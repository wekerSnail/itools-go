// Package logging writes the app's log to a file and to stderr.
package logging

import (
	"io"
	"log"
	"log/slog"
	"os"
	"path/filepath"
)

const maxLogSize = 5 << 20

// Setup opens path for appending and makes it the default slog output.
func Setup(path string) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		log.Printf("create log directory: %v", err)
		return
	}
	if info, err := os.Stat(path); err == nil && info.Size() >= maxLogSize {
		rotated := path + ".1"
		_ = os.Remove(rotated)
		if err := os.Rename(path, rotated); err != nil {
			_ = os.Remove(path)
		}
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		log.Printf("open log file: %v", err)
		return
	}
	handler := slog.NewTextHandler(io.MultiWriter(os.Stderr, file), &slog.HandlerOptions{
		Level: slog.LevelInfo,
	})
	slog.SetDefault(slog.New(handler))
}
