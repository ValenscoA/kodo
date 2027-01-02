package worktree

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestDirBackupRollbackPreservesFilesBeyondBackupCap(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir := t.TempDir()

	for i := 0; i < 415; i++ {
		p := filepath.Join(dir, fmt.Sprintf("file_%03d.txt", i))
		if err := os.WriteFile(p, []byte(fmt.Sprintf("orig-%03d", i)), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	cp, err := CreatePreTurnSnapshot(dir, "th-nongit", "baseline", 0, 1)
	if err != nil {
		t.Fatalf("CreatePreTurnSnapshot failed: %v", err)
	}
	if cp.BackupDir == "" {
		t.Fatal("expected BackupDir for non-git workspace")
	}

	first := filepath.Join(dir, "file_000.txt")
	if err := os.WriteFile(first, []byte("modified"), 0o644); err != nil {
		t.Fatal(err)
	}
	created := filepath.Join(dir, "created_later.txt")
	if err := os.WriteFile(created, []byte("remove me"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := RollbackCheckpoint(dir, cp); err != nil {
		t.Fatalf("RollbackCheckpoint failed: %v", err)
	}

	gotFirst, err := os.ReadFile(first)
	if err != nil || string(gotFirst) != "orig-000" {
		t.Fatalf("expected file_000.txt restored to orig-000, got %q err=%v", string(gotFirst), err)
	}
	if _, err := os.Stat(created); !os.IsNotExist(err) {
		t.Fatalf("expected created_later.txt removed on rollback, err=%v", err)
	}
	for i := 400; i < 415; i++ {
		p := filepath.Join(dir, fmt.Sprintf("file_%03d.txt", i))
		got, err := os.ReadFile(p)
		want := fmt.Sprintf("orig-%03d", i)
		if err != nil || string(got) != want {
			t.Fatalf("expected %s preserved (%q), got %q err=%v", filepath.Base(p), want, string(got), err)
		}
	}
}

func TestCurrentBranchAndInspectGitStatusSpacesAndUnicode(t *testing.T) {
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}

	run("init", "-b", "feat/test-branch")
	run("config", "user.email", "test@example.com")
	run("config", "user.name", "Test User")
	if err := os.WriteFile(filepath.Join(dir, "old file.txt"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "old file.txt")
	run("commit", "-m", "init")

	if got := CurrentBranch(dir); got != "feat/test-branch" {
		t.Fatalf("expected CurrentBranch=feat/test-branch, got %q", got)
	}

	run("mv", "old file.txt", "new file.txt")
	if err := os.WriteFile(filepath.Join(dir, "café résumé.txt"), []byte("two\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "café résumé.txt")
	if err := os.WriteFile(filepath.Join(dir, "hello world.txt"), []byte("three\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	st := InspectGitStatus(dir)
	if !st.IsRepo || st.Branch != "feat/test-branch" {
		t.Fatalf("unexpected git status header: %+v", st)
	}
	staged := map[string]string{}
	for _, f := range st.Staged {
		staged[f.Path] = f.Code
	}
	if staged["new file.txt"] != "R" || staged["café résumé.txt"] != "A" {
		t.Fatalf("expected unquoted spaced/unicode staged paths, got %+v", st.Staged)
	}
	foundUntracked := false
	for _, f := range st.Unstaged {
		if f.Path == "hello world.txt" && f.Code == "?" {
			foundUntracked = true
		}
	}
	if !foundUntracked {
		t.Fatalf("expected untracked 'hello world.txt', got %+v", st.Unstaged)
	}
}
