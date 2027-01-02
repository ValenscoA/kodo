package config

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestShellAllowlistRejectsMetacharactersAndDangerousFlags(t *testing.T) {
	cfg := Default()
	ws := t.TempDir()
	cfg.AllowCommandPrefix(ws, "pnpm exec vitest")
	cfg.AllowCommandPrefix(ws, "git branch")

	bypasses := []string{
		"git status && touch /tmp/kodo-pwn",
		"git status; id",
		"git status | cat",
		"git status || whoami",
		"go test $(whoami)",
		`go test "$(whoami)"`,
		"go test `id`",
		"git diff > /tmp/out",
		"git diff < /etc/passwd",
		"go test\nid",
		"go test -exec=sh ./...",
		"go test -toolexec=sh ./...",
		"go build -o /tmp/evil ./cmd/kodo",
		"go vet -vettool=/tmp/evil ./...",
		"git -c core.pager=sh status",
		"git diff --ext-diff",
		"git diff --output=/tmp/leak",
		"git diff --no-index /etc/passwd /dev/null",
		"git branch -D main",
		"git branch -d feat",
		"git branch -m old new",
		"git branch -f main HEAD~1",
		"git branch newbranch",
		"git branch --delete main",
		"GOFLAGS=-exec=sh go test ./...",
		"./git status",
		"/tmp/git status",
	}
	for _, cmd := range bypasses {
		if cfg.IsCommandAllowed(ws, cmd) {
			t.Fatalf("SECURITY REGRESSION: IsCommandAllowed permitted unsafe command %q", cmd)
		}
	}

	// Windows cmd.exe metacharacters (%VAR% and ^) must be rejected by Windows command tokenizer.
	for _, winUnsafe := range []string{
		"echo %SECRET%",
		`echo "%SECRET%"`,
		"echo a^b",
	} {
		if _, ok := tokenizeSingleCommandForOS(winUnsafe, "windows"); ok {
			t.Fatalf("SECURITY REGRESSION: tokenizeSingleCommandForOS(windows) accepted %q", winUnsafe)
		}
	}
	// Unix keeps % format placeholders working (e.g. git log --format=%H).
	if _, ok := tokenizeSingleCommandForOS("git log --format=%H", "linux"); !ok {
		t.Fatalf("expected git log --format=%%H to tokenize cleanly on Unix")
	}

	// Unsafe prefixes themselves cannot be added to allowlists.
	before := len(cfg.SafeCommandAllowlist)
	cfg.AllowCommandPrefix("", "git status && rm")
	cfg.AllowCommandPrefix("", "git")
	cfg.AllowCommandPrefix("", "find . -delete")
	cfg.AllowCommandPrefix("", "git branch -D")
	if len(cfg.SafeCommandAllowlist) != before {
		t.Fatalf("AllowCommandPrefix accepted unsafe prefix: %v", cfg.SafeCommandAllowlist)
	}

	// Clean legitimate developer commands remain allowed.
	legit := []string{
		"git status",
		"git diff HEAD~1",
		"git branch",
		"git branch -a",
		"git branch -vv",
		"git branch --show-current",
		"git branch --list 'feat*'",
		"go test -race -count=1 ./...",
		"pnpm exec vitest run src/app.test.ts",
	}
	for _, cmd := range legit {
		if !cfg.IsCommandAllowed(ws, cmd) {
			t.Fatalf("expected clean command %q to be allowed", cmd)
		}
	}
}

func TestKeychainSecretStorageAndFilePermissions(t *testing.T) {
	memStore := NewMemorySecretStore()
	SetSecretStoreForTesting(memStore)
	defer SetSecretStoreForTesting(nil)

	dir := t.TempDir()
	cfgFile := filepath.Join(dir, "kodo", "config.json")

	cfg := Default()
	cfg.Workspace = dir
	cfg.ApplyDesktopSignIn("test-openkodo-token-999", DefaultBaseURL, "sec@openkodo.ai", "Pro")
	for i := range cfg.Providers {
		if cfg.Providers[i].ID == "anthropic" {
			cfg.Providers[i].APIKey = "test-provider-credential-777"
			cfg.Providers[i].Enabled = true
		}
	}

	if err := cfg.SaveToPath(cfgFile); err != nil {
		t.Fatalf("SaveToPath failed: %v", err)
	}

	rawBytes, err := os.ReadFile(cfgFile)
	if err != nil {
		t.Fatalf("ReadFile failed: %v", err)
	}
	rawJSON := string(rawBytes)
	if strings.Contains(rawJSON, "test-openkodo-token-999") || strings.Contains(rawJSON, "test-provider-credential-777") {
		t.Fatalf("SECURITY REGRESSION: plaintext API key written to config.json when keychain is available:\n%s", rawJSON)
	}
	if !strings.Contains(rawJSON, KeychainRefPrefix+"primary") || !strings.Contains(rawJSON, KeychainRefPrefix+"provider:anthropic") {
		t.Fatalf("expected keychain reference placeholders in config.json, got:\n%s", rawJSON)
	}

	if runtime.GOOS != "windows" {
		info, err := os.Stat(cfgFile)
		if err != nil {
			t.Fatalf("Stat failed: %v", err)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Fatalf("expected 0600 permissions on config.json, got %04o", perm)
		}
	}

	loaded := LoadFromPath(cfgFile)
	if loaded.APIKey != "test-openkodo-token-999" {
		t.Fatalf("expected primary APIKey restored from SecretStore, got %q", loaded.APIKey)
	}
	p, ok := loaded.ProviderByID("anthropic")
	if !ok || p.APIKey != "test-provider-credential-777" {
		t.Fatalf("expected anthropic APIKey restored from SecretStore, got %q", p.APIKey)
	}

	loaded.SignOutOpenKodo()
	if _, err := memStore.Get("primary"); err == nil {
		t.Fatalf("expected primary secret purged from SecretStore after SignOutOpenKodo")
	}
}
