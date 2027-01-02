package kodoui

import (
	"context"
	"encoding/json"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/OpenKodo/kodo/internal/agent"
	"github.com/OpenKodo/kodo/internal/config"
	"github.com/OpenKodo/kodo/internal/gateway"
	"github.com/OpenKodo/kodo/internal/memory"
	"github.com/OpenKodo/kodo/internal/router"
	"github.com/OpenKodo/kodo/internal/skills"
	"github.com/OpenKodo/kodo/internal/store"
	"github.com/OpenKodo/kodo/internal/terminal"
	"github.com/OpenKodo/kodo/internal/tools"
	"github.com/OpenKodo/kodo/internal/worktree"
	"github.com/egoist/mygo/ui"
)

func TestIntentClassificationAndVerificationProtocols(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if got := router.ClassifyIntent("debug panic in worker"); got != "debug" {
		t.Fatalf("expected debug intent, got %s", got)
	}
	if !strings.Contains(router.ProtocolBrief("debug"), "Reproduce") {
		t.Fatal("expected debug protocol brief to require reproduction")
	}
	if got := router.ClassifyIntent("optimize latency and run benchmark"); got != "optimize" {
		t.Fatalf("expected optimize intent, got %s", got)
	}
	if !strings.Contains(router.ProtocolBrief("optimize"), "baseline benchmark") {
		t.Fatal("expected optimize protocol brief to require baseline benchmark")
	}
	if got := router.ClassifyIntent("fix responsive CSS layout alignment"); got != "layout" {
		t.Fatalf("expected layout intent, got %s", got)
	}
	if router.ProtocolBrief("general") != "" {
		t.Fatal("expected empty protocol brief for general intent")
	}
}

