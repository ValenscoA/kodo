package tools

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestEditFilePreservesPermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX execute bit check is Unix-only")
	}
	dir := t.TempDir()
	script := filepath.Join(dir, "run.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho old\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(script, 0o755); err != nil {
		t.Fatal(err)
	}

	rc := NewReadCache()
	if _, err := Execute(context.Background(), dir, rc, "edit_file", `{"path":"run.sh","target":"echo old","replacement":"echo new"}`); err != nil {
		t.Fatalf("edit_file failed: %v", err)
	}
	info, err := os.Stat(script)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o755 {
		t.Fatalf("expected mode 0755 preserved, got %o", info.Mode().Perm())
	}
}

func TestShellCommandBuildsPlatformCmd(t *testing.T) {
	cmd := ShellCommand(context.Background(), "echo ok")
	if cmd == nil || len(cmd.Args) < 3 {
		t.Fatalf("expected valid shell command with args, got %+v", cmd)
	}
	if runtime.GOOS == "windows" {
		if cmd.Args[1] != "/C" {
			t.Fatalf("expected /C flag on Windows, got %v", cmd.Args)
		}
		return
	}
	if cmd.Args[0] != "/bin/sh" || cmd.Args[1] != "-c" {
		t.Fatalf("expected /bin/sh -c on Unix, got %v", cmd.Args)
	}
}

func TestBoundedHeadTailBufferCapsMemory(t *testing.T) {
	buf := NewBoundedHeadTailBuffer(600)
	headChunk := bytes.Repeat([]byte("H"), 500)
	midChunk := bytes.Repeat([]byte("M"), 2*1024*1024) // 2 MiB middle stream discarded in O(1) RAM
	tailChunk := bytes.Repeat([]byte("T"), 300)

	if _, err := buf.Write(headChunk); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 64; i++ {
		if _, err := buf.Write(midChunk[:32768]); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := buf.Write(tailChunk); err != nil {
		t.Fatal(err)
	}

	out := buf.String()
	if len(out) > 800 {
		t.Fatalf("expected bounded output string <= 800 bytes, got %d", len(out))
	}
	if !strings.HasPrefix(out, strings.Repeat("H", 400)) {
		t.Fatalf("expected preserved 400-byte head prefix")
	}
	if !strings.HasSuffix(out, strings.Repeat("T", 200)) {
		t.Fatalf("expected preserved 200-byte tail suffix")
	}
	if !strings.Contains(out, "bytes omitted to preserve KV cache") {
		t.Fatalf("expected truncation notice in output, got %q", out)
	}
}

func TestEditFileRejectsAmbiguousTarget(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "dup.txt")
	orig := "alpha\nrepeated line\nbeta\nrepeated line\n"
	if err := os.WriteFile(p, []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}
	rc := NewReadCache()
	_, err := Execute(context.Background(), dir, rc, "edit_file", `{"path":"dup.txt","target":"repeated line","replacement":"unique"}`)
	if err == nil || !strings.Contains(err.Error(), "2 locations") {
		t.Fatalf("expected ambiguous edit_file rejection mentioning 2 locations, got %v", err)
	}
	after, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != orig {
		t.Fatalf("expected file untouched after ambiguous edit rejection")
	}
}

func TestReadFileRejectsBinaryAndOversize(t *testing.T) {
	dir := t.TempDir()
	rc := NewReadCache()
	ctx := context.Background()

	binPath := filepath.Join(dir, "bin.dat")
	if err := os.WriteFile(binPath, []byte{'a', 'b', 0x00, 'c'}, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Execute(ctx, dir, rc, "read_file", `{"path":"bin.dat"}`); err == nil || !strings.Contains(err.Error(), "binary") {
		t.Fatalf("expected binary read_file rejection, got %v", err)
	}

	hugePath := filepath.Join(dir, "huge.txt")
	f, err := os.Create(hugePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(maxReadFileBytes + 1); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	_ = f.Close()
	if _, err := Execute(ctx, dir, rc, "read_file", `{"path":"huge.txt"}`); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("expected oversize read_file rejection, got %v", err)
	}
}

func TestExecGrepPureGo(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".git", "config"), []byte("needle_in_git\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "blob.bin"), []byte{'n', 'e', 'e', 'd', 'l', 'e', 0x00}, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "src", "app.go"), []byte("package main\n// needle_target\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	out, err := execGrepPureGo(context.Background(), dir, "needle_")
	if err != nil {
		t.Fatalf("execGrepPureGo failed: %v", err)
	}
	if !strings.Contains(out, "needle_target") {
		t.Fatalf("expected match in src/app.go, got %q", out)
	}
	if strings.Contains(out, "needle_in_git") {
		t.Fatalf("expected .git directory skipped, got %q", out)
	}

	noMatch, err := execGrepPureGo(context.Background(), dir, "definitely_absent_token")
	if err != nil || noMatch != "no matches found" {
		t.Fatalf("expected 'no matches found', got %q err=%v", noMatch, err)
	}

	if _, err := execGrepPureGo(context.Background(), dir, "[unclosed"); err == nil {
		t.Fatalf("expected invalid regex error from execGrepPureGo")
	}
	if _, err := Execute(context.Background(), dir, NewReadCache(), "grep_search", `{"query":"[unclosed","path":"."}`); err == nil {
		t.Fatalf("expected grep_search not to mask invalid regex errors")
	}
}
