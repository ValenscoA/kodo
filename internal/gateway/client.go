package gateway

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
)

var retryBaseDelay = 500 * time.Millisecond

const maxRetryAttempts = 3

func isRetryableStatus(code int) bool {
	switch code {
	case http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, 529:
		return true
	default:
		return false
	}
}

func retryDelay(retryAfter string, attempt int) time.Duration {
	if ra := strings.TrimSpace(retryAfter); ra != "" {
		if secs, err := strconv.Atoi(ra); err == nil {
			if secs < 0 {
				secs = 0
			}
			d := time.Duration(secs) * time.Second
			if d > 10*time.Second {
				d = 10 * time.Second
			}
			return d
		}
	}
	d := retryBaseDelay << attempt
	if d > 10*time.Second {
		d = 10 * time.Second
	}
	return d
}

func doRequestWithRetry(ctx context.Context, httpClient *http.Client, makeReq func() (*http.Request, error)) (*http.Response, error) {
	if httpClient == nil {
		httpClient = &http.Client{}
	}
	for attempt := 0; attempt < maxRetryAttempts; attempt++ {
		req, err := makeReq()
		if err != nil {
			return nil, err
		}
		resp, err := httpClient.Do(req)
		if err != nil {
			return nil, err
		}
		if !isRetryableStatus(resp.StatusCode) || attempt == maxRetryAttempts-1 {
			return resp, nil
		}
		delay := retryDelay(resp.Header.Get("Retry-After"), attempt)
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()

		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
	return nil, errors.New("request failed after retries")
}

type ContentPart struct {
	Type     string    `json:"type"` // "text" or "image_url"
	Text     string    `json:"text,omitempty"`
	ImageURL *ImageURL `json:"image_url,omitempty"`
}

type ImageURL struct {
	URL string `json:"url"`
}

type Message struct {
	Role              string        `json:"role"`
	Content           string        `json:"-"`
	Parts             []ContentPart `json:"-"` // When non-empty, marshals as multimodal content array
	ToolCalls         []ToolCall    `json:"tool_calls,omitempty"`
	ToolCallID        string        `json:"tool_call_id,omitempty"`
	Name              string        `json:"name,omitempty"`
	Thinking          string        `json:"-"` // In-memory Anthropic thinking block content
	ThinkingSignature string        `json:"-"` // In-memory Anthropic thinking block signature
}

func (m Message) MarshalJSON() ([]byte, error) {
	wire := map[string]any{"role": m.Role}
	if len(m.Parts) > 0 {
		wire["content"] = m.Parts
	} else if m.Content != "" || m.Role == "user" || m.Role == "system" || m.Role == "tool" {
		wire["content"] = m.Content
	}
	if len(m.ToolCalls) > 0 {
		wire["tool_calls"] = m.ToolCalls
	}
	if m.ToolCallID != "" {
		wire["tool_call_id"] = m.ToolCallID
	}
	if m.Name != "" {
		wire["name"] = m.Name
	}
	return json.Marshal(wire)
}

func (m *Message) UnmarshalJSON(data []byte) error {
	var raw struct {
		Role       string          `json:"role"`
		Content    json.RawMessage `json:"content"`
		ToolCalls  []ToolCall      `json:"tool_calls"`
		ToolCallID string          `json:"tool_call_id"`
		Name       string          `json:"name"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	m.Role = raw.Role
	m.ToolCalls = raw.ToolCalls
	m.ToolCallID = raw.ToolCallID
	m.Name = raw.Name
	if len(raw.Content) > 0 {
		var s string
		if err := json.Unmarshal(raw.Content, &s); err == nil {
			m.Content = s
		} else {
			var parts []ContentPart
			if err := json.Unmarshal(raw.Content, &parts); err == nil {
				m.Parts = parts
				for _, p := range parts {
					if p.Type == "text" {
						m.Content += p.Text
					}
				}
			}
		}
	}
	return nil
}

type ToolCall struct {
	ID       string       `json:"id"`
	Type     string       `json:"type"`
	Function FunctionCall `json:"function"`
}

type FunctionCall struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type ToolDef struct {
	Type     string      `json:"type"`
	Function FunctionDef `json:"function"`
}

type FunctionDef struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters"`
}

type Usage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
	CachedTokens     int `json:"cached_tokens"`
}

type QuotaSnapshot struct {
	Email            string
	Plan             string
	PlanCode         string
	CreditsRemaining float64
	CreditsIncluded  float64
	Used5h           float64
	Limit5h          float64
	Used7d           float64
	Limit7d          float64
	Requests5h       int
	RequestsLimit5h  int
	Requests7d       int
	Oldest5h         *time.Time
	Oldest7d         *time.Time
	PeriodEnd        *time.Time
	Connected        bool
	LatencyMS        int64
	LastError        string
}

type StreamCallbacks struct {
	OnFirstToken func(ttft time.Duration)
	OnDelta      func(text string)
	OnReasoning  func(text string)
}

type StreamResult struct {
	Content           string
	Reasoning         string
	ThinkingSignature string
	ToolCalls         []ToolCall
	Usage             Usage
	TTFT              time.Duration
	Latency           time.Duration
}

// ChatOptions specifies provider-specific routing, wire format, auth, and reasoning depth.
type ChatOptions struct {
	ProviderID        string // e.g. "openkodo", "anthropic", "openai", "ollama"
	ProviderName      string
	APIFormat         string // "openai-chat" or "anthropic-messages"
	BaseURL           string
	APIKey            string
	Model             string
	CacheKey          string
	ReasoningEffort   string // "off", "low", "medium", "high", "max"
	SupportsReasoning bool
}

type Client struct {
	BaseURL  string
	UsageURL string
	APIKey   string
	HTTP     *http.Client
}

func NewClient(baseURL, usageURL, apiKey string) *Client {
	return &Client{
		BaseURL:  strings.TrimRight(baseURL, "/"),
		UsageURL: usageURL,
		APIKey:   apiKey,
		HTTP: &http.Client{
			Timeout: 0,
		},
	}
}

type chatRequest struct {
	Model           string      `json:"model"`
	Messages        []Message   `json:"messages"`
	Tools           []ToolDef   `json:"tools,omitempty"`
	Stream          bool        `json:"stream"`
	StreamOptions   *streamOpts `json:"stream_options,omitempty"`
	Temperature     *float64    `json:"temperature,omitempty"`
	ReasoningEffort string      `json:"reasoning_effort,omitempty"`
	PromptCacheKey  string      `json:"prompt_cache_key,omitempty"` // Sticky KV-cache prefix affinity key
}

type streamOpts struct {
	IncludeUsage bool `json:"include_usage"`
}

type sseChunk struct {
	Choices []struct {
		Delta struct {
			Content          string `json:"content"`
			ReasoningContent string `json:"reasoning_content"`
			Reasoning        string `json:"reasoning"`
			ToolCalls        []struct {
				Index    int    `json:"index"`
				ID       string `json:"id"`
				Type     string `json:"type"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"delta"`
	} `json:"choices"`
	Usage *struct {
		PromptTokens         int `json:"prompt_tokens"`
		CompletionTokens     int `json:"completion_tokens"`
		TotalTokens          int `json:"total_tokens"`
		PromptCacheHitTokens int `json:"prompt_cache_hit_tokens"`
		PromptTokensDetails  *struct {
			CachedTokens int `json:"cached_tokens"`
		} `json:"prompt_tokens_details"`
	} `json:"usage"`
}

// StreamChat preserves the default OpenKodo Gateway streaming signature.
func (c *Client) StreamChat(ctx context.Context, model, cacheKey string, messages []Message, tools []ToolDef, cb StreamCallbacks) (*StreamResult, error) {
	return c.StreamChatWithOptions(ctx, ChatOptions{
		ProviderID:   "openkodo",
		ProviderName: "OpenKodo Gateway",
		APIFormat:    "openai-chat",
		BaseURL:      c.BaseURL,
		APIKey:       c.APIKey,
		Model:        model,
		CacheKey:     cacheKey,
	}, messages, tools, cb)
}

// StreamChatWithOptions streams from OpenKodo, any OpenAI-compatible provider, local Ollama, or Anthropic Messages API.
func (c *Client) StreamChatWithOptions(ctx context.Context, opts ChatOptions, messages []Message, tools []ToolDef, cb StreamCallbacks) (*StreamResult, error) {
	baseURL := strings.TrimRight(strings.TrimSpace(opts.BaseURL), "/")
	if baseURL == "" {
		baseURL = c.BaseURL
	}
	apiKey := strings.TrimSpace(opts.APIKey)
	if apiKey == "" && (opts.ProviderID == "" || opts.ProviderID == "openkodo") {
		apiKey = c.APIKey
	}
	if apiKey == "" && opts.ProviderID != "ollama" && !strings.Contains(baseURL, "127.0.0.1") && !strings.Contains(baseURL, "localhost") {
		pname := opts.ProviderName
		if pname == "" {
			pname = "Provider"
		}
		return nil, fmt.Errorf("missing API key for %s (open Settings ⌘, → Providers to configure)", pname)
	}

	if opts.APIFormat == "anthropic-messages" {
		return c.streamAnthropic(ctx, baseURL, apiKey, opts, messages, tools, cb)
	}
	return c.streamOpenAIChat(ctx, baseURL, apiKey, opts, messages, tools, cb)
}

func isOpenAIReasoningModel(model string) bool {
	lid := strings.ToLower(strings.TrimSpace(model))
	return lid == "o1" || strings.HasPrefix(lid, "o1-") ||
		lid == "o3" || strings.HasPrefix(lid, "o3-") ||
		lid == "o4" || strings.HasPrefix(lid, "o4-") ||
		strings.HasPrefix(lid, "gpt-5")
}

func (c *Client) streamOpenAIChat(ctx context.Context, baseURL, apiKey string, opts ChatOptions, messages []Message, tools []ToolDef, cb StreamCallbacks) (*StreamResult, error) {
	reqBody := chatRequest{
		Model:    opts.Model,
		Messages: messages,
		Tools:    tools,
		Stream:   true,
	}
	// OpenAI-compatible usage in final SSE chunk
	if opts.ProviderID != "ollama" {
		reqBody.StreamOptions = &streamOpts{IncludeUsage: true}
	}
	if opts.CacheKey != "" && (opts.ProviderID == "openkodo" || opts.ProviderID == "openai" || opts.ProviderID == "deepseek" || opts.ProviderID == "") {
		reqBody.PromptCacheKey = opts.CacheKey
	}
	if opts.SupportsReasoning && opts.ReasoningEffort != "" && opts.ReasoningEffort != "off" {
		eff := opts.ReasoningEffort
		if eff == "max" {
			eff = "high"
		}
		// Only pass reasoning_effort on providers/models that accept it cleanly
		if opts.ProviderID == "openkodo" || opts.ProviderID == "openai" || opts.ProviderID == "openrouter" || strings.HasPrefix(opts.Model, "o") || strings.HasPrefix(opts.Model, "gpt-5") {
			reqBody.ReasoningEffort = eff
		}
	}
	if reqBody.ReasoningEffort == "" && !isOpenAIReasoningModel(opts.Model) {
		temp := 0.2
		reqBody.Temperature = &temp
	}

	payload, err := json.Marshal(reqBody)
	if err != nil {
		return nil, err
	}

	start := time.Now()
	resp, err := doRequestWithRetry(ctx, c.HTTP, func() (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/chat/completions", bytes.NewReader(payload))
		if err != nil {
			return nil, err
		}
		if apiKey != "" {
			req.Header.Set("Authorization", "Bearer "+apiKey)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "text/event-stream")
		req.Header.Set("User-Agent", "kodo-client/0.4")
		if opts.CacheKey != "" && (opts.ProviderID == "openkodo" || opts.ProviderID == "") {
			req.Header.Set("X-OpenKodo-Cache-Key", opts.CacheKey)
		}
		return req, nil
	})
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("%s HTTP %d: %s", firstNonEmpty(opts.ProviderName, "gateway"), resp.StatusCode, strings.TrimSpace(string(body)))
	}

	res := &StreamResult{}
	var contentBuf strings.Builder
	var reasonBuf strings.Builder
	tcMap := map[int]*ToolCall{}
	maxTCIndex := -1
	gotFirst := false
	markFirst := func() {
		if !gotFirst {
			gotFirst = true
			res.TTFT = time.Since(start)
			if cb.OnFirstToken != nil {
				cb.OnFirstToken(res.TTFT)
			}
		}
	}

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)

	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "" || data == "[DONE]" {
			continue
		}
		var chunk sseChunk
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			continue
		}
		if chunk.Usage != nil {
			res.Usage.PromptTokens = chunk.Usage.PromptTokens
			res.Usage.CompletionTokens = chunk.Usage.CompletionTokens
			res.Usage.TotalTokens = chunk.Usage.TotalTokens
			if chunk.Usage.PromptCacheHitTokens > 0 {
				res.Usage.CachedTokens = chunk.Usage.PromptCacheHitTokens
			} else if chunk.Usage.PromptTokensDetails != nil {
				res.Usage.CachedTokens = chunk.Usage.PromptTokensDetails.CachedTokens
			}
		}
		if len(chunk.Choices) == 0 {
			continue
		}
		delta := chunk.Choices[0].Delta
		rDelta := delta.ReasoningContent
		if rDelta == "" {
			rDelta = delta.Reasoning
		}
		if rDelta != "" {
			markFirst()
			reasonBuf.WriteString(rDelta)
			if cb.OnReasoning != nil {
				cb.OnReasoning(rDelta)
			}
		}
		if delta.Content != "" {
			markFirst()
			contentBuf.WriteString(delta.Content)
			if cb.OnDelta != nil {
				cb.OnDelta(delta.Content)
			}
		}
		for _, tc := range delta.ToolCalls {
			markFirst()
			if tc.Index > maxTCIndex {
				maxTCIndex = tc.Index
			}
			entry, ok := tcMap[tc.Index]
			if !ok {
				entry = &ToolCall{Type: "function"}
				tcMap[tc.Index] = entry
			}
			if tc.ID != "" {
				entry.ID = tc.ID
			}
			if tc.Type != "" {
				entry.Type = tc.Type
			}
			if tc.Function.Name != "" {
				entry.Function.Name += tc.Function.Name
			}
			if tc.Function.Arguments != "" {
				entry.Function.Arguments += tc.Function.Arguments
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}

	res.Content = contentBuf.String()
	res.Reasoning = reasonBuf.String()
	res.Latency = time.Since(start)
	for i := 0; i <= maxTCIndex; i++ {
		if tc, ok := tcMap[i]; ok {
			res.ToolCalls = append(res.ToolCalls, *tc)
		}
	}
	return res, nil
}

func contentToAnthropicBlocks(content any) []map[string]any {
	switch v := content.(type) {
	case []map[string]any:
		return v
	case string:
		if v == "" {
			return nil
		}
		return []map[string]any{{"type": "text", "text": v}}
	default:
		return nil
	}
}

func appendAnthropicMessage(anthMsgs []map[string]any, role string, content any) []map[string]any {
	if n := len(anthMsgs); n > 0 && anthMsgs[n-1]["role"] == role {
		prev := contentToAnthropicBlocks(anthMsgs[n-1]["content"])
		curr := contentToAnthropicBlocks(content)
		if len(curr) == 0 {
			return anthMsgs
		}
		anthMsgs[n-1]["content"] = append(prev, curr...)
		return anthMsgs
	}
	if blocks, ok := content.([]map[string]any); ok && len(blocks) == 0 {
		return anthMsgs
	}
	return append(anthMsgs, map[string]any{
		"role":    role,
		"content": content,
	})
}

func normalizeAnthropicMessages(messages []Message) ([]string, []map[string]any) {
	var systemParts []string
	var anthMsgs []map[string]any

	for _, m := range messages {
		if m.Role == "system" {
			if strings.TrimSpace(m.Content) != "" {
				systemParts = append(systemParts, m.Content)
			}
			continue
		}
		if m.Role == "tool" {
			block := map[string]any{
				"type":        "tool_result",
				"tool_use_id": m.ToolCallID,
				"content":     m.Content,
			}
			anthMsgs = appendAnthropicMessage(anthMsgs, "user", []map[string]any{block})
			continue
		}
		if m.Role == "assistant" {
			var blocks []map[string]any
			if m.Thinking != "" && m.ThinkingSignature != "" {
				blocks = append(blocks, map[string]any{
					"type":      "thinking",
					"thinking":  m.Thinking,
					"signature": m.ThinkingSignature,
				})
			}
			if strings.TrimSpace(m.Content) != "" {
				blocks = append(blocks, map[string]any{"type": "text", "text": m.Content})
			}
			for _, tc := range m.ToolCalls {
				var inputObj any = map[string]any{}
				if strings.TrimSpace(tc.Function.Arguments) != "" {
					_ = json.Unmarshal([]byte(tc.Function.Arguments), &inputObj)
				}
				blocks = append(blocks, map[string]any{
					"type":  "tool_use",
					"id":    firstNonEmpty(tc.ID, fmt.Sprintf("toolu_%d", len(blocks))),
					"name":  tc.Function.Name,
					"input": inputObj,
				})
			}
			if len(blocks) > 0 {
				anthMsgs = appendAnthropicMessage(anthMsgs, "assistant", blocks)
			}
			continue
		}
		// User turn (text or multimodal base64 image parts)
		if len(m.Parts) > 0 {
			var blocks []map[string]any
			for _, pt := range m.Parts {
				if pt.Type == "text" && pt.Text != "" {
					blocks = append(blocks, map[string]any{"type": "text", "text": pt.Text})
				} else if pt.Type == "image_url" && pt.ImageURL != nil && strings.HasPrefix(pt.ImageURL.URL, "data:") {
					// data:image/png;base64,AAAA...
					comma := strings.IndexByte(pt.ImageURL.URL, ',')
					semi := strings.IndexByte(pt.ImageURL.URL, ';')
					if comma > 5 && semi > 5 && semi < comma {
						mediaType := pt.ImageURL.URL[5:semi]
						b64 := pt.ImageURL.URL[comma+1:]
						blocks = append(blocks, map[string]any{
							"type": "image",
							"source": map[string]any{
								"type":       "base64",
								"media_type": mediaType,
								"data":       b64,
							},
						})
					}
				}
			}
			anthMsgs = appendAnthropicMessage(anthMsgs, "user", blocks)
		} else {
			anthMsgs = appendAnthropicMessage(anthMsgs, "user", m.Content)
		}
	}

	if len(anthMsgs) > 0 && anthMsgs[0]["role"] == "assistant" {
		anthMsgs = append([]map[string]any{
			{"role": "user", "content": "Continue from the compacted prior context."},
		}, anthMsgs...)
	}

	return systemParts, anthMsgs
}

// streamAnthropic implements native Anthropic /v1/messages SSE streaming (text, thinking, tool_use, prompt caching).
func (c *Client) streamAnthropic(ctx context.Context, baseURL, apiKey string, opts ChatOptions, messages []Message, tools []ToolDef, cb StreamCallbacks) (*StreamResult, error) {
	systemParts, anthMsgs := normalizeAnthropicMessages(messages)

	var anthTools []map[string]any
	for _, td := range tools {
		schema := td.Function.Parameters
		if schema == nil {
			schema = map[string]any{"type": "object", "properties": map[string]any{}}
		}
		anthTools = append(anthTools, map[string]any{
			"name":         td.Function.Name,
			"description":  td.Function.Description,
			"input_schema": schema,
		})
	}

	maxTokens := 8192
	wire := map[string]any{
		"model":      opts.Model,
		"max_tokens": maxTokens,
		"messages":   anthMsgs,
		"stream":     true,
	}
	if len(systemParts) > 0 {
		wire["system"] = []map[string]any{
			{
				"type":          "text",
				"text":          strings.Join(systemParts, "\n\n"),
				"cache_control": map[string]string{"type": "ephemeral"},
			},
		}
	}
	if len(anthTools) > 0 {
		anthTools[len(anthTools)-1]["cache_control"] = map[string]string{"type": "ephemeral"}
		wire["tools"] = anthTools
	}
	if opts.SupportsReasoning && opts.ReasoningEffort != "" && opts.ReasoningEffort != "off" {
		budget := 2048
		switch opts.ReasoningEffort {
		case "low":
			budget = 1024
		case "medium":
			budget = 3072
		case "high":
			budget = 6144
		case "max":
			budget = 10240
			wire["max_tokens"] = 16384
		}
		wire["thinking"] = map[string]any{
			"type":          "enabled",
			"budget_tokens": budget,
		}
	}

	payload, err := json.Marshal(wire)
	if err != nil {
		return nil, err
	}

	endpoint := baseURL + "/messages"
	if strings.HasSuffix(baseURL, "/messages") {
		endpoint = baseURL
	}
	start := time.Now()
	resp, err := doRequestWithRetry(ctx, c.HTTP, func() (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
		if err != nil {
			return nil, err
		}
		req.Header.Set("x-api-key", apiKey)
		req.Header.Set("anthropic-version", "2023-06-01")
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "text/event-stream")
		return req, nil
	})
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("Anthropic HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	res := &StreamResult{}
	var contentBuf, reasonBuf, sigBuf strings.Builder
	tcByBlock := map[int]*ToolCall{}
	var blockOrder []int
	gotFirst := false
	markFirst := func() {
		if !gotFirst {
			gotFirst = true
			res.TTFT = time.Since(start)
			if cb.OnFirstToken != nil {
				cb.OnFirstToken(res.TTFT)
			}
		}
	}

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "" || data == "[DONE]" {
			continue
		}
		var ev struct {
			Type    string `json:"type"`
			Index   int    `json:"index"`
			Message *struct {
				Usage struct {
					InputTokens              int `json:"input_tokens"`
					CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
					CacheReadInputTokens     int `json:"cache_read_input_tokens"`
					OutputTokens             int `json:"output_tokens"`
				} `json:"usage"`
			} `json:"message"`
			ContentBlock *struct {
				Type string `json:"type"`
				ID   string `json:"id"`
				Name string `json:"name"`
			} `json:"content_block"`
			Delta *struct {
				Type        string `json:"type"`
				Text        string `json:"text"`
				Thinking    string `json:"thinking"`
				Signature   string `json:"signature"`
				PartialJSON string `json:"partial_json"`
			} `json:"delta"`
			Usage *struct {
				OutputTokens int `json:"output_tokens"`
			} `json:"usage"`
			Error *struct {
				Type    string `json:"type"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal([]byte(data), &ev); err != nil {
			continue
		}
		switch ev.Type {
		case "message_start":
			if ev.Message != nil {
				res.Usage.PromptTokens = ev.Message.Usage.InputTokens + ev.Message.Usage.CacheCreationInputTokens + ev.Message.Usage.CacheReadInputTokens
				res.Usage.CachedTokens = ev.Message.Usage.CacheReadInputTokens
				res.Usage.CompletionTokens = ev.Message.Usage.OutputTokens
			}
		case "content_block_start":
			if ev.ContentBlock != nil && ev.ContentBlock.Type == "tool_use" {
				markFirst()
				tcByBlock[ev.Index] = &ToolCall{
					ID:       ev.ContentBlock.ID,
					Type:     "function",
					Function: FunctionCall{Name: ev.ContentBlock.Name},
				}
				blockOrder = append(blockOrder, ev.Index)
			}
		case "content_block_delta":
			if ev.Delta == nil {
				continue
			}
			switch ev.Delta.Type {
			case "text_delta":
				if ev.Delta.Text != "" {
					markFirst()
					contentBuf.WriteString(ev.Delta.Text)
					if cb.OnDelta != nil {
						cb.OnDelta(ev.Delta.Text)
					}
				}
			case "thinking_delta":
				if ev.Delta.Thinking != "" {
					markFirst()
					reasonBuf.WriteString(ev.Delta.Thinking)
					if cb.OnReasoning != nil {
						cb.OnReasoning(ev.Delta.Thinking)
					}
				}
			case "signature_delta":
				if ev.Delta.Signature != "" {
					sigBuf.WriteString(ev.Delta.Signature)
				}
			case "input_json_delta":
				if tc, ok := tcByBlock[ev.Index]; ok && ev.Delta.PartialJSON != "" {
					tc.Function.Arguments += ev.Delta.PartialJSON
				}
			}
		case "message_delta":
			if ev.Usage != nil && ev.Usage.OutputTokens > 0 {
				res.Usage.CompletionTokens = ev.Usage.OutputTokens
				res.Usage.TotalTokens = res.Usage.PromptTokens + res.Usage.CompletionTokens
			}
		case "error":
			if ev.Error != nil {
				return nil, fmt.Errorf("Anthropic stream error (%s): %s", firstNonEmpty(ev.Error.Type, "unknown"), firstNonEmpty(ev.Error.Message, "stream failed"))
			}
			return nil, errors.New("Anthropic stream error")
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}

	res.Content = contentBuf.String()
	res.Reasoning = reasonBuf.String()
	res.ThinkingSignature = sigBuf.String()
	res.Latency = time.Since(start)
	res.Usage.TotalTokens = res.Usage.PromptTokens + res.Usage.CompletionTokens
	for _, idx := range blockOrder {
		if tc, ok := tcByBlock[idx]; ok {
			if strings.TrimSpace(tc.Function.Arguments) == "" {
				tc.Function.Arguments = "{}"
			}
			res.ToolCalls = append(res.ToolCalls, *tc)
		}
	}
	return res, nil
}

// CompleteQuick runs a fast one-shot prompt (for Prompt Optimizer ✨, AI Commit Message, and Auto-Title).
func (c *Client) CompleteQuick(ctx context.Context, opts ChatOptions, systemPrompt, userPrompt string) (string, error) {
	tctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	opts.ReasoningEffort = "off"
	msgs := []Message{
		{Role: "system", Content: systemPrompt},
		{Role: "user", Content: userPrompt},
	}
	res, err := c.StreamChatWithOptions(tctx, opts, msgs, nil, StreamCallbacks{})
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(res.Content), nil
}

// RemoteModelDescriptor captures exact model metadata returned by GET /v1/models (OpenAI, OpenKodo, Anthropic, OpenRouter, Ollama).
type RemoteModelDescriptor struct {
	ID                string
	Name              string
	Kind              string // "chat" | "image" | "video"
	ContextWindow     int
	MaxOutputTokens   int
	SupportsTools     bool
	SupportsVision    bool
	SupportsReasoning bool
	ReasoningEfforts  []string
}

type rawModelEntry struct {
	ID                  string   `json:"id"`
	Code                string   `json:"code"`
	Name                string   `json:"name"`
	DisplayName         string   `json:"display_name"`
	Kind                string   `json:"kind"`
	IsActive            *bool    `json:"is_active"`
	ComingSoon          bool     `json:"coming_soon"`
	ContextLength       int      `json:"context_length"`
	ContextWindow       int      `json:"context_window"`
	MaxOutputTokens     int      `json:"max_output_tokens"`
	MaxCompletionTokens int      `json:"max_completion_tokens"`
	MaxOutput           int      `json:"max_output"`
	SupportedParameters []string `json:"supported_parameters"`
	ReasoningEfforts    []string `json:"reasoning_efforts"`
	Capabilities        any      `json:"capabilities"`
	TopProvider         *struct {
		ContextLength       int `json:"context_length"`
		MaxCompletionTokens int `json:"max_completion_tokens"`
	} `json:"top_provider"`
	Architecture *struct {
		InputModalities []string `json:"input_modalities"`
	} `json:"architecture"`
}

func inferMediaKind(id, rawKind string) (string, bool) {
	k := strings.ToLower(strings.TrimSpace(rawKind))
	switch k {
	case "", "chat", "text", "llm":
		// Also detect obvious image/video model IDs on OpenAI-style /v1/models endpoints that omit "kind"
		lid := strings.ToLower(id)
		for _, vkw := range []string{"sora", "veo", "kling", "seedance", "wan2", "wan-", "hailuo", "minimax-video", "hunyuan-video", "cogvideo", "luma-ray"} {
			if strings.Contains(lid, vkw) {
				return "video", true
			}
		}
		for _, ikw := range []string{"gpt-image", "dall-e", "flux", "imagen", "seedream", "recraft", "ideogram", "midjourney", "sdxl", "stable-diffusion"} {
			if strings.Contains(lid, ikw) {
				return "image", true
			}
		}
		return "chat", true
	case "image", "video":
		return k, true
	default:
		// Skip embedding / speech / rerank models from interactive model picker
		return "", false
	}
}

func parseRawModelEntry(m rawModelEntry) (RemoteModelDescriptor, bool) {
	id := strings.TrimSpace(firstNonEmpty(m.ID, m.Code))
	if id == "" {
		return RemoteModelDescriptor{}, false
	}
	kind, usable := inferMediaKind(id, m.Kind)
	if !usable {
		return RemoteModelDescriptor{}, false
	}
	if m.IsActive != nil && !*m.IsActive {
		return RemoteModelDescriptor{}, false
	}
	if m.ComingSoon {
		return RemoteModelDescriptor{}, false
	}
	// Display whatever name the API returned; if none, display the exact model ID!
	name := strings.TrimSpace(firstNonEmpty(m.Name, m.DisplayName))
	if name == "" {
		name = id
	}
	if kind == "image" || kind == "video" {
		return RemoteModelDescriptor{
			ID:   id,
			Name: name,
			Kind: kind,
		}, true
	}
	ctxWin := m.ContextLength
	if ctxWin <= 0 {
		ctxWin = m.ContextWindow
	}
	if ctxWin <= 0 && m.TopProvider != nil {
		ctxWin = m.TopProvider.ContextLength
	}
	if ctxWin <= 0 {
		ctxWin = 128000
	}
	maxOut := m.MaxOutputTokens
	if maxOut <= 0 {
		maxOut = m.MaxCompletionTokens
	}
	if maxOut <= 0 {
		maxOut = m.MaxOutput
	}
	if maxOut <= 0 && m.TopProvider != nil {
		maxOut = m.TopProvider.MaxCompletionTokens
	}

	supportsTools := true
	supportsVision := false
	supportsReasoning := len(m.ReasoningEfforts) > 0

	if len(m.SupportedParameters) > 0 {
		hasToolParam := false
		for _, sp := range m.SupportedParameters {
			switch strings.ToLower(sp) {
			case "tools", "tool_choice", "functions":
				hasToolParam = true
			case "reasoning", "reasoning_effort", "thinking":
				supportsReasoning = true
			}
		}
		supportsTools = hasToolParam
	}
	if m.Architecture != nil {
		for _, mod := range m.Architecture.InputModalities {
			if strings.EqualFold(mod, "image") || strings.EqualFold(mod, "vision") {
				supportsVision = true
			}
		}
	}
	switch caps := m.Capabilities.(type) {
	case []any:
		hasToolCap := false
		for _, c := range caps {
			cs := strings.ToLower(fmt.Sprint(c))
			if cs == "tools" || cs == "tool_call" || cs == "toolcall" || cs == "function_calling" {
				hasToolCap = true
			}
			if cs == "vision" || cs == "image" {
				supportsVision = true
			}
			if cs == "reasoning" || cs == "thinking" {
				supportsReasoning = true
			}
		}
		if len(caps) > 0 {
			supportsTools = hasToolCap
		}
	case map[string]any:
		if v, ok := caps["tools"].(bool); ok {
			supportsTools = v
		}
		if v, ok := caps["tool_call"].(bool); ok {
			supportsTools = v
		}
		if v, ok := caps["vision"].(bool); ok && v {
			supportsVision = true
		}
		if v, ok := caps["reasoning"].(bool); ok && v {
			supportsReasoning = true
		}
	}

	// Infer obvious reasoning/vision capabilities for minimal /v1/models payloads (e.g. standard OpenAI/DeepSeek/Anthropic IDs)
	lid := strings.ToLower(id)
	if strings.Contains(lid, "reasoner") || strings.Contains(lid, "-r1") || strings.Contains(lid, "thinking") || strings.HasPrefix(lid, "o1") || strings.HasPrefix(lid, "o3") || strings.HasPrefix(lid, "o4") {
		supportsReasoning = true
	}
	if strings.Contains(lid, "claude-") || strings.Contains(lid, "gpt-4o") || strings.Contains(lid, "gpt-5") || strings.Contains(lid, "gemini-") || strings.Contains(lid, "vl") {
		supportsVision = true
	}

	return RemoteModelDescriptor{
		ID:                id,
		Name:              name,
		Kind:              "chat",
		ContextWindow:     ctxWin,
		MaxOutputTokens:   maxOut,
		SupportsTools:     supportsTools,
		SupportsVision:    supportsVision,
		SupportsReasoning: supportsReasoning,
		ReasoningEfforts:  m.ReasoningEfforts,
	}, true
}

// FetchRemoteModelDescriptors queries GET <baseURL>/models and returns rich model descriptors verbatim from the API.
func FetchRemoteModelDescriptors(ctx context.Context, baseURL, apiKey, apiFormat string) ([]RemoteModelDescriptor, error) {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if baseURL == "" {
		return nil, errors.New("empty Base URL")
	}
	tctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()

	endpoint := baseURL + "/models"
	if strings.HasSuffix(baseURL, "/models") {
		endpoint = baseURL
	}
	req, err := http.NewRequestWithContext(tctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	if apiFormat == "anthropic-messages" {
		if apiKey != "" {
			req.Header.Set("x-api-key", apiKey)
		}
		req.Header.Set("anthropic-version", "2023-06-01")
	} else if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}

	resp, err := (&http.Client{Timeout: 8 * time.Second}).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var parsed struct {
		Data   []rawModelEntry `json:"data"`
		Models []rawModelEntry `json:"models"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return nil, err
	}
	rawList := parsed.Data
	if len(rawList) == 0 {
		rawList = parsed.Models
	}
	seen := map[string]bool{}
	var out []RemoteModelDescriptor
	for _, item := range rawList {
		desc, ok := parseRawModelEntry(item)
		if !ok || seen[desc.ID] {
			continue
		}
		seen[desc.ID] = true
		out = append(out, desc)
	}
	return out, nil
}

// FetchRemoteModels queries GET <baseURL>/models (or Ollama tags) to discover available model IDs.
func FetchRemoteModels(ctx context.Context, baseURL, apiKey, apiFormat string) ([]string, error) {
	descs, err := FetchRemoteModelDescriptors(ctx, baseURL, apiKey, apiFormat)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(descs))
	for _, d := range descs {
		ids = append(ids, d.ID)
	}
	sort.Strings(ids)
	return ids, nil
}

// TestProviderConnection verifies endpoint reachability and credentials with latency measurement.
func (c *Client) TestProviderConnection(ctx context.Context, opts ChatOptions) (int64, string, error) {
	start := time.Now()
	if ids, err := FetchRemoteModels(ctx, opts.BaseURL, opts.APIKey, opts.APIFormat); err == nil && len(ids) > 0 {
		return time.Since(start).Milliseconds(), fmt.Sprintf("Connected · %d models available", len(ids)), nil
	}
	// Fallback to a 1-token ping chat completion if /models is unsupported
	out, err := c.CompleteQuick(ctx, opts, "Reply with OK.", "ping")
	lat := time.Since(start).Milliseconds()
	if err != nil {
		return lat, "", err
	}
	return lat, fmt.Sprintf("Connected (%dms) · %s", lat, truncateOneLine(out, 24)), nil
}

// FetchQuota calls OpenKodo's /api/plugin/usage endpoint and parses exact micro-dollar usage windows.
func (c *Client) FetchQuota(ctx context.Context) QuotaSnapshot {
	var snap QuotaSnapshot
	if strings.TrimSpace(c.APIKey) == "" {
		snap.LastError = "No API key"
		return snap
	}
	usageEndpoint := strings.TrimSpace(c.UsageURL)
	if base := strings.TrimRight(strings.TrimSpace(c.BaseURL), "/"); base != "" {
		apiRoot := strings.TrimSuffix(base, "/v1")
		if usageEndpoint == "" || (strings.Contains(usageEndpoint, "api.openkodo.ai") && !strings.Contains(apiRoot, "openkodo.ai")) {
			usageEndpoint = apiRoot + "/api/plugin/usage"
		}
	}
	if usageEndpoint == "" {
		usageEndpoint = "https://api.openkodo.ai/api/plugin/usage"
	}

	start := time.Now()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, usageEndpoint, nil)
	if err != nil {
		snap.LastError = err.Error()
		return snap
	}
	req.Header.Set("Authorization", "Bearer "+c.APIKey)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "kodo-desktop/0.5")

	httpClient := &http.Client{Timeout: 6 * time.Second}
	resp, err := httpClient.Do(req)
	if err != nil {
		snap.LastError = err.Error()
		return snap
	}
	defer resp.Body.Close()
	snap.LatencyMS = time.Since(start).Milliseconds()

	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if resp.StatusCode >= 300 {
		snap.LastError = fmt.Sprintf("HTTP %d", resp.StatusCode)
		return snap
	}

	var u struct {
		Email                  string     `json:"email"`
		Plan                   string     `json:"plan"`
		PlanCode               string     `json:"plan_code"`
		CreditsRemainingMicros *int64     `json:"credits_remaining_micros"`
		CreditsIncludedMicros  *int64     `json:"credits_included_micros"`
		Requests5h             int        `json:"requests_5h"`
		RequestsLimit5h        int        `json:"requests_limit_5h"`
		CreditsPer5hMicros     *int64     `json:"credits_per_5h_micros"`
		Cost5hMicros           *int64     `json:"cost_5h_micros"`
		CreditsPerWeekMicros   *int64     `json:"credits_per_week_micros"`
		Cost7dMicros           *int64     `json:"cost_7d_micros"`
		Requests7d             int        `json:"requests_7d"`
		Oldest5h               *time.Time `json:"oldest_5h"`
		Oldest7d               *time.Time `json:"oldest_7d"`
		PeriodEnd              *time.Time `json:"period_end"`

		Used5h   *float64 `json:"used_5h"`
		Limit5h  *float64 `json:"limit_5h"`
		Used7d   *float64 `json:"used_7d"`
		Limit7d  *float64 `json:"limit_7d"`
		Window5h *struct {
			Used  float64 `json:"used"`
			Limit float64 `json:"limit"`
		} `json:"window_5h"`
		Window7d *struct {
			Used  float64 `json:"used"`
			Limit float64 `json:"limit"`
		} `json:"window_7d"`
	}
	if err := json.Unmarshal(body, &u); err != nil {
		snap.LastError = err.Error()
		return snap
	}

	snap.Connected = true
	snap.Email = strings.TrimSpace(u.Email)
	snap.Plan = strings.TrimSpace(u.Plan)
	snap.PlanCode = strings.TrimSpace(u.PlanCode)
	if snap.Plan == "" && snap.PlanCode != "" {
		snap.Plan = strings.ToUpper(snap.PlanCode[:1]) + snap.PlanCode[1:]
	}
	if u.CreditsRemainingMicros != nil {
		snap.CreditsRemaining = float64(*u.CreditsRemainingMicros) / 1_000_000.0
	}
	if u.CreditsIncludedMicros != nil {
		snap.CreditsIncluded = float64(*u.CreditsIncludedMicros) / 1_000_000.0
	}
	if u.Cost5hMicros != nil {
		snap.Used5h = float64(*u.Cost5hMicros) / 1_000_000.0
	} else if u.Used5h != nil {
		snap.Used5h = *u.Used5h
	} else if u.Window5h != nil {
		snap.Used5h = u.Window5h.Used
	}
	if u.CreditsPer5hMicros != nil {
		snap.Limit5h = float64(*u.CreditsPer5hMicros) / 1_000_000.0
	} else if u.Limit5h != nil {
		snap.Limit5h = *u.Limit5h
	} else if u.Window5h != nil {
		snap.Limit5h = u.Window5h.Limit
	}
	if u.Cost7dMicros != nil {
		snap.Used7d = float64(*u.Cost7dMicros) / 1_000_000.0
	} else if u.Used7d != nil {
		snap.Used7d = *u.Used7d
	} else if u.Window7d != nil {
		snap.Used7d = u.Window7d.Used
	}
	if u.CreditsPerWeekMicros != nil {
		snap.Limit7d = float64(*u.CreditsPerWeekMicros) / 1_000_000.0
	} else if u.Limit7d != nil {
		snap.Limit7d = *u.Limit7d
	} else if u.Window7d != nil {
		snap.Limit7d = u.Window7d.Limit
	}
	snap.Requests5h = u.Requests5h
	snap.RequestsLimit5h = u.RequestsLimit5h
	snap.Requests7d = u.Requests7d
	snap.Oldest5h = u.Oldest5h
	snap.Oldest7d = u.Oldest7d
	snap.PeriodEnd = u.PeriodEnd
	return snap
}

func firstNonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

func truncateOneLine(s string, max int) string {
	s = strings.ReplaceAll(strings.TrimSpace(s), "\n", " ")
	if len(s) <= max {
		return s
	}
	return s[:max] + "…"
}
