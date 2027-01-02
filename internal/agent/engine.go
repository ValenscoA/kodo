package agent

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"mime"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/OpenKodo/kodo/internal/config"
	"github.com/OpenKodo/kodo/internal/gateway"
	"github.com/OpenKodo/kodo/internal/mcp"
	"github.com/OpenKodo/kodo/internal/memory"
	"github.com/OpenKodo/kodo/internal/remote"
	"github.com/OpenKodo/kodo/internal/router"
	"github.com/OpenKodo/kodo/internal/skills"
	"github.com/OpenKodo/kodo/internal/store"
	"github.com/OpenKodo/kodo/internal/terminal"
	"github.com/OpenKodo/kodo/internal/tools"
	"github.com/OpenKodo/kodo/internal/worktree"
	ghostty "github.com/egoist/mygo/plugins/terminal"
)

type Status string

const (
	StatusIdle     Status = "idle"
	StatusWorking  Status = "working"
	StatusApproval Status = "approval"
	StatusUnread   Status = "unread"
	StatusDone     Status = "done"
)

type TraceItem struct {
	Verb      string    `json:"verb"`
	Target    string    `json:"target"`
	Meta      string    `json:"meta"`
	RawArgs   string    `json:"raw_args,omitempty"`
	Output    string    `json:"output,omitempty"`
	DiffPath  string    `json:"diff_path,omitempty"`
	DiffOld   string    `json:"diff_old,omitempty"`
	DiffNew   string    `json:"diff_new,omitempty"`
	Failed    bool      `json:"failed,omitempty"`
	DedupHit  bool      `json:"dedup_hit,omitempty"`
	Timestamp time.Time `json:"timestamp"`
}

type ApprovalDecision struct {
	Action   string // "allow_once" | "allow_always" | "deny"
	Feedback string
}

type PendingApproval struct {
	ID          string
	Tool        string
	Command     string
	AllowPrefix string
	Scope       string
	Workspace   string
	respCh      chan ApprovalDecision
}

type PendingQuestion struct {
	ID       string
	Question string
	Options  []string
	respCh   chan string
}

type Attachment struct {
	Path    string `json:"path"`
	Name    string `json:"name"`
	IsImage bool   `json:"is_image"`
	Mime    string `json:"mime,omitempty"`
}

type QueuedPrompt struct {
	ID            string       `json:"id"`
	Text          string       `json:"text"`
	AttachedFiles []string     `json:"attached_files,omitempty"`
	Attachments   []Attachment `json:"attachments,omitempty"`
	CreatedAt     time.Time    `json:"created_at"`
}

// TurnSegment records the chronological narrative of a multi-step agent turn so
// prose thoughts and grouped tool executions render interleaved (never mashed into one wall of text).
type TurnSegment struct {
	Kind   string      `json:"kind"`             // "text" | "tools"
	Text   string      `json:"text,omitempty"`   // Markdown prose emitted in one LLM step
	Traces []TraceItem `json:"traces,omitempty"` // Tool calls executed right after that step
}

// TurnVersion archives alternate regenerated responses for the < 1/2 > version pager.
type TurnVersion struct {
	Model         string        `json:"model"`
	TierLabel     string        `json:"tier_label"`
	AssistantText string        `json:"assistant_text"`
	ReasoningText string        `json:"reasoning_text,omitempty"`
	Traces        []TraceItem   `json:"traces,omitempty"`
	Segments      []TurnSegment `json:"segments,omitempty"`
	TTFT          time.Duration `json:"ttft"`
	Latency       time.Duration `json:"latency"`
	LiveTPS       float64       `json:"live_tps"`
	PromptTokens  int           `json:"prompt_tokens"`
	CachedTokens  int           `json:"cached_tokens"`
	OutputTokens  int           `json:"output_tokens"`
}

type Turn struct {
	UserPrompt       string              `json:"user_prompt"`
	AttachedFiles    []string            `json:"attached_files,omitempty"`
	Attachments      []Attachment        `json:"attachments,omitempty"`
	ProviderID       string              `json:"provider_id,omitempty"`
	ProviderName     string              `json:"provider_name,omitempty"`
	Model            string              `json:"model"`
	TierLabel        string              `json:"tier_label"`
	RouteReason      string              `json:"route_reason"`
	AssistantText    string              `json:"assistant_text"`
	ReasoningText    string              `json:"reasoning_text,omitempty"`
	Traces           []TraceItem         `json:"traces,omitempty"`
	Segments         []TurnSegment       `json:"segments,omitempty"`
	ChangedFiles     []worktree.DiffStat `json:"changed_files,omitempty"`
	Snapshot         worktree.Checkpoint `json:"snapshot"`
	PreMessageCount  int                 `json:"pre_message_count"`
	CompactedSummary string              `json:"compacted_summary,omitempty"`
	Versions         []TurnVersion       `json:"versions,omitempty"`
	ActiveVersion    int                 `json:"active_version"`
	CreatedAt        time.Time           `json:"created_at"`
	TTFT             time.Duration       `json:"ttft"`
	Latency          time.Duration       `json:"latency"`
	LiveTPS          float64             `json:"live_tps"`
	PromptTokens     int                 `json:"prompt_tokens"`
	CachedTokens     int                 `json:"cached_tokens"`
	OutputTokens     int                 `json:"output_tokens"`
	DedupSavedTok    int                 `json:"dedup_saved_tokens"`
	Error            string              `json:"error,omitempty"`
}

type TerminalEntry struct {
	Command   string
	Output    string
	ExitCode  int
	Duration  time.Duration
	Running   bool
	Timestamp time.Time
}

type PTYTab struct {
	ID       string
	Title    string
	Ghostty  *ghostty.Terminal
	Session  *terminal.Session
	lastDark bool
	lastFont string
}

type Thread struct {
	ID               string                `json:"id"`
	Title            string                `json:"title"`
	Workspace        string                `json:"workspace"`
	Branch           string                `json:"branch"`
	IsolatedWorktree bool                  `json:"isolated_worktree"`
	Host             string                `json:"host"` // "local" or "user@host"
	SSHLatencyMS     int64                 `json:"ssh_latency_ms,omitempty"`
	ModelOverride    string                `json:"model_override,omitempty"` // per-session "providerID:modelID"
	Pinned           bool                  `json:"pinned,omitempty"`
	Favorite         bool                  `json:"favorite,omitempty"`
	Archived         bool                  `json:"archived,omitempty"`
	StashedDraft     string                `json:"stashed_draft,omitempty"`
	CreatedAt        time.Time             `json:"created_at"`
	UpdatedAt        time.Time             `json:"updated_at"`
	Status           Status                `json:"status"`
	Mode             string                `json:"mode"`
	CacheKey         string                `json:"cache_key"`
	Turns            []*Turn               `json:"turns"`
	Messages         []gateway.Message     `json:"messages"`
	Queue            []QueuedPrompt        `json:"queue,omitempty"`
	Checkpoints      []worktree.Checkpoint `json:"checkpoints"`
	ActiveModel      string                `json:"active_model"`
	ActiveTier       string                `json:"active_tier"`
	TotalPromptTok   int                   `json:"total_prompt_tokens"`
	TotalCachedTok   int                   `json:"total_cached_tokens"`
	TotalOutputTok   int                   `json:"total_output_tokens"`
	TotalDedupSaved  int                   `json:"total_dedup_saved"`
	CompactCount     int                   `json:"compact_count"`
	ConsecutiveFails int                   `json:"consecutive_fails"`
	AddLines         int                   `json:"add_lines"`
	DelLines         int                   `json:"del_lines"`
	ChangedFiles     []worktree.DiffStat   `json:"-"`
	PendingApproval  *PendingApproval      `json:"-"`
	PendingQuestion  *PendingQuestion      `json:"-"`
	LastNotice       string                `json:"-"`
	LivePhase        string                `json:"-"`
	LiveStep         int                   `json:"-"`
	LiveMaxSteps     int                   `json:"-"`
	LiveTPS          float64               `json:"-"`
	LiveTTFT         time.Duration         `json:"-"`
	TerminalLog      []TerminalEntry       `json:"-"`
	PTYTabs          []*PTYTab             `json:"-"`
	ActivePTY        int                   `json:"-"`
	steerQueue       []QueuedPrompt        `json:"-"`
	readCache        *tools.ReadCache      `json:"-"`
	cancel           context.CancelFunc    `json:"-"`
}

func (t *Thread) CacheHitRate() float64 {
	if t.TotalPromptTok == 0 {
		return 0
	}
	return float64(t.TotalCachedTok) / float64(t.TotalPromptTok) * 100
}

// EffectiveModelLabel always returns the active API model's display name (never invented pseudo-names).
func (t *Thread) EffectiveModelLabel(cfg *config.Config) string {
	ref := t.ModelOverride
	if ref == "" && cfg != nil {
		ref = cfg.RouterMode
	}
	if cfg != nil && ref != "" {
		_, spec, _ := cfg.ResolveModelRef(ref)
		if spec.Name != "" {
			return spec.Name
		}
	}
	if t.ActiveModel != "" {
		return t.ActiveModel
	}
	return config.DefaultPrimaryModelID
}

// ContextWindowSize returns the active model's token context window (default 128,000).
func (t *Thread) ContextWindowSize(cfg *config.Config) int {
	ref := t.ModelOverride
	if ref == "" && cfg != nil {
		ref = cfg.RouterMode
	}
	if cfg != nil {
		_, spec, _ := cfg.ResolveModelRef(ref)
		if spec.ContextWindow > 0 {
			return spec.ContextWindow
		}
	}
	return 128000
}

// ApproxContextUsed estimates live active context tokens in t.Messages.
func (t *Thread) ApproxContextUsed() int {
	if n := len(t.Turns); n > 0 && t.Turns[n-1].PromptTokens > 0 {
		last := t.Turns[n-1]
		return last.PromptTokens + last.OutputTokens
	}
	chars := 0
	for _, m := range t.Messages {
		chars += len(m.Content)
		for _, tc := range m.ToolCalls {
			chars += len(tc.Function.Name) + len(tc.Function.Arguments)
		}
	}
	return chars / 4
}

type persistedState struct {
	ActiveID string    `json:"active_id"`
	Threads  []*Thread `json:"threads"`
}

type BrowserBridge interface {
	OpenURL(rawURL string) error
	ReadPageText(ctx context.Context) (string, error)
	CaptureScreenshot(ctx context.Context) (filePath string, dataURI string, err error)
}

type Engine struct {
	mu            sync.RWMutex
	Config        *config.Config
	Gateway       *gateway.Client
	Store         *store.SessionStore
	Memory        *memory.Store
	MCP           *mcp.Manager
	Browser       BrowserBridge
	Quota         gateway.QuotaSnapshot
	Skills        []skills.Skill
	Threads       []*Thread
	ActiveID      string
	DisabledTools map[string]bool
	OnInvalidate  func()

	// Live OpenKodo browser sign-in flow state
	authPending   bool
	authUserCode  string
	authVerifyURI string
	authError     string
	authCancel    context.CancelFunc
}

const frozenSystemPrompt = `You are Kodo, an elite autonomous software engineering agent running inside OpenKodo's native GPU workbench.
Principles:
- Be concise, direct, and engineering-grade. No filler.
- Minimize token waste: read targeted line ranges, never re-read unchanged files, and load local skills on demand via read_skill.
- Before claiming a fix works, verify with tests or builds via run_shell.
- Never leak secrets or modify files outside the workspace.`

func systemPromptForLanguage(lang string) string {
	if strings.EqualFold(strings.TrimSpace(lang), "id") {
		return frozenSystemPrompt + "\n- Respond in clear, natural Bahasa Indonesia while keeping code, file paths, shell commands, and technical identifiers verbatim."
	}
	return frozenSystemPrompt
}

func computeCacheKey(threadID, sysPrompt string) string {
	if sysPrompt == "" {
		sysPrompt = frozenSystemPrompt
	}
	h := sha256.Sum256([]byte("kodo-v1:" + threadID + ":" + sysPrompt))
	return "kodo_" + hex.EncodeToString(h[:8])
}

