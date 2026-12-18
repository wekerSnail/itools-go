package scheduler

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"itools/internal/core/jsontime"
	"itools/internal/core/store"
)

func TestFixedOccurrence(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.Local)
	task := Task{
		StartAt:       jsontime.From(start),
		IntervalValue: 5,
		IntervalUnit:  UnitMinute,
	}
	if got := occurrenceIndex(task, start.Add(12*time.Minute)); got != 2 {
		t.Fatalf("occurrence = %d, want 2", got)
	}
	if got := occurrenceIndex(task, start.Add(-time.Minute)); got != -1 {
		t.Fatalf("occurrence before start = %d, want -1", got)
	}
}

func TestMonthOccurrenceClampsMonthEnd(t *testing.T) {
	start := time.Date(2026, 1, 31, 9, 0, 0, 0, time.Local)
	task := Task{
		StartAt:       jsontime.From(start),
		IntervalValue: 1,
		IntervalUnit:  UnitMonth,
	}
	february := time.Date(2026, 2, 28, 10, 0, 0, 0, time.Local)
	if got := occurrenceIndex(task, february); got != 1 {
		t.Fatalf("february occurrence = %d, want 1", got)
	}
	march := time.Date(2026, 3, 31, 10, 0, 0, 0, time.Local)
	if got := occurrenceIndex(task, march); got != 2 {
		t.Fatalf("march occurrence = %d, want 2", got)
	}
}

func TestApplyCmdVariables(t *testing.T) {
	got := applyCmdVariables(`echo "{{name}}"`, map[string]any{"name": `a&b`})
	if got != `echo "a&b"` {
		t.Fatalf("command = %q", got)
	}
	got = applyCmdVariables(`echo {{value}}`, map[string]any{"value": 100})
	if got != `echo "100"` {
		t.Fatalf("number command = %q", got)
	}
}

func TestEscapeCmdLiteral(t *testing.T) {
	got := escapeCmdLiteral("100%\n\"x\"!y")
	want := `"100%% ""x""^!y"`
	if got != want {
		t.Fatalf("escape = %q, want %q", got, want)
	}
}

