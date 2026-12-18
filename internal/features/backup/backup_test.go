package backup

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"itools/internal/core/store"
)

func TestExportImportRoundTrip(t *testing.T) {
	dir := t.TempDir()
	dataStore := store.New(filepath.Join(dir, "data"))
	if err := dataStore.Write("settings/theme.json", []byte(`{"themeStyle":"modern"}`)); err != nil {
		t.Fatal(err)
	}
	if err := dataStore.Write("scheduler/tasks.json", []byte(`[]`)); err != nil {
		t.Fatal(err)
	}
	service := New(dataStore)
	backupPath := filepath.Join(dir, "backup.json")
	if _, err := service.Export(backupPath); err != nil {
		t.Fatal(err)
	}

	target := store.New(filepath.Join(dir, "target"))
	targetService := New(target)
	if _, err := targetService.Import(backupPath); err != nil {
		t.Fatal(err)
	}
	data, err := target.Read("settings/theme.json")
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != `{"themeStyle":"modern"}` {
		t.Fatalf("theme = %q", data)
	}
}

func TestImportRejectsNewerSchema(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "backup.json")
	content := `{"schemaVersion":99,"files":{}}`
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	service := New(store.New(dir))
	if _, err := service.Import(path); err == nil {
		t.Fatal("expected an error")
	}
}

func TestImportSkipsUnknownAndNonString(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "backup.json")
	content := `{
		"schemaVersion": 2,
		"files": {
			"settings/theme.json": "{\"themeStyle\":\"luxury\"}",
			"../outside.json": "nope",
			"settings/hotkeys.json": 3
		}
	}`
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	dataStore := store.New(filepath.Join(dir, "data"))
	service := New(dataStore)
	summary, err := service.Import(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(summary.Files) != 1 || summary.Files[0] != "settings/theme.json" {
		t.Fatalf("files = %v", summary.Files)
	}
	if _, err := os.Stat(filepath.Join(dir, "outside.json")); err == nil {
		t.Fatal("path traversal wrote outside the data directory")
	}
}

func TestImportRejectsInvalidJSON(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "backup.json")
	content := `{
		"schemaVersion": 2,
		"files": {
			"settings/theme.json": "not json"
		}
	}`
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	target := store.New(filepath.Join(dir, "data"))
	if err := target.Write("settings/theme.json", []byte(`{"old":true}`)); err != nil {
		t.Fatal(err)
	}
	service := New(target)
	if _, err := service.Import(path); err == nil {
		t.Fatal("expected invalid JSON to be rejected")
	}
	data, err := target.Read("settings/theme.json")
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != `{"old":true}` {
		t.Fatalf("theme = %q, want it unchanged", data)
	}
}

func TestImportRollsBackOnWriteFailure(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "backup.json")
	content := `{
		"schemaVersion": 2,
		"files": {
			"scheduler/tasks.json": "[]",
			"settings/theme.json": "{\"themeStyle\":\"new\"}"
		}
	}`
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	targetRoot := filepath.Join(dir, "data")
	target := store.New(targetRoot)
	if err := target.Write("scheduler/tasks.json", []byte(`[{"old":true}]`)); err != nil {
		t.Fatal(err)
	}
	// A directory at the second target makes its atomic rename fail.
	if err := os.MkdirAll(filepath.Join(targetRoot, "settings", "theme.json"), 0o755); err != nil {
		t.Fatal(err)
	}
	service := New(target)
	if _, err := service.Import(path); err == nil {
		t.Fatal("expected the import to fail")
	}
	data, err := target.Read("scheduler/tasks.json")
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != `[{"old":true}]` {
		t.Fatalf("tasks = %q, want the previous content restored", data)
	}
}

func TestExportSummaryIsSorted(t *testing.T) {
	dir := t.TempDir()
	dataStore := store.New(dir)
	if err := dataStore.Write("settings/theme.json", []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	if err := dataStore.Write("scheduler/tasks.json", []byte(`[]`)); err != nil {
		t.Fatal(err)
	}
	service := New(dataStore)
	path := filepath.Join(dir, "backup.json")
	summary, err := service.Export(path)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"scheduler/tasks.json", "settings/theme.json"}
	if len(summary.Files) != len(want) {
		t.Fatalf("files = %v, want %v", summary.Files, want)
	}
	for index := range want {
		if summary.Files[index] != want[index] {
			t.Fatalf("files = %v, want %v", summary.Files, want)
		}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		ExportedAt string `json:"exportedAt"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.ExportedAt != summary.ExportedAt.Format("2006-01-02T15:04:05.000") {
		t.Fatalf("exportedAt = %q, summary = %v", decoded.ExportedAt, summary.ExportedAt)
	}
}

func TestExportShape(t *testing.T) {
	dir := t.TempDir()
	dataStore := store.New(dir)
	if err := dataStore.Write("settings/theme.json", []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	service := New(dataStore)
	path := filepath.Join(dir, "backup.json")
	if _, err := service.Export(path); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded["schemaVersion"] != float64(2) || decoded["app"] != "itools-flutter" {
		t.Fatalf("payload = %v", decoded)
	}
}
