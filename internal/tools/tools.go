package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/OpenKodo/kodo/internal/config"
	"github.com/OpenKodo/kodo/internal/gateway"
	"github.com/OpenKodo/kodo/internal/procutil"
	"github.com/OpenKodo/kodo/internal/skills"
)

const (
	maxOutputBytes   = 6144            // Cap tool output to protect KV prefix cache from bloat
	maxReadFileBytes = 5 * 1024 * 1024 // Guard against unbounded memory reads on huge files
)

// ReadCache deduplicates repeated read_file calls on unchanged files within a thread,
// saving 25–40% of redundant input tokens on multi-step coding sessions.
type ReadCache struct {
	mu      sync.Mutex
	entries map[string]readEntry
}

type readEntry struct {
	modTime     time.Time
	size        int64
	approxToken int
}

func NewReadCache() *ReadCache {
	return &ReadCache{entries: map[string]readEntry{}}
}

func (rc *ReadCache) Invalidate(absPath string) {
	if rc == nil {
		return
	}
	rc.mu.Lock()
	defer rc.mu.Unlock()
	for k := range rc.entries {
		if strings.HasPrefix(k, absPath+"|") {
			delete(rc.entries, k)
		}
	}
}

func (rc *ReadCache) Clear() {
	if rc == nil {
		return
	}
	rc.mu.Lock()
	defer rc.mu.Unlock()
	rc.entries = map[string]readEntry{}
}

// ExecResult includes deduplicated token savings and edit diff snippets for timeline rendering.
type ExecResult struct {
	Output      string
	SavedTokens int
	DedupHit    bool
	DiffPath    string
	DiffOld     string
	DiffNew     string
}

type WorkspaceFileInfo struct {
	RelPath string
	Lines   int
	Size    int64
}

