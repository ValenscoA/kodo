package kodoui

import (
	"fmt"
	"math"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/OpenKodo/kodo/internal/agent"
	"github.com/OpenKodo/kodo/internal/tools"
	"github.com/OpenKodo/kodo/internal/update"
	"github.com/OpenKodo/kodo/internal/worktree"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

// monoFont uses "monospace" by default so macOS CoreText invokes [NSFont monospacedSystemFontOfSize:weight:]
// (true Apple SF Mono with optical weights) instead of failing namedDesc("SF Mono") and falling back to sans-serif!
var monoFont = "monospace, PingFang SC"

// ActiveView is preserved for compatibility and synchronizes seamlessly with the Side-by-Side Workbench Dock.
type ActiveView int

const (
	ViewExecution ActiveView = iota
	ViewSwarm
	ViewChanges
	ViewBrowser
)

// DockTabKind identifies the active right-hand Side-by-Side Workbench Dock tab.
type DockTabKind string

const (
	DockFiles    DockTabKind = "files"
	DockChanges  DockTabKind = "changes"
	DockCommit   DockTabKind = "commit"
	DockTerminal DockTabKind = "terminal"
	DockContext  DockTabKind = "context"
	DockPreview  DockTabKind = "preview"
	DockSwarm    DockTabKind = "swarm"
)

// App owns UI state and renders the entire Kodo spatial workbench directly on Metal/D3D11/Vulkan GPU via mygo/ui.
type App struct {
	Engine        *agent.Engine
	Dark          bool
	ShowSidebar   bool
	SidebarWidth  float32
	ShowInspector bool
	ShowTerminal  bool
	View          ActiveView

	// Side-by-Side Resizable Workbench Dock (Center Chat stays live alongside Dock!)
	DockOpen      bool
	DockMaximized bool
	DockWidth     float32
	DockTab       DockTabKind

	// Sidebar navigation, grouping, filtering & batch selection
	ShowSidebarSearch      bool
	SidebarFilter          string
	SidebarWorkspaceFilter string
	CollapsedProjects      map[string]bool
	SidebarSelectMode      bool
	SelectedThreads        map[string]bool
	ArchivedPopoverOpen    bool
	InlineRenameThreadID   string
	RenameOpen             bool
	RenameDraft            string
	NavHistory             []string
	NavIndex               int

	// Composer & 5+ Non-Blocking Anchored Popovers
	ComposerText        string
	ComposerExpanded    bool
	ComposerQuote       string
	OptimizingPrompt    bool
	PromptHistory       []string
	PromptHistoryIdx    int
	AttachedFiles       []string
	Attachments         []agent.Attachment
	WorkspacePopover    bool
	AttachPathPopover   bool
	AttachPathDraft     string
	SlashPopover        bool
	SlashSelected       int
	SlashLastSel        int
	RefPopover          bool
	RefQuery            string
	RefTokenStart       int
	RefTokenEnd         int
	RefSelected         int
	RefLastSel          int
	RefFavoritesOnly    bool
	FilePickerOpen      bool
	FileQuery           string
	ToolsPopover        bool
	ToolsModalOpen      bool
	ToolsSearch         string
	ToolsTab            string // "tools" | "skills"
	ModelPopover        bool
	ModelPickerOpen     bool
	ModelSearch         string
	ModelSelected       int
	ModelLastSel        int
	ReasoningPopover    bool
	AutonomyPopover     bool
	ContextGaugePopover bool

	// Timeline, In-Chat Search, Dual-Mode Rollback, Trace Inspector & Lightbox
	ThreadScrolls         map[string]*ui.ScrollState
	ThreadPinned          map[string]bool
	LastScrollY           map[string]float32
	LastPinnedSig         map[string]string
	LastPromptCardID      map[string]string
	ChatSearchOpen        bool
	ChatSearchQuery       string
	ChatSearchIdx         int
	EditingTurnIdx        int
	EditingTurnDraft      string
	ExpandedTraces        map[string]bool
	ExpandedReasoning     map[int]bool
	ExpandedCompacted     map[int]bool
	ExpandedTurnWork      map[int]bool
	UsagePopoverTurn      int
	MoreMenuTurn          int
	SidebarMenuThreadID   string
	PendingToast          string
	FileDialogHook        func() ([]string, error)
	DirDialogHook         func() (string, error)
	SaveDialogHook        func(defaultName string) (string, error)
	BrowserOpenHook       func(uri string)
	ApprovalFeedbackOpen  bool
	ApprovalFeedbackDraft string
	QuestionCustomDraft   string
	RollbackModalOpen     bool
	RollbackTurnIdx       int
	RollbackFilesAndMsgs  bool
	TraceModalOpen        bool
	TraceModalTurnIdx     int
	LightboxOpen          bool
	LightboxSrc           string
	LightboxTitle         string
	QuotaPopover          bool

	// Dock Tabs State (Files Explorer, Diff Changes, Git Commit, Multi-PTY Terminal, Preview/Browser)
	ExplorerCollapsed    map[string]bool
	ExplorerFullFile     map[string]bool
	ExplorerTreeWidth    float32
	ExplorerShowHidden   bool
	ExplorerHideTree     bool
	ExplorerFilter       string
	SelectedExplorerFile string
	SideBySideDiff       bool
	DiffModeUserSet      bool
	SelectedDiffIdx      int
	CommitMessageDraft   string
	GeneratingCommitMsg  bool
	GitBusyOp            string
	BranchPopoverOpen    bool
	NewBranchDraft       string
	SelectedCommitHash   string
	ConfirmMergeThreadID string
	ExpandedSubAgents    map[string]bool
	SkillsSubTab         string // "skills" | "prompts"
	TerminalScroll       ui.ScrollState
	TerminalPinned       bool
	TerminalInput        string
	TerminalHistory      []string
	TerminalHistIdx      int
	PreviewMode          string // "browser" | "artifact" | "media"
	ContextFilterCat     string // "all" | "images" | "files" | "tool_results" | "conversation" | "system"
	MediaStudioKind      string // "image" | "video"
	MediaStudioModel     string
	MediaStudioPrompt    string
	MediaStudioOutPath   string
	MediaStudioSize      string
	MediaStudioSeconds   int
	MediaStudioRes       string
	MediaStudioBusy      bool
	MediaStudioStatus    string
	MediaStudioLastFile  string
	MediaModelPopover    bool
	ManualKeyOpen        bool
	ArtifactSourceMode   bool
	ArtifactOpen         bool
	ArtifactLang         string
	ArtifactCode         string

	// Embedded WebViews
	win        *mygo.Window
	browserWV  *mygo.WebView
	artifactWV *mygo.WebView
	BrowserURL string

	// Self-update state (GitHub Releases of OpenKodo/kodo)
	UpdateClient     *update.Client
	UpdateRelease    *update.Release
	UpdatePhase      string // "", "checking", "uptodate", "available", "downloading", "installed", "error"
	UpdateLatest     string
	UpdateInstalled  string
	UpdateReleaseURL string
	UpdateError      string
	UpdateProgress   int

	// Full-Window Settings Center (⌘,) & Command Palette (⌘K) & Session Creation
	SettingsOpen           bool
	SettingsSection        string
	SettingsSearch         string
	SelectedProviderID     string
	ShowProviderAPIKey     bool
	ProviderTestStatus     string
	NewCustomProvOpen      bool
	NewProvName            string
	NewProvURL             string
	NewProvKey             string
	NewProvFormat          string
	NewModelIDDraft        string
	NewAllowCmdDraft       string
	NewPromptName          string
	NewPromptDesc          string
	NewPromptBody          string
	NewAgentName           string
	NewAgentRole           string
	NewAgentPrompt         string
	NewSSHLabel            string
	NewSSHHost             string
	NewSSHDir              string
	MCPSubTab              string // "installed" | "presets"
	NewMCPName             string
	NewMCPCmd              string
	NewMCPArgs             string
	NewMCPEnv              string
	EditingMCPName         string
	EditMCPCmd             string
	EditMCPArgs            string
	EditMCPEnv             string
	ArchitectModelPopover  bool
	ExpandedSkillPath      string
	SkillSearchQuery       string
	MemoryModalOpen        bool
	MemorySearchQuery      string
	NewMemoryScope         string
	NewMemoryText          string
	CompactThresholdDraft  string
	CompactThresholdSynced int

	NewSessionOpen    bool
	NewSessionSSH     bool
	NewSessionTitle   string
	NewSessionDir     string
	NewSessionIsolate bool
	DraftAPIKey       string
	DraftBaseURL      string
	DraftWorkspace    string
	TestStatus        string

	CmdOpen     bool
	CmdQuery    string
	CmdSelected int
	CmdLastSel  int

	// 120Hz Frame Cache for Git Diff & Status Docks (stale-while-revalidate async refresh)
	cachedDiffKey           string
	cachedDiffWS            string
	cachedDiffAt            time.Time
	cachedDiffLoading       string
	cachedDiffs             []worktree.FileDiff
	cachedStatusKey         string
	cachedStatusWS          string
	cachedStatusAt          time.Time
	cachedStatusLoading     string
	cachedStatus            worktree.DetailedGitStatus
	cachedExplorerKey       string
	cachedExplorerWS        string
	cachedExplorerAt        time.Time
	cachedExplorerLoading   string
	cachedExplorer          []worktree.ExplorerEntry
	cachedPreviewKey        string
	cachedPreviewAt         time.Time
	cachedPreviewLoading    string
	cachedPreviewContent    string
	cachedPreviewLines      int
	cachedPreviewBin        bool
	cachedPreviewErr        error
	cachedCommitDiffs       map[string][]worktree.FileDiff
	cachedCommitDiffLoading map[string]bool
	cachedRollbackKey       string
	cachedRollbackAt        time.Time
	cachedRollbackLoading   string
	cachedRollbackFiles     []worktree.DiffStat
	cachedWSFilesKey        string
	cachedWSFilesWS         string
	cachedWSFilesAt         time.Time
	cachedWSFilesLoading    string
	cachedWSFiles           []tools.WorkspaceFileInfo

	Media *MediaCache
}

func NewApp(engine *agent.Engine) *App {
	dockW := engine.Config.UI.DockWidth
	if dockW < 340 {
		dockW = 460
	}
	activeID := engine.ActiveID
	var hist []string
	if activeID != "" {
		hist = []string{activeID}
	}
	return &App{
		Engine:               engine,
		Dark:                 engine.Config.DarkTheme,
		ShowSidebar:          true,
		SidebarWidth:         248,
		DockOpen:             false,
		DockWidth:            dockW,
		DockTab:              DockChanges,
		CollapsedProjects:    map[string]bool{},
		SelectedThreads:      map[string]bool{},
		NavHistory:           hist,
		NavIndex:             0,
		PromptHistoryIdx:     -1,
		SlashLastSel:         -1,
		RefLastSel:           -1,
		ModelLastSel:         -1,
		CmdLastSel:           -1,
		ToolsTab:             "tools",
		ThreadScrolls:        map[string]*ui.ScrollState{},
		ThreadPinned:         map[string]bool{},
		LastScrollY:          map[string]float32{},
		LastPinnedSig:        map[string]string{},
		LastPromptCardID:     map[string]string{},
		EditingTurnIdx:       -1,
		ExpandedTraces:       map[string]bool{},
		ExpandedReasoning:    map[int]bool{},
		ExpandedCompacted:    map[int]bool{},
		ExpandedTurnWork:     map[int]bool{},
		UsagePopoverTurn:     -1,
		MoreMenuTurn:         -1,
		RollbackTurnIdx:      -1,
		RollbackFilesAndMsgs: true,
		TraceModalTurnIdx:    -1,
		ExplorerCollapsed:    map[string]bool{},
		ExplorerFullFile:     map[string]bool{},
		ExplorerTreeWidth:    176,
		ExpandedSubAgents:    map[string]bool{},
		SideBySideDiff:       false,
		TerminalPinned:       true,
		TerminalHistIdx:      -1,
		PreviewMode:          "browser",
		ContextFilterCat:     "all",
		MediaStudioKind:      "image",
		MediaStudioSize:      "1024x1024",
		MediaStudioSeconds:   5,
		MediaStudioRes:       "720p",
		SkillsSubTab:         "skills",
		SettingsSection:      "general",
		SelectedProviderID:   "openkodo",
		NewProvFormat:        "openai-chat",
		MCPSubTab:            "installed",
		NewMemoryScope:       "global",
		NewSessionDir:        engine.Config.Workspace,
		NewSessionIsolate:    engine.Config.AutoWorktree,
		NewSSHDir:            "~",
		DraftAPIKey:          engine.Config.APIKey,
		DraftBaseURL:         engine.Config.BaseURL,
		DraftWorkspace:       engine.Config.Workspace,
		Media:                NewMediaCache(engine.OnInvalidate),
	}
}

func (a *App) InvalidateGitDockCache() {
	a.cachedDiffKey = ""
	a.cachedStatusKey = ""
	a.cachedExplorerKey = ""
	a.cachedPreviewKey = ""
	a.cachedRollbackKey = ""
	a.cachedWSFilesKey = ""
}

func (a *App) gitDockCacheSignature(ws string, t *agent.Thread) string {
	if t == nil {
		return ws
	}
	return fmt.Sprintf("%s|%s|%d|%d|%d", ws, t.Branch, len(t.ChangedFiles), t.AddLines, t.DelLines)
}

func (a *App) cachedSideBySideDiff(ws string, t *agent.Thread) []worktree.FileDiff {
	sig := a.gitDockCacheSignature(ws, t)
	if a.cachedDiffKey == sig && time.Since(a.cachedDiffAt) < 1500*time.Millisecond {
		return a.cachedDiffs
	}
	if a.win == nil {
		a.cachedDiffs = worktree.ParseSideBySideDiff(ws)
		a.cachedDiffKey = sig
		a.cachedDiffWS = ws
		a.cachedDiffAt = time.Now()
		return a.cachedDiffs
	}
	if a.cachedDiffWS != ws {
		a.cachedDiffs = nil
		a.cachedDiffWS = ws
	}
	if a.cachedDiffLoading != sig {
		a.cachedDiffLoading = sig
		go func() {
			diffs := worktree.ParseSideBySideDiff(ws)
			a.DispatchUI(func() {
				if a.cachedDiffWS == ws || a.cachedDiffWS == "" {
					a.cachedDiffs = diffs
					a.cachedDiffKey = sig
					a.cachedDiffWS = ws
					a.cachedDiffAt = time.Now()
				}
				if a.cachedDiffLoading == sig {
					a.cachedDiffLoading = ""
				}
			})
		}()
	}
	return a.cachedDiffs
}

func (a *App) cachedGitStatus(ws string, t *agent.Thread) worktree.DetailedGitStatus {
	sig := a.gitDockCacheSignature(ws, t)
	if a.cachedStatusKey == sig && time.Since(a.cachedStatusAt) < 1500*time.Millisecond {
		return a.cachedStatus
	}
	if a.win == nil {
		a.cachedStatus = worktree.InspectGitStatus(ws)
		a.cachedStatusKey = sig
		a.cachedStatusWS = ws
		a.cachedStatusAt = time.Now()
		return a.cachedStatus
	}
	if a.cachedStatusWS != ws {
		a.cachedStatus = worktree.DetailedGitStatus{}
		a.cachedStatusWS = ws
	}
	if a.cachedStatusLoading != sig {
		a.cachedStatusLoading = sig
		go func() {
			st := worktree.InspectGitStatus(ws)
			a.DispatchUI(func() {
				if a.cachedStatusWS == ws || a.cachedStatusWS == "" {
					a.cachedStatus = st
					a.cachedStatusKey = sig
					a.cachedStatusWS = ws
					a.cachedStatusAt = time.Now()
				}
				if a.cachedStatusLoading == sig {
					a.cachedStatusLoading = ""
				}
			})
		}()
	}
	return a.cachedStatus
}

func (a *App) cachedExplorerEntries(ws string, t *agent.Thread) []worktree.ExplorerEntry {
	var collapsedKeys []string
	collapsedCopy := make(map[string]bool, len(a.ExplorerCollapsed))
	for k, v := range a.ExplorerCollapsed {
		if v {
			collapsedKeys = append(collapsedKeys, k)
			collapsedCopy[k] = true
		}
	}
	sort.Strings(collapsedKeys)
	showHidden := a.ExplorerShowHidden
	filter := a.ExplorerFilter
	sig := fmt.Sprintf("%s|%t|%s|%s|%s", ws, showHidden, filter, strings.Join(collapsedKeys, ","), a.gitDockCacheSignature(ws, t))
	if a.cachedExplorerKey == sig && time.Since(a.cachedExplorerAt) < 1500*time.Millisecond {
		return a.cachedExplorer
	}
	if a.win == nil {
		a.cachedExplorer = worktree.BuildExplorerEntries(ws, collapsedCopy, showHidden, filter)
		a.cachedExplorerKey = sig
		a.cachedExplorerWS = ws
		a.cachedExplorerAt = time.Now()
		return a.cachedExplorer
	}
	if a.cachedExplorerWS != ws {
		a.cachedExplorer = nil
		a.cachedExplorerWS = ws
	}
	if a.cachedExplorerLoading != sig {
		a.cachedExplorerLoading = sig
		go func() {
			entries := worktree.BuildExplorerEntries(ws, collapsedCopy, showHidden, filter)
			a.DispatchUI(func() {
				if a.cachedExplorerWS == ws || a.cachedExplorerWS == "" {
					a.cachedExplorer = entries
					a.cachedExplorerKey = sig
					a.cachedExplorerWS = ws
					a.cachedExplorerAt = time.Now()
				}
				if a.cachedExplorerLoading == sig {
					a.cachedExplorerLoading = ""
				}
			})
		}()
	}
	return a.cachedExplorer
}

func (a *App) cachedPreviewFile(ws, relPath string, maxLines int, t *agent.Thread) (string, int, bool, error) {
	sig := fmt.Sprintf("%s|%s|%d|%s", ws, relPath, maxLines, a.gitDockCacheSignature(ws, t))
	if a.cachedPreviewKey == sig && time.Since(a.cachedPreviewAt) < 1500*time.Millisecond {
		return a.cachedPreviewContent, a.cachedPreviewLines, a.cachedPreviewBin, a.cachedPreviewErr
	}
	if a.win == nil {
		content, totalLines, isBin, err := worktree.ReadPreviewFile(ws, relPath, maxLines)
		a.cachedPreviewContent = content
		a.cachedPreviewLines = totalLines
		a.cachedPreviewBin = isBin
		a.cachedPreviewErr = err
		a.cachedPreviewKey = sig
		a.cachedPreviewAt = time.Now()
		return content, totalLines, isBin, err
	}
	filePrefix := ws + "|" + relPath + "|"
	if !strings.HasPrefix(a.cachedPreviewKey, filePrefix) {
		a.cachedPreviewContent = ""
		a.cachedPreviewLines = 0
		a.cachedPreviewBin = false
		a.cachedPreviewErr = nil
	}
	if a.cachedPreviewLoading != sig {
		a.cachedPreviewLoading = sig
		go func() {
			content, totalLines, isBin, err := worktree.ReadPreviewFile(ws, relPath, maxLines)
			a.DispatchUI(func() {
				if a.cachedPreviewLoading != sig {
					return
				}
				a.cachedPreviewContent = content
				a.cachedPreviewLines = totalLines
				a.cachedPreviewBin = isBin
				a.cachedPreviewErr = err
				a.cachedPreviewKey = sig
				a.cachedPreviewAt = time.Now()
				a.cachedPreviewLoading = ""
			})
		}()
	}
	return a.cachedPreviewContent, a.cachedPreviewLines, a.cachedPreviewBin, a.cachedPreviewErr
}

func (a *App) cachedCommitDiff(ws, hash string) []worktree.FileDiff {
	if a.cachedCommitDiffs == nil || len(a.cachedCommitDiffs) > 64 {
		a.cachedCommitDiffs = map[string][]worktree.FileDiff{}
		a.cachedCommitDiffLoading = map[string]bool{}
	}
	key := ws + "|" + hash
	if diffs, ok := a.cachedCommitDiffs[key]; ok {
		return diffs
	}
	if a.win == nil {
		diffs := worktree.CommitDiff(ws, hash)
		a.cachedCommitDiffs[key] = diffs
		return diffs
	}
	if a.cachedCommitDiffLoading == nil {
		a.cachedCommitDiffLoading = map[string]bool{}
	}
	if !a.cachedCommitDiffLoading[key] {
		a.cachedCommitDiffLoading[key] = true
		go func() {
			diffs := worktree.CommitDiff(ws, hash)
			a.DispatchUI(func() {
				if a.cachedCommitDiffs == nil {
					a.cachedCommitDiffs = map[string][]worktree.FileDiff{}
				}
				a.cachedCommitDiffs[key] = diffs
				delete(a.cachedCommitDiffLoading, key)
			})
		}()
	}
	return nil
}

func (a *App) cachedRollbackPreview(ws string, cp worktree.Checkpoint) []worktree.DiffStat {
	sig := fmt.Sprintf("%s|%s|%s|%s", ws, cp.ID, cp.TreeHash, cp.RefHash)
	if a.cachedRollbackKey == sig && time.Since(a.cachedRollbackAt) < 3*time.Second {
		return a.cachedRollbackFiles
	}
	if a.win == nil {
		a.cachedRollbackFiles = worktree.PreviewRollbackChanges(ws, cp)
		a.cachedRollbackKey = sig
		a.cachedRollbackAt = time.Now()
		return a.cachedRollbackFiles
	}
	if a.cachedRollbackKey != sig {
		a.cachedRollbackFiles = nil
	}
	if a.cachedRollbackLoading != sig {
		a.cachedRollbackLoading = sig
		go func() {
			files := worktree.PreviewRollbackChanges(ws, cp)
			a.DispatchUI(func() {
				a.cachedRollbackFiles = files
				a.cachedRollbackKey = sig
				a.cachedRollbackAt = time.Now()
				if a.cachedRollbackLoading == sig {
					a.cachedRollbackLoading = ""
				}
			})
		}()
	}
	return a.cachedRollbackFiles
}

func (a *App) cachedWorkspaceFiles(ws, query string, maxResults int) []tools.WorkspaceFileInfo {
	if strings.TrimSpace(ws) == "" {
		return nil
	}
	sig := fmt.Sprintf("%s|%s|%d", ws, strings.ToLower(strings.TrimSpace(query)), maxResults)
	if a.cachedWSFilesKey == sig && time.Since(a.cachedWSFilesAt) < 3*time.Second {
		return a.cachedWSFiles
	}
	if a.win == nil {
		a.cachedWSFiles = tools.ListWorkspaceFilesDetailed(ws, query, maxResults)
		a.cachedWSFilesKey = sig
		a.cachedWSFilesWS = ws
		a.cachedWSFilesAt = time.Now()
		return a.cachedWSFiles
	}
	if a.cachedWSFilesWS != ws {
		a.cachedWSFiles = nil
		a.cachedWSFilesWS = ws
	}
	if a.cachedWSFilesLoading != sig {
		a.cachedWSFilesLoading = sig
		go func() {
			files := tools.ListWorkspaceFilesDetailed(ws, query, maxResults)
			a.DispatchUI(func() {
				if a.cachedWSFilesWS == ws || a.cachedWSFilesWS == "" {
					a.cachedWSFiles = files
					a.cachedWSFilesKey = sig
					a.cachedWSFilesWS = ws
					a.cachedWSFilesAt = time.Now()
				}
				if a.cachedWSFilesLoading == sig {
					a.cachedWSFilesLoading = ""
				}
			})
		}()
	}
	return a.cachedWSFiles
}

// runAsyncGit runs a Git mutation off the UI thread, refreshes thread diff stats in the background,
// and then updates dock caches and toast state safely back on the UI thread.
func (a *App) runAsyncGit(tid, opName, okMsg string, onSuccess func(), fn func() error) {
	if a.GitBusyOp != "" {
		return
	}
	a.GitBusyOp = opName
	go func() {
		err := fn()
		if err == nil && tid != "" {
			a.Engine.RefreshThreadDiff(tid)
		}
		a.DispatchUI(func() {
			a.GitBusyOp = ""
			a.InvalidateGitDockCache()
			if err != nil {
				a.PendingToast = opName + " failed: " + err.Error()
			} else {
				if onSuccess != nil {
					onSuccess()
				}
				if okMsg != "" {
					a.PendingToast = okMsg
				}
			}
		})
	}()
}

func (a *App) OpenDock(tab DockTabKind) {
	a.InvalidateGitDockCache()
	if a.DockOpen && a.DockTab == tab {
		return
	}
	a.DockTab = tab
	a.DockOpen = true
}

func (a *App) ToggleDock(tab DockTabKind) {
	a.InvalidateGitDockCache()
	if a.DockOpen && a.DockTab == tab {
		a.DockOpen = false
		a.DockMaximized = false
		a.View = ViewExecution
		a.ShowTerminal = false
		a.ShowInspector = false
		return
	}
	a.DockTab = tab
	a.DockOpen = true
}

func (a *App) NavigateToThread(id string) {
	if id == "" {
		return
	}
	a.Engine.SelectThread(id)
	a.EditingTurnIdx = -1
	if a.NavIndex >= 0 && a.NavIndex < len(a.NavHistory) && a.NavHistory[a.NavIndex] == id {
		return
	}
	if a.NavIndex < len(a.NavHistory)-1 {
		a.NavHistory = a.NavHistory[:a.NavIndex+1]
	}
	a.NavHistory = append(a.NavHistory, id)
	a.NavIndex = len(a.NavHistory) - 1
}

func (a *App) CanNavBack() bool    { return a.NavIndex > 0 }
func (a *App) CanNavForward() bool { return a.NavIndex >= 0 && a.NavIndex < len(a.NavHistory)-1 }

func (a *App) NavBack() {
	if !a.CanNavBack() {
		return
	}
	a.NavIndex--
	a.Engine.SelectThread(a.NavHistory[a.NavIndex])
}

func (a *App) NavForward() {
	if !a.CanNavForward() {
		return
	}
	a.NavIndex++
	a.Engine.SelectThread(a.NavHistory[a.NavIndex])
}

func (a *App) scrollFor(threadID string) (*ui.ScrollState, bool) {
	if a.ThreadScrolls == nil {
		a.ThreadScrolls = map[string]*ui.ScrollState{}
	}
	if a.ThreadPinned == nil {
		a.ThreadPinned = map[string]bool{}
	}
	s, ok := a.ThreadScrolls[threadID]
	if !ok {
		s = &ui.ScrollState{}
		a.ThreadScrolls[threadID] = s
		a.ThreadPinned[threadID] = true
	}
	return s, a.ThreadPinned[threadID]
}

func (a *App) palette() Palette {
	if a.Dark {
		return DarkPalette()
	}
	return LightPalette()
}

func (a *App) chatMaxWidth() float32 {
	switch a.Engine.Config.UI.ChatWidth {
	case "compact":
		return 640
	case "wide":
		return 920
	case "full":
		return 1400
	default:
		return 760
	}
}

// DispatchUI safely runs fn on the main UI thread when attached to a live window,
// or synchronously in headless ui.Tester tests.
func (a *App) DispatchUI(fn func()) {
	if a.win != nil && !a.win.IsDestroyed() {
		a.win.Update(fn)
		return
	}
	fn()
	if a.Engine != nil && a.Engine.OnInvalidate != nil {
		a.Engine.OnInvalidate()
	}
}

// OpenExternalBrowser launches uri in the user's default browser (or invokes BrowserOpenHook in headless tests).
// Only http:// and https:// URLs are permitted to prevent file:// or custom handler execution.
func (a *App) OpenExternalBrowser(c *ui.Context, uri string) {
	uri = strings.TrimSpace(uri)
	if uri == "" {
		return
	}
	parsed, err := url.Parse(uri)
	if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Host == "" {
		return
	}
	if a.BrowserOpenHook != nil {
		a.BrowserOpenHook(uri)
		return
	}
	if c != nil {
		c.OpenURL(uri)
		return
	}
	if runtime.GOOS == "darwin" {
		_ = exec.Command("open", uri).Start()
	} else if runtime.GOOS == "windows" {
		_ = exec.Command("rundll32", "url.dll,FileProtocolHandler", uri).Start()
	} else {
		_ = exec.Command("xdg-open", uri).Start()
	}
}

// StartOpenKodoSignIn starts the 1-click OpenKodo browser sign-in flow (30-day persistent local session).
func (a *App) StartOpenKodoSignIn(_ *ui.Context) {
	a.Engine.StartOpenKodoBrowserLogin(func(uri string) {
		a.DispatchUI(func() {
			a.OpenExternalBrowser(nil, uri)
		})
	})
}

// PickFilesNative opens the native OS file picker (macOS NSOpenPanel sheet) to select images and local files.
func (a *App) PickFilesNative(defaultDir string) {
	if a.FileDialogHook != nil {
		paths, err := a.FileDialogHook()
		if err == nil && len(paths) > 0 {
			n := a.attachLocalPaths(paths)
			if n > 0 {
				a.PendingToast = fmt.Sprintf("Attached %d file(s)", n)
			}
		}
		return
	}
	if a.win == nil || a.win.IsDestroyed() {
		// Headless fallback when no native window is attached
		a.AttachPathPopover = !a.AttachPathPopover
		return
	}
	win := a.win
	go func() {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
			Parent:      win,
			Title:       "Attach Images or Local Files",
			DefaultPath: defaultDir,
			ButtonLabel: "Attach",
			Multiple:    true,
			Filters: []mygo.FileFilter{
				{Name: "All Files", Extensions: []string{"*"}},
				{Name: "Images", MIMETypes: []string{"image/*"}, Extensions: []string{"png", "jpg", "jpeg", "webp", "gif", "svg"}},
				{Name: "Code & Documents", Extensions: []string{"pdf", "md", "txt", "json", "yaml", "yml", "csv", "go", "ts", "tsx", "js", "py", "rs", "html", "css", "sql", "sh"}},
			},
		})
		if err != nil || len(paths) == 0 {
			return
		}
		a.DispatchUI(func() {
			n := a.attachLocalPaths(paths)
			if n > 0 {
				a.PendingToast = fmt.Sprintf("Attached %d file(s)", n)
			}
		})
	}()
}

