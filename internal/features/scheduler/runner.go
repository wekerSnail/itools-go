package scheduler

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

const defaultTimeout = 600 * time.Second

func timeoutFor(task Task) time.Duration {
	if task.TimeoutSeconds != nil && *task.TimeoutSeconds > 0 {
		return time.Duration(*task.TimeoutSeconds) * time.Second
	}
	return defaultTimeout
}

func (e *Engine) run(task Task) (code int, timedOut bool, err error) {
	switch task.Type {
	case TypeJS:
		return e.runScript(task)
	default:
		return e.runCommand(task)
	}
}

func (e *Engine) runCommand(task Task) (int, bool, error) {
	command := applyCmdVariables(task.Command, task.RuntimeVariables())
	dir, err := os.MkdirTemp("", "itools_cmd_")
	if err != nil {
		return -1, false, err
	}
	defer os.RemoveAll(dir)

	script := dir + string(os.PathSeparator) + "task_" + safeFileName(task.ID) + ".cmd"
	if err := os.WriteFile(script, []byte(command), 0o600); err != nil {
		return -1, false, err
	}

	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		cmd = exec.Command("cmd", "/c", script)
	} else {
		cmd = exec.Command("sh", script)
	}
	hideConsole(cmd)
	return e.runProcess(cmd, task, task.Name, "["+task.Name+"]")
}

func (e *Engine) runScript(task Task) (int, bool, error) {
	script := ""
	if task.Script != nil {
		script = *task.Script
	}
	if script == "" {
		return -1, false, fmt.Errorf("JS 脚本为空")
	}
	node, ok := e.nodePath()
	if !ok {
		return -1, false, fmt.Errorf("未检测到 Node.js，请先安装并配置 PATH")
	}

	variables, err := json.Marshal(task.RuntimeVariables())
	if err != nil {
		return -1, false, err
	}
	dir, err := os.MkdirTemp("", "itools_js_")
	if err != nil {
		return -1, false, err
	}
	defer os.RemoveAll(dir)

	path := dir + string(os.PathSeparator) + "task_" + safeFileName(task.ID) + ".js"
	content := "const vars = " + string(variables) + ";\n" + script
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		return -1, false, err
	}
	cmd := exec.Command(node, path)
	hideConsole(cmd)
	return e.runProcess(cmd, task, task.Name, "["+task.Name+"][JS]")
}

func (e *Engine) runProcess(cmd *exec.Cmd, task Task, label, prefix string) (int, bool, error) {
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return -1, false, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return -1, false, err
	}
	if err := cmd.Start(); err != nil {
		return -1, false, err
	}
	pid := cmd.Process.Pid
	if !e.setActive(task.ID, pid) {
		_ = cmd.Wait()
		return -1, true, nil
	}
	defer e.clearActive(task.ID, pid)

	var scannerWG sync.WaitGroup
	scannerWG.Add(2)
	go func() {
		defer scannerWG.Done()
		scanLines(stdout, func(line string) {
			e.logs.Append(prefix + " " + line)
		})
	}()
	go func() {
		defer scannerWG.Done()
		scanLines(stderr, func(line string) {
			e.logs.Append(prefix + "[ERR] " + line)
		})
	}()

	done := make(chan error, 1)
	go func() {
		done <- cmd.Wait()
	}()

	timer := time.NewTimer(timeoutFor(task))
	defer timer.Stop()
	select {
	case waitErr := <-done:
		scannerWG.Wait()
		return exitCode(waitErr), false, nil
	case <-timer.C:
		killTree(pid)
		if !waitDone(done, killWait) {
			_ = cmd.Process.Kill()
			waitDone(done, time.Second)
		}
		// The process may have left a child holding the pipes: close
		// them so the readers finish instead of blocking the task.
		_ = stdout.Close()
		_ = stderr.Close()
		scannerWG.Wait()
		return -1, true, nil
	}
}

const (
	maxLogLineBytes = 1024 * 1024
	killWait        = 5 * time.Second
)

func waitDone(done <-chan error, timeout time.Duration) bool {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
		return true
	case <-timer.C:
		return false
	}
}

func (e *Engine) setActive(taskID string, pid int) bool {
	e.mu.Lock()
	if e.stopping {
		e.mu.Unlock()
		killTree(pid)
		return false
	}
	e.active[taskID] = pid
	e.mu.Unlock()
	return true
}

func (e *Engine) clearActive(taskID string, pid int) {
	e.mu.Lock()
	if e.active[taskID] == pid {
		delete(e.active, taskID)
	}
	e.mu.Unlock()
}

func scanLines(reader io.Reader, fn func(string)) {
	buffered := bufio.NewReaderSize(reader, 64*1024)
	for {
		line, truncated, err := readLogLine(buffered, maxLogLineBytes)
		if err != nil && len(line) == 0 && !truncated {
			return
		}
		if truncated {
			line += " [输出过长，已截断]"
		}
		fn(line)
		if err != nil {
			return
		}
	}
}

// readLogLine reads one line up to limit bytes, draining the rest of an
// overlong line so the child never blocks on a full pipe.
func readLogLine(reader *bufio.Reader, limit int) (string, bool, error) {
	var buffer []byte
	truncated := false
	for {
		fragment, err := reader.ReadSlice('\n')
		if len(fragment) > 0 {
			if room := limit - len(buffer); room > 0 {
				if len(fragment) > room {
					buffer = append(buffer, fragment[:room]...)
					truncated = true
				} else {
					buffer = append(buffer, fragment...)
				}
			} else {
				truncated = true
			}
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		return strings.TrimRight(string(buffer), "\r\n"), truncated, err
	}
}

func exitCode(err error) int {
	if err == nil {
		return 0
	}
	if exitError, ok := err.(*exec.ExitError); ok {
		return exitError.ExitCode()
	}
	return -1
}

func (e *Engine) nodePath() (string, bool) {
	e.nodeOnce.Do(func() {
		path, err := exec.LookPath("node")
		e.node = path
		e.nodeOK = err == nil
	})
	return e.node, e.nodeOK
}

func safeFileName(value string) string {
	var builder strings.Builder
	for _, r := range value {
		switch {
		case r >= 'a' && r <= 'z',
			r >= 'A' && r <= 'Z',
			r >= '0' && r <= '9',
			r == '-', r == '_':
			builder.WriteRune(r)
		default:
			builder.WriteByte('_')
		}
	}
	if builder.Len() == 0 {
		return "task"
	}
	return builder.String()
}

func killTree(pid int) {
	if pid <= 0 {
		return
	}
	if runtime.GOOS == "windows" {
		kill := exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(pid))
		hideConsole(kill)
		_ = kill.Run()
		return
	}
	if process, err := os.FindProcess(pid); err == nil {
		_ = process.Kill()
	}
}