// Definitions returns Kodo's core tool surface, keeping schema tokens compact for maximum KV cache hit rate.
func Definitions() []gateway.ToolDef {
	return []gateway.ToolDef{
		{
			Type: "function",
			Function: gateway.FunctionDef{
				Name:        "list_files",
				Description: "List files in a directory inside the workspace.",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"path": map[string]any{"type": "string", "description": "Relative directory path (default '.')"},
					},
				},
			},
		},
		{
			Type: "function",
			Function: gateway.FunctionDef{
				Name:        "read_file",
				Description: "Read a file inside the workspace with optional start/end line range.",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"path":       map[string]any{"type": "string"},
						"start_line": map[string]any{"type": "integer"},
						"end_line":   map[string]any{"type": "integer"},
					},
					"required": []string{"path"},
				},
			},
		},
		{
			Type: "function",
			Function: gateway.FunctionDef{
				Name:        "edit_file",
				Description: "Replace an exact target string in a workspace file with replacement text (or create file if target is empty and file does not exist).",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"path":        map[string]any{"type": "string"},
						"target":      map[string]any{"type": "string"},
						"replacement": map[string]any{"type": "string"},
					},
					"required": []string{"path", "target", "replacement"},
				},
			},
		},
		{
			Type: "function",
			Function: gateway.FunctionDef{
				Name:        "grep_search",
				Description: "Search for a text pattern across workspace files using ripgrep or grep.",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"query": map[string]any{"type": "string"},
						"path":  map[string]any{"type": "string"},
					},
					"required": []string{"query"},
				},
			},
		},
		{
			Type: "function",
			Function: gateway.FunctionDef{
				Name:        "read_skill",
				Description: "Load a local SKILL.md instruction guide by skill name on demand.",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"name": map[string]any{"type": "string"},
					},
					"required": []string{"name"},
				},
			},
		},
		{
			Type: "function",
			Function: gateway.FunctionDef{
				Name:        "run_shell",
				Description: "Run a shell command in the workspace.",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"command": map[string]any{"type": "string"},
					},
					"required": []string{"command"},
				},
			},
		},
		{
			Type: "function",
			Function: gateway.FunctionDef{
				Name:        "ask_user",
				Description: "Ask the user a concise clarifying multiple-choice question when requirements are ambiguous.",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"question": map[string]any{"type": "string", "description": "Concise question for the user"},
						"options": map[string]any{
							"type":        "array",
							"items":       map[string]any{"type": "string"},
							"description": "2 to 4 short choices",
						},
					},
					"required": []string{"question"},
				},
			},
		},
		{
			Type: "function",
			Function: gateway.FunctionDef{
				Name:        "spawn_subagent",
				Description: "Delegate a focused read-only research or code-analysis task to a fast parallel sub-agent running on Economy model. Multiple calls in one turn run concurrently.",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"role": map[string]any{"type": "string", "description": "Short role name, e.g. 'API Researcher'"},
						"task": map[string]any{"type": "string", "description": "Exact question and files/areas to inspect"},
					},
					"required": []string{"role", "task"},
				},
			},
		},
		{
			Type: "function",
			Function: gateway.FunctionDef{
				Name:        "save_memory",
				Description: "Save a durable user preference or project fact to Kodo's local cross-session memory (~/.kodo/MEMORY.md).",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"scope":   map[string]any{"type": "string", "description": "'global' or project folder name"},
						"content": map[string]any{"type": "string", "description": "Concise 1-sentence fact or preference"},
					},
					"required": []string{"content"},
				},
			},
		},
		{
			Type: "function",
			Function: gateway.FunctionDef{
				Name:        "recall_memory",
				Description: "Search Kodo's local cross-session memory for stored preferences or project facts.",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"query": map[string]any{"type": "string"},
					},
				},
			},
		},
		{
			Type: "function",
			Function: gateway.FunctionDef{
				Name:        "browser_open",
				Description: "Open a URL in Kodo's built-in interactive Browser tab so the user can watch and the agent can inspect it.",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"url": map[string]any{"type": "string"},
					},
					"required": []string{"url"},
				},
			},
		},
		{
			Type: "function",
			Function: gateway.FunctionDef{
				Name:        "browser_read",
				Description: "Read the visible text and title of the current page open in Kodo's built-in Browser tab.",
				Parameters: map[string]any{
					"type":       "object",
					"properties": map[string]any{},
				},
			},
		},
		{
			Type: "function",
			Function: gateway.FunctionDef{
				Name:        "browser_screenshot",
				Description: "Capture a PNG screenshot of the current page in Kodo's built-in Browser tab so you can visually inspect layout, spacing, alignment, and contrast.",
				Parameters: map[string]any{
					"type":       "object",
					"properties": map[string]any{},
				},
			},
		},
		{
			Type: "function",
			Function: gateway.FunctionDef{
				Name:        "generate_image",
				Description: "Generate a UI asset, hero illustration, icon, or mockup using an OpenKodo Image Model (/v1/images/generations) and save it directly into the workspace.",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"prompt":      map[string]any{"type": "string", "description": "Detailed visual prompt describing style, subject, composition, and lighting"},
						"output_path": map[string]any{"type": "string", "description": "Relative workspace path to save PNG (e.g. 'public/assets/hero.png')"},
						"model":       map[string]any{"type": "string", "description": "Optional image model ID from synced catalog"},
						"size":        map[string]any{"type": "string", "description": "Optional resolution: '1024x1024', '1536x1024', or '1024x1536'"},
					},
					"required": []string{"prompt"},
				},
			},
		},
		{
			Type: "function",
			Function: gateway.FunctionDef{
				Name:        "generate_video",
				Description: "Generate an MP4 motion asset, product demo clip, or background loop using an OpenKodo Video Model (/v1/videos) and save it directly into the workspace.",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"prompt":      map[string]any{"type": "string", "description": "Detailed motion & visual prompt"},
						"output_path": map[string]any{"type": "string", "description": "Relative workspace path to save MP4 (e.g. 'public/assets/demo.mp4')"},
						"model":       map[string]any{"type": "string", "description": "Optional video model ID from synced catalog"},
						"seconds":     map[string]any{"type": "integer", "description": "Clip duration in seconds (default 5)"},
						"resolution":  map[string]any{"type": "string", "description": "'720p' (default) or '1080p'"},
					},
					"required": []string{"prompt"},
				},
			},
		},
	}
}