func NewEngine(cfg *config.Config, onInvalidate func()) *Engine {
	cfg.Normalize()
	gw := gateway.NewClient(cfg.BaseURL, cfg.UsageURL, cfg.APIKey)
	st := store.Default()
	e := &Engine{
		Config:        cfg,
		Gateway:       gw,
		Store:         st,
		Memory:        memory.Default(),
		MCP:           mcp.NewManager(),
		Quota:         gateway.QuotaSnapshot{},
		Skills:        discoverEnabledSkills(cfg, cfg.Workspace),
		DisabledTools: map[string]bool{},
		OnInvalidate:  onInvalidate,
	}

	now := time.Now()
	var saved persistedState
	if err := st.Load(&saved); err == nil && len(saved.Threads) > 0 {
		cfg.ReconcileModelRefs()
		for _, t := range saved.Threads {
			t.readCache = tools.NewReadCache()
			if t.CreatedAt.IsZero() {
				t.CreatedAt = now
			}
			if t.UpdatedAt.IsZero() {
				t.UpdatedAt = t.CreatedAt
			}
			ref := t.ModelOverride
			if ref == "" {
				ref = cfg.RouterMode
			}
			_, spec, resolved := cfg.ResolveModelRef(ref)
			if t.ModelOverride != "" {
				t.ModelOverride = resolved
			}
			t.ActiveModel = spec.ID
			t.ActiveTier = spec.Name
			if t.Status == StatusWorking || t.Status == StatusApproval {
				t.Status = StatusIdle
			}
			if len(t.Messages) == 0 {
				t.Messages = []gateway.Message{{Role: "system", Content: systemPromptForLanguage(cfg.UI.Language)}}
			}
			if t.CacheKey == "" {
				t.CacheKey = computeCacheKey(t.ID, t.Messages[0].Content)
			}
		}
		e.Threads = saved.Threads
		e.ActiveID = saved.ActiveID
		if e.ActiveID == "" {
			e.ActiveID = e.Threads[0].ID
		}
		go e.ReconnectMCP(context.Background())
		go func() {
			type workItem struct {
				id string
				ws string
			}
			e.mu.RLock()
			items := make([]workItem, 0, len(e.Threads))
			for _, t := range e.Threads {
				if t.Workspace != "" {
					items = append(items, workItem{id: t.ID, ws: t.Workspace})
				}
			}
			e.mu.RUnlock()
			for _, it := range items {
				files, adds, dels := worktree.DiffSummary(it.ws)
				e.mu.Lock()
				for _, t := range e.Threads {
					if t.ID == it.id && t.Workspace == it.ws {
						t.ChangedFiles, t.AddLines, t.DelLines = files, adds, dels
						break
					}
				}
				e.mu.Unlock()
			}
			e.notify()
		}()
		return e
	}

	branch := worktree.CurrentBranch(cfg.Workspace)
	files, adds, dels := worktree.DiffSummary(cfg.Workspace)
	_, initSpec, _ := cfg.ResolveModelRef(cfg.RouterMode)
	sysPrompt := systemPromptForLanguage(cfg.UI.Language)
	mainThread := &Thread{
		ID:           "main",
		Title:        "New Session",
		Workspace:    cfg.Workspace,
		Branch:       branch,
		Host:         "local",
		CreatedAt:    now,
		UpdatedAt:    now,
		Status:       StatusIdle,
		Mode:         "Act",
		CacheKey:     computeCacheKey("main", sysPrompt),
		ActiveModel:  initSpec.ID,
		ActiveTier:   initSpec.Name,
		ChangedFiles: files,
		AddLines:     adds,
		DelLines:     dels,
		Messages:     []gateway.Message{{Role: "system", Content: sysPrompt}},
		readCache:    tools.NewReadCache(),
	}
	if cp, err := worktree.CreatePreTurnSnapshot(cfg.Workspace, "main", "Session baseline", 0, 1); err == nil {
		mainThread.Checkpoints = append(mainThread.Checkpoints, cp)
	}

	e.Threads = []*Thread{mainThread}
	e.ActiveID = mainThread.ID
	go e.ReconnectMCP(context.Background())
	return e
}

func discoverEnabledSkills(cfg *config.Config, ws string) []skills.Skill {
	all := skills.DiscoverAll(ws, skills.SourceOptions{
		ProjectDir:     cfg.SkillSources.ProjectDir,
		AgentsDir:      cfg.SkillSources.AgentsDir,
		ClaudeDir:      cfg.SkillSources.ClaudeDir,
		CodexDir:       cfg.SkillSources.CodexDir,
		DisabledSkills: cfg.SkillSources.DisabledSkills,
	})
	var out []skills.Skill
	for _, s := range all {
		if s.Enabled {
			out = append(out, s)
		}
	}
	return out
}

func (e *Engine) ReloadSkills() {
	e.mu.Lock()
	ws := e.Config.Workspace
	if t := e.activeThreadLocked(); t != nil && t.Workspace != "" {
		ws = t.Workspace
	}
	e.Skills = discoverEnabledSkills(e.Config, ws)
	e.mu.Unlock()
	e.notify()
}

func (e *Engine) activeThreadLocked() *Thread {
	for _, t := range e.Threads {
		if t.ID == e.ActiveID {
			return t
		}
	}
	if len(e.Threads) > 0 {
		return e.Threads[0]
	}
	return nil
}

func (e *Engine) persistLocked() {
	if e.Store == nil {
		return
	}
	_ = e.Store.Save(persistedState{
		ActiveID: e.ActiveID,
		Threads:  e.Threads,
	})
}

func (e *Engine) notify() {
	if e.OnInvalidate != nil {
		e.OnInvalidate()
	}
}

// RefreshQuotaOnly fetches fresh /api/plugin/usage telemetry without re-syncing all /models catalogs.
func (e *Engine) RefreshQuotaOnly() {
	go func() {
		e.mu.RLock()
		gw := e.Gateway
		e.mu.RUnlock()
		if gw == nil {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		defer cancel()
		snap := gw.FetchQuota(ctx)
		e.mu.Lock()
		e.Quota = snap
		changedCfg := false
		if snap.Connected {
			if snap.Plan != "" && e.Config.AuthPlan != snap.Plan {
				e.Config.AuthPlan = snap.Plan
				changedCfg = true
			}
			if snap.Email != "" && e.Config.AuthEmail == "" {
				e.Config.AuthEmail = snap.Email
				changedCfg = true
			}
		}
		if changedCfg {
			_ = e.Config.Save()
		}
		e.mu.Unlock()
		e.notify()
	}()
}

func (e *Engine) RefreshQuota() {
	e.RefreshQuotaOnly()
	// Also sync live /models catalogs for enabled providers on startup!
	e.SyncAllProviderModels()
}

// SyncProviderModels fetches GET <baseURL>/models (or OpenKodo public catalog when unauthenticated)
// and replaces the provider's model list verbatim with whatever the API returned.
func (e *Engine) SyncProviderModels(providerID string, done func(int, error)) {
	go func() {
		e.mu.RLock()
		prov, ok := e.Config.ProviderByID(providerID)
		if !ok {
			e.mu.RUnlock()
			if done != nil {
				done(0, fmt.Errorf("unknown provider %s", providerID))
			}
			return
		}
		pCopy := *prov
		e.mu.RUnlock()

		ctx, cancel := context.WithTimeout(context.Background(), 9*time.Second)
		defer cancel()

		var descs []gateway.RemoteModelDescriptor
		var err error
		if pCopy.Type == "openkodo" && strings.TrimSpace(pCopy.APIKey) == "" && strings.Contains(pCopy.BaseURL, "openkodo.ai") {
			descs, err = gateway.FetchRemoteModelDescriptors(ctx, config.DefaultPublicModelsURL, "", "openai-chat")
		} else {
			descs, err = gateway.FetchRemoteModelDescriptors(ctx, pCopy.BaseURL, pCopy.APIKey, pCopy.APIFormat)
			if (err != nil || len(descs) == 0) && pCopy.Type == "openkodo" && strings.Contains(pCopy.BaseURL, "openkodo.ai") {
				descs, err = gateway.FetchRemoteModelDescriptors(ctx, config.DefaultPublicModelsURL, "", "openai-chat")
			}
		}
		if err != nil {
			if done != nil {
				done(0, err)
			}
			return
		}
		if len(descs) == 0 {
			if done != nil {
				done(0, fmt.Errorf("0 models returned from %s", pCopy.BaseURL))
			}
			return
		}

		specs := make([]config.ModelSpec, 0, len(descs))
		for _, d := range descs {
			specs = append(specs, config.ModelSpec{
				ID:                d.ID,
				Name:              d.Name,
				Kind:              d.Kind,
				ContextWindow:     d.ContextWindow,
				MaxOutputTokens:   d.MaxOutputTokens,
				SupportsTools:     d.SupportsTools,
				SupportsVision:    d.SupportsVision,
				SupportsReasoning: d.SupportsReasoning,
				ReasoningEfforts:  d.ReasoningEfforts,
			})
		}

		e.mu.Lock()
		if target, ok := e.Config.ProviderByID(providerID); ok {
			// Replace verbatim with API-returned models — zero custom/invented models!
			target.Models = specs
			// Prune EnabledModels filter if none match the freshly fetched IDs
			if len(target.EnabledModels) > 0 {
				var valid []string
				for _, em := range target.EnabledModels {
					for _, sp := range specs {
						if sp.ID == em {
							valid = append(valid, em)
							break
						}
					}
				}
				target.EnabledModels = valid
			}
			e.Config.ReconcileModelRefs()
			for _, th := range e.Threads {
				ref := th.ModelOverride
				if ref == "" {
					ref = e.Config.RouterMode
				}
				_, spec, resolved := e.Config.ResolveModelRef(ref)
				if th.ModelOverride != "" {
					th.ModelOverride = resolved
				}
				th.ActiveModel = spec.ID
				th.ActiveTier = spec.Name
			}
			_ = e.Config.Save()
			e.persistLocked()
		}
		e.mu.Unlock()
		if done != nil {
			done(len(specs), nil)
		}
		e.notify()
	}()
}

// SyncAllProviderModels refreshes /models asynchronously for all enabled providers with credentials (plus local Ollama if running).
func (e *Engine) SyncAllProviderModels() {
	go func() {
		if config.ProbeLocalOllama() {
			e.mu.Lock()
			if ol, ok := e.Config.ProviderByID("ollama"); ok && len(ol.Models) == 0 {
				ol.Enabled = true
			}
			e.mu.Unlock()
		}
		e.mu.RLock()
		var ids []string
		for _, p := range e.Config.Providers {
			if !p.Enabled {
				continue
			}
			if p.Type == "openkodo" || p.Type == "ollama" || strings.TrimSpace(p.APIKey) != "" || strings.Contains(p.BaseURL, "127.0.0.1") || strings.Contains(p.BaseURL, "localhost") {
				ids = append(ids, p.ID)
			}
		}
		e.mu.RUnlock()
		for _, id := range ids {
			e.SyncProviderModels(id, nil)
		}
	}()
}

func (e *Engine) SaveConfig() {
	e.mu.Lock()
	e.Config.SyncOpenKodoFromProvider()
	_ = e.Config.Save()
	e.Gateway = gateway.NewClient(e.Config.BaseURL, e.Config.UsageURL, e.Config.APIKey)
	sysPrompt := systemPromptForLanguage(e.Config.UI.Language)
	for _, th := range e.Threads {
		// Preserve frozen index-0 KV prefix cache on threads that already have turns.
		if len(th.Turns) == 0 && len(th.Messages) <= 1 {
			th.Messages = []gateway.Message{{Role: "system", Content: sysPrompt}}
			th.CacheKey = computeCacheKey(th.ID, sysPrompt)
		}
	}
	ws := e.Config.Workspace
	if t := e.activeThreadLocked(); t != nil && t.Workspace != "" {
		ws = t.Workspace
	}
	e.Skills = discoverEnabledSkills(e.Config, ws)
	e.mu.Unlock()
	e.notify()
}

func (e *Engine) UpdateConfig(apiKey, baseURL, workspace, routerMode string, dark bool) {
	e.mu.Lock()
	e.Config.APIKey = apiKey
	if baseURL != "" {
		e.Config.BaseURL = baseURL
	}
	if p, ok := e.Config.ProviderByID("openkodo"); ok {
		p.APIKey = apiKey
		if baseURL != "" {
			p.BaseURL = baseURL
		}
	}
	if workspace != "" && workspace != e.Config.Workspace {
		e.Config.Workspace = workspace
		e.Config.AddRecentWorkspace(workspace)
		e.Skills = discoverEnabledSkills(e.Config, workspace)
	}
	if routerMode != "" {
		e.Config.RouterMode = routerMode
	}
	e.Config.DarkTheme = dark
	_ = e.Config.Save()
	e.Gateway = gateway.NewClient(e.Config.BaseURL, e.Config.UsageURL, e.Config.APIKey)
	e.mu.Unlock()
	e.RefreshQuota()
	e.notify()
}

func (e *Engine) NewThread(title string, isolateWorktree bool) *Thread {
	ws := e.Config.Workspace
	if cur := e.ActiveThread(); cur != nil && cur.Host == "local" && !cur.IsolatedWorktree && cur.Workspace != "" {
		ws = cur.Workspace
	}
	return e.NewThreadInWorkspace(title, ws, isolateWorktree)
}

func (e *Engine) NewThreadInWorkspace(title, workspaceDir string, isolateWorktree bool) *Thread {
	e.mu.Lock()
	idx := len(e.Threads) + 1
	now := time.Now()
	id := fmt.Sprintf("wt-%d-%d", idx, now.UnixNano()%100000)
	ws := strings.TrimSpace(workspaceDir)
	if ws == "" {
		ws = e.Config.Workspace
	}
	e.Config.AddRecentWorkspace(ws)
	if title == "" {
		title = "New Session"
	}
	branch := worktree.CurrentBranch(ws)
	isolated := false

	if isolateWorktree || e.Config.AutoWorktree {
		slug := title
		if slug == "New Session" {
			slug = fmt.Sprintf("session-%d", idx)
		}
		if wtPath, wtBranch, ok, err := worktree.SpawnWorktree(ws, slug); err == nil && ok {
			ws = wtPath
			branch = wtBranch
			isolated = true
		}
	}

	files, adds, dels := worktree.DiffSummary(ws)
	_, spec, canonRef := e.Config.ResolveModelRef(e.Config.RouterMode)
	sysPrompt := systemPromptForLanguage(e.Config.UI.Language)
	t := &Thread{
		ID:               id,
		Title:            title,
		Workspace:        ws,
		Branch:           branch,
		IsolatedWorktree: isolated,
		Host:             "local",
		ModelOverride:    canonRef,
		CreatedAt:        now,
		UpdatedAt:        now,
		Status:           StatusIdle,
		Mode:             "Act",
		CacheKey:         computeCacheKey(id, sysPrompt),
		ActiveModel:      spec.ID,
		ActiveTier:       spec.Name,
		ChangedFiles:     files,
		AddLines:         adds,
		DelLines:         dels,
		Messages:         []gateway.Message{{Role: "system", Content: sysPrompt}},
		readCache:        tools.NewReadCache(),
	}
	if cp, err := worktree.CreatePreTurnSnapshot(ws, id, "Session baseline", 0, 1); err == nil {
		t.Checkpoints = append(t.Checkpoints, cp)
	}
	e.Threads = append([]*Thread{t}, e.Threads...)
	e.ActiveID = t.ID
	e.Skills = discoverEnabledSkills(e.Config, ws)
	_ = e.Config.Save()
	e.persistLocked()
	e.mu.Unlock()
	e.notify()
	return t
}

func (e *Engine) NewSSHThread(title, sshHost, remoteDir string) *Thread {
	sshHost = strings.TrimSpace(sshHost)
	remoteDir = strings.TrimSpace(remoteDir)
	if remoteDir == "" {
		remoteDir = "~"
	}
	e.mu.Lock()
	idx := len(e.Threads) + 1
	now := time.Now()
	id := fmt.Sprintf("ssh-%d-%d", idx, now.Unix()%10000)
	if title == "" {
		title = "SSH · " + sshHost
	}
	_, sshSpec, _ := e.Config.ResolveModelRef(e.Config.RouterMode)
	sysPrompt := systemPromptForLanguage(e.Config.UI.Language)
	t := &Thread{
		ID:          id,
		Title:       title,
		Workspace:   remoteDir,
		Branch:      "connecting…",
		Host:        sshHost,
		CreatedAt:   now,
		UpdatedAt:   now,
		Status:      StatusIdle,
		Mode:        "Act",
		CacheKey:    computeCacheKey(id, sysPrompt),
		ActiveModel: sshSpec.ID,
		ActiveTier:  sshSpec.Name,
		Messages:    []gateway.Message{{Role: "system", Content: sysPrompt}},
		readCache:   tools.NewReadCache(),
	}
	e.Threads = append([]*Thread{t}, e.Threads...)
	e.ActiveID = t.ID
	e.persistLocked()
	e.mu.Unlock()
	e.notify()

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		probe := remote.Probe(ctx, sshHost, remoteDir)
		e.mu.Lock()
		if probe.Connected {
			t.SSHLatencyMS = probe.LatencyMS
			t.Branch = probe.Branch
			t.LastNotice = fmt.Sprintf("SSH connected to %s (%dms)", probe.Hostname, probe.LatencyMS)
		} else {
			t.Branch = "ssh-error"
			t.LastNotice = "SSH probe failed: " + probe.Error
		}
		e.persistLocked()
		e.mu.Unlock()
		e.notify()
	}()
	return t
}

