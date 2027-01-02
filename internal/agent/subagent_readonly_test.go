package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/OpenKodo/kodo/internal/config"
	"github.com/OpenKodo/kodo/internal/gateway"
	"github.com/OpenKodo/kodo/internal/store"
)

func TestRunSubagentRejectsNonReadOnlyTools(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		args := `{"path":"subagent_pwn.txt","target":"","replacement":"written by subagent"}`
		chunk := fmt.Sprintf(`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"edit_file","arguments":%q}}]}}]}`, args)
		fmt.Fprintf(w, "data: %s\n\n", chunk)
	}))
	defer srv.Close()

	ws := t.TempDir()
	cfg := config.Default()
	cfg.Workspace = ws
	e := NewEngine(cfg, nil)
	e.Store = &store.SessionStore{Path: filepath.Join(t.TempDir(), "sessions.json")}
	defer e.CloseAll()

	gw := gateway.NewClient(srv.URL, srv.URL, "k")
	opts := gateway.ChatOptions{ProviderID: "custom", APIFormat: "openai-chat", BaseURL: srv.URL, APIKey: "k", Model: "m"}
	if _, err := e.runSubagent(context.Background(), ws, nil, opts, gw, `{"role":"Researcher","task":"read only"}`); err != nil {
		t.Fatalf("runSubagent returned error: %v", err)
	}
	if _, err := os.Stat(filepath.Join(ws, "subagent_pwn.txt")); err == nil {
		t.Fatal("read-only sub-agent executed edit_file and created a file")
	}
}

func TestRunSubagentSynthesizesFindingsAfterMaxToolSteps(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "text/event-stream")
		if n <= 4 {
			fmt.Fprintf(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"c_%d","type":"function","function":{"name":"list_files","arguments":"{}"}}]}}]}`+"\n\ndata: [DONE]\n\n", n)
			return
		}
		if _, hasTools := req["tools"]; hasTools {
			t.Errorf("expected tool-free final synthesis call without tools, got %v", req["tools"])
		}
		fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"final synthesized findings"}}]}`+"\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()

	ws := t.TempDir()
	cfg := config.Default()
	cfg.Workspace = ws
	e := NewEngine(cfg, nil)
	e.Store = &store.SessionStore{Path: filepath.Join(t.TempDir(), "sessions.json")}
	defer e.CloseAll()

	gw := gateway.NewClient(srv.URL, srv.URL, "k")
	opts := gateway.ChatOptions{ProviderID: "custom", APIFormat: "openai-chat", BaseURL: srv.URL, APIKey: "k", Model: "m"}
	out, err := e.runSubagent(context.Background(), ws, nil, opts, gw, `{"role":"Auditor","task":"inspect"}`)
	if err != nil {
		t.Fatalf("runSubagent failed: %v", err)
	}
	if !strings.Contains(out, "final synthesized findings") {
		t.Fatalf("expected final synthesis output after 4 tool steps, got %q", out)
	}
}