// IsReadOnlyTool reports whether name is part of the safe read-only tool subset used by sub-agents.
func IsReadOnlyTool(name string) bool {
	switch name {
	case "list_files", "read_file", "grep_search", "read_skill":
		return true
	}
	return false
}

// ReadOnlyDefinitions returns the safe read-only tool subset for parallel sub-agents.
func ReadOnlyDefinitions() []gateway.ToolDef {
	all := Definitions()
	var out []gateway.ToolDef
	for _, d := range all {
		if IsReadOnlyTool(d.Function.Name) {
			out = append(out, d)
		}
	}
	return out
}

// ListWorkspaceFilesDetailed includes file line counts for the Composer @ Reference Popover.
func ListWorkspaceFilesDetailed(root string, query string, maxResults int) []WorkspaceFileInfo {
	if maxResults <= 0 {
		maxResults = 40
	}
	if strings.TrimSpace(root) == "" {
		return nil
	}
	q := strings.ToLower(strings.TrimSpace(query))
	var results []WorkspaceFileInfo
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		name := d.Name()
		if d.IsDir() {
			if name == ".git" || name == "node_modules" || name == "dist" || name == "bin" || name == ".kodo-worktrees" || name == "target" || (strings.HasPrefix(name, ".") && p != root) {
				return filepath.SkipDir
			}
			rel, _ := filepath.Rel(root, p)
			if strings.Count(rel, string(filepath.Separator)) >= 4 {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return nil
		}
		if q == "" || strings.Contains(strings.ToLower(rel), q) {
			var sz int64
			lines := 0
			if info, err := d.Info(); err == nil {
				sz = info.Size()
				if sz > 0 && sz <= 256*1024 {
					if data, err := os.ReadFile(p); err == nil && bytes.IndexByte(data, 0) < 0 {
						lines = bytes.Count(data, []byte{'\n'}) + 1
					}
				}
			}
			results = append(results, WorkspaceFileInfo{
				RelPath: rel,
				Lines:   lines,
				Size:    sz,
			})
			if len(results) >= maxResults {
				return filepath.SkipAll
			}
		}
		return nil
	})
	return results
}

// ExtractCommandPrefix returns a clean 1–3 token prefix (e.g. "pnpm exec vitest", "npm run build", "cargo build")
// for Option 2 ("Yes, and don't ask again for '<prefix>' in this project").
// Compound, piped, redirected, or shell-expanding commands return "" so unsafe prefixes cannot be allowlisted.
func ExtractCommandPrefix(cmd string) string {
	fields, ok := config.TokenizeSingleCommand(cmd)
	if !ok || len(fields) == 0 || config.HasDangerousCommandFlags(fields) {
		return ""
	}
	if len(fields) == 1 {
		if !config.IsValidAllowlistPrefix(fields[0]) {
			return ""
		}
		return fields[0]
	}
	second := strings.ToLower(fields[1])
	var candidate string
	if (second == "run" || second == "exec" || second == "dlx" || second == "x") && len(fields) >= 3 && !strings.HasPrefix(fields[2], "-") {
		candidate = fields[0] + " " + fields[1] + " " + fields[2]
	} else if strings.HasPrefix(fields[1], "-") {
		candidate = fields[0]
	} else {
		candidate = fields[0] + " " + fields[1]
	}
	if !config.IsValidAllowlistPrefix(candidate) {
		return ""
	}
	return candidate
}