func TestReadFileDedupCache(t *testing.T) {
	dir := t.TempDir()
	sample := filepath.Join(dir, "main.go")
	if err := os.WriteFile(sample, []byte("package main\nfunc main() { println(\"hello kodo\") }\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	rc := tools.NewReadCache()
	// First read: full content
	r1, err := tools.Execute(context.Background(), dir, rc, "read_file", `{"path":"main.go"}`)
	if err != nil || r1.DedupHit {
		t.Fatalf("expected fresh read on first call, got err=%v dedup=%v", err, r1.DedupHit)
	}
	// Second read (unchanged): dedup hit saving tokens
	r2, err := tools.Execute(context.Background(), dir, rc, "read_file", `{"path":"main.go"}`)
	if err != nil || !r2.DedupHit || r2.SavedTokens <= 0 || !strings.Contains(r2.Output, "Kodo Dedup") {
		t.Fatalf("expected dedup hit on second unchanged read, got %+v err=%v", r2, err)
	}
	// After edit_file: cache invalidated -> fresh read
	if _, err := tools.Execute(context.Background(), dir, rc, "edit_file", `{"path":"main.go","target":"hello kodo","replacement":"hello 2027"}`); err != nil {
		t.Fatal(err)
	}
	r3, err := tools.Execute(context.Background(), dir, rc, "read_file", `{"path":"main.go"}`)
	if err != nil || r3.DedupHit || !strings.Contains(r3.Output, "hello 2027") {
		t.Fatalf("expected fresh read after edit invalidation, got %+v err=%v", r3, err)
	}
}

func TestSessionStoreAndSkillsDiscovery(t *testing.T) {
	dir := t.TempDir()
	st := &store.SessionStore{Path: filepath.Join(dir, "sessions.json")}
	in := map[string]string{"active_id": "main"}
	if err := st.Save(in); err != nil {
		t.Fatal(err)
	}
	var out map[string]string
	if err := st.Load(&out); err != nil || out["active_id"] != "main" {
		t.Fatalf("store round-trip failed: %v %v", out, err)
	}

	skillDir := filepath.Join(dir, ".agents", "skills", "kodo-bench")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: kodo-bench\ndescription: Benchmark KV prefix cache hit rate\n---\n# Guide\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	found := skills.Discover(dir)
	matched := false
	for _, sk := range found {
		if sk.Name == "kodo-bench" {
			matched = true
		}
	}
	if !matched {
		t.Fatalf("expected to discover kodo-bench skill in %s", dir)
	}
}

func TestAutonomyPolicyAndSafeCommands(t *testing.T) {
	// Turbo never blocks
	if tools.NeedsApproval("turbo", "run_shell", `{"command":"rm -rf tmp"}`) {
		t.Fatal("turbo mode must not require approval")
	}
	// Ask always blocks run_shell
	if !tools.NeedsApproval("ask", "run_shell", `{"command":"go test ./..."}`) {
		t.Fatal("ask mode must require approval for run_shell")
	}
	// Auto allows safe tests/builds/git-inspect, blocks destructive/push
	if tools.NeedsApproval("auto", "run_shell", `{"command":"go test -race ./..."}`) {
		t.Fatal("auto mode should auto-approve go test")
	}
	if !tools.NeedsApproval("auto", "run_shell", `{"command":"git push origin main"}`) {
		t.Fatal("auto mode must block git push")
	}
	if !tools.NeedsApproval("auto", "run_shell", `{"command":"rm -rf /tmp/foo"}`) {
		t.Fatal("auto mode must block rm -rf")
	}
}

func TestSideBySideDiffAndMultimodalAndPTY(t *testing.T) {
	// 1. Side-by-Side diff pairing
	sampleDiff := "diff --git a/main.go b/main.go\n--- a/main.go\n+++ b/main.go\n@@ -10,3 +10,4 @@\n func main() {\n-  oldCall()\n+  newCall()\n+  verify()\n }\n"
	parsed := worktree.ParseUnifiedString(sampleDiff)
	if len(parsed) != 1 || parsed[0].Insertions != 2 || parsed[0].Deletions != 1 {
		t.Fatalf("unexpected diff parse: %+v", parsed)
	}

	// 2. Multimodal image_url message JSON marshaling
	msg := gateway.Message{
		Role: "user",
		Parts: []gateway.ContentPart{
			{Type: "text", Text: "describe this screenshot"},
			{Type: "image_url", ImageURL: &gateway.ImageURL{URL: "data:image/png;base64,iVBOR"}},
		},
	}
	raw, err := json.Marshal(msg)
	if err != nil || !strings.Contains(string(raw), `"image_url"`) {
		t.Fatalf("multimodal marshal failed: %s %v", string(raw), err)
	}

	// 3. Real persistent PTY shell bound to temp dir
	dir := t.TempDir()
	sess, err := terminal.Start(dir, nil)
	if err != nil {
		t.Fatalf("pty start failed: %v", err)
	}
	defer sess.Close()
	if err := sess.WriteCommand("echo KODO_PTY_OK"); err != nil {
		t.Fatalf("pty write failed: %v", err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(sess.Output(), "KODO_PTY_OK") {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if !strings.Contains(sess.Output(), "KODO_PTY_OK") {
		t.Fatalf("expected KODO_PTY_OK in PTY output, got: %q", sess.Output())
	}
}

func TestMultiTurnStreamingAutoScrollInteractive(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cfg := config.Default()
	engine := agent.NewEngine(cfg, nil)
	defer engine.CloseAll()
	th := engine.ActiveThread()
	th.Turns = nil

	app := NewApp(engine)
	tt := ui.NewTester(app.Render, 1280, 800)

	// Simulate 3 turns of streaming chunks across 30 frames
	for turnIdx := 1; turnIdx <= 3; turnIdx++ {
		turn := &agent.Turn{
			UserPrompt: "Multi-turn streaming stress test turn",
			Model:      "kodo-coder",
			TierLabel:  "Kodo Coder",
		}
		th.Turns = append(th.Turns, turn)
		th.Status = agent.StatusWorking
		for chunk := 0; chunk < 10; chunk++ {
			turn.AssistantText += "\n- Streaming line with `code` and **bold** verification output.\n"
			tt.Frame()
		}
		th.Status = agent.StatusDone
		tt.Frame()
	}

	sc, pinned := app.scrollFor(th.ID)
	if !pinned {
		t.Fatalf("expected timeline to stay pinned during 3-turn streaming")
	}
	if sc.MaxY <= 200 {
		t.Fatalf("expected scrollable overflow after 3 long turns, got MaxY=%.1f", sc.MaxY)
	}
	if sc.Y != sc.MaxY {
		t.Fatalf("expected auto-scroll locked to bottom (Y==MaxY), got Y=%.1f MaxY=%.1f", sc.Y, sc.MaxY)
	}

	// Simulate user scrolling UP with trackpad/mouse wheel
	tt.Move(600, 320)
	tt.Scroll(600, 320, 0, -250)
	tt.Frame()
	savedY := sc.Y
	if savedY >= sc.MaxY-24 {
		t.Fatalf("expected user wheel scroll-up to move Y above bottom, got Y=%.1f MaxY=%.1f", savedY, sc.MaxY)
	}

	// Stream more tokens while user is scrolled up: MUST NOT hijack user's scroll position!
	lastTurn := th.Turns[len(th.Turns)-1]
	lastTurn.AssistantText += "\n### Extra streamed block\nMore lines arriving while reading history.\n\n- Line A\n- Line B\n- Line C\n"
	tt.Frame()
	if sc.Y != savedY {
		t.Fatalf("expected scrolled-up position %.1f to be preserved during streaming, got %.1f", savedY, sc.Y)
	}
	if !tt.HasText("↓ Jump to latest") {
		t.Fatalf("expected '↓ Jump to latest' button to appear when scrolled up")
	}

	// Click '↓ Jump to latest' -> must re-pin and jump to exact bottom!
	if err := tt.Click("↓ Jump to latest"); err != nil {
		t.Fatalf("failed to click Jump to latest: %v", err)
	}
	tt.Frame()
	if sc.Y != sc.MaxY {
		t.Fatalf("expected clicking 'Jump to latest' to snap to bottom, got Y=%.1f MaxY=%.1f", sc.Y, sc.MaxY)
	}
}

func TestMarkdownImageAndVideoParsing(t *testing.T) {
	dir := t.TempDir()
	// Create a valid 2x2 PNG file
	imgPath := filepath.Join(dir, "preview.png")
	f, err := os.Create(imgPath)
	if err != nil {
		t.Fatal(err)
	}
	_ = png.Encode(f, image.NewRGBA(image.Rect(0, 0, 16, 16)))
	f.Close()

	md := "### Visual Output\n![Rendered Preview](preview.png)\n[Demo Recording](demo.mp4)\n"
	chunks := splitMarkdownMediaChunks(md)
	mediaCount := 0
	for _, ch := range chunks {
		if ch.isMedia {
			mediaCount++
		}
	}
	if mediaCount != 2 {
		t.Fatalf("expected 2 media blocks (image + video), got %d", mediaCount)
	}

	mc := NewMediaCache(nil)
	defer mc.Close()
	entry := mc.Get(dir, "preview.png")
	if entry.kind != mediaBitmap || entry.bitmap == nil {
		t.Fatalf("expected decoded GPU bitmap for preview.png, got kind=%v err=%s", entry.kind, entry.errMsg)
	}
}

func TestMemoryStoreAndANSIColorParsing(t *testing.T) {
	dir := t.TempDir()
	ms := memory.NewAt(dir)
	e := ms.Add("kodo", "Always use CGO_ENABLED=0 and OpenKodo monochrome tokens")
	if e.ID == "" || len(ms.List()) != 1 {
		t.Fatalf("expected 1 stored memory, got %+v", ms.List())
	}
	if brief := ms.RelevantBrief("/tmp/kodo", 5); !strings.Contains(brief, "CGO_ENABLED=0") {
		t.Fatalf("expected memory brief to include stored fact, got: %s", brief)
	}
	if _, err := os.Stat(filepath.Join(dir, "MEMORY.md")); err != nil {
		t.Fatalf("expected human-readable MEMORY.md mirror: %v", err)
	}
	if !ms.Delete(e.ID) || len(ms.List()) != 0 {
		t.Fatal("expected memory delete to remove item")
	}

	spans := terminal.ParseANSI("\x1b[1;32mPASS\x1b[0m ok \x1b[31mFAIL\x1b[0m")
	if len(spans) < 3 || spans[0].Color != 32 || !spans[0].Bold || spans[0].Text != "PASS" {
		t.Fatalf("unexpected ANSI spans: %+v", spans)
	}
}

func TestIntentProtocolsAndSmartAutoBenchmarks(t *testing.T) {
	if got := router.ClassifyIntent("debug panic in worker"); got != "debug" {
		t.Fatalf("expected debug intent, got %s", got)
	}
	if got := router.ClassifyIntent("optimize latency and run benchmark"); got != "optimize" {
		t.Fatalf("expected optimize intent, got %s", got)
	}
	if got := router.ClassifyIntent("fix responsive CSS layout alignment"); got != "layout" {
		t.Fatalf("expected layout intent, got %s", got)
	}
	// Benchmark commands auto-approved in Smart Auto mode
	if tools.NeedsApproval("auto", "run_shell", `{"command":"go test -bench=. -benchmem ./internal/router"}`) {
		t.Fatal("auto mode should allow go test -bench")
	}
}

func TestGPURenderDarkAndLightMVP(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cfg := config.Default()
	cfg.AutonomyMode = "turbo"
	engine := agent.NewEngine(cfg, nil)
	th := engine.ActiveThread()
	th.TotalPromptTok = 84000
	th.TotalCachedTok = 73000
	th.TotalDedupSaved = 14200
	th.LiveTPS = 148
	th.LiveTTFT = 240 * time.Millisecond
	th.TerminalLog = []agent.TerminalEntry{
		{Command: "go test -v ./internal/router", Output: "PASS ok github.com/OpenKodo/kodo/internal/router 0.014s", ExitCode: 0, Duration: 14 * time.Millisecond},
	}
	th.Turns = []*agent.Turn{
		{
			UserPrompt:    "Verify idempotency on POST /api/events/order and add a Go unit test.",
			AttachedFiles: []string{"internal/order/handler.go"},
			Model:         "kodo-coder",
			TierLabel:     "Kodo Coder",
			RouteReason:   "KV-prefix pinned",
			TTFT:          240 * time.Millisecond,
			LiveTPS:       148,
			PromptTokens:  12400,
			CachedTokens:  10800,
			Traces: []agent.TraceItem{
				{Verb: "spawn_subagent", Target: "Order Auditor", Meta: "subagent · 620ms"},
				{Verb: "read_file", Target: "internal/order/handler.go", Meta: "dedup -1420 tok", DedupHit: true},
				{Verb: "run_shell", Target: "go test -race ./internal/order", Meta: "1410ms", Output: "PASS TestOrderEventIdempotency (0.42s)"},
			},
			AssistantText: "### Summary\nWrapped `HandleOrderEvent` in a **serializable transaction** with `ON CONFLICT DO NOTHING` so retries are *strictly idempotent*.\n\n- Added unique constraint on `(source, event_id)`\n- Verified concurrent retries return `200 OK` without duplicate state transitions\n\n```go\ninserted, err := s.recordEventTx(ctx, tx, \"orders\", evt.ID)\nif err != nil || !inserted { return err }\n```",
		},
	}

	app := NewApp(engine)
	app.ComposerText = ""
	app.ShowTerminal = false
	defer engine.CloseAll()

	// Dark mode snapshot
	imgDark := ui.Render(app.Render, 1280, 800, 1.0)
	if imgDark == nil {
		t.Fatal("dark render returned nil")
	}
	savePNG(t, filepath.Join(os.TempDir(), "kodo-mvp-dark.png"), imgDark)

	// Light mode snapshot
	app.Dark = false
	imgLight := ui.Render(app.Render, 1280, 800, 1.0)
	if imgLight == nil {
		t.Fatal("light render returned nil")
	}
	savePNG(t, filepath.Join(os.TempDir(), "kodo-mvp-light.png"), imgLight)
}

func savePNG(t *testing.T, path string, img *image.RGBA) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := png.Encode(f, img); err != nil {
		t.Fatal(err)
	}
}

func TestCachedWorkspaceFiles(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "alpha.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := config.Default()
	cfg.Workspace = ws
	engine := agent.NewEngine(cfg, nil)
	defer engine.CloseAll()
	app := NewApp(engine)

	got := app.cachedWorkspaceFiles(ws, "", 10)
	if len(got) != 1 || got[0].RelPath != "alpha.go" {
		t.Fatalf("expected [alpha.go], got %+v", got)
	}

	// Add another file; within TTL the cached slice should be served without re-walking.
	if err := os.WriteFile(filepath.Join(ws, "beta.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cached := app.cachedWorkspaceFiles(ws, "", 10)
	if len(cached) != 1 {
		t.Fatalf("expected cached 1-file result within TTL, got %+v", cached)
	}

	app.InvalidateGitDockCache()
	refreshed := app.cachedWorkspaceFiles(ws, "", 10)
	if len(refreshed) != 2 {
		t.Fatalf("expected 2 files after cache invalidation, got %+v", refreshed)
	}
}
