package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestOpenAIReasoningOmitsTemperatureAndSetsCacheKey(t *testing.T) {
	var captured map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&captured)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()

	c := NewClient(srv.URL, srv.URL, "test-openai-key")
	res, err := c.StreamChatWithOptions(context.Background(), ChatOptions{
		ProviderID:        "openai",
		ProviderName:      "OpenAI",
		APIFormat:         "openai-chat",
		BaseURL:           srv.URL,
		APIKey:            "test-openai-key",
		Model:             "o3-mini",
		CacheKey:          "kodo_cache_1",
		ReasoningEffort:   "high",
		SupportsReasoning: true,
	}, []Message{{Role: "user", Content: "hi"}}, nil, StreamCallbacks{})
	if err != nil {
		t.Fatalf("StreamChatWithOptions failed: %v", err)
	}
	if res.Content != "ok" {
		t.Fatalf("expected content 'ok', got %q", res.Content)
	}
	if _, hasTemp := captured["temperature"]; hasTemp {
		t.Fatalf("expected temperature omitted for reasoning model o3-mini, got %v", captured["temperature"])
	}
	if got := captured["prompt_cache_key"]; got != "kodo_cache_1" {
		t.Fatalf("expected prompt_cache_key 'kodo_cache_1' for openai provider, got %v", got)
	}
}

func TestAnthropicPreservesThinkingSignatureAndToolCacheControl(t *testing.T) {
	var captured map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&captured)
		w.Header().Set("Content-Type", "text/event-stream")
		events := []string{
			`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"step 1"}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"sig_123"}}`,
			`{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"done"}}`,
		}
		for _, ev := range events {
			fmt.Fprintf(w, "data: %s\n\n", ev)
		}
	}))
	defer srv.Close()

	c := NewClient(srv.URL, srv.URL, "test-anthropic-key")
	res, err := c.StreamChatWithOptions(context.Background(), ChatOptions{
		ProviderID:        "anthropic",
		ProviderName:      "Anthropic",
		APIFormat:         "anthropic-messages",
		BaseURL:           srv.URL,
		APIKey:            "test-anthropic-key",
		Model:             "claude-sonnet-4-6",
		ReasoningEffort:   "medium",
		SupportsReasoning: true,
	}, []Message{
		{Role: "system", Content: "sys"},
		{Role: "user", Content: "go"},
		{
			Role:              "assistant",
			Thinking:          "prior thought",
			ThinkingSignature: "sig_prev",
			ToolCalls:         []ToolCall{{ID: "toolu_1", Type: "function", Function: FunctionCall{Name: "read_file", Arguments: `{"path":"a.go"}`}}},
		},
		{Role: "tool", ToolCallID: "toolu_1", Name: "read_file", Content: "ok"},
	}, []ToolDef{
		{Type: "function", Function: FunctionDef{Name: "read_file", Description: "read", Parameters: map[string]any{"type": "object"}}},
	}, StreamCallbacks{})
	if err != nil {
		t.Fatalf("anthropic stream failed: %v", err)
	}
	if res.Reasoning != "step 1" || res.ThinkingSignature != "sig_123" || res.Content != "done" {
		t.Fatalf("unexpected stream result: %+v", res)
	}

	toolsRaw, ok := captured["tools"].([]any)
	if !ok || len(toolsRaw) != 1 {
		t.Fatalf("expected 1 tool in request, got %v", captured["tools"])
	}
	lastTool, _ := toolsRaw[0].(map[string]any)
	cc, _ := lastTool["cache_control"].(map[string]any)
	if cc["type"] != "ephemeral" {
		t.Fatalf("expected ephemeral cache_control on last tool, got %v", lastTool["cache_control"])
	}

	msgsRaw, _ := captured["messages"].([]any)
	if len(msgsRaw) < 2 {
		t.Fatalf("expected assistant message in payload, got %v", captured["messages"])
	}
	asst, _ := msgsRaw[1].(map[string]any)
	blocks, _ := asst["content"].([]any)
	if len(blocks) == 0 {
		t.Fatalf("expected assistant content blocks, got %v", asst["content"])
	}
	firstBlock, _ := blocks[0].(map[string]any)
	if firstBlock["type"] != "thinking" || firstBlock["thinking"] != "prior thought" || firstBlock["signature"] != "sig_prev" {
		t.Fatalf("expected preserved thinking block with signature, got %v", firstBlock)
	}
}