// NeedsApproval evaluates whether a tool call requires user confirmation under the active autonomy mode.
func NeedsApproval(autonomyMode, toolName, argsJSON string) bool {
	if toolName != "run_shell" {
		return false
	}
	switch strings.ToLower(autonomyMode) {
	case "turbo":
		return false
	case "ask":
		return true
	default: // "auto"
		var a struct {
			Command string `json:"command"`
		}
		_ = json.Unmarshal([]byte(argsJSON), &a)
		return !IsSafeReadOrTestCommand(a.Command)
	}
}

var smartAutoSafePrefixes = []string{
	"go test", "go build", "go vet", "go doc", "go list", "go version",
	"git status", "git diff", "git log", "git branch", "git show", "git rev-parse",
	"ls", "pwd", "cat", "head", "tail", "wc", "rg", "grep", "find", "which", "uname",
	"npm test", "npm run build", "npm run lint", "pnpm test", "pnpm build", "pnpm lint",
	"bun test", "node --test", "vitest", "pytest", "hyperfine",
	"cargo test", "cargo check", "cargo bench", "make test", "make build",
}

// IsSafeReadOrTestCommand returns true only for single, metacharacter-free, non-destructive inspection,
// build, and test commands without dangerous flags or out-of-workspace file operands.
func IsSafeReadOrTestCommand(cmd string) bool {
	return config.IsSafeAllowlistedCommand(cmd, smartAutoSafePrefixes)
}

// Execute runs a tool safely scoped to workspaceRoot, deduplicating unchanged reads and truncating output.
func Execute(ctx context.Context, workspaceRoot string, rc *ReadCache, name, argsJSON string) (ExecResult, error) {
	var args map[string]any
	if strings.TrimSpace(argsJSON) != "" {
		if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
			return ExecResult{}, fmt.Errorf("invalid tool arguments: %w", err)
		}
	}
	if args == nil {
		args = map[string]any{}
	}

	switch name {
	case "list_files":
		out, err := execListFiles(workspaceRoot, strArg(args, "path", "."))
		return ExecResult{Output: truncateHeadTail(out, maxOutputBytes)}, err
	case "read_file":
		return execReadFile(workspaceRoot, rc, strArg(args, "path", ""), intArg(args, "start_line", 1), intArg(args, "end_line", 250))
	case "edit_file":
		rel := strArg(args, "path", "")
		target := strArg(args, "target", "")
		repl := strArg(args, "replacement", "")
		out, absPath, err := execEditFile(workspaceRoot, rel, target, repl)
		if err == nil {
			rc.Invalidate(absPath)
		}
		return ExecResult{
			Output:   out,
			DiffPath: rel,
			DiffOld:  target,
			DiffNew:  repl,
		}, err
	case "grep_search":
		out, err := execGrep(ctx, workspaceRoot, strArg(args, "query", ""), strArg(args, "path", "."))
		return ExecResult{Output: truncateHeadTail(out, maxOutputBytes)}, err
	case "read_skill":
		out, err := execReadSkill(workspaceRoot, strArg(args, "name", ""))
		return ExecResult{Output: truncateHeadTail(out, maxOutputBytes)}, err
	case "run_shell":
		out, err := execShell(ctx, workspaceRoot, strArg(args, "command", ""))
		return ExecResult{Output: truncateHeadTail(out, maxOutputBytes)}, err
	default:
		return ExecResult{}, fmt.Errorf("unknown tool: %s", name)
	}
}