// PickDirectoryNative opens the native OS directory chooser (macOS Finder folder sheet).
func (a *App) PickDirectoryNative(title, defaultDir string, onPicked func(dir string)) {
	if onPicked == nil {
		return
	}
	if a.DirDialogHook != nil {
		dir, err := a.DirDialogHook()
		if err == nil && strings.TrimSpace(dir) != "" {
			onPicked(strings.TrimSpace(dir))
		}
		return
	}
	if a.win == nil || a.win.IsDestroyed() {
		a.NewSessionSSH = false
		if defaultDir != "" {
			a.NewSessionDir = defaultDir
		}
		a.NewSessionOpen = true
		return
	}
	win := a.win
	go func() {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
			Parent:            win,
			Title:             firstStr(title, "Choose Workspace Folder"),
			DefaultPath:       defaultDir,
			ButtonLabel:       "Open",
			Directory:         true,
			CreateDirectories: true,
		})
		if err != nil || len(paths) == 0 || strings.TrimSpace(paths[0]) == "" {
			return
		}
		chosen := strings.TrimSpace(paths[0])
		a.DispatchUI(func() {
			onPicked(chosen)
		})
	}()
}

// SaveTextFileNative opens a native OS Save dialog (NSSavePanel on macOS) and writes content to disk.
func (a *App) SaveTextFileNative(title, defaultName, content string) {
	if a.SaveDialogHook != nil {
		dest, err := a.SaveDialogHook(defaultName)
		if err == nil && strings.TrimSpace(dest) != "" {
			if werr := os.WriteFile(dest, []byte(content), 0o644); werr == nil {
				a.PendingToast = a.trf("Saved %s", "已保存 %s", filepath.Base(dest))
			} else {
				a.PendingToast = "Save failed: " + werr.Error()
			}
		}
		return
	}
	if a.win == nil || a.win.IsDestroyed() {
		dest := filepath.Join(os.TempDir(), defaultName)
		if err := os.WriteFile(dest, []byte(content), 0o644); err == nil {
			a.PendingToast = a.trf("Saved %s", "已保存 %s", dest)
		}
		return
	}
	win := a.win
	dlgTitle := firstStr(title, a.tr("Export Session", "导出会话"))
	btnLbl := a.tr("Save", "保存")
	go func() {
		dest, err := mygo.Dialog.Save(mygo.SaveDialogOptions{
			Parent:      win,
			Title:       dlgTitle,
			DefaultPath: defaultName,
			ButtonLabel: btnLbl,
		})
		if err != nil || strings.TrimSpace(dest) == "" {
			return
		}
		werr := os.WriteFile(dest, []byte(content), 0o644)
		a.DispatchUI(func() {
			if werr != nil {
				a.PendingToast = "Save failed: " + werr.Error()
			} else {
				a.PendingToast = a.trf("Saved %s", "已保存 %s", filepath.Base(dest))
			}
		})
	}()
}

