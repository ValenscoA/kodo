package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestMCPHelperProcess acts as a lightweight stdio MCP server when invoked by tests
// with KODO_TEST_MCP_HELPER=1, keeping MCP integration tests pure-Go and cross-platform.
func TestMCPHelperProcess(t *testing.T) {
	if os.Getenv("KODO_TEST_MCP_HELPER") != "1" {
		return
	}
	if delayMS, err := strconv.Atoi(strings.TrimSpace(os.Getenv("KODO_TEST_MCP_STARTUP_DELAY_MS"))); err == nil && delayMS > 0 {
		time.Sleep(time.Duration(delayMS) * time.Millisecond)
	}

	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	var outMu sync.Mutex
	writeResp := func(v any) {
		b, _ := json.Marshal(v)
		outMu.Lock()
		_, _ = os.Stdout.Write(append(b, '\n'))
		outMu.Unlock()
	}

	for scanner.Scan() {
		line := scanner.Bytes()
		var req struct {
			JSONRPC string          `json:"jsonrpc"`
			ID      json.RawMessage `json:"id"`
			Method  string          `json:"method"`
			Params  json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal(line, &req); err != nil {
			continue
		}
		if len(req.ID) == 0 || string(req.ID) == "null" {
			continue // notification
		}

		switch req.Method {
		case "initialize":
			writeResp(map[string]any{
				"jsonrpc": "2.0",
				"id":      json.RawMessage(req.ID),
				"result": map[string]any{
					"protocolVersion": "2024-11-05",
					"capabilities":    map[string]any{},
					"serverInfo":      map[string]any{"name": "test-helper", "version": "1.0.0"},
				},
			})
		case "tools/list":
			writeResp(map[string]any{
				"jsonrpc": "2.0",
				"id":      json.RawMessage(req.ID),
				"result": map[string]any{
					"tools": []map[string]any{
						{"name": "slow", "description": "slow tool"},
						{"name": "echo", "description": "echo tool"},
						{"name": "fail_tool", "description": "returns isError"},
					},
				},
			})
		case "tools/call":
			var p struct {
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
			}
			_ = json.Unmarshal(req.Params, &p)
			idCopy := append(json.RawMessage(nil), req.ID...)
			switch p.Name {
			case "slow":
				go func() {
					time.Sleep(180 * time.Millisecond)
					writeResp(map[string]any{
						"jsonrpc": "2.0",
						"id":      idCopy,
						"result": map[string]any{
							"content": []map[string]any{{"type": "text", "text": "slow_done"}},
						},
					})
				}()
			case "echo":
				val, _ := p.Arguments["value"].(string)
				writeResp(map[string]any{
					"jsonrpc": "2.0",
					"id":      idCopy,
					"result": map[string]any{
						"content": []map[string]any{{"type": "text", "text": "echo:" + val}},
					},
				})
			case "fail_tool":
				writeResp(map[string]any{
					"jsonrpc": "2.0",
					"id":      idCopy,
					"result": map[string]any{
						"isError": true,
						"content": []map[string]any{{"type": "text", "text": "boom from helper"}},
					},
				})
			}
		}
	}
	os.Exit(0)
}

func helperServerConfig(extraEnv map[string]string) ServerConfig {
	env := map[string]string{"KODO_TEST_MCP_HELPER": "1"}
	for k, v := range extraEnv {
		env[k] = v
	}
	return ServerConfig{
		Command: os.Args[0],
		Args:    []string{"-test.run=^TestMCPHelperProcess$"},
		Env:     env,
	}
}

func TestStdioClientCancelAndConcurrentCallsNoRace(t *testing.T) {
	t.Setenv("KODO_HOME", t.TempDir())
	if err := SaveGlobalServer("helper", helperServerConfig(nil)); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager()
	defer mgr.Close()
	mgr.LoadAndConnect(context.Background(), t.TempDir())

	statuses := mgr.Statuses()
	if len(statuses) != 1 || !statuses[0].Connected {
		t.Fatalf("expected helper server connected, got %+v", statuses)
	}

	// Cancel/timeout an in-flight call, then fire concurrent calls and verify strict ID correlation.
	slowCtx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	_, err := mgr.CallTool(slowCtx, "mcp__helper__slow", `{}`)
	cancel()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected context.DeadlineExceeded on timed-out slow call, got %v", err)
	}

	const n = 12
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			val := fmt.Sprintf("msg-%d", idx)
			out, callErr := mgr.CallTool(context.Background(), "mcp__helper__echo", fmt.Sprintf(`{"value":%q}`, val))
			if callErr != nil {
				errs <- fmt.Errorf("call %d failed: %w", idx, callErr)
				return
			}
			want := "echo:" + val
			if out != want {
				errs <- fmt.Errorf("call %d got %q, want %q", idx, out, want)
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Fatal(e)
	}
}

func TestMCPCallToolIsErrorReturnsError(t *testing.T) {
	t.Setenv("KODO_HOME", t.TempDir())
	if err := SaveGlobalServer("helper", helperServerConfig(nil)); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager()
	defer mgr.Close()
	mgr.LoadAndConnect(context.Background(), t.TempDir())

	_, err := mgr.CallTool(context.Background(), "mcp__helper__fail_tool", `{}`)
	if err == nil || !strings.Contains(err.Error(), "boom from helper") {
		t.Fatalf("expected MCP isError tool result to return error containing 'boom from helper', got %v", err)
	}
}

func TestParallelServerStartupAndCleanClose(t *testing.T) {
	t.Setenv("KODO_HOME", t.TempDir())
	for _, name := range []string{"srv1", "srv2", "srv3"} {
		if err := SaveGlobalServer(name, helperServerConfig(map[string]string{
			"KODO_TEST_MCP_STARTUP_DELAY_MS": "250",
		})); err != nil {
			t.Fatal(err)
		}
	}

	mgr := NewManager()
	start := time.Now()
	mgr.LoadAndConnect(context.Background(), t.TempDir())
	elapsed := time.Since(start)

	statuses := mgr.Statuses()
	if len(statuses) != 3 {
		t.Fatalf("expected 3 server statuses, got %d", len(statuses))
	}
	for _, st := range statuses {
		if !st.Connected {
			t.Fatalf("expected server %s connected, got %+v", st.Name, st)
		}
	}
	// Sequential startup of 3x250ms would take >=750ms; concurrent should finish comfortably faster.
	if elapsed >= 650*time.Millisecond {
		t.Fatalf("expected concurrent MCP startup <650ms, took %v", elapsed)
	}

	mgr.mu.RLock()
	clients := make([]*stdioClient, 0, len(mgr.clients))
	for _, sc := range mgr.clients {
		clients = append(clients, sc)
	}
	mgr.mu.RUnlock()

	mgr.Close()
	for _, sc := range clients {
		select {
		case <-sc.waitDone:
		case <-time.After(time.Second):
			t.Fatalf("expected MCP child process %s to be reaped on Close()", sc.name)
		}
	}
}
