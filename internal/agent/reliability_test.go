package agent

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/OpenKodo/kodo/internal/config"
	"github.com/OpenKodo/kodo/internal/gateway"
	"github.com/OpenKodo/kodo/internal/router"
	"github.com/OpenKodo/kodo/internal/store"
	"github.com/OpenKodo/kodo/internal/tools"
)

func TestSafeCompactionTailStartNeverOrphansToolMessages(t *testing.T) {
	msgs := []gateway.Message{
		{Role: "system", Content: "sys"},
		{Role: "user", Content: "u1"},
		{Role: "assistant", ToolCalls: []gateway.ToolCall{{ID: "c1", Type: "function", Function: gateway.FunctionCall{Name: "read_file", Arguments: `{}`}}}},
		{Role: "tool", ToolCallID: "c1", Name: "read_file", Content: "r1"},
		{Role: "tool", ToolCallID: "c2", Name: "read_file", Content: "r2"},
		{Role: "assistant", Content: "a1"},
		{Role: "user", Content: "u2"},
	}
	if got := safeCompactionTailStart(msgs, 4); got != 2 {
		t.Fatalf("expected tailStart=2 so tool messages are never orphaned, got %d", got)
	}
}

func TestPruneInvalidatesReadCache(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	ws := t.TempDir()
	sample := filepath.Join(ws, "main.go")
	if err := os.WriteFile(sample, []byte("package main\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := config.Default()
	cfg.Workspace = ws
	e := NewEngine(cfg, nil)
	e.Store = &store.SessionStore{Path: filepath.Join(t.TempDir(), "sessions.json")}
	defer e.CloseAll()

	th := e.ActiveThread()
	if _, err := tools.Execute(context.Background(), ws, th.readCache, "read_file", `{"path":"main.go"}`); err != nil {
		t.Fatal(err)
	}
	r2, err := tools.Execute(context.Background(), ws, th.readCache, "read_file", `{"path":"main.go"}`)
	if err != nil || !r2.DedupHit {
		t.Fatalf("expected dedup hit before pruning, got %+v err=%v", r2, err)
	}

	th.Messages = append(th.Messages,
		gateway.Message{Role: "assistant", ToolCalls: []gateway.ToolCall{{ID: "call_1", Type: "function", Function: gateway.FunctionCall{Name: "read_file", Arguments: `{"path":"main.go"}`}}}},
		gateway.Message{Role: "tool", ToolCallID: "call_1", Name: "read_file", Content: strings.Repeat("verbose tool output line\n", 80)},
	)

	freed := e.PruneLargeToolOutputs(th.ID)
	if freed <= 0 {
		t.Fatalf("expected PruneLargeToolOutputs to free tokens, got %d", freed)
	}

	r3, err := tools.Execute(context.Background(), ws, th.readCache, "read_file", `{"path":"main.go"}`)
	if err != nil || r3.DedupHit {
		t.Fatalf("expected fresh read after pruning invalidated ReadCache, got %+v err=%v", r3, err)
	}
}

func TestTruncateRunesUTF8Safe(t *testing.T) {
	src := "🚀你好世界αβγδ"
	got := truncateRunes(src, 4)
	if !utf8.ValidString(got) || got != "🚀你好世" {
		t.Fatalf("expected valid 4-rune prefix '🚀你好世', got %q (valid=%v)", got, utf8.ValidString(got))
	}
}

type mockSequentialBrowser struct {
	mu        sync.Mutex
	active    atomic.Int32
	maxActive atomic.Int32
	calls     []string
}

func (b *mockSequentialBrowser) enter(name string) {
	cur := b.active.Add(1)
	for {
		prev := b.maxActive.Load()
		if cur <= prev || b.maxActive.CompareAndSwap(prev, cur) {
			break
		}
	}
	b.mu.Lock()
	b.calls = append(b.calls, name)
	b.mu.Unlock()
}

func (b *mockSequentialBrowser) leave() {
	b.active.Add(-1)
}

func (b *mockSequentialBrowser) OpenURL(rawURL string) error {
	b.enter("open")
	time.Sleep(15 * time.Millisecond)
	b.leave()
	return nil
}

func (b *mockSequentialBrowser) ReadPageText(ctx context.Context) (string, error) {
	b.enter("read")
	time.Sleep(10 * time.Millisecond)
	b.leave()
	return "page text", nil
}

func (b *mockSequentialBrowser) CaptureScreenshot(ctx context.Context) (string, string, error) {
	b.enter("screenshot")
	b.leave()
	return "", "", nil
}

func TestRunLoopBrowserToolsSequentialAndStepLimitNotice(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	var step atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := step.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		if n == 1 {
			fmt.Fprint(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"c1","type":"function","function":{"name":"browser_open","arguments":"{\"url\":\"https://example.com\"}"}},{"index":1,"id":"c2","type":"function","function":{"name":"browser_read","arguments":"{}"}}]}}]}`+"\n\ndata: [DONE]\n\n")
			return
		}
		fmt.Fprintf(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"c_%d","type":"function","function":{"name":"list_files","arguments":"{}"}}]}}]}`+"\n\ndata: [DONE]\n\n", n)
	}))
	defer srv.Close()

	ws := t.TempDir()
	cfg := config.Default()
	cfg.Workspace = ws
	e := NewEngine(cfg, nil)
	e.Store = &store.SessionStore{Path: filepath.Join(t.TempDir(), "sessions.json")}
	defer e.CloseAll()

	mb := &mockSequentialBrowser{}
	e.Browser = mb

	th := e.ActiveThread()
	th.Status = StatusWorking
	turn := &Turn{UserPrompt: "check page"}
	th.Turns = append(th.Turns, turn)

	gw := gateway.NewClient(srv.URL, srv.URL, "k")
	opts := gateway.ChatOptions{ProviderID: "custom", APIFormat: "openai-chat", BaseURL: srv.URL, APIKey: "k", Model: "m"}
	e.runLoop(context.Background(), th, turn, "general", opts, router.Decision{Model: "m"}, gw)

	if mb.maxActive.Load() != 1 {
		t.Fatalf("expected browser tools to execute sequentially (maxActive=1), got %d", mb.maxActive.Load())
	}
	if len(mb.calls) != 2 || mb.calls[0] != "open" || mb.calls[1] != "read" {
		t.Fatalf("expected sequential call order [open read], got %v", mb.calls)
	}
	if !strings.Contains(th.LastNotice, "step limit") || !strings.Contains(turn.AssistantText, "step limit") {
		t.Fatalf("expected step-limit notice in LastNotice and turn text, got LastNotice=%q text=%q", th.LastNotice, turn.AssistantText)
	}
}