func (a *App) submitComposer(_ *ui.Context, t *agent.Thread) {
	a.submitDraft(t, a.ComposerText)
}

// submitDraft submits rawDraft cleanly without relying on between-frame ui.Context or post-SetText ComposerText.
func (a *App) submitDraft(t *agent.Thread, rawDraft string) {
	if t == nil {
		return
	}
	trimmed := strings.TrimSpace(rawDraft)
	if (trimmed == "" || trimmed == "/") && len(a.Attachments) == 0 && len(a.AttachedFiles) == 0 {
		return
	}
	if strings.HasPrefix(trimmed, "/") && len(a.Attachments) == 0 {
		if a.executeSlashCommandNoCtx(trimmed, t) {
			a.ComposerText = ""
			a.SlashPopover = false
			return
		}
	}
	finalPrompt := trimmed
	if a.ComposerQuote != "" {
		quoted := strings.ReplaceAll(strings.TrimSpace(a.ComposerQuote), "\n", "\n> ")
		finalPrompt = "> " + quoted + "\n\n" + finalPrompt
		a.ComposerQuote = ""
	}
	if trimmed != "" {
		a.PromptHistory = append(a.PromptHistory, trimmed)
		a.PromptHistoryIdx = -1
	}
	files := append([]string(nil), a.AttachedFiles...)
	atts := append([]agent.Attachment(nil), a.Attachments...)
	a.ComposerText = ""
	a.AttachedFiles = nil
	a.Attachments = nil
	a.SlashPopover = false
	a.RefPopover = false

	// If thread is currently working/awaiting approval, enqueue or steer instead of killing active turn!
	a.Engine.SubmitOrQueuePrompt(t.ID, finalPrompt, files, atts)
	s, _ := a.scrollFor(t.ID)
	a.ThreadPinned[t.ID] = true
	s.Y = math.MaxFloat32
}