func safePath(root, rel string) (string, error) {
	if rel == "" {
		rel = "."
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	realRoot, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		return "", fmt.Errorf("invalid workspace root: %w", err)
	}

	var target string
	if filepath.IsAbs(rel) {
		cleanRel := filepath.Clean(rel)
		// Remap alias prefixes (e.g. macOS /var -> /private/var) when caller passes an absolute path under absRoot.
		if cleanRel == absRoot {
			target = realRoot
		} else if strings.HasPrefix(cleanRel, absRoot+string(filepath.Separator)) {
			target = filepath.Join(realRoot, strings.TrimPrefix(cleanRel, absRoot+string(filepath.Separator)))
		} else {
			target = cleanRel
		}
	} else {
		target = filepath.Join(realRoot, rel)
	}
	target, err = filepath.Abs(target)
	if err != nil {
		return "", err
	}
	if !isWithinBoundary(realRoot, target) {
		return "", errors.New("path escapes workspace boundary")
	}

	// Walk up from target to the deepest existing filesystem entry, rejecting dangling symlinks
	// and verifying the canonical resolved ancestor stays strictly inside realRoot.
	cur := target
	var missing []string
	for {
		info, lerr := os.Lstat(cur)
		if lerr == nil {
			resolved, rerr := filepath.EvalSymlinks(cur)
			if rerr != nil {
				if info.Mode()&os.ModeSymlink != 0 {
					return "", errors.New("dangling symlink escapes workspace boundary")
				}
				return "", rerr
			}
			if !isWithinBoundary(realRoot, resolved) {
				return "", errors.New("path escapes workspace boundary via symlink")
			}
			for i := len(missing) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, missing[i])
			}
			if !isWithinBoundary(realRoot, resolved) {
				return "", errors.New("path escapes workspace boundary")
			}
			return resolved, nil
		}
		if !os.IsNotExist(lerr) {
			return "", lerr
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", errors.New("path escapes workspace boundary")
		}
		missing = append(missing, filepath.Base(cur))
		cur = parent
	}
}

func isWithinBoundary(realRoot, candidate string) bool {
	realRoot = filepath.Clean(realRoot)
	candidate = filepath.Clean(candidate)
	return candidate == realRoot || strings.HasPrefix(candidate, realRoot+string(filepath.Separator))
}

func execListFiles(root, rel string) (string, error) {
	p, err := safePath(root, rel)
	if err != nil {
		return "", err
	}
	entries, err := os.ReadDir(p)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	count := 0
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") && e.Name() != ".env.example" {
			continue
		}
		if e.IsDir() {
			b.WriteString(e.Name() + "/\n")
		} else {
			b.WriteString(e.Name() + "\n")
		}
		count++
		if count >= 120 {
			b.WriteString("... (more entries omitted)\n")
			break
		}
	}
	return b.String(), nil
}

func execReadFile(root string, rc *ReadCache, rel string, startLine, endLine int) (ExecResult, error) {
	p, err := safePath(root, rel)
	if err != nil {
		return ExecResult{}, err
	}
	info, err := os.Stat(p)
	if err != nil {
		return ExecResult{}, err
	}
	if info.IsDir() {
		return ExecResult{}, errors.New("path is a directory; use list_files instead")
	}
	if info.Size() > maxReadFileBytes {
		return ExecResult{}, fmt.Errorf("file too large (%d bytes > %d bytes limit); read smaller files or use grep_search/run_shell", info.Size(), maxReadFileBytes)
	}

	key := fmt.Sprintf("%s|%d|%d", p, startLine, endLine)
	if rc != nil {
		rc.mu.Lock()
		if prev, ok := rc.entries[key]; ok && prev.modTime.Equal(info.ModTime()) && prev.size == info.Size() {
			rc.mu.Unlock()
			return ExecResult{
				Output:      fmt.Sprintf("[Kodo Dedup: %s (L%d-L%d) is unchanged since previous read in this session — refer to prior content. Saved ~%d tokens]", rel, startLine, endLine, prev.approxToken),
				SavedTokens: prev.approxToken,
				DedupHit:    true,
			}, nil
		}
		rc.mu.Unlock()
	}

	data, err := os.ReadFile(p)
	if err != nil {
		return ExecResult{}, err
	}
	sampleLen := len(data)
	if sampleLen > 8192 {
		sampleLen = 8192
	}
	if bytes.IndexByte(data[:sampleLen], 0) >= 0 {
		return ExecResult{}, fmt.Errorf("cannot read binary file %s", rel)
	}
	lines := strings.Split(string(data), "\n")
	if startLine < 1 {
		startLine = 1
	}
	if endLine <= 0 || endLine > len(lines) {
		endLine = len(lines)
	}
	if startLine > len(lines) {
		return ExecResult{}, nil
	}
	var b strings.Builder
	for i := startLine - 1; i < endLine; i++ {
		fmt.Fprintf(&b, "%4d | %s\n", i+1, lines[i])
	}
	out := truncateHeadTail(b.String(), maxOutputBytes)
	approxTok := len(out) / 4
	if approxTok < 1 {
		approxTok = 1
	}

	if rc != nil {
		rc.mu.Lock()
		rc.entries[key] = readEntry{
			modTime:     info.ModTime(),
			size:        info.Size(),
			approxToken: approxTok,
		}
		rc.mu.Unlock()
	}

	return ExecResult{Output: out}, nil
}