func TestTaskJSONCompatibility(t *testing.T) {
	old := `{
		"id":"t1",
		"name":"旧任务",
		"type":"terminalCommand",
		"command":"echo hi",
		"startAt":"2026-01-01T09:00:00.000",
		"intervalMinutes":5,
		"intervalUnit":"minute",
		"variables":{"name":"Ada"},
		"script":null
	}`
	var task Task
	if err := json.Unmarshal([]byte(old), &task); err != nil {
		t.Fatal(err)
	}
	if task.IntervalValue != 5 || !task.Enabled {
		t.Fatalf("task = %+v", task)
	}
	if len(task.Variables) != 1 || task.Variables[0].Name != "name" || task.Variables[0].Value != "Ada" {
		t.Fatalf("variables = %+v", task.Variables)
	}
	data, err := json.Marshal(task)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"startAt":"2026-01-01T09:00:00.000"`) {
		t.Fatalf("startAt format changed: %s", data)
	}
}

func TestTaskRejectsMissingFields(t *testing.T) {
	var task Task
	if err := json.Unmarshal([]byte(`{"id":"x"}`), &task); err == nil {
		t.Fatal("expected an error")
	}
}

func TestRunCommand(t *testing.T) {
	engine := NewEngine(store.New(t.TempDir()), nil)
	defer engine.Stop()
	task := Task{
		ID:            "t1",
		Name:          "echo",
		Type:          TypeTerminal,
		Command:       "echo hello",
		StartAt:       jsontime.Now(),
		IntervalValue: 1,
		IntervalUnit:  UnitMinute,
		Enabled:       true,
	}
	code, timedOut, err := engine.run(task)
	if err != nil || timedOut || code != 0 {
		t.Fatalf("run = code %d timedOut %v err %v", code, timedOut, err)
	}
	found := false
	for _, line := range engine.Logs() {
		if strings.Contains(line, "[echo] hello") {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("log does not contain output: %v", engine.Logs())
	}
}

func TestIntervalClamped(t *testing.T) {
	var task Task
	if err := json.Unmarshal([]byte(`{
		"id":"x","name":"n","startAt":"2026-01-01T09:00:00.000",
		"intervalValue":0,"intervalUnit":"minute"
	}`), &task); err != nil {
		t.Fatal(err)
	}
	if task.IntervalValue != 1 {
		t.Fatalf("interval = %d, want 1", task.IntervalValue)
	}
}

func testTask(id, name string) Task {
	return Task{
		ID:            id,
		Name:          name,
		Type:          TypeTerminal,
		Command:       "echo hi",
		StartAt:       jsontime.Now(),
		IntervalValue: 5,
		IntervalUnit:  UnitMinute,
		Enabled:       true,
	}
}

// blockTasksFile replaces scheduler/tasks.json with a directory so the
// next save fails at the atomic rename.
func blockTasksFile(t *testing.T, base string) {
	t.Helper()
	target := filepath.Join(base, "scheduler", "tasks.json")
	if err := os.Remove(target); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestAddRollsBackOnSaveFailure(t *testing.T) {
	base := t.TempDir()
	engine := NewEngine(store.New(base), nil)
	defer engine.Stop()
	blockTasksFile(t, base)
	if err := engine.Add(testTask("t1", "first")); err == nil {
		t.Fatal("expected the save to fail")
	}
	if tasks := engine.Tasks(); len(tasks) != 0 {
		t.Fatalf("tasks = %+v, want empty after failed Add", tasks)
	}
}

func TestUpdateAndRemoveRollBackOnSaveFailure(t *testing.T) {
	base := t.TempDir()
	engine := NewEngine(store.New(base), nil)
	defer engine.Stop()
	if err := engine.Add(testTask("t1", "first")); err != nil {
		t.Fatal(err)
	}
	blockTasksFile(t, base)

	updated := testTask("t1", "renamed")
	if err := engine.Update(updated); err == nil {
		t.Fatal("expected Update save to fail")
	}
	task, ok := engine.Task("t1")
	if !ok || task.Name != "first" {
		t.Fatalf("task after failed Update = %+v, ok %v", task, ok)
	}
	if err := engine.Remove("t1"); err == nil {
		t.Fatal("expected Remove save to fail")
	}
	if tasks := engine.Tasks(); len(tasks) != 1 || tasks[0].Name != "first" {
		t.Fatalf("tasks after failed Remove = %+v", tasks)
	}
}

func TestParseVariableValue(t *testing.T) {
	if value, err := parseVariableValue("布尔", " TRUE "); err != nil || value != true {
		t.Fatalf("boolean true = %v, %v", value, err)
	}
	if value, err := parseVariableValue("布尔", "false"); err != nil || value != false {
		t.Fatalf("boolean false = %v, %v", value, err)
	}
	if _, err := parseVariableValue("布尔", "yes"); err == nil {
		t.Fatal("boolean accepted a non-boolean value")
	}
	if value, err := parseVariableValue("数字", " 3.5 "); err != nil || value != 3.5 {
		t.Fatalf("number = %v, %v", value, err)
	}
}

func TestSaveDraftValidatesContent(t *testing.T) {
	engine := NewEngine(store.New(t.TempDir()), nil)
	defer engine.Stop()
	controller := NewController(Deps{Engine: engine})

	emptyCommand := newDraft()
	emptyCommand.name = "空命令"
	emptyCommand.command = "   "
	controller.editing = emptyCommand
	if controller.saveDraft() {
		t.Fatal("saved a task with an empty command")
	}

	emptyScript := newDraft()
	emptyScript.name = "空脚本"
	emptyScript.taskType = 1
	controller.editing = emptyScript
	if controller.saveDraft() {
		t.Fatal("saved a JS task with an empty script")
	}

	terminal := newDraft()
	terminal.name = "终端"
	terminal.command = "echo hi"
	controller.editing = terminal
	if !controller.saveDraft() {
		t.Fatalf("terminal save failed: %s", controller.toast)
	}

	js := newDraft()
	js.name = "脚本"
	js.taskType = 1
	js.script.Buffer.Set("console.log(1)")
	controller.editing = js
	if !controller.saveDraft() {
		t.Fatalf("JS save failed: %s", controller.toast)
	}

	tasks := engine.Tasks()
	if len(tasks) != 2 {
		t.Fatalf("tasks = %d, want 2", len(tasks))
	}
	for _, task := range tasks {
		switch task.Name {
		case "终端":
			if task.Script != nil {
				t.Fatalf("terminal task script = %q, want nil", *task.Script)
			}
		case "脚本":
			if task.Script == nil || *task.Script != "console.log(1)" {
				t.Fatalf("JS task script = %v", task.Script)
			}
		}
	}
}

func TestRunCommandTimesOut(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("uses the Windows ping command to sleep")
	}
	engine := NewEngine(store.New(t.TempDir()), nil)
	defer engine.Stop()
	seconds := 1
	task := Task{
		ID:             "t1",
		Name:           "slow",
		Type:           TypeTerminal,
		Command:        "ping -n 10 127.0.0.1 >nul",
		StartAt:        jsontime.Now(),
		IntervalValue:  1,
		IntervalUnit:   UnitMinute,
		Enabled:        true,
		TimeoutSeconds: &seconds,
	}
	start := time.Now()
	code, timedOut, err := engine.run(task)
	if err != nil || !timedOut || code != -1 {
		t.Fatalf("run = code %d timedOut %v err %v", code, timedOut, err)
	}
	if elapsed := time.Since(start); elapsed > 8*time.Second {
		t.Fatalf("timeout took %v, want the process tree killed promptly", elapsed)
	}
}

func TestScanLinesTruncatesLongLine(t *testing.T) {
	long := strings.Repeat("x", 2*maxLogLineBytes)
	var lines []string
	scanLines(strings.NewReader(long+"\nnext\r\n\n"), func(line string) {
		lines = append(lines, line)
	})
	if len(lines) != 3 {
		t.Fatalf("lines = %d, want 3", len(lines))
	}
	if !strings.HasSuffix(lines[0], " [输出过长，已截断]") {
		t.Fatalf("long line was not marked as truncated: %.40q...", lines[0])
	}
	if len(lines[0]) > maxLogLineBytes+len(" [输出过长，已截断]") {
		t.Fatalf("long line kept %d bytes, want at most %d", len(lines[0]), maxLogLineBytes)
	}
	if lines[1] != "next" || lines[2] != "" {
		t.Fatalf("lines after the long line = %q", lines[1:])
	}
}

func TestLogBufferIgnoresAppendAfterClose(t *testing.T) {
	buffer := newLogBuffer(NewStore(store.New(t.TempDir())), nil)
	buffer.Close()
	buffer.Append("late")
	if messages := buffer.Messages(); len(messages) != 0 {
		t.Fatalf("messages after Close = %v, want none", messages)
	}
}

func TestConcurrentMutationsAndReload(t *testing.T) {
	engine := NewEngine(store.New(t.TempDir()), nil)
	defer engine.Stop()
	const count = 20
	var wg sync.WaitGroup
	for i := 0; i < count; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := engine.Add(testTask(string(rune('a'+i)), "task")); err != nil {
				t.Errorf("Add: %v", err)
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 10; i++ {
			engine.Reload()
		}
	}()
	wg.Wait()
	if tasks := engine.Tasks(); len(tasks) != count {
		t.Fatalf("tasks = %d, want %d", len(tasks), count)
	}
}
