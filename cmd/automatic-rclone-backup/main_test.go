package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestStringList(t *testing.T) {
	var list stringList
	if err := list.Set("node_modules"); err != nil {
		t.Fatalf("Set() error = %v", err)
	}
	if err := list.Set("*.log"); err != nil {
		t.Fatalf("Set() error = %v", err)
	}
	want := []string{"node_modules", "*.log"}
	if !slices.Equal([]string(list), want) {
		t.Errorf("list = %v, want %v", []string(list), want)
	}
	if got := list.String(); got != "node_modules,*.log" {
		t.Errorf("String() = %q, want %q", got, "node_modules,*.log")
	}
}

func TestRunRejectsInvalidExcludeFlag(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "docs")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(root, "backup.conf")
	content := "destination = fake:backups\n" + src + "\n"
	if err := os.WriteFile(configPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	if code := run([]string{"--config", configPath, "--exclude", "[abc"}); code != 2 {
		t.Errorf("run() exit code = %d, want 2", code)
	}
}