// syncLegacyFlags maps any external test mutations (a.View, a.ShowTerminal, a.ShowInspector, a.ToolsModalOpen, a.FilePickerOpen)
// cleanly onto the unified Side-by-Side Workbench Dock and Anchored Popovers!
func (a *App) syncLegacyFlags() {
	if a.ToolsModalOpen {
		a.ToolsPopover = true
		a.ToolsModalOpen = false
	}
	if a.FilePickerOpen {
		a.RefPopover = true
		a.RefQuery = a.FileQuery
		a.RefTokenStart = len([]rune(a.ComposerText))
		a.RefTokenEnd = a.RefTokenStart
		a.FilePickerOpen = false
	}
	if a.ModelPickerOpen {
		a.ModelPopover = true
		a.ModelPickerOpen = false
	}
	if a.ShowTerminal {
		a.DockOpen = true
		a.DockTab = DockTerminal
		a.ShowTerminal = false
	}
	if a.ShowInspector {
		a.DockOpen = true
		a.DockTab = DockSwarm
		a.ShowInspector = false
	}
	switch a.View {
	case ViewSwarm:
		a.DockOpen = true
		a.DockTab = DockSwarm
		a.View = ViewExecution
	case ViewChanges:
		a.DockOpen = true
		a.DockTab = DockChanges
		a.View = ViewExecution
	case ViewBrowser:
		a.DockOpen = true
		a.DockTab = DockPreview
		a.PreviewMode = "browser"
		a.View = ViewExecution
	}
	if a.ArtifactOpen {
		a.DockOpen = true
		a.DockTab = DockPreview
		a.PreviewMode = "artifact"
		a.ArtifactOpen = false
	}
}