func execEditFile(root, rel, target, replacement string) (string, string, error) {
	p, err := safePath(root, rel)
	if err != nil {
		return "", "", err
	}
	data, err := os.ReadFile(p)
	if err != nil {
		if os.IsNotExist(err) && target == "" {
			if mkErr := os.MkdirAll(filepath.Dir(p), 0o755); mkErr != nil {
				return "", "", mkErr
			}
			if wErr := os.WriteFile(p, []byte(replacement), 0o644); wErr != nil {
				return "", "", wErr
			}
			return fmt.Sprintf("created %s successfully", rel), p, nil
		}
		return "", "", err
	}
	src := string(data)
	if target == "" || !strings.Contains(src, target) {
		return "", "", errors.New("target snippet not found in file")
	}
	if count := strings.Count(src, target); count > 1 {
		return "", "", fmt.Errorf("target snippet matched %d locations in %s; include more surrounding context to make it unique", count, rel)
	}
	mode := os.FileMode(0o644)
	if info, statErr := os.Stat(p); statErr == nil {
		mode = info.Mode().Perm()
	}
	updated := strings.Replace(src, target, replacement, 1)
	if err := os.WriteFile(p, []byte(updated), mode); err != nil {
		return "", "", err
	}
	return fmt.Sprintf("edited %s successfully", rel), p, nil
}

func execGrep(ctx context.Context, root, query, rel string) (string, error) {
	if query == "" {
		return "", errors.New("empty grep query")
	}
	p, err := safePath(root, rel)
	if err != nil {
		return "", err
	}
	tctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	if _, err := exec.LookPath("rg"); err == nil {
		cmd := exec.CommandContext(tctx, "rg", "-n", "--max-count", "40", "-e", query, "--", p)
		procutil.HideWindow(cmd)
		buf := NewBoundedHeadTailBuffer(maxOutputBytes * 2)
		cmd.Stdout = buf
		cmd.Stderr = buf
		runErr := cmd.Run()
		out := buf.String()
		if runErr == nil {
			if strings.TrimSpace(out) == "" {
				return "no matches found", nil
			}
			return out, nil
		}
		var ee *exec.ExitError
		if errors.As(runErr, &ee) && ee.ExitCode() == 1 && strings.TrimSpace(out) == "" {
			return "no matches found", nil
		}
		if tctx.Err() != nil {
			return "", fmt.Errorf("grep_search timed out or cancelled: %w", tctx.Err())
		}
		if trimmed := strings.TrimSpace(out); trimmed != "" {
			return "", fmt.Errorf("grep_search failed (%v): %s", runErr, trimmed)
		}
		return "", fmt.Errorf("grep_search failed: %w", runErr)
	}

	return execGrepPureGo(tctx, p, query)
}