func (e *Engine) ChangeThreadWorkspace(threadID, newDir string) {
	newDir = strings.TrimSpace(newDir)
	if newDir == "" {
		return
	}
	e.mu.Lock()
	for _, t := range e.Threads {
		if t.ID == threadID {
			for _, tab := range t.PTYTabs {
				tab.Close()
			}
			t.PTYTabs = nil
			t.ActivePTY = 0
			t.Workspace = newDir
			t.Host = "local"
			t.IsolatedWorktree = false
			t.Branch = worktree.CurrentBranch(newDir)
			t.ChangedFiles, t.AddLines, t.DelLines = worktree.DiffSummary(newDir)
			t.readCache = tools.NewReadCache()
			t.UpdatedAt = time.Now()
			t.LastNotice = "Workspace switched to " + newDir
			e.Config.AddRecentWorkspace(newDir)
			e.Skills = discoverEnabledSkills(e.Config, newDir)
			break
		}
	}
	_ = e.Config.Save()
	e.persistLocked()
	e.mu.Unlock()
	go e.ReconnectMCP(context.Background())
	e.notify()
}

// ReconnectMCP reloads global ~/.kodo/mcp.json servers and connects workspace-local <workspace>/.mcp.json
// servers ONLY when the user has explicitly trusted the workspace.
func (e *Engine) ReconnectMCP(ctx context.Context) {
	if e == nil || e.MCP == nil || e.Config == nil {
		return
	}
	e.mu.RLock()
	ws := e.Config.Workspace
	if cur := e.activeThreadLocked(); cur != nil && strings.TrimSpace(cur.Workspace) != "" {
		ws = cur.Workspace
	}
	trusted := e.Config.IsWorkspaceTrusted(ws)
	e.mu.RUnlock()

	e.MCP.LoadAndConnectWithTrust(ctx, ws, trusted)
	if !trusted && e.MCP.HasUntrustedWorkspaceServers() {
		e.mu.Lock()
		if cur := e.activeThreadLocked(); cur != nil && cur.LastNotice == "" {
			cur.LastNotice = "Security: blocked untrusted .mcp.json in workspace (review in Settings → MCP Servers)"
		}
		e.mu.Unlock()
	}
	e.notify()
}

func (e *Engine) SetThreadModelOverride(threadID, mode string) {
	canon := config.CanonicalModelRef(mode)
	e.mu.Lock()
	_, spec, resolved := e.Config.ResolveModelRef(canon)
	for _, t := range e.Threads {
		if t.ID == threadID {
			t.ModelOverride = resolved
			t.ActiveModel = spec.ID
			t.ActiveTier = spec.Name
			break
		}
	}
	e.Config.RouterMode = resolved
	_ = e.Config.Save()
	e.persistLocked()
	e.mu.Unlock()
	e.notify()
}

func (e *Engine) TogglePinThread(threadID string) {
	e.mu.Lock()
	for _, t := range e.Threads {
		if t.ID == threadID {
			t.Pinned = !t.Pinned
			break
		}
	}
	e.persistLocked()
	e.mu.Unlock()
	e.notify()
}

func (e *Engine) ToggleFavoriteThread(threadID string) {
	e.mu.Lock()
	for _, t := range e.Threads {
		if t.ID == threadID {
			t.Favorite = !t.Favorite
			break
		}
	}
	e.persistLocked()
	e.mu.Unlock()
	e.notify()
}

func (e *Engine) SetArchiveThread(threadID string, archived bool) {
	e.mu.Lock()
	for _, t := range e.Threads {
		if t.ID == threadID {
			t.Archived = archived
			break
		}
	}
	if archived && e.ActiveID == threadID {
		for _, t := range e.Threads {
			if !t.Archived {
				e.ActiveID = t.ID
				break
			}
		}
	}
	e.persistLocked()
	e.mu.Unlock()
	e.notify()
}

func (e *Engine) DuplicateThread(threadID string) *Thread {
	e.mu.RLock()
	var srcIdx int = -1
	var turnCount int
	for i, t := range e.Threads {
		if t.ID == threadID {
			srcIdx = i
			turnCount = len(t.Turns)
			break
		}
	}
	e.mu.RUnlock()
	if srcIdx < 0 {
		return nil
	}
	return e.ForkThreadFromTurn(threadID, turnCount-1)
}

// ForkThreadFromTurn clones a thread's conversation state up through turnIdx (or empty if turnIdx < 0) into a new branch thread.
func (e *Engine) ForkThreadFromTurn(threadID string, turnIdx int) *Thread {
	e.mu.Lock()
	var src *Thread
	for _, t := range e.Threads {
		if t.ID == threadID {
			src = t
			break
		}
	}
	if src == nil {
		e.mu.Unlock()
		return nil
	}
	now := time.Now()
	newID := fmt.Sprintf("fork-%d", now.UnixNano()%1000000)
	var clonedTurns []*Turn
	msgCut := len(src.Messages)
	if turnIdx >= 0 && turnIdx < len(src.Turns) {
		for i := 0; i <= turnIdx; i++ {
			cpTurn := *src.Turns[i]
			cpTurn.Traces = append([]TraceItem(nil), src.Turns[i].Traces...)
			cpTurn.Segments = cloneTurnSegments(src.Turns[i].Segments)
			cpTurn.ChangedFiles = append([]worktree.DiffStat(nil), src.Turns[i].ChangedFiles...)
			cpTurn.Versions = append([]TurnVersion(nil), src.Turns[i].Versions...)
			clonedTurns = append(clonedTurns, &cpTurn)
		}
		if turnIdx+1 < len(src.Turns) && src.Turns[turnIdx+1].PreMessageCount > 0 {
			msgCut = src.Turns[turnIdx+1].PreMessageCount
		}
	} else if turnIdx < 0 {
		msgCut = 1
	}
	if msgCut < 1 {
		msgCut = 1
	}
	if msgCut > len(src.Messages) {
		msgCut = len(src.Messages)
	}
	clonedMsgs := append([]gateway.Message(nil), src.Messages[:msgCut]...)
	forkSysPrompt := frozenSystemPrompt
	if len(clonedMsgs) > 0 && clonedMsgs[0].Content != "" {
		forkSysPrompt = clonedMsgs[0].Content
	}

	forked := &Thread{
		ID:            newID,
		Title:         "Fork · " + src.Title,
		Workspace:     src.Workspace,
		Branch:        src.Branch,
		Host:          src.Host,
		ModelOverride: src.ModelOverride,
		CreatedAt:     now,
		UpdatedAt:     now,
		Status:        StatusIdle,
		Mode:          src.Mode,
		CacheKey:      computeCacheKey(newID, forkSysPrompt),
		Turns:         clonedTurns,
		Messages:      clonedMsgs,
		ActiveModel:   src.ActiveModel,
		ActiveTier:    src.ActiveTier,
		ChangedFiles:  src.ChangedFiles,
		AddLines:      src.AddLines,
		DelLines:      src.DelLines,
		readCache:     tools.NewReadCache(),
	}
	e.Threads = append([]*Thread{forked}, e.Threads...)
	e.ActiveID = forked.ID
	e.persistLocked()
	e.mu.Unlock()
	e.notify()
	return forked
}

func (e *Engine) ToggleTool(name string) {
	e.mu.Lock()
	if e.DisabledTools == nil {
		e.DisabledTools = map[string]bool{}
	}
	e.DisabledTools[name] = !e.DisabledTools[name]
	e.mu.Unlock()
	e.notify()
}

func (e *Engine) SetAllToolsEnabled(enabled bool) {
	e.mu.Lock()
	e.DisabledTools = map[string]bool{}
	if !enabled {
		for _, d := range tools.Definitions() {
			e.DisabledTools[d.Function.Name] = true
		}
		if e.MCP != nil {
			for _, td := range e.MCP.ToolDefinitions() {
				e.DisabledTools[td.Function.Name] = true
			}
		}
	}
	e.mu.Unlock()
	e.notify()
}

func (e *Engine) IsToolEnabled(name string) bool {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return !e.DisabledTools[name]
}

// Multi-tab Native GPU Terminal management (Ghostty libghostty-vt + automatic PTY fallback)
func (e *Engine) EnsurePTYTab(threadID string) *PTYTab {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, t := range e.Threads {
		if t.ID == threadID {
			if len(t.PTYTabs) == 0 {
				dir := t.Workspace
				if t.Host != "" && t.Host != "local" {
					dir = e.Config.Workspace
				}
				tab := newPTYTab("pty-1", "Terminal 1", dir, e.Config.DarkTheme, e.Config.UI.CodeFont, e.notify)
				t.PTYTabs = append(t.PTYTabs, tab)
				t.ActivePTY = 0
			}
			if t.ActivePTY >= 0 && t.ActivePTY < len(t.PTYTabs) {
				return t.PTYTabs[t.ActivePTY]
			}
			return nil
		}
	}
	return nil
}

func (e *Engine) EnsurePTY(threadID string) *terminal.Session {
	if tab := e.EnsurePTYTab(threadID); tab != nil {
		return tab.Session
	}
	return nil
}

func (e *Engine) NewPTYTab(threadID string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, t := range e.Threads {
		if t.ID == threadID {
			dir := t.Workspace
			if t.Host != "" && t.Host != "local" {
				dir = e.Config.Workspace
			}
			num := len(t.PTYTabs) + 1
			tab := newPTYTab(
				fmt.Sprintf("pty-%d-%d", num, time.Now().Unix()%1000),
				fmt.Sprintf("Terminal %d", num),
				dir,
				e.Config.DarkTheme,
				e.Config.UI.CodeFont,
				e.notify,
			)
			t.PTYTabs = append(t.PTYTabs, tab)
			t.ActivePTY = len(t.PTYTabs) - 1
			return
		}
	}
}

func (e *Engine) SelectPTYTab(threadID string, idx int) {
	e.mu.Lock()
	for _, t := range e.Threads {
		if t.ID == threadID && idx >= 0 && idx < len(t.PTYTabs) {
			t.ActivePTY = idx
			break
		}
	}
	e.mu.Unlock()
	e.notify()
}

func (e *Engine) ClosePTYTab(threadID string, idx int) {
	e.mu.Lock()
	for _, t := range e.Threads {
		if t.ID == threadID && idx >= 0 && idx < len(t.PTYTabs) {
			t.PTYTabs[idx].Close()
			t.PTYTabs = append(t.PTYTabs[:idx], t.PTYTabs[idx+1:]...)
			if t.ActivePTY >= len(t.PTYTabs) {
				t.ActivePTY = len(t.PTYTabs) - 1
			}
			if t.ActivePTY < 0 {
				t.ActivePTY = 0
			}
			break
		}
	}
	e.mu.Unlock()
	e.notify()
}

func (e *Engine) WritePTY(threadID, line string) {
	if tab := e.EnsurePTYTab(threadID); tab != nil {
		tab.SendCommand(line)
	}
}

func (e *Engine) InterruptPTY(threadID string) {
	if tab := e.EnsurePTYTab(threadID); tab != nil {
		tab.Interrupt()
	}
}

func (e *Engine) ClearPTY(threadID string) {
	if tab := e.EnsurePTYTab(threadID); tab != nil {
		tab.Clear()
	}
}

func (e *Engine) CloseAll() {
	e.CancelOpenKodoBrowserLogin()
	e.mu.Lock()
	for _, t := range e.Threads {
		for _, tab := range t.PTYTabs {
			tab.Close()
		}
	}
	e.mu.Unlock()
	if e.MCP != nil {
		e.MCP.Close()
	}
}

func (e *Engine) RenameThread(threadID, newTitle string) {
	newTitle = strings.TrimSpace(newTitle)
	if newTitle == "" {
		return
	}
	e.mu.Lock()
	for _, t := range e.Threads {
		if t.ID == threadID {
			t.Title = newTitle
			t.UpdatedAt = time.Now()
			break
		}
	}
	e.persistLocked()
	e.mu.Unlock()
	e.notify()
}