// Render is invoked by mygo on every frame / state invalidation on the main thread.
func (a *App) Render(c *ui.Context) {
	a.syncLegacyFlags()
	p := a.palette()
	monoFont = ResolveCodeFontFamily(a.Engine.Config.UI.CodeFont)
	c.SetTheme(BuildMyGoThemeExt(p, a.Engine.Config.UI.UIFont, a.Engine.Config.UI.FontSize))

	if a.PendingToast != "" {
		c.Toast(a.PendingToast)
		a.PendingToast = ""
	}

	a.handleGlobalShortcuts(c)

	ui.Column(c).Fill().Background(p.Background).Children(func() {
		if a.SettingsOpen {
			a.renderSettingsCenter(c, p)
		} else {
			a.renderWorkbenchLayout(c, p)
		}
	})

	// Global dialogs & floating command palette
	a.renderCommandPalette(c, p)
	a.renderNewSessionDialog(c, p)
	a.renderRollbackDialog(c, p)
	a.renderTraceInspectorModal(c, p)
	a.renderLightboxModal(c, p)
	a.renderMemoryModal(c, p)
}

func (a *App) handleGlobalShortcuts(c *ui.Context) {
	t := a.Engine.ActiveThread()
	if !a.CmdOpen && a.CmdQuery != "" {
		a.CmdQuery = ""
	}

	if c.Shortcut(ui.Cmd, ui.KeyK) {
		a.CmdOpen = !a.CmdOpen
		a.CmdQuery = ""
		a.CmdSelected = 0
		a.CmdLastSel = -1
	}
	if c.Shortcut(ui.Cmd, ui.KeyComma) {
		a.SettingsOpen = !a.SettingsOpen
	}
	if c.Shortcut(ui.Cmd, ui.KeyN) {
		a.NewSessionTitle = ""
		a.NewSessionSSH = false
		if t != nil && t.Host == "local" && !t.IsolatedWorktree {
			a.NewSessionDir = t.Workspace
		} else {
			a.NewSessionDir = a.Engine.Config.Workspace
		}
		a.NewSessionOpen = true
	}
	if c.Shortcut(ui.Cmd, ui.KeyB) {
		a.ShowSidebar = !a.ShowSidebar
	}
	if c.Shortcut(ui.Cmd|ui.Alt, ui.KeyB) {
		a.DockOpen = !a.DockOpen
		if !a.DockOpen {
			a.DockMaximized = false
		}
	}
	if c.Shortcut(ui.Cmd|ui.Alt, ui.KeyF) {
		if !a.DockOpen {
			a.DockOpen = true
		}
		a.DockMaximized = !a.DockMaximized
	}
	if c.Shortcut(ui.Cmd, ui.KeyJ) {
		a.ToggleDock(DockTerminal)
	}
	if c.Shortcut(ui.Cmd, ui.KeyD) {
		a.ToggleDock(DockChanges)
	}
	if c.Shortcut(ui.Cmd|ui.Alt, ui.KeyC) {
		a.ToggleDock(DockContext)
	}
	if c.Shortcut(ui.Cmd, ui.KeyF) {
		a.ChatSearchOpen = !a.ChatSearchOpen
	}
	if c.Shortcut(ui.Cmd, ui.KeyBracketLeft) {
		a.NavBack()
	}
	if c.Shortcut(ui.Cmd, ui.KeyBracketRight) {
		a.NavForward()
	}
	if c.Shortcut(ui.Cmd, ui.KeyS) && t != nil {
		if strings.TrimSpace(a.ComposerText) != "" {
			t.StashedDraft = a.ComposerText
			a.ComposerText = ""
			c.Toast("Draft stashed (" + kbdMod("S") + " to restore)")
		} else if t.StashedDraft != "" {
			a.ComposerText = t.StashedDraft
			t.StashedDraft = ""
			c.Toast("Restored stashed draft")
		}
	}
	// Quick 1 / 2 / 3 shortcut resolution when Approval or Ask-User card is waiting and composer is empty
	if t != nil && strings.TrimSpace(a.ComposerText) == "" && !a.ApprovalFeedbackOpen {
		if t.PendingApproval != nil {
			if c.Shortcut(0, ui.Key1) {
				a.Engine.ResolveApprovalDetailed(t.ID, "allow_once", "")
			} else if c.Shortcut(0, ui.Key2) {
				a.Engine.ResolveApprovalDetailed(t.ID, "allow_always", "")
			} else if c.Shortcut(0, ui.Key3) || c.Shortcut(0, ui.KeyEscape) {
				a.ApprovalFeedbackOpen = true
			}
		} else if t.PendingQuestion != nil {
			opts := t.PendingQuestion.Options
			if c.Shortcut(0, ui.Key1) && len(opts) >= 1 {
				a.Engine.ResolveQuestion(t.ID, opts[0])
			} else if c.Shortcut(0, ui.Key2) && len(opts) >= 2 {
				a.Engine.ResolveQuestion(t.ID, opts[1])
			} else if c.Shortcut(0, ui.Key3) && len(opts) >= 3 {
				a.Engine.ResolveQuestion(t.ID, opts[2])
			}
		}
	}

	// Stop active streaming generation via Cmd+. (anytime) or Esc (when no overlay/draft is active)
	if t != nil && t.Status == agent.StatusWorking {
		if c.Shortcut(ui.Cmd, ui.KeyPeriod) {
			a.Engine.CancelThread(t.ID)
			c.Toast(a.tr("Generation stopped", "已停止生成"))
		} else if strings.TrimSpace(a.ComposerText) == "" &&
			!a.CmdOpen && !a.SettingsOpen && !a.NewSessionOpen && !a.RollbackModalOpen &&
			!a.TraceModalOpen && !a.LightboxOpen && !a.MemoryModalOpen && !a.ChatSearchOpen &&
			!a.SlashPopover && !a.RefPopover && !a.ModelPopover && !a.ToolsPopover &&
			!a.WorkspacePopover && !a.ReasoningPopover && !a.AutonomyPopover && !a.ContextGaugePopover {
			if c.Shortcut(0, ui.KeyEscape) {
				a.Engine.CancelThread(t.ID)
				c.Toast(a.tr("Generation stopped", "已停止生成"))
			}
		}
	}
}