func execGrepPureGo(ctx context.Context, targetPath, query string) (string, error) {
	re, err := regexp.Compile(query)
	if err != nil {
		return "", fmt.Errorf("invalid search pattern: %w", err)
	}
	info, err := os.Stat(targetPath)
	if err != nil {
		return "", err
	}

	const (
		maxFileSize     = 2 * 1024 * 1024
		maxPerFileMatch = 40
		maxTotalMatches = 200
	)
	var b strings.Builder
	totalMatches := 0

	scanFile := func(fp string, singleFile bool) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		fi, statErr := os.Stat(fp)
		if statErr != nil || fi.IsDir() || fi.Size() > maxFileSize {
			return nil
		}
		data, readErr := os.ReadFile(fp)
		if readErr != nil {
			return nil
		}
		sampleLen := len(data)
		if sampleLen > 8192 {
			sampleLen = 8192
		}
		if bytes.IndexByte(data[:sampleLen], 0) >= 0 {
			return nil
		}
		lines := bytes.Split(data, []byte{'\n'})
		perFile := 0
		for idx, rawLine := range lines {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			line := strings.TrimSuffix(string(rawLine), "\r")
			if re.MatchString(line) {
				if singleFile {
					fmt.Fprintf(&b, "%d:%s\n", idx+1, line)
				} else {
					fmt.Fprintf(&b, "%s:%d:%s\n", fp, idx+1, line)
				}
				perFile++
				totalMatches++
				if perFile >= maxPerFileMatch || totalMatches >= maxTotalMatches {
					break
				}
			}
		}
		return nil
	}

	if !info.IsDir() {
		if err := scanFile(targetPath, true); err != nil {
			return "", err
		}
	} else {
		walkErr := filepath.WalkDir(targetPath, func(fp string, d fs.DirEntry, werr error) error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if werr != nil {
				return nil
			}
			name := d.Name()
			if d.IsDir() {
				if fp != targetPath && (name == ".git" || name == "node_modules" || name == "dist" || name == "bin" || name == ".kodo-worktrees" || name == "target") {
					return filepath.SkipDir
				}
				return nil
			}
			if err := scanFile(fp, false); err != nil {
				return err
			}
			if totalMatches >= maxTotalMatches {
				return filepath.SkipAll
			}
			return nil
		})
		if walkErr != nil && !errors.Is(walkErr, filepath.SkipAll) {
			return "", walkErr
		}
	}

	if totalMatches == 0 {
		return "no matches found", nil
	}
	return b.String(), nil
}

func execReadSkill(root, name string) (string, error) {
	for _, sk := range skills.Discover(root) {
		if strings.EqualFold(sk.Name, name) {
			data, err := os.ReadFile(sk.Path)
			if err != nil {
				return "", err
			}
			return string(data), nil
		}
	}
	return "", fmt.Errorf("skill %q not found", name)
}

// ShellCommand builds a platform-appropriate shell invocation (cmd.exe /C on Windows, /bin/sh -c on Unix)
// isolated in its own process group so timeouts and cancellations reap all descendant processes.
func ShellCommand(ctx context.Context, command string) *exec.Cmd {
	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		comspec := os.Getenv("COMSPEC")
		if strings.TrimSpace(comspec) == "" {
			comspec = "cmd.exe"
		}
		cmd = exec.CommandContext(ctx, comspec, "/C", command)
	} else {
		cmd = exec.CommandContext(ctx, "/bin/sh", "-c", command)
	}
	configureProcessGroup(cmd)
	return cmd
}

func execShell(ctx context.Context, root, command string) (string, error) {
	if strings.TrimSpace(command) == "" {
		return "", errors.New("empty command")
	}
	tctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	cmd := ShellCommand(tctx, command)
	cmd.Dir = root
	buf := NewBoundedHeadTailBuffer(maxOutputBytes)
	cmd.Stdout = buf
	cmd.Stderr = buf
	err := cmd.Run()
	return buf.String(), err
}

func truncateHeadTail(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	head := limit * 2 / 3
	tail := limit - head
	return s[:head] + fmt.Sprintf("\n... [%d bytes omitted to preserve KV cache] ...\n", len(s)-limit) + s[len(s)-tail:]
}

func strArg(m map[string]any, key, def string) string {
	if v, ok := m[key].(string); ok {
		return v
	}
	return def
}

func intArg(m map[string]any, key string, def int) int {
	if v, ok := m[key].(float64); ok {
		return int(v)
	}
	return def
}
