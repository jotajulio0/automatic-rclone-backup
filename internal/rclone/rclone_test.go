package rclone

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func fakeRclone(t *testing.T) (binary, argsFile string) {
	t.Helper()
	dir := t.TempDir()
	argsFile = filepath.Join(dir, "args.log")
	script := `#!/bin/sh
printf '%s\n' "$@" >> "$ARGS_FILE"
case "$1" in
listremotes)
	printf 'gdrive:\nlocal:\n'
	;;
lsf)
	printf 'backup-host-20260101-000000.tar.gz\n/backup-host-20260102-000000.tar.gz\n'
	;;
copy)
	if [ "$2" = "/fail" ]; then
		printf 'upload failed\n' >&2
		exit 3
	fi
	;;
deletefile)
	;;
*)
	printf 'unexpected command\n' >&2
	exit 2
	;;
esac
`
	binary = filepath.Join(dir, "rclone")
	if err := os.WriteFile(binary, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ARGS_FILE", argsFile)
	return binary, argsFile
}

func readArgs(t *testing.T, argsFile string) []string {
	t.Helper()
	data, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
}

func TestClientCommands(t *testing.T) {
	binary, argsFile := fakeRclone(t)
	client := New(binary)
	ctx := context.Background()

	remotes, err := client.ListRemotes(ctx)
	if err != nil {
		t.Fatalf("ListRemotes() error = %v", err)
	}
	if want := []string{"gdrive", "local"}; !reflect.DeepEqual(remotes, want) {
		t.Errorf("ListRemotes() = %v, want %v", remotes, want)
	}

	files, err := client.ListFiles(ctx, "gdrive:backups")
	if err != nil {
		t.Fatalf("ListFiles() error = %v", err)
	}
	wantFiles := []string{"backup-host-20260101-000000.tar.gz", "backup-host-20260102-000000.tar.gz"}
	if !reflect.DeepEqual(files, wantFiles) {
		t.Errorf("ListFiles() = %v, want %v", files, wantFiles)
	}

	if err := client.Copy(ctx, "/tmp/archive.tar.gz", "gdrive:backups"); err != nil {
		t.Fatalf("Copy() error = %v", err)
	}
	if err := client.DeleteFile(ctx, "gdrive:backups/old.tar.gz"); err != nil {
		t.Fatalf("DeleteFile() error = %v", err)
	}

	args := readArgs(t, argsFile)
	want := []string{
		"listremotes",
		"lsf", "--files-only", "gdrive:backups",
		"copy", "/tmp/archive.tar.gz", "gdrive:backups",
		"deletefile", "gdrive:backups/old.tar.gz",
	}
	if !reflect.DeepEqual(args, want) {
		t.Errorf("invocations = %v, want %v", args, want)
	}
}

func TestClientErrorIncludesStderr(t *testing.T) {
	binary, _ := fakeRclone(t)
	err := New(binary).Copy(context.Background(), "/fail", "gdrive:backups")
	if err == nil {
		t.Fatal("Copy() error = nil")
	}
	for _, want := range []string{"rclone copy", "upload failed"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %v, want substring %q", err, want)
		}
	}
}

func TestJoinRemote(t *testing.T) {
	tests := []struct {
		dir, name, want string
	}{
		{"gdrive:backups", "a.tar.gz", "gdrive:backups/a.tar.gz"},
		{"gdrive:backups/", "a.tar.gz", "gdrive:backups/a.tar.gz"},
		{"gdrive:backups/nested", "a.tar.gz", "gdrive:backups/nested/a.tar.gz"},
		{"gdrive:", "a.tar.gz", "gdrive:a.tar.gz"},
		{"gdrive:/", "a.tar.gz", "gdrive:a.tar.gz"},
	}
	for _, tt := range tests {
		if got := JoinRemote(tt.dir, tt.name); got != tt.want {
			t.Errorf("JoinRemote(%q, %q) = %q, want %q", tt.dir, tt.name, got, tt.want)
		}
	}
}

func TestClientWithRealRclone(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	if _, err := exec.LookPath("rclone"); err != nil {
		t.Skip("rclone binary not available")
	}

	ctx := context.Background()
	root := t.TempDir()
	src := filepath.Join(root, "archive.tar.gz")
	if err := os.WriteFile(src, []byte("content"), 0o600); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(root, "remote")
	client := New("rclone")

	if err := client.Copy(ctx, src, dest); err != nil {
		t.Fatalf("Copy() error = %v", err)
	}
	files, err := client.ListFiles(ctx, dest)
	if err != nil {
		t.Fatalf("ListFiles() error = %v", err)
	}
	if want := []string{"archive.tar.gz"}; !reflect.DeepEqual(files, want) {
		t.Fatalf("ListFiles() = %v, want %v", files, want)
	}
	if err := client.DeleteFile(ctx, JoinRemote(dest, "archive.tar.gz")); err != nil {
		t.Fatalf("DeleteFile() error = %v", err)
	}
	files, err = client.ListFiles(ctx, dest)
	if err != nil {
		t.Fatalf("ListFiles() after delete error = %v", err)
	}
	if len(files) != 0 {
		t.Errorf("files after delete = %v, want none", files)
	}
}