func TestNormalizeAnthropicMessages(t *testing.T) {
	// 1. Leading assistant message (e.g. after CompactThread) must prepend a synthetic user turn.
	sys, msgs := normalizeAnthropicMessages([]Message{
		{Role: "system", Content: "sys"},
		{Role: "assistant", Content: "[Compacted Prior Context]\nsummary"},
		{Role: "user", Content: "next question"},
	})
	if len(sys) != 1 || sys[0] != "sys" {
		t.Fatalf("expected system part preserved, got %+v", sys)
	}
	if len(msgs) != 3 {
		t.Fatalf("expected 3 alternating messages, got %d (%+v)", len(msgs), msgs)
	}
	if msgs[0]["role"] != "user" || msgs[1]["role"] != "assistant" || msgs[2]["role"] != "user" {
		t.Fatalf("expected user/assistant/user alternation, got %v/%v/%v", msgs[0]["role"], msgs[1]["role"], msgs[2]["role"])
	}

	// 2. Consecutive tool_result + live steer + multimodal screenshot + consecutive assistant must merge cleanly.
	_, merged := normalizeAnthropicMessages([]Message{
		{Role: "user", Content: "go"},
		{Role: "assistant", Content: "step 1"},
		{Role: "assistant", ToolCalls: []ToolCall{{ID: "t1", Type: "function", Function: FunctionCall{Name: "browser_screenshot", Arguments: "{}"}}}},
		{Role: "tool", ToolCallID: "t1", Name: "browser_screenshot", Content: "captured"},
		{Role: "user", Content: "[Live User Steer]: check mobile layout"},
		{Role: "user", Parts: []ContentPart{
			{Type: "text", Text: "screenshot attached"},
			{Type: "image_url", ImageURL: &ImageURL{URL: "data:image/png;base64,AAAA"}},
		}},
	})
	if len(merged) != 3 {
		t.Fatalf("expected merged 3 alternating turns (user, assistant, user), got %d (%+v)", len(merged), merged)
	}
	asstBlocks, ok := merged[1]["content"].([]map[string]any)
	if !ok || len(asstBlocks) != 2 {
		t.Fatalf("expected merged assistant blocks [text, tool_use], got %+v", merged[1]["content"])
	}
	userBlocks, ok := merged[2]["content"].([]map[string]any)
	if !ok || len(userBlocks) != 4 {
		t.Fatalf("expected 4 merged user blocks [tool_result, steer text, part text, image], got %+v", merged[2]["content"])
	}
	if userBlocks[0]["type"] != "tool_result" || userBlocks[1]["type"] != "text" || userBlocks[2]["type"] != "text" || userBlocks[3]["type"] != "image" {
		t.Fatalf("unexpected merged user block types: %+v", userBlocks)
	}
}