func (a *App) workbenchContentWidth(c *ui.Context) (availW, dockMin float32, autoStackDock bool) {
	winW, _ := c.Size()
	availW = winW
	if a.ShowSidebar {
		availW -= min(max(a.SidebarWidth, 216), 360)
	}
	dockMin = max(float32(360), 292+c.TitleBar().Right)
	autoStackDock = availW < 420+dockMin
	return availW, dockMin, autoStackDock
}

func (a *App) renderWorkbenchLayout(c *ui.Context, p Palette) {
	t := a.Engine.ActiveThread()
	_, dockMin, autoStackDock := a.workbenchContentWidth(c)

	renderCenterAndDock := func() {
		if a.DockOpen && (a.DockMaximized || autoStackDock) {
			ui.Column(c).Fill().MinWidth(0).MinHeight(0).Children(func() {
				a.renderWorkbenchDock(c, p, t)
			})
			return
		}
		if a.DockOpen {
			if a.DockWidth < dockMin {
				a.DockWidth = dockMin
			}
			ui.Split(c, &a.DockWidth, func() {
				a.renderCenterChatPane(c, p, t)
			}, func() {
				a.renderWorkbenchDock(c, p, t)
			}).SplitSecond().SplitGap(0).SplitLimits(ui.SplitLimits{
				FirstMin:  420,
				SecondMin: dockMin,
				SecondMax: 880,
			}).Fill()
			return
		}
		ui.Box(c).Fill().MinWidth(0).MinHeight(0).Children(func() {
			a.renderCenterChatPane(c, p, t)
		})
	}

	if a.ShowSidebar {
		ui.Split(c, &a.SidebarWidth, func() {
			a.renderSidebar(c, p, t)
		}, func() {
			renderCenterAndDock()
		}).SplitGap(0).SplitLimits(ui.SplitLimits{
			FirstMin:  216,
			FirstMax:  360,
			SecondMin: 480,
		}).Fill()
	} else {
		renderCenterAndDock()
	}
}