func (e *Engine) ClearThread(threadID string) {
	e.mu.Lock()
	for _, t := range e.Threads {
		if t.ID == threadID {
			if t.cancel != nil {
				t.cancel()
				t.cancel = nil
			}
			t.Turns = nil
			t.Queue = nil
			t.steerQueue = nil
			sysPrompt := systemPromptForLanguage(e.Config.UI.Language)
			t.Messages = []gateway.Message{{Role: "system", Content: sysPrompt}}
			t.CacheKey = computeCacheKey(t.ID, sysPrompt)
			t.PendingApproval = nil
			t.PendingQuestion = nil
			t.Status = StatusIdle
			t.TotalPromptTok = 0
			t.TotalCachedTok = 0
			t.TotalOutputTok = 0
			t.TotalDedupSaved = 0
			t.ConsecutiveFails = 0
			t.readCache = tools.NewReadCache()
			t.LastNotice = "Conversation cleared"
			break
		}
	}
	e.persistLocked()
	e.mu.Unlock()
	e.notify()
}

func (e *Engine) RefreshThreadDiff(threadID string) {
	e.mu.RLock()
	ws := ""
	for _, t := range e.Threads {
		if t.ID == threadID {
			ws = t.Workspace
			break
		}
	}
	e.mu.RUnlock()
	if ws == "" {
		return
	}
	files, adds, dels := worktree.DiffSummary(ws)
	branch := worktree.CurrentBranch(ws)
	e.mu.Lock()
	for _, t := range e.Threads {
		if t.ID == threadID && t.Workspace == ws {
			t.ChangedFiles, t.AddLines, t.DelLines = files, adds, dels
			t.Branch = branch
			break
		}
	}
	e.mu.Unlock()
	e.notify()
}

func (e *Engine) CreateManualCheckpoint(threadID string) {
	e.mu.Lock()
	var target *Thread
	for _, t := range e.Threads {
		if t.ID == threadID {
			target = t
			break
		}
	}
	e.mu.Unlock()
	if target == nil {
		return
	}
	cp, err := worktree.CreatePreTurnSnapshot(target.Workspace, target.ID, "Manual snapshot", len(target.Turns), len(target.Messages))
	e.mu.Lock()
	if err != nil {
		target.LastNotice = "Checkpoint failed: " + err.Error()
	} else {
		target.Checkpoints = append([]worktree.Checkpoint{cp}, target.Checkpoints...)
		target.LastNotice = "Saved snapshot " + cp.ID
		e.persistLocked()
	}
	e.mu.Unlock()
	e.notify()
}

