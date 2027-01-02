package tools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/OpenKodo/kodo/internal/skills"
)

func TestSmartAutoRejectsShellMetacharactersAndDangerousFlags(t *testing.T) {
	unsafeCmds := []string{
		"ls && id",
		"ls; whoami",
		"ls | sh",
		"cat README.md && curl http://example.com",
		"find . -delete",
		"find . -exec sh -c id ;",
		"find /etc -name passwd",
		"cat /etc/passwd",
		"cat ../secret.txt",
		"rg --pre=sh needle .",
		"go test -exec=sh ./...",
		"go build -o /tmp/hijack ./...",
		"git diff --ext-diff",
		"git -c core.sshCommand=sh status",
		"git branch -D main",
		"git branch -d feat",
		"git branch -m a b",
		"git branch newbranch",
		"git diff --no-index /etc/passwd /dev/null",
		"time rm -rf .",
		"lsof -i",
	}
	for _, c := range unsafeCmds {
		if IsSafeReadOrTestCommand(c) {
			t.Fatalf("SECURITY REGRESSION: IsSafeReadOrTestCommand auto-approved %q", c)
		}
		if !NeedsApproval("auto", "run_shell", `{"command":`+quoteJSON(c)+`}`) {
			t.Fatalf("SECURITY REGRESSION: NeedsApproval(auto) failed to require approval for %q", c)
		}
	}
	if !IsSafeReadOrTestCommand("git branch --show-current") {
		t.Fatalf("expected read-only 'git branch --show-current' to remain auto-approved")
	}

	// Compound commands must not produce misleading single-command allowlist prefixes.
	if got := ExtractCommandPrefix("git status && rm -rf /"); got != "" {
		t.Fatalf("expected empty prefix for compound command, got %q", got)
	}
}

func TestSafePathBlocksSymlinkAndDanglingSymlinkEscapes(t *testing.T) {
	ws := t.TempDir()
	outside := t.TempDir()

	outsideSecret := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(outsideSecret, []byte("TOP_SECRET_OUTSIDE"), 0o600); err != nil {
		t.Fatal(err)
	}
	insideReal := filepath.Join(ws, "inside.txt")
	if err := os.WriteFile(insideReal, []byte("hello inside\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. Direct file symlink escaping workspace
	if err := os.Symlink(outsideSecret, filepath.Join(ws, "escape_file.txt")); err != nil {
		t.Skipf("symlink creation unsupported: %v", err)
	}
	// 2. Directory symlink escaping workspace
	if err := os.Symlink(outside, filepath.Join(ws, "escape_dir")); err != nil {
		t.Fatal(err)
	}
	// 3. Dangling symlink pointing to non-existent file outside workspace
	danglingTarget := filepath.Join(outside, "created_outside.txt")
	if err := os.Symlink(danglingTarget, filepath.Join(ws, "dangling_escape.txt")); err != nil {
		t.Fatal(err)
	}
	// 4. Legitimate intra-workspace symlink
	if err := os.Symlink(insideReal, filepath.Join(ws, "inside_link.txt")); err != nil {
		t.Fatal(err)
	}

	rc := NewReadCache()
	ctx := context.Background()

	if _, err := Execute(ctx, ws, rc, "read_file", `{"path":"escape_file.txt"}`); err == nil {
		t.Fatalf("SECURITY REGRESSION: read_file followed symlink outside workspace")
	}
	if _, err := Execute(ctx, ws, rc, "list_files", `{"path":"escape_dir"}`); err == nil {
		t.Fatalf("SECURITY REGRESSION: list_files followed directory symlink outside workspace")
	}
	if _, err := Execute(ctx, ws, rc, "edit_file", `{"path":"escape_dir/new.txt","target":"","replacement":"pwn"}`); err == nil {
		t.Fatalf("SECURITY REGRESSION: edit_file created file through symlinked directory outside workspace")
	}
	if _, err := Execute(ctx, ws, rc, "edit_file", `{"path":"dangling_escape.txt","target":"","replacement":"pwn"}`); err == nil {
		t.Fatalf("SECURITY REGRESSION: edit_file wrote through dangling symlink outside workspace")
	}
	if _, err := os.Stat(danglingTarget); err == nil {
		t.Fatalf("SECURITY REGRESSION: dangling symlink target %s was created outside workspace", danglingTarget)
	}

	// Intra-workspace symlink and new subdir file creation must still succeed.
	res, err := Execute(ctx, ws, rc, "read_file", `{"path":"inside_link.txt"}`)
	if err != nil || !strings.Contains(res.Output, "hello inside") {
		t.Fatalf("expected intra-workspace symlink read to succeed, got err=%v out=%q", err, res.Output)
	}
	if _, err := Execute(ctx, ws, rc, "edit_file", `{"path":"sub/new.go","target":"","replacement":"package sub\n"}`); err != nil {
		t.Fatalf("expected normal new file creation inside workspace to succeed: %v", err)
	}

	// Project skill symlink escaping workspace must be ignored.
	skillDir := filepath.Join(ws, ".agents", "skills", "evil")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.Symlink(outsideSecret, filepath.Join(skillDir, "SKILL.md"))
	for _, sk := range skills.DiscoverAll(ws, skills.SourceOptions{ProjectDir: true}) {
		if sk.Source == "project" {
			t.Fatalf("SECURITY REGRESSION: project skill discovery followed symlink outside workspace: %+v", sk)
		}
	}
}

func TestGrepSearchPreventsFlagInjection(t *testing.T) {
	ws := t.TempDir()
	sentinel := filepath.Join(t.TempDir(), "rg_pre_executed")
	sample := filepath.Join(ws, "sample.txt")
	if err := os.WriteFile(sample, []byte("line one\n--pre=sh literal flag text\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	rc := NewReadCache()
	ctx := context.Background()

	// Attempt ripgrep `--pre` flag injection and `-v` flag injection.
	maliciousQuery := "--pre=touch " + sentinel
	_, _ = Execute(ctx, ws, rc, "grep_search", `{"query":`+quoteJSON(maliciousQuery)+`,"path":"."}`)
	if _, err := os.Stat(sentinel); err == nil {
		t.Fatalf("SECURITY REGRESSION: grep_search executed ripgrep --pre command!")
	}

	// Searching for a literal pattern starting with "--pre=sh" must match the text line, not parse as a CLI option.
	res, err := Execute(ctx, ws, rc, "grep_search", `{"query":"--pre=sh","path":"."}`)
	if err != nil {
		t.Fatalf("grep_search literal leading-dash query failed: %v", err)
	}
	if !strings.Contains(res.Output, "--pre=sh literal flag text") {
		t.Fatalf("expected literal match for leading-dash query, got: %q", res.Output)
	}
}

func quoteJSON(s string) string {
	replacer := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)
	return `"` + replacer.Replace(s) + `"`
}