func TestAnthropicSSEErrorAndCacheCreationTokens(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":100,\"cache_creation_input_tokens\":250,\"cache_read_input_tokens\":500,\"output_tokens\":1}}}\n\n")
		fmt.Fprint(w, "data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"ok\"}}\n\n")
		fmt.Fprint(w, "data: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":12}}\n\n")
	}))
	defer srv.Close()

	c := NewClient(srv.URL, srv.URL, "test-anthropic-key")
	res, err := c.StreamChatWithOptions(context.Background(), ChatOptions{
		ProviderID:   "anthropic",
		ProviderName: "Anthropic",
		APIFormat:    "anthropic-messages",
		BaseURL:      srv.URL,
		APIKey:       "test-anthropic-key",
		Model:        "claude-sonnet-4-6",
	}, []Message{{Role: "user", Content: "hi"}}, nil, StreamCallbacks{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.Usage.PromptTokens != 850 || res.Usage.CachedTokens != 500 || res.Usage.CompletionTokens != 12 || res.Usage.TotalTokens != 862 {
		t.Fatalf("unexpected usage accounting: %+v", res.Usage)
	}

	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":10}}}\n\n")
		fmt.Fprint(w, "data: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"Overloaded\"}}\n\n")
	}))
	defer errSrv.Close()

	_, err = c.StreamChatWithOptions(context.Background(), ChatOptions{
		ProviderID:   "anthropic",
		ProviderName: "Anthropic",
		APIFormat:    "anthropic-messages",
		BaseURL:      errSrv.URL,
		APIKey:       "test-anthropic-key",
		Model:        "claude-sonnet-4-6",
	}, []Message{{Role: "user", Content: "hi"}}, nil, StreamCallbacks{})
	if err == nil || !strings.Contains(err.Error(), "overloaded_error") || !strings.Contains(err.Error(), "Overloaded") {
		t.Fatalf("expected Anthropic SSE error propagated, got %v", err)
	}
}

func TestRetryBackoffOnTransientHTTPStatus(t *testing.T) {
	origDelay := retryBaseDelay
	retryBaseDelay = time.Millisecond
	t.Cleanup(func() { retryBaseDelay = origDelay })

	for _, tc := range []struct {
		name      string
		apiFormat string
		sseBody   string
	}{
		{
			name:      "openai-chat",
			apiFormat: "openai-chat",
			sseBody:   "data: {\"choices\":[{\"delta\":{\"content\":\"recovered\"}}]}\n\ndata: [DONE]\n\n",
		},
		{
			name:      "anthropic-messages",
			apiFormat: "anthropic-messages",
			sseBody:   "data: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"recovered\"}}\n\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var attempts atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := attempts.Add(1)
				if n == 1 {
					w.Header().Set("Retry-After", "0")
					w.WriteHeader(http.StatusTooManyRequests)
					_, _ = w.Write([]byte("rate limited"))
					return
				}
				if n == 2 {
					w.WriteHeader(529)
					_, _ = w.Write([]byte("overloaded"))
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = fmt.Fprint(w, tc.sseBody)
			}))
			defer srv.Close()

			c := NewClient(srv.URL, srv.URL, "k")
			res, err := c.StreamChatWithOptions(context.Background(), ChatOptions{
				ProviderID:   "custom",
				ProviderName: tc.name,
				APIFormat:    tc.apiFormat,
				BaseURL:      srv.URL,
				APIKey:       "k",
				Model:        "m",
			}, []Message{{Role: "user", Content: "hi"}}, nil, StreamCallbacks{})
			if err != nil {
				t.Fatalf("expected retry to recover, got err=%v", err)
			}
			if res.Content != "recovered" || attempts.Load() != 3 {
				t.Fatalf("unexpected retry outcome: content=%q attempts=%d", res.Content, attempts.Load())
			}
		})
	}

	// Context cancellation aborts Retry-After wait promptly.
	cancelSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "5")
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer cancelSrv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
	defer cancel()
	c := NewClient(cancelSrv.URL, cancelSrv.URL, "k")
	_, err := c.StreamChatWithOptions(ctx, ChatOptions{
		ProviderID: "custom",
		APIFormat:  "openai-chat",
		BaseURL:    cancelSrv.URL,
		APIKey:     "k",
		Model:      "m",
	}, []Message{{Role: "user", Content: "hi"}}, nil, StreamCallbacks{})
	if err == nil {
		t.Fatal("expected context deadline exceeded during retry wait")
	}
}