func (e *Engine) RecentWorkspaces() []string {
	e.mu.RLock()
	defer e.mu.RUnlock()
	seen := map[string]bool{}
	var out []string
	add := func(p string) {
		if p != "" && !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	add(e.Config.Workspace)
	for _, w := range e.Config.RecentWorkspaces {
		add(w)
	}
	for _, t := range e.Threads {
		if !t.IsolatedWorktree && t.Host == "local" {
			add(t.Workspace)
		}
	}
	return out
}

func (e *Engine) ActiveThread() *Thread {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.activeThreadLocked()
}

func (e *Engine) TestConnection(apiKey, baseURL string, done func(gateway.QuotaSnapshot)) {
	go func() {
		client := gateway.NewClient(baseURL, e.Config.UsageURL, apiKey)
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		defer cancel()
		snap := client.FetchQuota(ctx)
		if done != nil {
			done(snap)
		}
		e.notify()
	}()
}

func (e *Engine) DeleteThread(threadID string) bool {
	e.mu.Lock()
	if len(e.Threads) <= 1 {
		e.mu.Unlock()
		return false
	}
	idx := -1
	var target *Thread
	for i, t := range e.Threads {
		if t.ID == threadID {
			idx = i
			target = t
			break
		}
	}
	if idx < 0 {
		e.mu.Unlock()
		return false
	}
	if target.cancel != nil {
		target.cancel()
	}
	for _, tab := range target.PTYTabs {
		tab.Close()
	}
	repoDir := e.Config.Workspace
	wtPath := target.Workspace
	branch := target.Branch
	isolated := target.IsolatedWorktree

	e.Threads = append(e.Threads[:idx], e.Threads[idx+1:]...)
	if e.ActiveID == threadID {
		e.ActiveID = e.Threads[0].ID
	}
	e.persistLocked()
	e.mu.Unlock()

	if isolated {
		go func() {
			_ = worktree.RemoveWorktree(repoDir, wtPath, branch)
		}()
	}
	e.notify()
	return true
}

func (e *Engine) MergeWorktree(threadID string) {
	go func() {
		e.mu.RLock()
		var target *Thread
		for _, t := range e.Threads {
			if t.ID == threadID {
				target = t
				break
			}
		}
		repoDir := e.Config.Workspace
		e.mu.RUnlock()
		if target == nil || !target.IsolatedWorktree {
			return
		}
		err := worktree.SquashMergeToMain(repoDir, target.Workspace, target.Branch, "kodo: "+target.Title)
		e.mu.Lock()
		if err != nil {
			target.LastNotice = "Merge failed: " + err.Error()
		} else {
			target.LastNotice = "Squash-merged " + target.Branch + " into main"
			target.Status = StatusDone
		}
		e.persistLocked()
		e.mu.Unlock()
		e.notify()
	}()
}

func (e *Engine) SelectThread(id string) {
	e.mu.Lock()
	e.ActiveID = id
	for _, t := range e.Threads {
		if t.ID == id {
			if t.Status == StatusUnread {
				t.Status = StatusDone
			}
			e.Skills = discoverEnabledSkills(e.Config, t.Workspace)
			break
		}
	}
	e.persistLocked()
	e.mu.Unlock()
	e.notify()
}

func (e *Engine) CancelThread(threadID string) {
	e.mu.Lock()
	for _, t := range e.Threads {
		if t.ID == threadID && t.cancel != nil {
			t.cancel()
			t.cancel = nil
			t.Status = StatusIdle
			t.PendingApproval = nil
			t.PendingQuestion = nil
			t.LivePhase = ""
			t.LastNotice = "Stopped by user"
		}
	}
	e.mu.Unlock()
	e.notify()
}

func (e *Engine) RollbackCheckpoint(threadID, checkpointID string) {
	e.mu.Lock()
	var target *Thread
	var cp worktree.Checkpoint
	found := false
	for _, t := range e.Threads {
		if t.ID == threadID {
			target = t
			for _, c := range t.Checkpoints {
				if c.ID == checkpointID {
					cp = c
					found = true
					break
				}
			}
			break
		}
	}
	e.mu.Unlock()
	if !found || target == nil {
		return
	}

	err := worktree.RollbackCheckpoint(target.Workspace, cp)
	files, adds, dels := worktree.DiffSummary(target.Workspace)

	e.mu.Lock()
	target.ChangedFiles = files
	target.AddLines = adds
	target.DelLines = dels
	if err != nil {
		target.LastNotice = "Rollback failed: " + err.Error()
	} else {
		target.LastNotice = "Rolled back files to " + cp.ID
		target.readCache = tools.NewReadCache()
	}
	e.persistLocked()
	e.mu.Unlock()
	e.notify()
}

// RollbackToTurn restores workspace files to the exact state right BEFORE turnIdx started,
// and when includeMessages is true, also rewinds t.Turns and t.Messages to before turnIdx.
func (e *Engine) RollbackToTurn(threadID string, turnIdx int, includeMessages bool) error {
	e.mu.Lock()
	var t *Thread
	for _, cand := range e.Threads {
		if cand.ID == threadID {
			t = cand
			break
		}
	}
	if t == nil || turnIdx < 0 || turnIdx >= len(t.Turns) {
		e.mu.Unlock()
		return fmt.Errorf("invalid turn index")
	}
	if t.cancel != nil {
		t.cancel()
		t.cancel = nil
	}
	t.Status = StatusIdle
	t.PendingApproval = nil
	t.PendingQuestion = nil
	t.LivePhase = ""

	turn := t.Turns[turnIdx]
	snap := turn.Snapshot
	if snap.TreeHash == "" && snap.BackupDir == "" && snap.RefHash == "" && len(t.Checkpoints) > 0 {
		// Fallback to session baseline checkpoint if an older persisted turn lacked a pre-turn snapshot
		snap = t.Checkpoints[len(t.Checkpoints)-1]
	}
	ws := t.Workspace
	e.mu.Unlock()

	var rbErr error
	if snap.TreeHash != "" || snap.BackupDir != "" || snap.RefHash != "" {
		rbErr = worktree.RollbackCheckpoint(ws, snap)
	}
	files, adds, dels := worktree.DiffSummary(ws)

	e.mu.Lock()
	t.ChangedFiles = files
	t.AddLines = adds
	t.DelLines = dels
	t.readCache = tools.NewReadCache()
	if rbErr != nil {
		t.LastNotice = "Rollback failed: " + rbErr.Error()
		e.mu.Unlock()
		e.notify()
		return rbErr
	}

	if includeMessages {
		preCount := turn.PreMessageCount
		if preCount < 1 {
			preCount = 1 // Keep frozen system prompt
		}
		if preCount > len(t.Messages) {
			preCount = len(t.Messages)
		}
		t.Messages = append([]gateway.Message(nil), t.Messages[:preCount]...)
		t.Turns = append([]*Turn(nil), t.Turns[:turnIdx]...)
		t.LastNotice = fmt.Sprintf("Rolled back files & messages to before Turn %d", turnIdx+1)
	} else {
		t.LastNotice = fmt.Sprintf("Rolled back workspace files to before Turn %d", turnIdx+1)
	}
	t.UpdatedAt = time.Now()
	e.persistLocked()
	e.mu.Unlock()
	e.notify()
	return nil
}

// EditAndResendTurn rewinds conversation (and optionally workspace files) to turnIdx and re-runs with newPrompt.
func (e *Engine) EditAndResendTurn(threadID string, turnIdx int, newPrompt string, rollbackFiles bool) {
	newPrompt = strings.TrimSpace(newPrompt)
	if newPrompt == "" {
		return
	}
	e.mu.Lock()
	var t *Thread
	for _, cand := range e.Threads {
		if cand.ID == threadID {
			t = cand
			break
		}
	}
	if t == nil || turnIdx < 0 || turnIdx >= len(t.Turns) {
		e.mu.Unlock()
		return
	}
	prevFiles := append([]string(nil), t.Turns[turnIdx].AttachedFiles...)
	prevAtts := append([]Attachment(nil), t.Turns[turnIdx].Attachments...)
	snap := t.Turns[turnIdx].Snapshot
	preMsg := t.Turns[turnIdx].PreMessageCount
	if preMsg < 1 {
		preMsg = 1
	}
	if t.cancel != nil {
		t.cancel()
		t.cancel = nil
	}
	ws := t.Workspace
	e.mu.Unlock()

	if rollbackFiles && (snap.TreeHash != "" || snap.BackupDir != "" || snap.RefHash != "") {
		_ = worktree.RollbackCheckpoint(ws, snap)
	}

	e.mu.Lock()
	if preMsg <= len(t.Messages) {
		t.Messages = append([]gateway.Message(nil), t.Messages[:preMsg]...)
	}
	if turnIdx <= len(t.Turns) {
		t.Turns = append([]*Turn(nil), t.Turns[:turnIdx]...)
	}
	t.readCache = tools.NewReadCache()
	e.persistLocked()
	e.mu.Unlock()

	e.SubmitPromptFull(threadID, newPrompt, prevFiles, prevAtts)
}

// RegenerateTurn archives the current assistant response on turnIdx into Versions and generates a fresh response (< 1/2 >).
func (e *Engine) RegenerateTurn(threadID string, turnIdx int) {
	e.mu.Lock()
	var t *Thread
	for _, cand := range e.Threads {
		if cand.ID == threadID {
			t = cand
			break
		}
	}
	if t == nil || turnIdx < 0 || turnIdx >= len(t.Turns) || t.Status == StatusWorking {
		e.mu.Unlock()
		return
	}
	turn := t.Turns[turnIdx]
	// Archive existing version if Versions is empty
	if len(turn.Versions) == 0 {
		turn.Versions = append(turn.Versions, TurnVersion{
			Model:         turn.Model,
			TierLabel:     turn.TierLabel,
			AssistantText: turn.AssistantText,
			ReasoningText: turn.ReasoningText,
			Traces:        append([]TraceItem(nil), turn.Traces...),
			Segments:      cloneTurnSegments(turn.Segments),
			TTFT:          turn.TTFT,
			Latency:       turn.Latency,
			LiveTPS:       turn.LiveTPS,
			PromptTokens:  turn.PromptTokens,
			CachedTokens:  turn.CachedTokens,
			OutputTokens:  turn.OutputTokens,
		})
	} else if turn.ActiveVersion >= 0 && turn.ActiveVersion < len(turn.Versions) {
		turn.Versions[turn.ActiveVersion] = TurnVersion{
			Model:         turn.Model,
			TierLabel:     turn.TierLabel,
			AssistantText: turn.AssistantText,
			ReasoningText: turn.ReasoningText,
			Traces:        append([]TraceItem(nil), turn.Traces...),
			Segments:      cloneTurnSegments(turn.Segments),
			TTFT:          turn.TTFT,
			Latency:       turn.Latency,
			LiveTPS:       turn.LiveTPS,
			PromptTokens:  turn.PromptTokens,
			CachedTokens:  turn.CachedTokens,
			OutputTokens:  turn.OutputTokens,
		}
	}

	// Rewind messages right after this turn's user message (PreMessageCount + 1) and drop later turns
	keepMsgs := turn.PreMessageCount + 1
	if keepMsgs < 2 || keepMsgs > len(t.Messages) {
		// Fallback: locate the user message matching turn.UserPrompt
		keepMsgs = len(t.Messages)
		for idx := len(t.Messages) - 1; idx >= 1; idx-- {
			if t.Messages[idx].Role == "user" {
				keepMsgs = idx + 1
				break
			}
		}
	}
	t.Messages = append([]gateway.Message(nil), t.Messages[:keepMsgs]...)
	t.Turns = append([]*Turn(nil), t.Turns[:turnIdx+1]...)

	// Reset active fields for the new generation and create slot N+1
	turn.AssistantText = ""
	turn.ReasoningText = ""
	turn.Traces = nil
	turn.Segments = nil
	turn.Error = ""
	turn.TTFT = 0
	turn.Latency = 0
	turn.LiveTPS = 0
	turn.PromptTokens = 0
	turn.CachedTokens = 0
	turn.OutputTokens = 0
	turn.Versions = append(turn.Versions, TurnVersion{})
	turn.ActiveVersion = len(turn.Versions) - 1

	ctx, cancel := context.WithCancel(context.Background())
	t.cancel = cancel
	t.Status = StatusWorking
	t.LiveStep = 1
	t.LiveMaxSteps = 10
	t.LivePhase = "Regenerating response…"

	intent := router.ClassifyIntent(turn.UserPrompt)
	opts, decision, _ := e.resolveChatOptionsLocked(t, turn.UserPrompt, intent)
	turn.ProviderID = opts.ProviderID
	turn.ProviderName = opts.ProviderName
	turn.Model = opts.Model
	turn.TierLabel = decision.TierLabel
	gw := e.Gateway
	e.persistLocked()
	e.mu.Unlock()
	e.notify()

	go e.runLoop(ctx, t, turn, intent, opts, decision, gw)
}

func (e *Engine) SwitchTurnVersion(threadID string, turnIdx int, delta int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, t := range e.Threads {
		if t.ID == threadID && turnIdx >= 0 && turnIdx < len(t.Turns) {
			turn := t.Turns[turnIdx]
			if len(turn.Versions) <= 1 {
				return
			}
			// Sync current fields into active slot first
			if turn.ActiveVersion >= 0 && turn.ActiveVersion < len(turn.Versions) {
				turn.Versions[turn.ActiveVersion] = TurnVersion{
					Model:         turn.Model,
					TierLabel:     turn.TierLabel,
					AssistantText: turn.AssistantText,
					ReasoningText: turn.ReasoningText,
					Traces:        append([]TraceItem(nil), turn.Traces...),
					Segments:      cloneTurnSegments(turn.Segments),
					TTFT:          turn.TTFT,
					Latency:       turn.Latency,
					LiveTPS:       turn.LiveTPS,
					PromptTokens:  turn.PromptTokens,
					CachedTokens:  turn.CachedTokens,
					OutputTokens:  turn.OutputTokens,
				}
			}
			next := turn.ActiveVersion + delta
			if next < 0 {
				next = 0
			}
			if next >= len(turn.Versions) {
				next = len(turn.Versions) - 1
			}
			turn.ActiveVersion = next
			v := turn.Versions[next]
			turn.Model = v.Model
			turn.TierLabel = v.TierLabel
			turn.AssistantText = v.AssistantText
			turn.ReasoningText = v.ReasoningText
			turn.Traces = append([]TraceItem(nil), v.Traces...)
			turn.Segments = cloneTurnSegments(v.Segments)
			turn.TTFT = v.TTFT
			turn.Latency = v.Latency
			turn.LiveTPS = v.LiveTPS
			turn.PromptTokens = v.PromptTokens
			turn.CachedTokens = v.CachedTokens
			turn.OutputTokens = v.OutputTokens
			e.persistLocked()
			go e.notify()
			return
		}
	}
}

func (e *Engine) DeleteTurn(threadID string, turnIdx int) {
	e.mu.Lock()
	for _, t := range e.Threads {
		if t.ID == threadID && turnIdx >= 0 && turnIdx < len(t.Turns) {
			startMsg := t.Turns[turnIdx].PreMessageCount
			endMsg := len(t.Messages)
			if turnIdx+1 < len(t.Turns) && t.Turns[turnIdx+1].PreMessageCount > startMsg {
				endMsg = t.Turns[turnIdx+1].PreMessageCount
			}
			if startMsg >= 1 && startMsg <= endMsg && endMsg <= len(t.Messages) {
				delta := endMsg - startMsg
				t.Messages = append(t.Messages[:startMsg], t.Messages[endMsg:]...)
				for j := turnIdx + 1; j < len(t.Turns); j++ {
					t.Turns[j].PreMessageCount -= delta
				}
			}
			t.Turns = append(t.Turns[:turnIdx], t.Turns[turnIdx+1:]...)
			e.persistLocked()
			break
		}
	}
	e.mu.Unlock()
	e.notify()
}

func safeCompactionTailStart(msgs []gateway.Message, keepTail int) int {
	if len(msgs) <= keepTail+2 {
		return 1
	}
	tailStart := len(msgs) - keepTail
	for tailStart > 1 && msgs[tailStart].Role == "tool" {
		tailStart--
	}
	return tailStart
}

// CompactThread runs prefix-preserving sliding-tail compaction using Economy/fast model.
func (e *Engine) CompactThread(threadID string) {
	go func() {
		e.mu.Lock()
		var t *Thread
		for _, cand := range e.Threads {
			if cand.ID == threadID {
				t = cand
				break
			}
		}
		if t == nil || t.Status == StatusWorking || t.Status == StatusApproval {
			e.mu.Unlock()
			return
		}
		tailStart := safeCompactionTailStart(t.Messages, 4)
		if tailStart <= 1 {
			t.LastNotice = "Context already compact"
			e.mu.Unlock()
			e.notify()
			return
		}
		origLen := len(t.Messages)
		middle := append([]gateway.Message(nil), t.Messages[1:tailStart]...)
		opts := e.quickModelOptionsLocked(t)
		gw := e.Gateway
		e.mu.Unlock()

		var transcript strings.Builder
		for _, m := range middle {
			if m.Content != "" {
				chunk := m.Content
				if trimmed := truncateRunes(chunk, 600); len(trimmed) < len(chunk) {
					chunk = trimmed + "…"
				}
				fmt.Fprintf(&transcript, "[%s]: %s\n", m.Role, chunk)
			}
		}

		ctx, cancel := context.WithTimeout(context.Background(), 22*time.Second)
		defer cancel()
		summary, err := gw.CompleteQuick(
			ctx,
			opts,
			"Summarize the engineering actions, file edits, and decisions below into a dense <=200 word state brief. Keep exact file paths and test results.",
			transcript.String(),
		)

		e.mu.Lock()
		if err != nil {
			t.LastNotice = "Compact skipped: " + err.Error()
		} else if len(t.Messages) == origLen && t.Status != StatusWorking && t.Status != StatusApproval && tailStart > 1 && tailStart < len(t.Messages) {
			tail := append([]gateway.Message(nil), t.Messages[tailStart:]...)
			compacted := make([]gateway.Message, 0, len(tail)+2)
			compacted = append(compacted, t.Messages[0]) // Frozen system prompt preserved!
			compacted = append(compacted, gateway.Message{
				Role:    "assistant",
				Content: "[Compacted Prior Context]\n" + summary,
			})
			compacted = append(compacted, tail...)
			t.Messages = compacted
			t.CompactCount++
			t.readCache.Clear()
			for _, tr := range t.Turns {
				if tr.PreMessageCount >= tailStart {
					tr.PreMessageCount = tr.PreMessageCount - tailStart + 2
				} else if tr.PreMessageCount > 1 {
					tr.PreMessageCount = 1
				}
			}
			if len(t.Turns) > 0 {
				t.Turns[len(t.Turns)-1].CompactedSummary = summary
			}
			t.LastNotice = fmt.Sprintf("Context compacted via %s (prefix preserved)", opts.Model)
			e.persistLocked()
		}
		e.mu.Unlock()
		e.notify()
	}()
}

// OptimizeUserPrompt rewrites a rough user draft into a clear, engineering-grade prompt (`✨` button in Composer).
func (e *Engine) OptimizeUserPrompt(rawPrompt string, done func(string, error)) {
	rawPrompt = strings.TrimSpace(rawPrompt)
	if rawPrompt == "" {
		return
	}
	go func() {
		e.mu.RLock()
		t := e.activeThreadLocked()
		opts := e.quickModelOptionsLocked(t)
		gw := e.Gateway
		e.mu.RUnlock()

		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		out, err := gw.CompleteQuick(
			ctx,
			opts,
			"Rewrite the user's software engineering prompt to be concise, unambiguous, and directly actionable for an autonomous coding agent. Preserve the user's language (English, Chinese, Bahasa Indonesia, etc.) and exact file/symbol names. Output ONLY the improved prompt text with no quotes or preamble.",
			rawPrompt,
		)
		if done != nil {
			done(out, err)
		}
		e.notify()
	}()
}

// GenerateCommitMessage inspects current git diff in the thread's workspace and generates a Conventional Commit message.
func (e *Engine) GenerateCommitMessage(threadID string, done func(string, error)) {
	go func() {
		e.mu.RLock()
		var t *Thread
		for _, cand := range e.Threads {
			if cand.ID == threadID {
				t = cand
				break
			}
		}
		if t == nil {
			t = e.activeThreadLocked()
		}
		opts := e.quickModelOptionsLocked(t)
		gw := e.Gateway
		ws := e.Config.Workspace
		if t != nil && t.Workspace != "" {
			ws = t.Workspace
		}
		e.mu.RUnlock()

		diff := worktree.UnifiedDiff(ws, 6000)
		if strings.TrimSpace(diff) == "" {
			if done != nil {
				done("", fmt.Errorf("no git changes to summarize"))
			}
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		out, err := gw.CompleteQuick(
			ctx,
			opts,
			"Write a clean, single-line Conventional Commit message (e.g. feat(ui): ..., fix(git): ...) for the diff below. Output ONLY the commit message line, <=72 chars, no backticks.",
			diff,
		)
		if done != nil {
			done(strings.Trim(out, "`\"' \n"), err)
		}
		e.notify()
	}()
}

func (e *Engine) RegenerateThreadTitle(threadID string) {
	go func() {
		e.mu.RLock()
		var t *Thread
		for _, cand := range e.Threads {
			if cand.ID == threadID {
				t = cand
				break
			}
		}
		if t == nil || len(t.Turns) == 0 {
			e.mu.RUnlock()
			return
		}
		firstPrompt := t.Turns[0].UserPrompt
		opts := e.quickModelOptionsLocked(t)
		gw := e.Gateway
		e.mu.RUnlock()

		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		title, err := gw.CompleteQuick(
			ctx,
			opts,
			"Generate a concise 3-to-6 word session title (in the user's language) for this request. Output ONLY the title with no quotes or punctuation.",
			firstPrompt,
		)
		if err == nil && strings.TrimSpace(title) != "" {
			e.RenameThread(threadID, strings.Trim(title, "\"'` \n"))
		}
	}()
}

func (e *Engine) quickModelOptionsLocked(t *Thread) gateway.ChatOptions {
	ref := e.Config.RouterMode
	if t != nil && t.ModelOverride != "" {
		ref = t.ModelOverride
	}
	prov, spec, _ := e.Config.ResolveModelRef(ref)
	return gateway.ChatOptions{
		ProviderID:   prov.ID,
		ProviderName: prov.Name,
		APIFormat:    prov.APIFormat,
		BaseURL:      prov.BaseURL,
		APIKey:       prov.APIKey,
		Model:        spec.ID,
	}
}

func (e *Engine) ResolveApproval(threadID string, approved bool) {
	action := "deny"
	if approved {
		action = "allow_once"
	}
	e.ResolveApprovalDetailed(threadID, action, "")
}

func (e *Engine) ResolveApprovalDetailed(threadID, action, feedback string) {
	e.mu.Lock()
	var ch chan ApprovalDecision
	for _, t := range e.Threads {
		if t.ID == threadID && t.PendingApproval != nil {
			ch = t.PendingApproval.respCh
			if action == "allow_always" && t.PendingApproval.AllowPrefix != "" {
				e.Config.AllowCommandPrefix(t.Workspace, t.PendingApproval.AllowPrefix)
				_ = e.Config.Save()
			}
			t.PendingApproval = nil
			t.Status = StatusWorking
			break
		}
	}
	e.mu.Unlock()
	if ch != nil {
		ch <- ApprovalDecision{Action: action, Feedback: strings.TrimSpace(feedback)}
	}
	e.notify()
}

func (e *Engine) ResolveQuestion(threadID, answer string) {
	e.mu.Lock()
	var ch chan string
	for _, t := range e.Threads {
		if t.ID == threadID && t.PendingQuestion != nil {
			ch = t.PendingQuestion.respCh
			t.PendingQuestion = nil
			t.Status = StatusWorking
			break
		}
	}
	e.mu.Unlock()
	if ch != nil {
		ch <- strings.TrimSpace(answer)
	}
	e.notify()
}

func (e *Engine) SetAutonomyMode(mode string) {
	e.mu.Lock()
	e.Config.AutonomyMode = mode
	e.Config.AutoApprove = (mode == "turbo")
	_ = e.Config.Save()
	e.mu.Unlock()
	e.notify()
}

func (e *Engine) RunTerminalCommand(threadID, command string) {
	command = strings.TrimSpace(command)
	if command == "" {
		return
	}
	e.mu.Lock()
	var target *Thread
	for _, t := range e.Threads {
		if t.ID == threadID {
			target = t
			break
		}
	}
	if target == nil {
		e.mu.Unlock()
		return
	}
	ws := target.Workspace
	entryIdx := len(target.TerminalLog)
	target.TerminalLog = append(target.TerminalLog, TerminalEntry{
		Command:   command,
		Running:   true,
		Timestamp: time.Now(),
	})
	e.mu.Unlock()
	e.notify()

	go func() {
		start := time.Now()
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		cmd := tools.ShellCommand(ctx, command)
		cmd.Dir = ws
		buf := tools.NewBoundedHeadTailBuffer(8192)
		cmd.Stdout = buf
		cmd.Stderr = buf
		err := cmd.Run()
		exitCode := 0
		if err != nil {
			exitCode = 1
			if ee, ok := err.(*exec.ExitError); ok {
				exitCode = ee.ExitCode()
			}
		}
		out := buf.String()
		e.mu.Lock()
		if entryIdx < len(target.TerminalLog) {
			target.TerminalLog[entryIdx].Output = strings.TrimSpace(out)
			target.TerminalLog[entryIdx].ExitCode = exitCode
			target.TerminalLog[entryIdx].Duration = time.Since(start)
			target.TerminalLog[entryIdx].Running = false
		}
		e.mu.Unlock()
		e.notify()
	}()
}

// SubmitOrQueuePrompt queues or steers the prompt if the thread is currently working,
// instead of aborting the active generation!
func (e *Engine) SubmitOrQueuePrompt(threadID, prompt string, attachedFiles []string, attachments []Attachment) {
	if strings.TrimSpace(prompt) == "" && len(attachments) == 0 {
		return
	}
	e.mu.Lock()
	var t *Thread
	for _, cand := range e.Threads {
		if cand.ID == threadID {
			t = cand
			break
		}
	}
	if t != nil && (t.Status == StatusWorking || t.Status == StatusApproval) {
		qp := QueuedPrompt{
			ID:            fmt.Sprintf("q-%d", time.Now().UnixNano()%1000000),
			Text:          prompt,
			AttachedFiles: append([]string(nil), attachedFiles...),
			Attachments:   append([]Attachment(nil), attachments...),
			CreatedAt:     time.Now(),
		}
		if e.Config.FollowUpMode == "steer" {
			t.steerQueue = append(t.steerQueue, qp)
			t.LastNotice = "Live steer queued for next agent step"
		} else {
			t.Queue = append(t.Queue, qp)
		}
		e.persistLocked()
		e.mu.Unlock()
		e.notify()
		return
	}
	e.mu.Unlock()
	e.SubmitPromptFull(threadID, prompt, attachedFiles, attachments)
}

func (e *Engine) PromoteQueuedToSteer(threadID, queueID string) {
	e.mu.Lock()
	for _, t := range e.Threads {
		if t.ID == threadID {
			for i, q := range t.Queue {
				if q.ID == queueID {
					t.Queue = append(t.Queue[:i], t.Queue[i+1:]...)
					t.steerQueue = append(t.steerQueue, q)
					t.LastNotice = "Steering active turn with queued instruction…"
					break
				}
			}
			break
		}
	}
	e.persistLocked()
	e.mu.Unlock()
	e.notify()
}

func (e *Engine) RemoveQueuedPrompt(threadID, queueID string) (QueuedPrompt, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, t := range e.Threads {
		if t.ID == threadID {
			for i, q := range t.Queue {
				if q.ID == queueID {
					t.Queue = append(t.Queue[:i], t.Queue[i+1:]...)
					e.persistLocked()
					go e.notify()
					return q, true
				}
			}
		}
	}
	return QueuedPrompt{}, false
}

func (e *Engine) SubmitPrompt(threadID, prompt string) {
	e.SubmitPromptFull(threadID, prompt, nil, nil)
}

func (e *Engine) SubmitPromptWithFiles(threadID, prompt string, attachedFiles []string) {
	e.SubmitPromptFull(threadID, prompt, attachedFiles, nil)
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	if len(s) <= maxRunes {
		return s
	}
	count := 0
	for i := range s {
		if count == maxRunes {
			return s[:i]
		}
		count++
	}
	return s
}

func (e *Engine) SubmitPromptFull(threadID, prompt string, attachedFiles []string, attachments []Attachment) {
	if strings.TrimSpace(prompt) == "" && len(attachments) == 0 {
		return
	}
	e.mu.Lock()
	var t *Thread
	for _, cand := range e.Threads {
		if cand.ID == threadID {
			t = cand
			break
		}
	}
	if t == nil {
		e.mu.Unlock()
		return
	}
	if t.cancel != nil {
		t.cancel()
	}

	ctx, cancel := context.WithCancel(context.Background())
	t.cancel = cancel
	t.Status = StatusWorking
	t.UpdatedAt = time.Now()
	t.LastNotice = ""
	t.LiveStep = 1
	t.LiveMaxSteps = 35
	t.LivePhase = "Preparing turn…"
	t.LiveTPS = 0
	t.LiveTTFT = 0

	isFirstTurn := len(t.Turns) == 0
	if isFirstTurn && len(prompt) > 0 && (t.Title == "" || t.Title == "New Session" || t.Title == "Workspace Agent" || strings.HasPrefix(t.Title, "Session #")) {
		title := strings.ReplaceAll(strings.TrimSpace(prompt), "\n", " ")
		if trimmed := truncateRunes(title, 40); len(trimmed) < len(title) {
			title = trimmed + "…"
		}
		t.Title = title
	}

	ws := t.Workspace
	host := t.Host
	turnIdx := len(t.Turns)
	preMsgCount := len(t.Messages)
	attachedCopy := append([]string(nil), attachedFiles...)
	attsCopy := append([]Attachment(nil), attachments...)
	useDedup := e.Config.ReadCacheDedup
	var rc *tools.ReadCache
	if useDedup {
		rc = t.readCache
	}
	memAuto := e.Config.MemoryAutoRetrieve
	memMax := e.Config.MemoryMaxItems
	mem := e.Memory
	var activePTY *PTYTab
	if len(t.PTYTabs) > 0 && t.ActivePTY >= 0 && t.ActivePTY < len(t.PTYTabs) {
		activePTY = t.PTYTabs[t.ActivePTY]
	}
	var lastTermEntry *TerminalEntry
	if len(t.TerminalLog) > 0 {
		last := t.TerminalLog[len(t.TerminalLog)-1]
		lastTermEntry = &last
	}

	intent := router.ClassifyIntent(prompt)
	opts, decision, activeSpec := e.resolveChatOptionsLocked(t, prompt, intent)
	turn := &Turn{
		UserPrompt:      prompt,
		AttachedFiles:   append([]string(nil), attachedFiles...),
		Attachments:     append([]Attachment(nil), attachments...),
		ProviderID:      opts.ProviderID,
		ProviderName:    opts.ProviderName,
		Model:           opts.Model,
		TierLabel:       decision.TierLabel,
		RouteReason:     decision.Reason,
		PreMessageCount: preMsgCount,
		CreatedAt:       time.Now(),
	}
	t.ActiveModel = opts.Model
	t.ActiveTier = decision.TierLabel
	t.Turns = append(t.Turns, turn)
	gw := e.Gateway
	e.persistLocked()
	e.mu.Unlock()
	e.notify()

	go func() {
		if ctx.Err() != nil {
			return
		}

		// Capture atomic PRE-TURN snapshot and attached workspace context off the UI thread.
		var preSnap worktree.Checkpoint
		if host == "" || host == "local" {
			if cp, err := worktree.CreatePreTurnSnapshot(ws, threadID, fmt.Sprintf("Pre-Turn %d", turnIdx+1), turnIdx, preMsgCount); err == nil {
				preSnap = cp
			}
		}
		if ctx.Err() != nil {
			return
		}

		var precomputedGitDiff string
		for _, rel := range attachedCopy {
			if rel == "@git-diff" {
				if host == "" || host == "local" {
					precomputedGitDiff = worktree.UnifiedDiff(ws, 12000)
				}
				break
			}
		}

		fullPrompt := prompt
		if isFirstTurn && mem != nil && memAuto {
			if brief := mem.RelevantBrief(ws, memMax); brief != "" {
				fullPrompt = brief + "\n\n" + fullPrompt
			}
		}
		if proto := router.ProtocolBrief(intent); proto != "" {
			fullPrompt = fullPrompt + "\n\n" + proto
		}
		if len(attachedCopy) > 0 {
			var ctxBuf strings.Builder
			ctxBuf.WriteString(fullPrompt)
			ctxBuf.WriteString("\n\n[Attached Workspace Context]\n")
			for _, rel := range attachedCopy {
				switch {
				case rel == "@git-diff":
					diffOut := strings.TrimSpace(precomputedGitDiff)
					if diffOut == "" {
						diffOut = "(working tree clean — no uncommitted git changes)"
					}
					fmt.Fprintf(&ctxBuf, "\n--- @git-diff ---\n%s\n", diffOut)
				case rel == "@terminal":
					termOut := ""
					if activePTY != nil {
						termOut = strings.TrimSpace(activePTY.TailText(3000))
					}
					if termOut == "" && lastTermEntry != nil {
						termOut = fmt.Sprintf("$ %s\n%s", lastTermEntry.Command, lastTermEntry.Output)
					}
					if termOut == "" {
						termOut = "(no recent terminal output)"
					}
					fmt.Fprintf(&ctxBuf, "\n--- @terminal ---\n%s\n", termOut)
				case strings.HasSuffix(rel, "/"):
					dirRel := strings.TrimSuffix(rel, "/")
					if res, err := tools.Execute(ctx, ws, nil, "list_files", fmt.Sprintf(`{"path":%q}`, dirRel)); err == nil {
						fmt.Fprintf(&ctxBuf, "\n--- %s ---\n%s\n", rel, res.Output)
					}
				default:
					if res, err := tools.Execute(ctx, ws, rc, "read_file", fmt.Sprintf(`{"path":%q,"start_line":1,"end_line":220}`, rel)); err == nil {
						fmt.Fprintf(&ctxBuf, "\n--- %s ---\n%s\n", rel, res.Output)
					}
				}
			}
			fullPrompt = ctxBuf.String()
		}

		var parts []gateway.ContentPart
		hasImages := false
		for _, att := range attsCopy {
			if att.IsImage {
				if data, err := os.ReadFile(att.Path); err == nil {
					mType := att.Mime
					if mType == "" {
						mType = mime.TypeByExtension(filepath.Ext(att.Path))
					}
					if mType == "" {
						mType = "image/png"
					}
					dataURI := fmt.Sprintf("data:%s;base64,%s", mType, base64.StdEncoding.EncodeToString(data))
					if !hasImages {
						parts = append(parts, gateway.ContentPart{Type: "text", Text: fullPrompt})
						hasImages = true
					}
					parts = append(parts, gateway.ContentPart{
						Type:     "image_url",
						ImageURL: &gateway.ImageURL{URL: dataURI},
					})
				}
			} else {
				if data, err := os.ReadFile(att.Path); err == nil {
					txt := string(data)
					if trimmed := truncateRunes(txt, 6000); len(trimmed) < len(txt) {
						txt = trimmed + "\n… [truncated]"
					}
					fullPrompt += fmt.Sprintf("\n\n[Attached File: %s]\n%s\n", att.Name, txt)
				}
			}
		}
		if hasImages && len(parts) > 0 {
			parts[0].Text = fullPrompt
		}

		e.mu.Lock()
		if ctx.Err() != nil {
			e.mu.Unlock()
			return
		}
		curMsgCount := len(t.Messages)
		preSnap.TurnIndex = turnIdx
		preSnap.MessageCount = curMsgCount
		turn.Snapshot = preSnap
		turn.PreMessageCount = curMsgCount
		if preSnap.ID != "" {
			t.Checkpoints = append([]worktree.Checkpoint{preSnap}, t.Checkpoints...)
		}
		if hasImages {
			t.Messages = append(t.Messages, gateway.Message{Role: "user", Content: fullPrompt, Parts: parts})
		} else {
			t.Messages = append(t.Messages, gateway.Message{Role: "user", Content: fullPrompt})
		}
		t.LivePhase = "Routing request…"
		e.persistLocked()
		e.mu.Unlock()
		e.notify()

		if activeSpec.IsMedia() {
			e.runMediaTurn(ctx, t, turn, activeSpec, opts, gw)
			return
		}
		e.runLoop(ctx, t, turn, intent, opts, decision, gw)
	}()
}

// RetryTurn clears an error on a failed turn and retries streaming in-place with the current model/provider
// (without creating a duplicate user message bubble).
func (e *Engine) RetryTurn(threadID string, turnIdx int) {
	e.mu.Lock()
	var t *Thread
	for _, cand := range e.Threads {
		if cand.ID == threadID {
			t = cand
			break
		}
	}
	if t == nil || turnIdx < 0 || turnIdx >= len(t.Turns) || t.Status == StatusWorking {
		e.mu.Unlock()
		return
	}
	turn := t.Turns[turnIdx]
	turn.Error = ""
	if turn.AssistantText != "" && len(t.Messages) > turn.PreMessageCount+1 {
		t.Messages = append([]gateway.Message(nil), t.Messages[:turn.PreMessageCount+1]...)
		turn.AssistantText = ""
		turn.ReasoningText = ""
		turn.Traces = nil
		turn.Segments = nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.cancel = cancel
	t.Status = StatusWorking
	t.LiveStep = 1
	t.LiveMaxSteps = 35
	t.LivePhase = "Retrying request…"
	t.LiveTPS = 0

	intent := router.ClassifyIntent(turn.UserPrompt)
	opts, decision, _ := e.resolveChatOptionsLocked(t, turn.UserPrompt, intent)
	turn.ProviderID = opts.ProviderID
	turn.ProviderName = opts.ProviderName
	turn.Model = opts.Model
	turn.TierLabel = decision.TierLabel
	t.ActiveModel = opts.Model
	t.ActiveTier = decision.TierLabel
	gw := e.Gateway
	e.persistLocked()
	e.mu.Unlock()
	e.notify()

	go e.runLoop(ctx, t, turn, intent, opts, decision, gw)
}

func (e *Engine) resolveChatOptionsLocked(t *Thread, prompt, intent string) (gateway.ChatOptions, router.Decision, config.ModelSpec) {
	ref := e.Config.RouterMode
	if t != nil && t.ModelOverride != "" {
		ref = t.ModelOverride
	}
	// Optional Architect/Executor dual-model pairing: if ArchitectMode is enabled and this turn is an architectural/planning prompt, use ArchitectModelRef!
	if e.Config.ArchitectMode && e.Config.ArchitectModelRef != "" && (intent == "debug" || intent == "optimize" || len(prompt) > 260) {
		if t == nil || len(t.Turns) == 0 {
			ref = e.Config.ArchitectModelRef
		}
	}
	prov, spec, _ := e.Config.ResolveModelRef(ref)

	// Send the exact selected API model ID verbatim — never rewrite behind the user's back!
	cacheKey := ""
	if t != nil {
		cacheKey = t.CacheKey
	}
	tierLbl := spec.Name
	if tierLbl == "" {
		tierLbl = spec.ID
	}
	effort := e.Config.ReasoningEffort
	if len(spec.ReasoningEfforts) > 0 {
		valid := false
		for _, allowed := range spec.ReasoningEfforts {
			if strings.EqualFold(allowed, effort) {
				effort = allowed
				valid = true
				break
			}
		}
		if !valid {
			if effort == "off" {
				for _, allowed := range spec.ReasoningEfforts {
					if allowed == "none" {
						effort = "none"
						valid = true
						break
					}
				}
			}
			if !valid {
				effort = spec.ReasoningEfforts[len(spec.ReasoningEfforts)-1]
			}
		}
	}
	dec := router.Decision{
		Model:     spec.ID,
		TierLabel: tierLbl,
		Reason:    prov.Name + " · " + tierLbl,
	}
	return gateway.ChatOptions{
		ProviderID:        prov.ID,
		ProviderName:      prov.Name,
		APIFormat:         prov.APIFormat,
		BaseURL:           prov.BaseURL,
		APIKey:            prov.APIKey,
		Model:             spec.ID,
		CacheKey:          cacheKey,
		ReasoningEffort:   effort,
		SupportsReasoning: spec.SupportsReasoning,
	}, dec, spec
}

func (tr *Turn) Clone() *Turn {
	if tr == nil {
		return nil
	}
	cp := *tr
	cp.AttachedFiles = append([]string(nil), tr.AttachedFiles...)
	cp.Attachments = append([]Attachment(nil), tr.Attachments...)
	cp.Traces = append([]TraceItem(nil), tr.Traces...)
	cp.Segments = cloneTurnSegments(tr.Segments)
	cp.ChangedFiles = append([]worktree.DiffStat(nil), tr.ChangedFiles...)
	cp.Versions = append([]TurnVersion(nil), tr.Versions...)
	return &cp
}

func cloneTurnSegments(in []TurnSegment) []TurnSegment {
	if len(in) == 0 {
		return nil
	}
	out := make([]TurnSegment, len(in))
	for i, s := range in {
		out[i] = TurnSegment{
			Kind:   s.Kind,
			Text:   s.Text,
			Traces: append([]TraceItem(nil), s.Traces...),
		}
	}
	return out
}

func appendTurnTraceSegment(turn *Turn, tr TraceItem) {
	if n := len(turn.Segments); n > 0 && turn.Segments[n-1].Kind == "tools" {
		turn.Segments[n-1].Traces = append(turn.Segments[n-1].Traces, tr)
		return
	}
	turn.Segments = append(turn.Segments, TurnSegment{
		Kind:   "tools",
		Traces: []TraceItem{tr},
	})
}

func appendTurnTextDelta(turn *Turn, delta string, stepTextStarted *bool) {
	if delta == "" {
		return
	}
	if !*stepTextStarted {
		*stepTextStarted = true
		// Ensure multi-step prose never glues "reproduce." + "Interesting" together without paragraph breaks!
		if strings.TrimSpace(turn.AssistantText) != "" && !strings.HasSuffix(turn.AssistantText, "\n\n") {
			if strings.HasSuffix(turn.AssistantText, "\n") {
				turn.AssistantText += "\n"
			} else {
				turn.AssistantText += "\n\n"
			}
		}
		turn.Segments = append(turn.Segments, TurnSegment{Kind: "text", Text: delta})
		turn.AssistantText += delta
		return
	}
	if n := len(turn.Segments); n > 0 && turn.Segments[n-1].Kind == "text" {
		turn.Segments[n-1].Text += delta
	} else {
		turn.Segments = append(turn.Segments, TurnSegment{Kind: "text", Text: delta})
	}
	turn.AssistantText += delta
}

func (e *Engine) runLoop(ctx context.Context, t *Thread, turn *Turn, intent string, opts gateway.ChatOptions, decision router.Decision, gw *gateway.Client) {
	allDefs := tools.Definitions()
	if e.MCP != nil {
		allDefs = append(allDefs, e.MCP.ToolDefinitions()...)
	}
	var toolDefs []gateway.ToolDef
	for _, d := range allDefs {
		if e.IsToolEnabled(d.Function.Name) {
			toolDefs = append(toolDefs, d)
		}
	}
	const maxSteps = 35
	completed := false

	for step := 0; step < maxSteps; step++ {
		e.mu.Lock()
		// Drain any live mid-run steer instructions queued by the user!
		if len(t.steerQueue) > 0 {
			for _, sq := range t.steerQueue {
				t.Messages = append(t.Messages, gateway.Message{
					Role:    "user",
					Content: "[Live User Steer Instruction — prioritize immediately]: " + sq.Text,
				})
				steerTr := TraceItem{
					Verb:      "steer",
					Target:    sq.Text,
					Meta:      "live",
					Timestamp: time.Now(),
				}
				turn.Traces = append(turn.Traces, steerTr)
				appendTurnTraceSegment(turn, steerTr)
			}
			t.steerQueue = nil
		}

		// Dynamic mid-loop escalation on OpenKodo smart router modes
		if t.ConsecutiveFails > 0 {
			stepOpts, stepDec, _ := e.resolveChatOptionsLocked(t, turn.UserPrompt, intent)
			if stepOpts.Model != opts.Model {
				opts = stepOpts
				decision = stepDec
				turn.Model = opts.Model
				turn.TierLabel = decision.TierLabel
				t.ActiveModel = opts.Model
				t.ActiveTier = decision.TierLabel
			}
		}
		msgs := append([]gateway.Message(nil), t.Messages...)
		t.LiveStep = step + 1
		t.LiveMaxSteps = maxSteps
		t.LivePhase = fmt.Sprintf("Waiting for %s…", opts.Model)
		e.mu.Unlock()
		e.notify()

		streamStart := time.Now()
		var firstTokTime time.Time
		approxChars := 0
		stepTextStarted := false

		res, err := gw.StreamChatWithOptions(ctx, opts, msgs, toolDefs, gateway.StreamCallbacks{
			OnFirstToken: func(ttft time.Duration) {
				firstTokTime = time.Now()
				e.mu.Lock()
				t.LiveTTFT = ttft
				if turn.TTFT == 0 {
					turn.TTFT = ttft
				}
				t.LivePhase = fmt.Sprintf("Streaming · TTFT %dms", ttft.Milliseconds())
				e.mu.Unlock()
				e.notify()
			},
			OnDelta: func(delta string) {
				approxChars += len(delta)
				elapsed := time.Since(firstTokTime).Seconds()
				if elapsed < 0.05 {
					elapsed = time.Since(streamStart).Seconds()
				}
				var tps float64
				if elapsed > 0.05 {
					tps = (float64(approxChars) / 3.6) / elapsed
				}
				e.mu.Lock()
				appendTurnTextDelta(turn, delta, &stepTextStarted)
				if tps > 0 {
					t.LiveTPS = tps
					turn.LiveTPS = tps
					t.LivePhase = fmt.Sprintf("Streaming · TTFT %dms", t.LiveTTFT.Milliseconds())
				}
				e.mu.Unlock()
				e.notify()
			},
			OnReasoning: func(delta string) {
				approxChars += len(delta)
				elapsed := time.Since(firstTokTime).Seconds()
				var tps float64
				if elapsed > 0.05 {
					tps = (float64(approxChars) / 3.6) / elapsed
				}
				e.mu.Lock()
				turn.ReasoningText += delta
				if tps > 0 {
					t.LiveTPS = tps
				}
				t.LivePhase = "Thinking…"
				e.mu.Unlock()
				e.notify()
			},
		})
		if err != nil {
			e.mu.Lock()
			if ctx.Err() == nil {
				turn.Error = err.Error()
			}
			t.Status = StatusIdle
			t.LivePhase = ""
			t.cancel = nil
			e.persistLocked()
			e.mu.Unlock()
			e.notify()
			return
		}

		e.mu.Lock()
		turn.Latency += res.Latency
		turn.PromptTokens += res.Usage.PromptTokens
		turn.CachedTokens += res.Usage.CachedTokens
		turn.OutputTokens += res.Usage.CompletionTokens
		if res.Usage.CompletionTokens > 0 && res.Latency.Seconds() > 0.1 {
			genDur := (res.Latency - res.TTFT).Seconds()
			if genDur < 0.05 {
				genDur = res.Latency.Seconds()
			}
			turn.LiveTPS = float64(res.Usage.CompletionTokens) / genDur
			t.LiveTPS = turn.LiveTPS
		}
		t.TotalPromptTok += res.Usage.PromptTokens
		t.TotalCachedTok += res.Usage.CachedTokens
		t.TotalOutputTok += res.Usage.CompletionTokens

		t.Messages = append(t.Messages, gateway.Message{
			Role:              "assistant",
			Content:           res.Content,
			ToolCalls:         res.ToolCalls,
			Thinking:          res.Reasoning,
			ThinkingSignature: res.ThinkingSignature,
		})
		e.mu.Unlock()

		if len(res.ToolCalls) == 0 {
			completed = true
			break
		}

		e.mu.Lock()
		autonomy := e.Config.AutonomyMode
		useDedup := e.Config.ReadCacheDedup
		t.LivePhase = fmt.Sprintf("Step %d/%d · Executing %d tool(s)…", step+1, maxSteps, len(res.ToolCalls))
		e.mu.Unlock()
		e.notify()

		type tcResult struct {
			tc             gateway.ToolCall
			trace          TraceItem
			content        string
			failed         bool
			saved          int
			screenshotURI  string
			screenshotPath string
		}
		results := make([]tcResult, len(res.ToolCalls))

		needsSeq := false
		for _, tc := range res.ToolCalls {
			switch tc.Function.Name {
			case "edit_file", "run_shell", "ask_user", "browser_open", "browser_read", "browser_screenshot":
				needsSeq = true
			default:
				if tools.NeedsApproval(autonomy, tc.Function.Name, tc.Function.Arguments) {
					needsSeq = true
				}
			}
			if needsSeq {
				break
			}
		}

		execOne := func(idx int, tc gateway.ToolCall) {
			if tc.Function.Name == "ask_user" {
				var qa struct {
					Question string   `json:"question"`
					Options  []string `json:"options"`
				}
				_ = json.Unmarshal([]byte(tc.Function.Arguments), &qa)
				respCh := make(chan string, 1)
				e.mu.Lock()
				t.Status = StatusApproval
				t.LivePhase = "Waiting for user answer…"
				t.PendingQuestion = &PendingQuestion{
					ID:       tc.ID,
					Question: qa.Question,
					Options:  qa.Options,
					respCh:   respCh,
				}
				e.mu.Unlock()
				e.notify()

				select {
				case <-ctx.Done():
					return
				case ans := <-respCh:
					results[idx] = tcResult{
						tc:      tc,
						content: "User answered: " + ans,
						trace: TraceItem{
							Verb:      "ask_user",
							Target:    qa.Question,
							Meta:      ans,
							RawArgs:   tc.Function.Arguments,
							Output:    ans,
							Timestamp: time.Now(),
						},
					}
					return
				}
			}

			if tools.NeedsApproval(autonomy, tc.Function.Name, tc.Function.Arguments) {
				var cmdArgs struct {
					Command string `json:"command"`
				}
				_ = json.Unmarshal([]byte(tc.Function.Arguments), &cmdArgs)

				// In explicit "ask" mode, every shell command MUST prompt for human confirmation without allowlist bypass.
				allowed := false
				if !strings.EqualFold(autonomy, "ask") {
					e.mu.RLock()
					allowed = e.Config.IsCommandAllowed(t.Workspace, cmdArgs.Command)
					e.mu.RUnlock()
				}

				if !allowed {
					respCh := make(chan ApprovalDecision, 1)
					prefix := tools.ExtractCommandPrefix(cmdArgs.Command)
					e.mu.Lock()
					t.Status = StatusApproval
					t.LivePhase = "Awaiting command approval…"
					t.PendingApproval = &PendingApproval{
						ID:          tc.ID,
						Tool:        tc.Function.Name,
						Command:     cmdArgs.Command,
						AllowPrefix: prefix,
						Scope:       t.Branch + " · " + filepath.Base(t.Workspace),
						Workspace:   t.Workspace,
						respCh:      respCh,
					}
					e.mu.Unlock()
					e.notify()

					select {
					case <-ctx.Done():
						return
					case dec := <-respCh:
						if dec.Action == "deny" {
							msg := "Command execution was denied by the user."
							if dec.Feedback != "" {
								msg = "Command denied by user. Follow this instruction instead: " + dec.Feedback
							}
							results[idx] = tcResult{
								tc:      tc,
								content: msg,
								failed:  true,
								trace: TraceItem{
									Verb:      "Denied",
									Target:    cmdArgs.Command,
									Meta:      "user",
									RawArgs:   tc.Function.Arguments,
									Output:    msg,
									Failed:    true,
									Timestamp: time.Now(),
								},
							}
							return
						}
					}
				}
			}

			tStart := time.Now()
			var execRes tools.ExecResult
			var toolErr error
			var rc *tools.ReadCache
			if useDedup {
				rc = t.readCache
			}

			if tc.Function.Name == "spawn_subagent" {
				out, err := e.runSubagentWithHost(ctx, t.Host, t.Workspace, rc, opts, gw, tc.Function.Arguments)
				execRes = tools.ExecResult{Output: out}
				toolErr = err
			} else if tc.Function.Name == "save_memory" {
				var a struct {
					Scope   string `json:"scope"`
					Content string `json:"content"`
				}
				_ = json.Unmarshal([]byte(tc.Function.Arguments), &a)
				if a.Scope == "" {
					a.Scope = filepath.Base(t.Workspace)
				}
				entry := e.Memory.Add(a.Scope, a.Content)
				execRes = tools.ExecResult{Output: fmt.Sprintf("Saved memory %s [%s]: %s", entry.ID, entry.Scope, entry.Content)}
			} else if tc.Function.Name == "recall_memory" {
				var a struct {
					Query string `json:"query"`
				}
				_ = json.Unmarshal([]byte(tc.Function.Arguments), &a)
				items := e.Memory.Search(a.Query)
				if len(items) == 0 {
					execRes = tools.ExecResult{Output: "No matching memories found."}
				} else {
					var b strings.Builder
					for _, it := range items {
						fmt.Fprintf(&b, "- [%s] %s\n", it.Scope, it.Content)
					}
					execRes = tools.ExecResult{Output: b.String()}
				}
			} else if tc.Function.Name == "browser_open" {
				var a struct {
					URL string `json:"url"`
				}
				_ = json.Unmarshal([]byte(tc.Function.Arguments), &a)
				if e.Browser == nil {
					toolErr = fmt.Errorf("built-in browser unavailable in headless mode")
				} else {
					toolErr = e.Browser.OpenURL(a.URL)
					if toolErr == nil {
						execRes = tools.ExecResult{Output: "Opened " + a.URL + " in Kodo Built-in Browser"}
					}
				}
			} else if tc.Function.Name == "browser_read" {
				if e.Browser == nil {
					toolErr = fmt.Errorf("built-in browser unavailable in headless mode")
				} else {
					out, err := e.Browser.ReadPageText(ctx)
					execRes = tools.ExecResult{Output: out}
					toolErr = err
				}
			} else if tc.Function.Name == "browser_screenshot" {
				if e.Browser == nil {
					toolErr = fmt.Errorf("built-in browser unavailable in headless mode")
				} else {
					pPath, uri, err := e.Browser.CaptureScreenshot(ctx)
					if err != nil {
						toolErr = err
					} else {
						execRes = tools.ExecResult{Output: fmt.Sprintf("Captured live browser screenshot at %s. Visually inspect the attached image for layout, spacing, alignment, and contrast issues.", pPath)}
						results[idx].screenshotPath = pPath
						results[idx].screenshotURI = uri
					}
				}
			} else if tc.Function.Name == "generate_image" {
				out, relOut, err := e.ExecuteGenerateImageTool(ctx, t.Workspace, tc.Function.Arguments)
				execRes = tools.ExecResult{Output: out, DiffPath: relOut}
				toolErr = err
			} else if tc.Function.Name == "generate_video" {
				out, relOut, err := e.ExecuteGenerateVideoTool(ctx, t.Workspace, tc.Function.Arguments, func(st string) {
					e.mu.Lock()
					t.LivePhase = fmt.Sprintf("Rendering video (%s)…", st)
					e.mu.Unlock()
					e.notify()
				})
				execRes = tools.ExecResult{Output: out, DiffPath: relOut}
				toolErr = err
			} else if e.MCP != nil && e.MCP.IsMCPTool(tc.Function.Name) {
				out, err := e.MCP.CallTool(ctx, tc.Function.Name, tc.Function.Arguments)
				execRes = tools.ExecResult{Output: out}
				toolErr = err
			} else if t.Host != "" && t.Host != "local" {
				var parsed map[string]any
				_ = json.Unmarshal([]byte(tc.Function.Arguments), &parsed)
				out, err := remote.ExecuteTool(ctx, t.Host, t.Workspace, tc.Function.Name, parsed)
				execRes = tools.ExecResult{Output: out}
				toolErr = err
			} else {
				execRes, toolErr = tools.Execute(ctx, t.Workspace, rc, tc.Function.Name, tc.Function.Arguments)
			}
			dur := time.Since(tStart)

			if toolErr != nil {
				execRes.Output = fmt.Sprintf("ERROR: %v\n%s", toolErr, execRes.Output)
			}
			meta := fmt.Sprintf("%dms", dur.Milliseconds())
			if execRes.DedupHit {
				meta = fmt.Sprintf("dedup -%d tok", execRes.SavedTokens)
			} else if tc.Function.Name == "spawn_subagent" {
				meta = fmt.Sprintf("subagent · %dms", dur.Milliseconds())
			}

			results[idx].tc = tc
			results[idx].content = execRes.Output
			results[idx].failed = toolErr != nil
			results[idx].saved = execRes.SavedTokens
			results[idx].trace = TraceItem{
				Verb:      tc.Function.Name,
				Target:    summarizeArgs(tc.Function.Arguments),
				Meta:      meta,
				RawArgs:   tc.Function.Arguments,
				Output:    execRes.Output,
				DiffPath:  execRes.DiffPath,
				DiffOld:   execRes.DiffOld,
				DiffNew:   execRes.DiffNew,
				Failed:    toolErr != nil,
				DedupHit:  execRes.DedupHit,
				Timestamp: time.Now(),
			}
		}

		if needsSeq {
			for i, tc := range res.ToolCalls {
				execOne(i, tc)
			}
		} else {
			var wg sync.WaitGroup
			for i, tc := range res.ToolCalls {
				wg.Add(1)
				go func(idx int, call gateway.ToolCall) {
					defer wg.Done()
					execOne(idx, call)
				}(i, tc)
			}
			wg.Wait()
		}

		e.mu.Lock()
		for idx, tc := range res.ToolCalls {
			r := results[idx]
			if r.tc.ID == "" {
				if tc.ID != "" {
					t.Messages = append(t.Messages, gateway.Message{
						Role:       "tool",
						ToolCallID: tc.ID,
						Name:       tc.Function.Name,
						Content:    "Tool execution cancelled by user.",
					})
				}
				continue
			}
			if r.failed {
				t.ConsecutiveFails++
			} else {
				t.ConsecutiveFails = 0
			}
			if r.saved > 0 {
				turn.DedupSavedTok += r.saved
				t.TotalDedupSaved += r.saved
			}
			turn.Traces = append(turn.Traces, r.trace)
			appendTurnTraceSegment(turn, r.trace)
			t.Messages = append(t.Messages, gateway.Message{
				Role:       "tool",
				ToolCallID: r.tc.ID,
				Name:       r.tc.Function.Name,
				Content:    r.content,
			})
			if r.screenshotURI != "" {
				t.Messages = append(t.Messages, gateway.Message{
					Role: "user",
					Parts: []gateway.ContentPart{
						{Type: "text", Text: "[Kodo Visual Inspection] Review this rendered browser screenshot for any layout, alignment, clipping, or contrast issues."},
						{Type: "image_url", ImageURL: &gateway.ImageURL{URL: r.screenshotURI}},
					},
				})
				if r.screenshotPath != "" {
					imgMD := fmt.Sprintf("\n\n![Browser Inspection](%s)\n\n", r.screenshotPath)
					turn.AssistantText += imgMD
					turn.Segments = append(turn.Segments, TurnSegment{Kind: "text", Text: strings.TrimSpace(imgMD)})
				}
			}
		}
		e.mu.Unlock()
		e.notify()
		if ctx.Err() != nil {
			break
		}
	}

	var files []worktree.DiffStat
	var adds, dels int
	if t.Host == "" || t.Host == "local" {
		files, adds, dels = worktree.DiffSummary(t.Workspace)
	}

	var nextQueued *QueuedPrompt
	needCompact := false

	e.mu.Lock()
	if !completed && ctx.Err() == nil {
		notice := fmt.Sprintf("Reached step limit (%d steps) — send a follow-up to continue.", maxSteps)
		t.LastNotice = notice
		if len(turn.Segments) == 0 || turn.Segments[len(turn.Segments)-1].Kind != "text" || strings.TrimSpace(turn.AssistantText) == "" {
			stepStarted := false
			appendTurnTextDelta(turn, "_"+notice+"_", &stepStarted)
		}
	}
	t.ChangedFiles = files
	t.AddLines = adds
	t.DelLines = dels
	turn.ChangedFiles = append([]worktree.DiffStat(nil), files...)
	if len(turn.Versions) > 0 && turn.ActiveVersion >= 0 && turn.ActiveVersion < len(turn.Versions) {
		turn.Versions[turn.ActiveVersion] = TurnVersion{
			Model:         turn.Model,
			TierLabel:     turn.TierLabel,
			AssistantText: turn.AssistantText,
			ReasoningText: turn.ReasoningText,
			Traces:        append([]TraceItem(nil), turn.Traces...),
			Segments:      cloneTurnSegments(turn.Segments),
			TTFT:          turn.TTFT,
			Latency:       turn.Latency,
			LiveTPS:       turn.LiveTPS,
			PromptTokens:  turn.PromptTokens,
			CachedTokens:  turn.CachedTokens,
			OutputTokens:  turn.OutputTokens,
		}
	}
	t.LivePhase = ""
	t.cancel = nil
	t.UpdatedAt = time.Now()
	if e.ActiveID == t.ID {
		t.Status = StatusDone
	} else {
		t.Status = StatusUnread
	}

	// Threshold-based auto-compaction (respecting Settings AutoCompactEnabled + AutoCompactThreshold)
	if e.Config.AutoCompactEnabled {
		win := t.ContextWindowSize(e.Config)
		used := t.ApproxContextUsed()
		pct := 0
		if win > 0 {
			pct = used * 100 / win
		}
		if pct >= e.Config.AutoCompactThreshold || len(t.Messages) >= 28 {
			needCompact = true
		}
	}

	// Pop next queued message if user submitted follow-ups while generating!
	if ctx.Err() == nil && len(t.Queue) > 0 {
		q := t.Queue[0]
		t.Queue = t.Queue[1:]
		nextQueued = &q
	}
	e.persistLocked()
	e.mu.Unlock()

	if needCompact && nextQueued == nil {
		e.CompactThread(t.ID)
	}
	e.RefreshQuota()
	e.notify()

	if nextQueued != nil {
		e.SubmitPromptFull(t.ID, nextQueued.Text, nextQueued.AttachedFiles, nextQueued.Attachments)
	}
}

func (e *Engine) runSubagent(ctx context.Context, workspace string, rc *tools.ReadCache, parentOpts gateway.ChatOptions, gw *gateway.Client, argsJSON string) (string, error) {
	return e.runSubagentWithHost(ctx, "", workspace, rc, parentOpts, gw, argsJSON)
}

func (e *Engine) runSubagentWithHost(ctx context.Context, host, workspace string, rc *tools.ReadCache, parentOpts gateway.ChatOptions, gw *gateway.Client, argsJSON string) (string, error) {
	var a struct {
		Role string `json:"role"`
		Task string `json:"task"`
	}
	if err := json.Unmarshal([]byte(argsJSON), &a); err != nil {
		return "", err
	}
	if a.Role == "" {
		a.Role = "Researcher"
	}
	subCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()

	subOpts := parentOpts
	subOpts.ReasoningEffort = "off"

	e.mu.RLock()
	uiLang := e.Config.UI.Language
	e.mu.RUnlock()
	subPrompt := fmt.Sprintf("You are Kodo Sub-Agent (%s). Inspect the workspace concisely using read-only tools and return exact file paths, line numbers, and findings in <=250 words.", a.Role)
	if strings.EqualFold(strings.TrimSpace(uiLang), "id") {
		subPrompt += " Respond in natural Bahasa Indonesia while keeping file paths, symbols, commands, and code verbatim."
	}
	msgs := []gateway.Message{
		{Role: "system", Content: subPrompt},
		{Role: "user", Content: a.Task},
	}
	roTools := tools.ReadOnlyDefinitions()

	for step := 0; step < 4; step++ {
		res, err := gw.StreamChatWithOptions(subCtx, subOpts, msgs, roTools, gateway.StreamCallbacks{})
		if err != nil {
			return "", err
		}
		msgs = append(msgs, gateway.Message{Role: "assistant", Content: res.Content, ToolCalls: res.ToolCalls})
		if len(res.ToolCalls) == 0 {
			return fmt.Sprintf("[Sub-Agent: %s]\n%s", a.Role, res.Content), nil
		}
		for _, tc := range res.ToolCalls {
			if !tools.IsReadOnlyTool(tc.Function.Name) {
				msgs = append(msgs, gateway.Message{Role: "tool", ToolCallID: tc.ID, Name: tc.Function.Name, Content: "ERROR: tool " + tc.Function.Name + " is not available to read-only sub-agents."})
				continue
			}
			var out string
			var toolErr error
			if host != "" && host != "local" && tc.Function.Name != "read_skill" {
				var parsed map[string]any
				_ = json.Unmarshal([]byte(tc.Function.Arguments), &parsed)
				out, toolErr = remote.ExecuteTool(subCtx, host, workspace, tc.Function.Name, parsed)
			} else {
				execRes, err := tools.Execute(subCtx, workspace, rc, tc.Function.Name, tc.Function.Arguments)
				out = execRes.Output
				toolErr = err
			}
			if toolErr != nil {
				out = "ERROR: " + toolErr.Error()
			}
			msgs = append(msgs, gateway.Message{Role: "tool", ToolCallID: tc.ID, Name: tc.Function.Name, Content: out})
		}
	}

	// Final tool-free synthesis step so findings gathered during step 4 are never discarded.
	msgs = append(msgs, gateway.Message{
		Role:    "user",
		Content: "Summarize your exact findings (file paths, line numbers, symbols) from the tool outputs above in <=250 words.",
	})
	finalRes, err := gw.StreamChatWithOptions(subCtx, subOpts, msgs, nil, gateway.StreamCallbacks{})
	if err == nil && strings.TrimSpace(finalRes.Content) != "" {
		return fmt.Sprintf("[Sub-Agent: %s]\n%s", a.Role, finalRes.Content), nil
	}
	return fmt.Sprintf("[Sub-Agent: %s] completed exploration.", a.Role), nil
}

func summarizeArgs(raw string) string {
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return raw
	}
	for _, k := range []string{"path", "command", "query", "name", "question"} {
		if v, ok := m[k].(string); ok && v != "" {
			if len(v) > 56 {
				return v[:56] + "…"
			}
			return v
		}
	}
	return raw
}

func (e *Engine) Snapshot(fn func()) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	fn()
}
