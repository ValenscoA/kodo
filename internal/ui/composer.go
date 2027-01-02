package kodoui

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/OpenKodo/kodo/internal/agent"
	"github.com/OpenKodo/kodo/internal/config"
	"github.com/OpenKodo/kodo/internal/tools"
	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"
)

type slashEntry struct {
	Cmd   string
	Label string
	Desc  string
	Kind  string // "command" | "prompt" | "skill"
	Fill  string // if non-empty, replaces composer text instead of immediate execution
}

type refEntry struct {
	Kind  string // "file" | "skill" | "session"
	Title string
	Meta  string
	Value string
}

type modelRowItem struct {
	Ref          string
	ProviderID   string
	ProviderName string
	ProviderType string
	Model        config.ModelSpec
	FromFav      bool
}

func (a *App) buildSlashEntries(query string) []slashEntry {
	builtins := []slashEntry{
		{Cmd: "/context", Label: "/context", Desc: a.tr("Open Context Window Treemap & Surgical Pruner ("+kbdModAlt("C")+")", "打开上下文可视化分析与定点清理面板 ("+kbdModAlt("C")+")"), Kind: "command"},
		{Cmd: "/compact", Label: "/compact", Desc: a.tr("Prefix-preserving context compaction", "保留前缀的上下文压缩"), Kind: "command"},
		{Cmd: "/image", Label: "/image", Desc: a.tr("Open OpenKodo Image Generation Studio", "打开 OpenKodo 图片生成媒体工坊"), Kind: "command"},
		{Cmd: "/video", Label: "/video", Desc: a.tr("Open OpenKodo Video Generation Studio", "打开 OpenKodo 视频生成媒体工坊"), Kind: "command"},
		{Cmd: "/worktree", Label: "/worktree", Desc: a.tr("Spawn isolated parallel Git worktree session", "新建隔离的并行 Git Worktree 会话"), Kind: "command"},
		{Cmd: "/diff", Label: "/diff", Desc: a.tr("Open Side-by-Side Changes Dock ("+kbdMod("D")+")", "打开代码变更对比面板 ("+kbdMod("D")+")"), Kind: "command"},
		{Cmd: "/commit", Label: "/commit", Desc: a.tr("Open Git Stage & Commit Dock", "打开 Git 暂存与提交面板"), Kind: "command"},
		{Cmd: "/files", Label: "/files", Desc: a.tr("Open Workspace File Explorer Dock", "打开工作区文件浏览面板"), Kind: "command"},
		{Cmd: "/terminal", Label: "/terminal", Desc: a.tr("Toggle persistent PTY Terminal Dock ("+kbdMod("J")+")", "打开/关闭交互式终端面板 ("+kbdMod("J")+")"), Kind: "command"},
		{Cmd: "/browser", Label: "/browser", Desc: a.tr("Open Controllable Preview & Browser Dock", "打开浏览器与产物预览面板"), Kind: "command"},
		{Cmd: "/swarm", Label: "/swarm", Desc: a.tr("Open Parallel Agents & Worktrees Dock", "打开并行子代理与 Worktree 面板"), Kind: "command"},
		{Cmd: "/providers", Label: "/providers", Desc: a.tr("Configure OpenKodo & Custom LLM Providers", "配置模型供应商与自定义接口"), Kind: "command"},
		{Cmd: "/turbo", Label: "/turbo", Desc: a.tr("Switch autonomy to Turbo (zero approval prompts)", "切换为 Turbo 全自动执行模式"), Kind: "command"},
		{Cmd: "/auto", Label: "/auto", Desc: a.tr("Switch autonomy to Smart Auto", "切换为 Smart Auto 智能自动模式"), Kind: "command"},
		{Cmd: "/ask", Label: "/ask", Desc: a.tr("Switch autonomy to Ask before shell commands", "切换为 Ask 每次命令前确认"), Kind: "command"},
		{Cmd: "/clear", Label: "/clear", Desc: a.tr("Clear messages in current session", "清空当前会话消息"), Kind: "command"},
		{Cmd: "/settings", Label: "/settings", Desc: a.tr("Open Settings Center ("+kbdMod(",")+")", "打开设置中心 ("+kbdMod(",")+")"), Kind: "command"},
	}

	for _, pr := range a.Engine.Config.Prompts {
		cmd := "/prompts:" + pr.Name
		builtins = append(builtins, slashEntry{
			Cmd:   cmd,
			Label: cmd,
			Desc:  firstStr(pr.Description, pr.Content),
			Kind:  "prompt",
			Fill:  pr.Content,
		})
	}
	for _, sk := range a.Engine.Skills {
		cmd := "/skills:" + sk.Name
		builtins = append(builtins, slashEntry{
			Cmd:   cmd,
			Label: cmd,
			Desc:  firstStr(sk.Description, "Load "+sk.Name+" SKILL.md guide"),
			Kind:  "skill",
			Fill:  fmt.Sprintf("Use the `%s` skill (via read_skill) to: ", sk.Name),
		})
	}

	q := strings.ToLower(strings.TrimSpace(query))
	var out []slashEntry
	for _, e := range builtins {
		if q == "" || q == "/" || strings.Contains(strings.ToLower(e.Cmd), strings.TrimPrefix(q, "/")) || strings.Contains(strings.ToLower(e.Desc), strings.TrimPrefix(q, "/")) {
			out = append(out, e)
		}
	}
	return out
}

func (a *App) buildRefEntries(ws, query string) []refEntry {
	q := strings.ToLower(strings.TrimSpace(query))
	var out []refEntry

	// 1. Live Engineering Context (@git-diff, @terminal) — top priority!
	ctxRefs := []refEntry{
		{
			Kind:  "context",
			Title: "@git-diff",
			Meta:  a.tr("uncommitted changes", "未提交 Git 变更"),
			Value: "@git-diff",
		},
		{
			Kind:  "context",
			Title: "@terminal",
			Meta:  a.tr("recent PTY output", "最近终端输出"),
			Value: "@terminal",
		},
	}
	for _, cr := range ctxRefs {
		if q == "" || strings.Contains(strings.ToLower(cr.Title), q) || strings.Contains(strings.ToLower(cr.Meta), q) {
			out = append(out, cr)
		}
	}

	// 2. Workspace Files & Distinct Parent Folders
	files := a.cachedWorkspaceFiles(ws, q, 22)
	seenDirs := map[string]bool{}
	for _, f := range files {
		dir := filepath.Dir(f.RelPath)
		if dir != "." && dir != "" && !seenDirs[dir] && len(seenDirs) < 4 {
			if q == "" || strings.Contains(strings.ToLower(dir), q) {
				seenDirs[dir] = true
				out = append(out, refEntry{
					Kind:  "folder",
					Title: dir + "/",
					Meta:  a.tr("folder", "目录"),
					Value: dir + "/",
				})
			}
		}
		meta := a.tr("file", "文件")
		if f.Lines > 0 {
			meta = fmt.Sprintf("%d lines", f.Lines)
		}
		out = append(out, refEntry{
			Kind:  "file",
			Title: f.RelPath,
			Meta:  meta,
			Value: f.RelPath,
		})
	}

	// 3. Recent Sessions
	sessCount := 0
	a.Engine.Snapshot(func() {
		for _, th := range a.Engine.Threads {
			if th.Archived {
				continue
			}
			if q == "" || strings.Contains(strings.ToLower(th.Title), q) {
				out = append(out, refEntry{
					Kind:  "session",
					Title: th.Title,
					Meta:  "session · " + th.Branch,
					Value: th.Title,
				})
				sessCount++
				if sessCount >= 5 {
					break
				}
			}
		}
	})

	// 4. Skills (only surfaced in `@` when user explicitly types a matching query; `/` handles default skill browsing!)
	if q != "" {
		for _, sk := range a.Engine.Skills {
			if strings.Contains(strings.ToLower(sk.Name), q) {
				out = append(out, refEntry{
					Kind:  "skill",
					Title: sk.Name,
					Meta:  "skill · " + sk.Source,
					Value: sk.Name,
				})
			}
		}
	}
	return out
}

// syncInlineTriggers inspects ComposerText to open/close inline `/` and `@` anchored popovers automatically.
func (a *App) syncInlineTriggers() {
	if a.SlashPopover || a.RefPopover || a.ModelPopover || a.ToolsPopover || a.WorkspacePopover || a.ReasoningPopover || a.AutonomyPopover || a.ContextGaugePopover {
		a.MoreMenuTurn = -1
	}
	txt := a.ComposerText
	trimmed := strings.TrimLeft(txt, " \t")

	// 1. Slash trigger: starts with `/` and no space yet
	if strings.HasPrefix(trimmed, "/") && !strings.ContainsAny(trimmed, " \n\t") {
		a.SlashPopover = true
	} else if a.SlashPopover && !strings.HasPrefix(trimmed, "/") {
		a.SlashPopover = false
	}

	// 2. `@` Reference trigger: trailing `@token` at start or after whitespace
	if idx := strings.LastIndex(txt, "@"); idx >= 0 {
		validStart := idx == 0 || txt[idx-1] == ' ' || txt[idx-1] == '\n' || txt[idx-1] == '\t'
		after := txt[idx+1:]
		if validStart && !strings.ContainsAny(after, " \n\t") {
			a.RefPopover = true
			a.RefQuery = after
			a.RefTokenStart = idx
			a.RefTokenEnd = len(txt)
			return
		}
	}
}

func (a *App) applySlashEntry(_ *ui.Context, t *agent.Thread, entry slashEntry) {
	a.SlashPopover = false
	if entry.Fill != "" {
		a.ComposerText = entry.Fill
		return
	}
	a.ComposerText = ""
	a.executeSlashCommandNoCtx(entry.Cmd, t)
}

func (a *App) applyRefEntry(entry refEntry) {
	// Strip the `@query` token cleanly if present in ComposerText
	if a.RefTokenStart >= 0 && a.RefTokenEnd <= len(a.ComposerText) && a.RefTokenStart < a.RefTokenEnd && strings.HasPrefix(a.ComposerText[a.RefTokenStart:], "@") {
		a.ComposerText = a.ComposerText[:a.RefTokenStart] + a.ComposerText[a.RefTokenEnd:]
	}
	switch entry.Kind {
	case "file", "folder", "context":
		if !slices.Contains(a.AttachedFiles, entry.Value) {
			a.AttachedFiles = append(a.AttachedFiles, entry.Value)
		}
	case "skill":
		prefix := fmt.Sprintf("Use skill `%s`: ", entry.Value)
		if !strings.Contains(a.ComposerText, prefix) {
			a.ComposerText = strings.TrimSpace(prefix + a.ComposerText)
		}
	case "session":
		a.ComposerText = strings.TrimSpace(a.ComposerText + fmt.Sprintf(" [Ref Session: %s] ", entry.Value))
	}
	a.RefPopover = false
	a.RefQuery = ""
}

func (a *App) attachLocalPaths(paths []string) int {
	added := 0
	for _, raw := range paths {
		clean := strings.Trim(strings.TrimSpace(raw), `"'`)
		if clean == "" {
			continue
		}
		if strings.HasPrefix(clean, "file://") {
			if u, err := url.Parse(clean); err == nil && u.Path != "" {
				clean = u.Path
			}
		}
		info, err := os.Stat(clean)
		if err != nil || info.IsDir() {
			continue
		}
		already := false
		for _, ex := range a.Attachments {
			if ex.Path == clean {
				already = true
				break
			}
		}
		if already {
			continue
		}
		ext := strings.ToLower(filepath.Ext(clean))
		isImg := ext == ".png" || ext == ".jpg" || ext == ".jpeg" || ext == ".webp" || ext == ".gif" || ext == ".svg"
		a.Attachments = append(a.Attachments, agent.Attachment{
			Path:    clean,
			Name:    filepath.Base(clean),
			IsImage: isImg,
		})
		added++
	}
	return added
}

func (a *App) saveClipboardPNG(pngBytes []byte) (string, error) {
	dir := ""
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		dir = filepath.Join(home, ".kodo", "attachments")
		if mkErr := os.MkdirAll(dir, 0o700); mkErr != nil {
			dir = ""
		}
	}
	if dir == "" {
		dir = os.TempDir()
	}
	p := filepath.Join(dir, fmt.Sprintf("clipboard-%d.png", time.Now().UnixNano()/1e6))
	if err := os.WriteFile(p, pngBytes, 0o600); err != nil {
		return "", err
	}
	return p, nil
}

// renderComposerSection renders the unified Kodo Composer with queued follow-up drawer,
// quote bar, stashed draft pill, GPU image thumbnails, drag-and-drop, and non-blocking anchored popovers.
func (a *App) renderComposerSection(c *ui.Context, p Palette, t *agent.Thread, maxWidth float32, isHero bool) {
	svc := c.Services()
	a.syncInlineTriggers()
	ws := a.Engine.Config.Workspace
	isWorking := false
	var queued []agent.QueuedPrompt
	stashed := ""
	if t != nil {
		ws = t.Workspace
		isWorking = t.Status == agent.StatusWorking || t.Status == agent.StatusApproval
		queued = append(queued, t.Queue...)
		stashed = t.StashedDraft
	}

	slashList := a.buildSlashEntries(a.ComposerText)
	if a.SlashSelected >= len(slashList) {
		a.SlashSelected = 0
	}
	refList := a.buildRefEntries(ws, a.RefQuery)
	if a.RefSelected >= len(refList) {
		a.RefSelected = 0
	}

	ui.Column(c).FillWidth().AlignItems(ui.Center).Children(func() {
		ui.Column(c).FillWidth().MaxWidth(maxWidth).Gap(6).Children(func() {

			// 1. Calm Integrated Queued Follow-Up Drawer (attached quietly right above Composer; hides action buttons only behind popover cleanly)
			if len(queued) > 0 && t != nil {
				ui.Column(c).FillWidth().Padding(7, 11).Radius(10).Background(p.Canvas).
					Border(1, p.Border).Gap(5).Children(func() {
					ui.Row(c).FillWidth().Justify(ui.SpaceBetween).AlignItems(ui.Center).Children(func() {
						ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
							ui.Icon(c, IconHistory).Size(12, 12).TextColor(p.MutedForeground)
							qLabel := fmt.Sprintf("%d queued messages", len(queued))
							if len(queued) == 1 {
								qLabel = "1 queued message"
							}
							ui.Text(c, qLabel).
								FontSize(11).FontWeight(600).TextColor(p.MutedForeground)
						})
					})
					for _, qp := range queued {
						qid := qp.ID
						qText := qp.Text
						ui.Row(c).FillWidth().Padding(5, 8).Radius(7).Background(p.Card).Border(1, p.Border).
							Justify(ui.SpaceBetween).AlignItems(ui.Center).Gap(8).Children(func() {
							ui.Text(c, qText).FontSize(12).TextColor(p.ForegroundSoft).MaxLines(1).Grow(1)
							ui.Row(c).Shrink(0).AlignItems(ui.Center).Gap(3).Children(func() {
								if toolbarPill(c, p, IconBolt, "Steer now", false, false).Clicked() {
									a.Engine.PromoteQueuedToSteer(t.ID, qid)
									c.Toast("Injected as live steer instruction")
								}
								if iconBtn(c, p, IconEdit, 11.5, false, "Edit queued prompt").Clicked() {
									if popped, ok := a.Engine.RemoveQueuedPrompt(t.ID, qid); ok {
										a.ComposerText = popped.Text
										a.AttachedFiles = popped.AttachedFiles
										a.Attachments = popped.Attachments
									}
								}
								if iconBtn(c, p, IconX, 11.5, false, "Remove").Clicked() {
									a.Engine.RemoveQueuedPrompt(t.ID, qid)
								}
							})
						})
					}
				})
			}

			// 2. Quote / Reply Bar
			if a.ComposerQuote != "" {
				ui.Row(c).FillWidth().Padding(6, 11).Radius(9).Background(p.Canvas).Border(1, p.Border).
					Justify(ui.SpaceBetween).AlignItems(ui.Center).Gap(8).Children(func() {
					ui.Row(c).Grow(1).MinWidth(0).AlignItems(ui.Center).Gap(7).Children(func() {
						ui.Icon(c, IconQuote).Size(12, 12).TextColor(p.Ember)
						ui.Text(c, strings.ReplaceAll(a.ComposerQuote, "\n", " ")).
							FontSize(11.5).TextColor(p.MutedForeground).MaxLines(1)
					})
					if iconBtn(c, p, IconX, 12, false, "Clear quote").Clicked() {
						a.ComposerQuote = ""
					}
				})
			}

			// 3. Stashed Draft Restore Pill (⌘S)
			if stashed != "" && strings.TrimSpace(a.ComposerText) == "" && t != nil {
				ui.Row(c).FillWidth().Padding(5, 11).Radius(8).Background(p.Canvas).Border(1, p.Border).
					Justify(ui.SpaceBetween).AlignItems(ui.Center).Children(func() {
					ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
						ui.Icon(c, IconHistory).Size(12, 12).TextColor(p.MutedForeground)
						ui.Text(c, "Stashed draft: "+truncateSingle(stashed, 48)).FontSize(11.5).TextColor(p.MutedForeground)
					})
					ui.Row(c).Gap(4).Children(func() {
						if toolbarPill(c, p, nil, "Restore ("+kbdMod("S")+")", false, false).Clicked() {
							a.ComposerText = t.StashedDraft
							t.StashedDraft = ""
						}
						if iconBtn(c, p, IconX, 11.5, false, "Discard stash").Clicked() {
							t.StashedDraft = ""
						}
					})
				})
			}

			// 4. Main Unified Composer Card
			card := ui.Column(c).FillWidth().Radius(13).Background(p.Card)
			if dropped := card.DroppedFiles(); len(dropped) > 0 {
				n := a.attachLocalPaths(dropped)
				if n > 0 {
					c.Toast(fmt.Sprintf("Attached %d dropped file(s)", n))
				}
			}
			dragOver := card.FileDragOver()
			borderCol := p.BorderStrong
			if dragOver {
				borderCol = p.Ember
			} else if card.FocusWithin() {
				borderCol = p.Faint
			}
			card.Border(1, borderCol)
			if !p.Dark {
				card.Shadow(0, 2, 10, 0, ui.RGBA(0, 0, 0, 0.04))
			}

			var textArea ui.Element
			card.Children(func() {
				if dragOver {
					ui.Row(c).FillWidth().Padding(8, 14).Background(p.QuestionBg).
						BorderWidth(0, 0, 1, 0).BorderColor(p.Border).
						AlignItems(ui.Center).Justify(ui.Center).Gap(8).Children(func() {
						ui.Icon(c, IconPaperclip).Size(13, 13).TextColor(p.Ember)
						ui.Text(c, "Drop images or workspace files to attach").FontSize(12).FontWeight(500).TextColor(p.Ember)
					})
				}

				// Rich Attachment Shelf: GPU 44x44 Image Thumbnails + @file Context Pills
				if len(a.AttachedFiles) > 0 || len(a.Attachments) > 0 {
					ui.Row(c).FillWidth().Padding(9, 12, 2, 12).Gap(6).Wrap().AlignItems(ui.Center).Children(func() {
						for idx, att := range a.Attachments {
							ai := idx
							if att.IsImage && a.Media != nil {
								entry := a.Media.Get(ws, att.Path)
								ui.Row(c).Height(44).Padding(3, 8, 3, 4).Radius(8).Background(p.Muted).Border(1, p.Border).
									AlignItems(ui.Center).Gap(7).Children(func() {
									if entry.kind == mediaBitmap && entry.bitmap != nil {
										imgThumb := ui.Box(c).Size(36, 36).Radius(5).Clip().Cursor(ui.CursorPointer).Children(func() {
											ui.Image(c, entry.bitmap).Size(36, 36)
										})
										if imgThumb.Clicked() {
											a.LightboxSrc = att.Path
											a.LightboxTitle = att.Name
											a.LightboxOpen = true
										}
									} else {
										ui.Icon(c, IconCamera).Size(14, 14).TextColor(p.Ember)
									}
									ui.Text(c, att.Name).Font(monoFont).FontSize(11).TextColor(p.ForegroundSoft).MaxLines(1)
									rm := ui.Box(c).Size(18, 18).Radius(4).AlignItems(ui.Center).Justify(ui.Center).Cursor(ui.CursorPointer).Children(func() {
										ui.Icon(c, IconX).Size(10.5, 10.5).TextColor(p.Faint)
									})
									if rm.Clicked() {
										a.Attachments = append(a.Attachments[:ai], a.Attachments[ai+1:]...)
									}
								})
							} else {
								ui.Row(c).Height(26).Padding(0, 8).Radius(6).Background(p.Muted).Border(1, p.Border).
									AlignItems(ui.Center).Gap(5).Children(func() {
									ui.Icon(c, IconPaperclip).Size(11, 11).TextColor(p.MutedForeground)
									ui.Text(c, att.Name).Font(monoFont).FontSize(11).TextColor(p.ForegroundSoft).SingleLine()
									rm := ui.Box(c).Size(16, 16).AlignItems(ui.Center).Justify(ui.Center).Cursor(ui.CursorPointer).Children(func() {
										ui.Icon(c, IconX).Size(10, 10).TextColor(p.Faint)
									})
									if rm.Clicked() {
										a.Attachments = append(a.Attachments[:ai], a.Attachments[ai+1:]...)
									}
								})
							}
						}

						for idx, rel := range a.AttachedFiles {
							fi := idx
							pillIc := IconFileCode
							if rel == "@git-diff" {
								pillIc = IconGitDiff
							} else if rel == "@terminal" {
								pillIc = IconTerminal
							} else if strings.HasSuffix(rel, "/") {
								pillIc = IconFolder
							}
							ui.Row(c).Height(26).Padding(0, 8).Radius(6).Background(p.Muted).Border(1, p.Border).
								AlignItems(ui.Center).Gap(5).Children(func() {
								ui.Icon(c, pillIc).Size(11.5, 11.5).TextColor(p.MutedForeground)
								ui.Text(c, rel).Font(monoFont).FontSize(11).TextColor(p.ForegroundSoft).SingleLine()
								rm := ui.Box(c).Size(16, 16).AlignItems(ui.Center).Justify(ui.Center).Cursor(ui.CursorPointer).Children(func() {
									ui.Icon(c, IconX).Size(10, 10).TextColor(p.Faint)
								})
								if rm.Clicked() {
									a.AttachedFiles = append(a.AttachedFiles[:fi], a.AttachedFiles[fi+1:]...)
								}
							})
						}
					})
				}

				// Multi-line Auto-Growing Editor + Top-Right Expand Toggle
				curModelRef := a.Engine.Config.RouterMode
				if t != nil && t.ModelOverride != "" {
					curModelRef = t.ModelOverride
				}
				_, curModelSpec, _ := a.Engine.Config.ResolveModelRef(curModelRef)
				curModelKind := curModelSpec.EffectiveKind()

				placeholder := a.tr(
					"Ask Kodo anything…  (@ files & context, / commands, paste or drop images)",
					"向 Kodo 提问…  (@ 引用文件与上下文，/ 快捷指令，支持粘贴或拖拽图片)",
				)
				if curModelKind == "image" {
					placeholder = a.tr(
						"Describe an image asset to generate directly into your workspace…",
						"描述要直接生成并保存到当前工作区的图片素材…",
					)
				} else if curModelKind == "video" {
					placeholder = a.tr(
						"Describe an MP4 video clip to render directly into your workspace…",
						"描述要直接渲染并保存到当前工作区的 MP4 视频片段…",
					)
				} else if isWorking {
					if a.Engine.Config.FollowUpMode == "steer" {
						placeholder = a.tr("Type to steer active agent live…", "输入补充指令以实时引导当前执行…")
					} else {
						placeholder = a.tr("Type a follow-up message to queue…", "输入后续消息加入发送队列…")
					}
				} else if isHero {
					placeholder = a.tr(
						"Describe a feature, bug, refactor, or audit…  (@ files & diff, / commands)",
						"描述要实现的功能、修复的 Bug、重构或代码审查…  (@ 引用文件，/ 快捷指令)",
					)
				}

				maxLines := 9
				targetEditorMinH := float32(46)
				if a.ComposerExpanded {
					maxLines = 20
					targetEditorMinH = 192
				}

				editorRow := ui.Row(c).Key("composer-editor-row").FillWidth().Padding(11, 10, 5, 14).AlignItems(ui.Start).Gap(8)
				animEditorMinH := editorRow.AnimateTo("composer-expand-h", targetEditorMinH, ui.Animation{
					Spring: ui.SpringOptions{Duration: 260 * time.Millisecond, Bounce: 0.08},
				})
				editorRow.MinHeight(animEditorMinH + 16).Children(func() {
					textArea = ui.TextAreaBase(c, &a.ComposerText).
						Label("Message input").
						Grow(1).MinWidth(0).MinHeight(animEditorMinH).
						Lines(2, maxLines).
						FontSize(a.Engine.Config.UI.FontSize).
						LineHeight(1.5).
						TextColor(p.Foreground).
						Placeholder(placeholder).
						PlaceholderColor(p.Faint)

					textArea.OnPaste(func(clipText string) bool {
						// 1. Native clipboard binary PNG screenshot (⌘⌃⇧4 / CleanShot / Snipaste) or Finder copied FileList!
						d := svc.ReadClipboardData(transfer.FileList, transfer.PNG)
						if files, err := d.Files(); err == nil && len(files) > 0 {
							if n := a.attachLocalPaths(files); n > 0 {
								a.PendingToast = a.trf("Attached %d pasted file(s)", "已粘贴 %d 个文件", n)
								return true
							}
						}
						if pngBytes, err := d.Read(transfer.PNG); err == nil && len(pngBytes) > 0 {
							if savedPath, sErr := a.saveClipboardPNG(pngBytes); sErr == nil {
								if a.attachLocalPaths([]string{savedPath}) > 0 {
									a.PendingToast = a.tr("Pasted image from clipboard", "已粘贴剪贴板截图")
									return true
								}
							}
						}
						// 2. Fallback: pasting local image/file paths or file:// URLs directly as text
						cand := strings.TrimSpace(clipText)
						if (strings.HasPrefix(cand, "/") || strings.HasPrefix(cand, "file://")) && !strings.Contains(cand, "\n") {
							if a.attachLocalPaths([]string{cand}) > 0 {
								a.PendingToast = a.tr("Attached pasted file", "已粘贴本地文件")
								return true
							}
						}
						return false
					})

					textArea.OnTextKey(func(k ui.TextKey) bool {
						// 1. Inline `/` Slash Picker keyboard navigation
						if a.SlashPopover && len(slashList) > 0 {
							switch k.Key {
							case ui.KeyDown:
								a.SlashSelected = (a.SlashSelected + 1) % len(slashList)
								return true
							case ui.KeyUp:
								a.SlashSelected = (a.SlashSelected - 1 + len(slashList)) % len(slashList)
								return true
							case ui.KeyTab, ui.KeyEnter:
								if k.Mods == 0 {
									chosen := slashList[a.SlashSelected]
									a.SlashPopover = false
									if chosen.Fill != "" {
										k.SetText(chosen.Fill)
									} else {
										k.SetText("")
										a.ComposerText = ""
										a.executeSlashCommandNoCtx(chosen.Cmd, t)
									}
									return true
								}
							case ui.KeyEscape:
								a.SlashPopover = false
								return true
							}
						}

						// 2. Inline `@` Reference Picker keyboard navigation
						if a.RefPopover && len(refList) > 0 {
							switch k.Key {
							case ui.KeyDown:
								a.RefSelected = (a.RefSelected + 1) % len(refList)
								return true
							case ui.KeyUp:
								a.RefSelected = (a.RefSelected - 1 + len(refList)) % len(refList)
								return true
							case ui.KeyTab, ui.KeyEnter:
								if k.Mods == 0 {
									chosen := refList[a.RefSelected]
									cur := k.Text()
									if idx := strings.LastIndex(cur, "@"); idx >= 0 {
										cur = cur[:idx]
									}
									k.SetText(cur)
									a.ComposerText = cur
									a.RefTokenStart = -1
									a.applyRefEntry(chosen)
									k.SetText(a.ComposerText)
									return true
								}
							case ui.KeyEscape:
								a.RefPopover = false
								return true
							}
						}

						// 3. Esc stops active streaming generation when editor is empty!
						if k.Key == ui.KeyEscape && k.Mods == 0 && isWorking && strings.TrimSpace(k.Text()) == "" && t != nil {
							a.Engine.CancelThread(t.ID)
							a.PendingToast = a.tr("Generation stopped", "已停止生成")
							return true
						}

						// 4. Submit shortcut (Enter vs Cmd+Enter)
						// CRITICAL: Capture draft BEFORE k.SetText("") — SetText("") mutates bound a.ComposerText immediately!
						if k.Key == ui.KeyEnter {
							wantCmd := a.Engine.Config.SendShortcut == "cmd_enter"
							hasCmd := (k.Mods & ui.Cmd) != 0
							hasShift := (k.Mods & ui.Shift) != 0
							if (!wantCmd && k.Mods == 0 && !hasShift) || (wantCmd && hasCmd) {
								draft := k.Text()
								trimmedDraft := strings.TrimSpace(draft)
								if (trimmedDraft != "" && trimmedDraft != "/") || len(a.Attachments) > 0 || len(a.AttachedFiles) > 0 {
									k.SetText("")
									a.ComposerText = ""
									a.submitDraft(t, draft)
								}
								return true
							}
						}

						// 4. Prompt history recall with Up/Down when composer is empty or browsing history
						if k.Key == ui.KeyUp && k.Mods == 0 && len(a.PromptHistory) > 0 && (strings.TrimSpace(k.Text()) == "" || a.PromptHistoryIdx >= 0) {
							if a.PromptHistoryIdx < 0 {
								a.PromptHistoryIdx = len(a.PromptHistory) - 1
							} else if a.PromptHistoryIdx > 0 {
								a.PromptHistoryIdx--
							}
							val := a.PromptHistory[a.PromptHistoryIdx]
							k.SetText(val)
							return true
						}
						if k.Key == ui.KeyDown && k.Mods == 0 && a.PromptHistoryIdx >= 0 {
							a.PromptHistoryIdx++
							if a.PromptHistoryIdx >= len(a.PromptHistory) {
								a.PromptHistoryIdx = -1
								k.SetText("")
							} else {
								k.SetText(a.PromptHistory[a.PromptHistoryIdx])
							}
							return true
						}
						return false
					})

					expIcon := IconMaximize
					expTip := a.tr("Expand editor", "放大输入框")
					if a.ComposerExpanded {
						expIcon = IconMinimize
						expTip = a.tr("Compact editor", "收起输入框")
					}
					if iconBtn(c, p, expIcon, 12, a.ComposerExpanded, expTip).Clicked() {
						a.ComposerExpanded = !a.ComposerExpanded
						textArea.Focus()
					}
				})

				// Bottom Action Toolbar: Left Context/Capabilities + Right Provider-Grouped Model/Reasoning/Gauge/Send
				a.renderComposerToolbar(c, p, t, ws, isWorking, a.DockOpen && !isHero)
			})

			// Anchored Inline `/` Slash Popover (attached directly above top-left of Composer card!)
			a.renderSlashAnchoredPopover(c, p, card, t, slashList)

			// Anchored Inline `@` Reference Popover (attached directly above top-left of Composer card!)
			a.renderRefAnchoredPopover(c, p, card, ws, refList)
		})
	})
}

func (a *App) renderComposerToolbar(c *ui.Context, p Palette, t *agent.Thread, ws string, isWorking bool, compact bool) {
	ui.Row(c).FillWidth().Padding(3, 10, 8, 10).Justify(ui.SpaceBetween).AlignItems(ui.Center).Gap(8).Wrap().Children(func() {

		// LEFT CLUSTER (4 calm anchors — responsive to narrow 3-pane splits!): [Attach] [@] [Tools] [Workspace/Branch ▾]
		ui.Row(c).Shrink(0).AlignItems(ui.Center).Gap(2).Children(func() {
			// 1. Native macOS File & Image Picker (1-click opens Finder file dialog; right-click also offers path input)
			attBtn := iconBtn(c, p, IconPaperclip, 13.5, a.AttachPathPopover, "Attach images or local files")
			if attBtn.Clicked() {
				a.PickFilesNative(ws)
			}
			attBtn.PopoverMenu(func(m *ui.Menu) {
				if m.Item("Choose Images or Files…").Chosen() {
					a.PickFilesNative(ws)
				}
				if m.Item("Attach by File Path…").Chosen() {
					a.AttachPathPopover = true
				}
			})
			anchoredPopover(c, p, attBtn, &a.AttachPathPopover, 332, true, false, func() {
				ui.Column(c).FillWidth().Padding(12).Gap(8).Children(func() {
					ui.Row(c).FillWidth().Justify(ui.SpaceBetween).AlignItems(ui.Center).Children(func() {
						ui.Text(c, "Attach Image or Local File").FontSize(12.5).FontWeight(600).TextColor(p.Foreground)
						if a.win != nil {
							if toolbarPill(c, p, IconFolder, "Browse…", false, false).Clicked() {
								a.AttachPathPopover = false
								a.PickFilesNative(ws)
							}
						}
					})
					in := styledInputFocus(c, p, &a.AttachPathDraft, "/path/to/screenshot.png or file…")
					submitAtt := in.Submitted()
					ui.Row(c).FillWidth().Justify(ui.End).Gap(6).Children(func() {
						if ghostBtn(c, p, "Cancel").Clicked() {
							a.AttachPathPopover = false
						}
						if primaryBtn(c, p, "Attach").Clicked() {
							submitAtt = true
						}
					})
					if submitAtt && strings.TrimSpace(a.AttachPathDraft) != "" {
						cand := strings.TrimSpace(a.AttachPathDraft)
						if !filepath.IsAbs(cand) && !strings.HasPrefix(cand, "file://") {
							cand = filepath.Join(ws, cand)
						}
						if a.attachLocalPaths([]string{cand}) > 0 {
							a.AttachPathDraft = ""
							a.AttachPathPopover = false
							c.Toast("Attached file")
						} else {
							c.Toast("File not found: " + cand)
						}
					}
				})
			})

			// 2. `@` Reference Picker Toggle
			atBtn := iconBtn(c, p, IconAt, 13.5, a.RefPopover, a.tr("Reference @file, @git-diff, or @terminal", "引用 @文件、@git-diff 或 @terminal"))
			if atBtn.Clicked() {
				a.RefPopover = !a.RefPopover
				a.RefTokenStart = -1
			}

			// 3. `Tools & Skills` Capabilities Popover (shows warning dot if user accidentally cleared all tools!)
			enabledTools := 0
			for _, td := range tools.Definitions() {
				if a.Engine.IsToolEnabled(td.Function.Name) {
					enabledTools++
				}
			}
			toolsTip := a.tr("Tools, MCP Servers & Skills", "工具、MCP 服务与技能")
			if enabledTools == 0 {
				toolsTip = a.tr("All tools disabled — click to enable", "所有工具已关闭 — 点击重新启用")
			}
			toolsBtn := ui.Box(c).Size(28, 28).Radius(6).Shrink(0).AlignItems(ui.Center).Justify(ui.Center).Cursor(ui.CursorPointer).
				Tooltip(toolsTip).Label(toolsTip)
			if toolsBtn.Hovered() || a.ToolsPopover {
				toolsBtn.Background(p.Muted)
			}
			toolsBtn.Children(func() {
				icCol := p.MutedForeground
				if a.ToolsPopover || toolsBtn.Hovered() {
					icCol = p.Foreground
				} else if enabledTools == 0 {
					icCol = p.Ember
				}
				ui.Icon(c, IconSliders).Size(13.5, 13.5).TextColor(icCol)
				if enabledTools == 0 {
					ui.Box(c).Size(5, 5).Radius(2.5).Background(p.Ember).Margin(-8, -10, 0, 0)
				}
			})
			if toolsBtn.Clicked() {
				a.ToolsPopover = !a.ToolsPopover
			}
			a.renderToolsCapabilitiesPopover(c, p, toolsBtn)

			// 4. Workspace & Worktree Popover Anchor (collapses cleanly to icon-only in narrow 3-pane splits — zero ugly truncation!)
			wsLabel := filepath.Base(ws)
			if t != nil && t.Host != "" && t.Host != "local" {
				wsLabel = t.Host
			} else if t != nil && t.IsolatedWorktree {
				wsLabel = filepath.Base(projectGroupKey(t, ws))
			}
			wsTip := ws
			if t != nil && t.Branch != "" {
				wsTip = ws + " (" + t.Branch + ")"
			}
			var wsBtn ui.Element
			if compact {
				wsBtn = iconBtn(c, p, IconFolder, 13.5, a.WorkspacePopover, wsTip)
			} else {
				wsBtn = toolbarPill(c, p, IconFolder, truncateSingle(wsLabel, 15), a.WorkspacePopover, true)
				wsBtn.Tooltip(wsTip)
			}
			if wsBtn.Clicked() {
				a.WorkspacePopover = !a.WorkspacePopover
			}
			a.renderWorkspacePopover(c, p, wsBtn, t, ws)
		})

		// RIGHT CLUSTER (Shrink(0) — fixed slot for ✨ so ZERO horizontal jump when typing!):
		ui.Row(c).Shrink(0).AlignItems(ui.Center).Gap(2).Children(func() {
			modelRef := a.Engine.Config.RouterMode
			if t != nil && t.ModelOverride != "" {
				modelRef = t.ModelOverride
			}
			prov, spec, resolvedRef := a.Engine.Config.ResolveModelRef(modelRef)

			// 1. Provider-Grouped Model Combobox Anchor
			maxModelRunes := 26
			if compact {
				maxModelRunes = 25
			}
			modelAnchor := ui.Row(c).Height(26).Padding(0, 7, 0, 5).Radius(6).Shrink(0).
				AlignItems(ui.Center).Gap(5).Cursor(ui.CursorPointer)
			if modelAnchor.Hovered() || a.ModelPopover {
				modelAnchor.Background(p.Muted)
			}
			modelAnchor.Children(func() {
				providerBadge(c, p, prov.Type, 16)
				ui.Text(c, truncateSingle(spec.Name, maxModelRunes)).FontSize(11.5).FontWeight(500).TextColor(p.ForegroundSoft).SingleLine()
				if spec.EffectiveKind() == "image" {
					ui.Icon(c, IconCamera).Size(11, 11).TextColor(p.Ember)
				} else if spec.EffectiveKind() == "video" {
					ui.Icon(c, IconVideo).Size(11, 11).TextColor(p.Ember)
				}
				ui.Icon(c, IconChevronDown).Size(10.5, 10.5).TextColor(p.Faint)
			})
			if modelAnchor.Clicked() {
				a.ModelPopover = !a.ModelPopover
				a.ModelSelected = 0
			}
			a.renderGroupedModelPopover(c, p, modelAnchor, t, resolvedRef)

			// 2. Dynamic Reasoning Effort Popover (respects exact API-returned reasoning_efforts levels!)
			if spec.SupportsReasoning {
				eff := a.Engine.Config.ReasoningEffort
				if eff == "" {
					eff = "high"
				}
				effLbl := strings.ToUpper(eff[:1]) + eff[1:]
				if eff == "medium" {
					effLbl = "Med"
				} else if eff == "none" {
					effLbl = "Off"
				}
				if compact {
					effLbl = ""
				}
				reasBtn := toolbarPill(c, p, IconLightbulb, effLbl, a.ReasoningPopover, false)
				reasBtn.Tooltip("Reasoning effort: " + eff)
				if reasBtn.Clicked() {
					a.ReasoningPopover = !a.ReasoningPopover
				}
				effChoices := []struct{ id, label, desc string }{
					{"none", "Off", "Direct output without thinking"},
					{"low", "Low", "Brief fast thinking"},
					{"medium", "Medium", "Balanced reasoning"},
					{"high", "High", "Deep verification"},
					{"max", "Max", "Maximum thinking budget"},
				}
				if len(spec.ReasoningEfforts) > 0 {
					var filtered []struct{ id, label, desc string }
					for _, allowed := range spec.ReasoningEfforts {
						for _, ch := range effChoices {
							if strings.EqualFold(ch.id, allowed) || (allowed == "off" && ch.id == "none") {
								item := ch
								item.id = allowed
								filtered = append(filtered, item)
								break
							}
						}
					}
					if len(filtered) > 0 {
						effChoices = filtered
					}
				}
				anchoredPopover(c, p, reasBtn, &a.ReasoningPopover, 196, true, true, func() {
					ui.Column(c).FillWidth().Padding(6).Gap(2).Children(func() {
						ui.Text(c, "Reasoning Effort").FontSize(10.5).FontWeight(600).TextColor(p.Faint).Padding(4, 8)
						for _, opt := range effChoices {
							oid := opt.id
							isSel := strings.EqualFold(a.Engine.Config.ReasoningEffort, oid)
							r := ui.Row(c).FillWidth().Padding(6, 8).Radius(6).Justify(ui.SpaceBetween).AlignItems(ui.Center).Cursor(ui.CursorPointer)
							if r.Hovered() || isSel {
								r.Background(p.Muted)
							}
							r.Children(func() {
								ui.Column(c).Gap(1).Children(func() {
									ui.Text(c, opt.label).FontSize(12).FontWeight(500).TextColor(p.Foreground)
									ui.Text(c, opt.desc).FontSize(10).TextColor(p.MutedForeground)
								})
								if isSel {
									ui.Icon(c, IconCheck).Size(12, 12).TextColor(p.Foreground)
								}
							})
							if r.Clicked() {
								a.Engine.Config.ReasoningEffort = oid
								_ = a.Engine.Config.Save()
								a.ReasoningPopover = false
							}
						}
					})
				})
			}

			// 3. Autonomy Mode Pill (`Ask / Auto / Turbo` — ALWAYS keeps crisp label next to status dot so there is never a nameless mystery dot!)
			autMode := a.Engine.Config.AutonomyMode
			autLbl := a.tr("Auto", "自动")
			autDot := p.Success
			if autMode == "turbo" {
				autLbl = "Turbo"
				autDot = p.Ember
			} else if autMode == "ask" {
				autLbl = a.tr("Ask", "询问")
				autDot = p.Working
			}
			autAnchor := ui.Row(c).Height(26).Padding(0, 6).Radius(6).Shrink(0).
				AlignItems(ui.Center).Gap(5).Cursor(ui.CursorPointer).Tooltip(a.tr("Autonomy mode: ", "执行模式: ") + autLbl)
			if autAnchor.Hovered() || a.AutonomyPopover {
				autAnchor.Background(p.Muted)
			}
			autAnchor.Children(func() {
				ui.Box(c).Size(5.5, 5.5).Radius(3).Background(autDot)
				ui.Text(c, autLbl).FontSize(11.5).FontWeight(500).TextColor(p.MutedForeground).SingleLine()
			})
			if autAnchor.Clicked() {
				a.AutonomyPopover = !a.AutonomyPopover
			}
			anchoredPopover(c, p, autAnchor, &a.AutonomyPopover, 232, true, true, func() {
				ui.Column(c).FillWidth().Padding(6).Gap(2).Children(func() {
					ui.Text(c, "Autonomy Mode").FontSize(10.5).FontWeight(600).TextColor(p.Faint).Padding(4, 8)
					for _, m := range []struct{ id, name, sub string }{
						{"ask", "Ask Every Command", "Confirm before any shell tool runs"},
						{"auto", "Smart Auto", "Auto-run safe tests/reads; ask on mutations"},
						{"turbo", "Turbo Autonomous", "Zero prompts — maximum execution speed"},
					} {
						mid := m.id
						sel := autMode == mid
						r := ui.Row(c).FillWidth().Padding(6, 8).Radius(6).Justify(ui.SpaceBetween).AlignItems(ui.Center).Cursor(ui.CursorPointer)
						if r.Hovered() || sel {
							r.Background(p.Muted)
						}
						r.Children(func() {
							ui.Column(c).Grow(1).MinWidth(0).Gap(1).Children(func() {
								ui.Text(c, m.name).FontSize(12).FontWeight(500).TextColor(p.Foreground)
								ui.Text(c, m.sub).FontSize(10).TextColor(p.MutedForeground).Wrap()
							})
							if sel {
								ui.Icon(c, IconCheck).Size(12, 12).TextColor(p.Foreground)
							}
						})
						if r.Clicked() {
							a.Engine.SetAutonomyMode(mid)
							a.AutonomyPopover = false
						}
					}
				})
			})

			// 4. Quiet Circular Context & Prefix Cache Gauge (pure 14px vector ring — factual token counts only!)
			ctxWin := spec.ContextWindow
			if ctxWin <= 0 {
				ctxWin = 128000
			}
			ctxUsed := 0
			cacheHit := 0.0
			dedupTok := 0
			if t != nil {
				if cw := t.ContextWindowSize(a.Engine.Config); cw > 0 {
					ctxWin = cw
				}
				if len(t.Turns) > 0 {
					ctxUsed = t.ApproxContextUsed()
					cacheHit = t.CacheHitRate()
					dedupTok = t.TotalDedupSaved
				}
			}
			ratio := float32(0)
			if ctxWin > 0 && ctxUsed > 0 {
				ratio = float32(ctxUsed) / float32(ctxWin)
			}
			ringCol := p.MutedForeground
			if ratio > 0.85 {
				ringCol = p.Destructive
			} else if ratio > 0.70 {
				ringCol = p.Working
			} else if cacheHit >= 50 {
				ringCol = p.Success
			}
			gaugeAnchor := ui.Box(c).Size(26, 26).Radius(6).Shrink(0).
				AlignItems(ui.Center).Justify(ui.Center).Cursor(ui.CursorPointer).
				Tooltip(fmt.Sprintf("Context: %s / %s (%d%%)", formatContextCount(ctxUsed), formatContextCount(ctxWin), int(ratio*100)))
			if gaugeAnchor.Hovered() || a.ContextGaugePopover {
				gaugeAnchor.Background(p.Muted)
			}
			gaugeAnchor.Children(func() {
				circularGauge(c, p, ratio, ringCol, 14)
			})
			if gaugeAnchor.Clicked() {
				a.ContextGaugePopover = !a.ContextGaugePopover
			}
			anchoredPopover(c, p, gaugeAnchor, &a.ContextGaugePopover, 268, true, true, func() {
				rep := a.Engine.InspectThreadContext("")
				if t != nil {
					rep = a.Engine.InspectThreadContext(t.ID)
				}
				if rep.UsedTokens > 0 {
					ctxUsed = rep.UsedTokens
				}
				if rep.WindowTokens > 0 {
					ctxWin = rep.WindowTokens
				}
				ui.Column(c).FillWidth().Padding(12).Gap(8).Children(func() {
					ui.Row(c).FillWidth().Justify(ui.SpaceBetween).AlignItems(ui.Center).Children(func() {
						ui.Text(c, a.tr("Context Window", "上下文窗口")).FontSize(12).FontWeight(600).TextColor(p.Foreground)
						ui.Textf(c, "%.0f%% used", rep.UsedPct).Font(monoFont).FontFeatures("tnum").FontSize(11).TextColor(p.MutedForeground)
					})
					ui.Row(c).FillWidth().Justify(ui.SpaceBetween).Children(func() {
						ui.Text(c, "Tokens").FontSize(11.5).TextColor(p.MutedForeground)
						ui.Textf(c, "%s / %s", formatContextCount(ctxUsed), formatContextCount(ctxWin)).Font(monoFont).FontFeatures("tnum").FontSize(11).TextColor(p.Foreground)
					})
					ui.Row(c).FillWidth().Justify(ui.SpaceBetween).Children(func() {
						ui.Text(c, "KV Prefix Cache").FontSize(11.5).TextColor(p.MutedForeground)
						ui.Textf(c, "%.0f%% hit", rep.CacheHitPct).Font(monoFont).FontFeatures("tnum").FontSize(11).TextColor(p.Success)
					})
					if rep.ImageCount > 0 {
						ui.Row(c).FillWidth().Justify(ui.SpaceBetween).Children(func() {
							ui.Text(c, a.tr("Images in Context", "上下文图片占用")).FontSize(11.5).TextColor(p.MutedForeground)
							ui.Textf(c, "%d (%s)", rep.ImageCount, formatContextCount(rep.ImageTokens)).Font(monoFont).FontFeatures("tnum").FontSize(11).TextColor(p.Ember)
						})
					}
					if dedupTok > 0 {
						ui.Row(c).FillWidth().Justify(ui.SpaceBetween).Children(func() {
							ui.Text(c, "ReadCache Saved").FontSize(11.5).TextColor(p.MutedForeground)
							ui.Textf(c, "%s tok", formatIntCommas(dedupTok)).Font(monoFont).FontFeatures("tnum").FontSize(11).TextColor(p.ForegroundSoft)
						})
					}
					ui.Textf(c, a.tr("Auto-compacts at %d%% preserving frozen system prefix.", "达到 %d%% 时自动压缩并保留系统前缀缓存。"), a.Engine.Config.AutoCompactThreshold).
						FontSize(10.5).TextColor(p.Faint).Wrap()

					// Primary Entry to Side-by-Side Context Window Inspector & Surgical Pruner
					openInspBtn := ui.Row(c).FillWidth().Height(30).Padding(0, 10).Radius(8).
						Background(p.Primary).AlignItems(ui.Center).Justify(ui.Center).Gap(6).Cursor(ui.CursorPointer)
					if openInspBtn.Hovered() {
						openInspBtn.Opacity(0.9)
					}
					openInspBtn.Children(func() {
						ui.Icon(c, IconContext).Size(12, 12).TextColor(p.PrimaryText)
						ui.Text(c, a.tr("Inspect & Prune Context →", "查看并定点清理上下文 →")).
							FontSize(11.5).FontWeight(600).TextColor(p.PrimaryText).SingleLine()
					})
					if openInspBtn.Clicked() {
						a.ContextGaugePopover = false
						a.OpenDock(DockContext)
					}

					if t != nil && len(t.Turns) >= 2 {
						if secondaryBtn(c, p, a.tr("Compact Context Now", "立即压缩上下文")).Clicked() {
							a.Engine.CompactThread(t.ID)
							a.ContextGaugePopover = false
							c.Toast(a.tr("Running prefix-preserving compaction…", "正在执行保留前缀的上下文压缩…"))
						}
					}
				})
			})

			// 5. Fixed-Slot `✨` Prompt Optimizer Button (ALWAYS occupies 26x26 so typing NEVER shifts toolbar buttons!)
			trimmedDraft := strings.TrimSpace(a.ComposerText)
			hasDraft := trimmedDraft != "" && trimmedDraft != "/"
			if a.OptimizingPrompt {
				ui.Box(c).Size(26, 26).Shrink(0).AlignItems(ui.Center).Justify(ui.Center).Children(func() {
					ui.Spinner(c).Size(12, 12)
				})
			} else {
				sparkBox := ui.Box(c).Size(26, 26).Radius(6).Shrink(0).AlignItems(ui.Center).Justify(ui.Center)
				if hasDraft {
					sparkBox.Cursor(ui.CursorPointer).Tooltip("Optimize prompt with AI (✨)")
					if sparkBox.Hovered() {
						sparkBox.Background(p.Muted)
					}
				} else {
					sparkBox.Opacity(0.32)
				}
				sparkBox.Children(func() {
					ui.Icon(c, IconSparkles).Size(13, 13).TextColor(p.MutedForeground)
				})
				if hasDraft && sparkBox.Clicked() {
					a.OptimizingPrompt = true
					draft := a.ComposerText
					a.Engine.OptimizeUserPrompt(draft, func(improved string, err error) {
						a.DispatchUI(func() {
							a.OptimizingPrompt = false
							if err == nil && strings.TrimSpace(improved) != "" {
								a.ComposerText = improved
							}
						})
					})
				}
			}

			// 6. Circular Send / Queue / Stop Action Button (properly muted when empty!)
			canSubmit := hasDraft || len(a.Attachments) > 0 || len(a.AttachedFiles) > 0
			if isWorking && !canSubmit && t != nil {
				// Stop active stream
				stopBtn := ui.Box(c).Size(28, 28).Radius(14).Shrink(0).
					Background(p.DestructiveBg).Border(1, p.Destructive).
					AlignItems(ui.Center).Justify(ui.Center).Cursor(ui.CursorPointer).Tooltip("Stop generation")
				stopBtn.Children(func() {
					ui.Icon(c, IconSquare).Size(10, 10).TextColor(p.Destructive)
				})
				if stopBtn.Clicked() {
					a.Engine.CancelThread(t.ID)
				}
			} else if isWorking && canSubmit {
				// Queue / Steer while working
				qTip := "Queue follow-up message"
				if a.Engine.Config.FollowUpMode == "steer" {
					qTip = "Steer active agent live"
				}
				qBtn := ui.Box(c).Size(28, 28).Radius(14).Shrink(0).
					Background(p.Ember).AlignItems(ui.Center).Justify(ui.Center).Cursor(ui.CursorPointer).Tooltip(qTip)
				qBtn.Children(func() {
					ui.Icon(c, IconArrowUp).Size(14, 14).TextColor(ui.Hex("#ffffff"))
				})
				if qBtn.Clicked() {
					a.submitComposer(c, t)
				}
			} else {
				// Normal Send button: muted disabled look when empty, crisp solid Primary when ready!
				btnBg := p.Muted
				iconCol := p.Faint
				cur := ui.CursorDefault
				if canSubmit {
					btnBg = p.Primary
					iconCol = p.PrimaryText
					cur = ui.CursorPointer
				}
				sendBtn := ui.Box(c).Size(28, 28).Radius(14).Shrink(0).
					Background(btnBg).AlignItems(ui.Center).Justify(ui.Center).Cursor(cur)
				if canSubmit && sendBtn.Hovered() {
					sendBtn.Opacity(0.88)
				}
				sendBtn.Children(func() {
					ui.Icon(c, IconArrowUp).Size(14, 14).TextColor(iconCol)
				})
				if canSubmit && sendBtn.Clicked() {
					a.submitComposer(c, t)
				}
			}
		})
	})
}

// renderGroupedModelPopover renders the multi-provider grouped model picker with search,
// Favorites section, collapsible provider groups, capability badges, and star toggles.
func (a *App) renderGroupedModelPopover(c *ui.Context, p Palette, anchor ui.Element, t *agent.Thread, activeRef string) {
	if !a.ModelPopover {
		return
	}
	groups := a.Engine.Config.EnabledProviderGroups()
	q := strings.ToLower(strings.TrimSpace(a.ModelSearch))

	// Flatten visible selectable rows for ↑ / ↓ / Enter keyboard navigation
	var flat []modelRowItem
	var favItems []modelRowItem
	for _, g := range groups {
		for _, m := range g.Models {
			ref := g.Provider.ID + ":" + m.ID
			if q != "" && !strings.Contains(strings.ToLower(m.Name), q) &&
				!strings.Contains(strings.ToLower(m.ID), q) &&
				!strings.Contains(strings.ToLower(g.Provider.Name), q) {
				continue
			}
			if a.Engine.Config.IsFavoriteModel(ref) {
				favItems = append(favItems, modelRowItem{
					Ref: ref, ProviderID: g.Provider.ID, ProviderName: g.Provider.Name,
					ProviderType: g.Provider.Type, Model: m, FromFav: true,
				})
			}
		}
	}
	flat = append(flat, favItems...)
	for _, g := range groups {
		if q == "" && a.Engine.Config.IsProviderCollapsed(g.Provider.ID) {
			continue
		}
		for _, m := range g.Models {
			if q != "" && !strings.Contains(strings.ToLower(m.Name), q) &&
				!strings.Contains(strings.ToLower(m.ID), q) &&
				!strings.Contains(strings.ToLower(g.Provider.Name), q) {
				continue
			}
			flat = append(flat, modelRowItem{
				Ref: g.Provider.ID + ":" + m.ID, ProviderID: g.Provider.ID,
				ProviderName: g.Provider.Name, ProviderType: g.Provider.Type, Model: m,
			})
		}
	}
	if a.ModelSelected >= len(flat) {
		a.ModelSelected = 0
	}

	selectModel := func(ref string) {
		tid := ""
		if t != nil {
			tid = t.ID
		}
		a.Engine.SetThreadModelOverride(tid, ref)
		a.ModelPopover = false
	}

	anchoredPopover(c, p, anchor, &a.ModelPopover, 332, true, true, func() {
		ui.Column(c).FillWidth().Children(func() {
			ui.Row(c).FillWidth().Height(35).Padding(0, 8, 0, 11).
				BorderWidth(0, 0, 1, 0).BorderColor(p.Border).
				AlignItems(ui.Center).Gap(6).Children(func() {
				ui.Icon(c, IconSearch).Size(13, 13).TextColor(p.Faint)
				searchIn := ui.TextInputBase(c, &a.ModelSearch).Grow(1).MinWidth(0).FontSize(12.5).TextColor(p.Foreground).
					Placeholder("Search models…").PlaceholderColor(p.Faint).AutoFocus()
				searchIn.OnTextKey(func(k ui.TextKey) bool {
					if len(flat) == 0 {
						return false
					}
					switch k.Key {
					case ui.KeyDown:
						a.ModelSelected = (a.ModelSelected + 1) % len(flat)
						return true
					case ui.KeyUp:
						a.ModelSelected = (a.ModelSelected - 1 + len(flat)) % len(flat)
						return true
					case ui.KeyEnter:
						selectModel(flat[a.ModelSelected].Ref)
						return true
					}
					return false
				})
				syncBtn := iconBtn(c, p, IconRefresh, 12, false, "Sync /models from API endpoints")
				if syncBtn.Clicked() {
					a.Engine.SyncAllProviderModels()
					c.Toast("Syncing live /models from enabled providers…")
				}
			})

			ui.Scroll(c).FillWidth().MaxHeight(396).Padding(6).Children(func() {
				kbMoved := a.ModelSelected != a.ModelLastSel
				a.ModelLastSel = a.ModelSelected
				ui.Column(c).FillWidth().Gap(4).Children(func() {
					rowCursor := 0

					// 1. ★ Favorites Section (uniform 28px single-line rows matching provider sections below!)
					if len(favItems) > 0 {
						ui.Column(c).FillWidth().Gap(1).Children(func() {
							ui.Row(c).FillWidth().Padding(2, 8).AlignItems(ui.Center).Gap(5).Children(func() {
								ui.Icon(c, IconStarFilled).Size(10, 10).TextColor(p.MutedForeground)
								ui.Text(c, a.tr("Favorites", "收藏模型")).FontSize(10.5).FontWeight(600).TextColor(p.MutedForeground)
							})
							for _, item := range favItems {
								idx := rowCursor
								rowCursor++
								provCollapsed := q == "" && a.Engine.Config.IsProviderCollapsed(item.ProviderID)
								effActive := ""
								if provCollapsed {
									effActive = activeRef
								}
								a.renderModelPickerRow(c, p, item, effActive, idx == a.ModelSelected && q != "", kbMoved && idx == a.ModelSelected, true, selectModel)
							}
						})
						ui.Box(c).FillWidth().Height(1).Background(p.Border).MarginY(2)
					}

					// 2. Collapsible Provider Groups
					for _, g := range groups {
						prov := g.Provider
						var matched []config.ModelSpec
						for _, m := range g.Models {
							if q == "" || strings.Contains(strings.ToLower(m.Name), q) ||
								strings.Contains(strings.ToLower(m.ID), q) ||
								strings.Contains(strings.ToLower(prov.Name), q) {
								matched = append(matched, m)
							}
						}
						if len(matched) == 0 {
							if prov.ID == "openkodo" && q == "" {
								ui.Column(c).FillWidth().Gap(2).Children(func() {
									hdr := ui.Row(c).FillWidth().Height(26).Padding(0, 6).Radius(6).
										Justify(ui.SpaceBetween).AlignItems(ui.Center)
									hdr.Children(func() {
										ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
											providerBadge(c, p, prov.Type, 16)
											ui.Text(c, prov.Name).FontSize(11).FontWeight(600).TextColor(p.MutedForeground).SingleLine()
										})
									})
									syncRow := ui.Row(c).FillWidth().Height(28).Padding(0, 8).Radius(6).
										AlignItems(ui.Center).Gap(6).Cursor(ui.CursorPointer)
									if syncRow.Hovered() {
										syncRow.Background(p.Muted)
									}
									syncRow.Children(func() {
										ui.Text(c, "Sign in or sync models in Settings…").FontSize(11.5).TextColor(p.MutedForeground).SingleLine()
									})
									if syncRow.Clicked() {
										a.ModelPopover = false
										a.SettingsOpen = true
										a.SettingsSection = "providers"
										a.SelectedProviderID = "openkodo"
									}
								})
							}
							continue
						}
						collapsed := q == "" && a.Engine.Config.IsProviderCollapsed(prov.ID)

						ui.Column(c).FillWidth().Gap(2).Children(func() {
							hdr := ui.Row(c).FillWidth().Height(26).Padding(0, 6).Radius(6).
								Justify(ui.SpaceBetween).AlignItems(ui.Center).Cursor(ui.CursorPointer)
							if hdr.Hovered() {
								hdr.Background(p.Muted)
							}
							hdr.Children(func() {
								ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
									providerBadge(c, p, prov.Type, 16)
									ui.Text(c, prov.Name).FontSize(11).FontWeight(600).TextColor(p.MutedForeground).SingleLine()
								})
								ui.Row(c).AlignItems(ui.Center).Gap(4).Children(func() {
									ui.Text(c, itoa(len(matched))).Font(monoFont).FontSize(10).TextColor(p.Faint)
									chev := IconChevronDown
									if collapsed {
										chev = IconChevronRight
									}
									ui.Icon(c, chev).Size(10.5, 10.5).TextColor(p.Faint)
								})
							})
							if hdr.Clicked() {
								a.Engine.Config.ToggleProviderCollapsed(prov.ID)
								_ = a.Engine.Config.Save()
							}

							if !collapsed {
								for _, m := range matched {
									idx := rowCursor
									rowCursor++
									item := modelRowItem{
										Ref:          prov.ID + ":" + m.ID,
										ProviderID:   prov.ID,
										ProviderName: prov.Name,
										ProviderType: prov.Type,
										Model:        m,
									}
									a.renderModelPickerRow(c, p, item, activeRef, idx == a.ModelSelected, kbMoved && idx == a.ModelSelected, false, selectModel)
								}
							}
						})
					}

					if len(flat) == 0 {
						ui.Text(c, "No matching models enabled").FontSize(12).TextColor(p.MutedForeground).Padding(12)
					}
				})
			})

			// Footer link to Custom Providers manager
			footer := ui.Row(c).FillWidth().Height(32).Padding(0, 12).
				BorderWidth(1, 0, 0, 0).BorderColor(p.Border).
				Justify(ui.SpaceBetween).AlignItems(ui.Center).Cursor(ui.CursorPointer)
			if footer.Hovered() {
				footer.Background(p.Muted)
			}
			footer.Children(func() {
				ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
					ui.Icon(c, IconPlus).Size(12, 12).TextColor(p.MutedForeground)
					ui.Text(c, "Manage Providers & Custom Endpoints…").FontSize(11.5).FontWeight(500).TextColor(p.ForegroundSoft)
				})
				ui.Icon(c, IconChevronRight).Size(11, 11).TextColor(p.Faint)
			})
			if footer.Clicked() {
				a.ModelPopover = false
				a.SettingsSection = "providers"
				a.SettingsOpen = true
			}
		})
	})
}

func (a *App) renderModelPickerRow(c *ui.Context, p Palette, item modelRowItem, activeRef string, kbHighlight bool, scrollIntoView bool, showProvSub bool, onSelect func(string)) {
	isCurrent := item.Ref == activeRef
	isFav := a.Engine.Config.IsFavoriteModel(item.Ref)
	bg := ui.Transparent
	if isCurrent || kbHighlight {
		bg = p.Muted
	}

	starClicked := false
	row := ui.Row(c).FillWidth().Height(28).Padding(0, 8).Radius(6).Background(bg).
		Justify(ui.SpaceBetween).AlignItems(ui.Center).Gap(6).Cursor(ui.CursorPointer)
	if row.Hovered() {
		row.Background(p.Muted)
	}
	if scrollIntoView {
		row.ScrollIntoView()
	}
	hovered := row.Hovered()

	row.Children(func() {
		ui.Row(c).Grow(1).MinWidth(0).AlignItems(ui.Center).Gap(7).Children(func() {
			if isCurrent {
				ui.Icon(c, IconCheck).Size(12, 12).TextColor(p.Foreground)
			} else {
				ui.Box(c).Size(12, 12)
			}
			// Uniform single-line model row — ZERO multi-line height mismatch between Favorites & Providers!
			ui.Text(c, item.Model.Name).FontSize(12).FontWeight(500).TextColor(p.Foreground).MaxLines(1)
		})

		// Subtle provider hint (in Favorites) + Media/Capability glyphs + quiet Star toggle
		ui.Row(c).Shrink(0).AlignItems(ui.Center).Gap(5).Children(func() {
			if showProvSub {
				ui.Text(c, item.ProviderName).FontSize(10).TextColor(p.Faint).SingleLine()
			}
			mKind := item.Model.EffectiveKind()
			if mKind == "image" {
				ui.Row(c).Padding(1, 5).Radius(4).Background(p.Canvas).Border(1, p.Border).AlignItems(ui.Center).Gap(3).Children(func() {
					ui.Icon(c, IconCamera).Size(10, 10).TextColor(p.Ember)
					ui.Text(c, "IMAGE").Font(monoFont).FontSize(8.5).TextColor(p.MutedForeground).SingleLine()
				})
			} else if mKind == "video" {
				ui.Row(c).Padding(1, 5).Radius(4).Background(p.Canvas).Border(1, p.Border).AlignItems(ui.Center).Gap(3).Children(func() {
					ui.Icon(c, IconVideo).Size(10, 10).TextColor(p.Ember)
					ui.Text(c, "VIDEO").Font(monoFont).FontSize(8.5).TextColor(p.MutedForeground).SingleLine()
				})
			} else {
				if item.Model.SupportsTools {
					ui.Icon(c, IconCode).Size(11, 11).TextColor(p.Faint)
				}
				if item.Model.SupportsVision {
					ui.Icon(c, IconEye).Size(11, 11).TextColor(p.Faint)
				}
				if item.Model.SupportsReasoning {
					ui.Icon(c, IconLightbulb).Size(11.5, 11.5).TextColor(p.Faint)
				}
			}
			if isFav || hovered {
				stIcon := IconStar
				stCol := p.Faint
				if isFav {
					stIcon = IconStarFilled
					stCol = p.MutedForeground
				}
				sb := ui.Box(c).Size(18, 18).Radius(4).AlignItems(ui.Center).Justify(ui.Center).Children(func() {
					ui.Icon(c, stIcon).Size(10.5, 10.5).TextColor(stCol)
				})
				if sb.Clicked() {
					starClicked = true
				}
			}
		})
	})

	if starClicked {
		a.Engine.Config.ToggleFavoriteModel(item.Ref)
		_ = a.Engine.Config.Save()
	} else if row.Clicked() {
		onSelect(item.Ref)
	}
}

func (a *App) renderSlashAnchoredPopover(c *ui.Context, p Palette, anchor ui.Element, t *agent.Thread, entries []slashEntry) {
	if !a.SlashPopover || len(entries) == 0 {
		return
	}
	anchoredPopover(c, p, anchor, &a.SlashPopover, 388, true, false, func() {
		kbMoved := a.SlashSelected != a.SlashLastSel
		a.SlashLastSel = a.SlashSelected
		ui.Column(c).FillWidth().Children(func() {
			ui.Row(c).FillWidth().Height(30).Padding(0, 11).
				BorderWidth(0, 0, 1, 0).BorderColor(p.Border).
				Justify(ui.SpaceBetween).AlignItems(ui.Center).Children(func() {
				ui.Text(c, a.tr("Slash Actions, Prompts & Skills", "快捷指令、提示词与技能")).FontSize(10.5).FontWeight(600).TextColor(p.MutedForeground)
				ui.Text(c, "↑↓ · Tab/↵").Font(monoFont).FontSize(10).TextColor(p.Faint)
			})
			// Snapped height: 1 section header (20px) + 7 rows * 28px + gaps + pad = 238px (zero half-clipped rows!)
			ui.Scroll(c).FillWidth().MaxHeight(238).Padding(5).Children(func() {
				ui.Column(c).FillWidth().Gap(2).Children(func() {
					lastKind := ""
					for idx, item := range entries {
						it := item
						if it.Kind != lastKind {
							lastKind = it.Kind
							secTitle := "COMMANDS"
							if it.Kind == "prompt" {
								secTitle = "PROMPT TEMPLATES"
							} else if it.Kind == "skill" {
								secTitle = "SKILLS"
							}
							ui.Row(c).FillWidth().Height(20).Padding(0, 8).AlignItems(ui.Center).Children(func() {
								ui.Text(c, secTitle).FontSize(9.5).FontWeight(600).TextColor(p.Faint)
							})
						}
						sel := idx == a.SlashSelected
						r := ui.Row(c).FillWidth().Height(28).Padding(0, 8).Radius(6).
							Justify(ui.SpaceBetween).AlignItems(ui.Center).Gap(8).Cursor(ui.CursorPointer)
						if sel || r.Hovered() {
							r.Background(p.Muted)
						}
						if sel && kbMoved {
							r.ScrollIntoView()
						}
						r.Children(func() {
							// Distinct vector glyph per command/prompt/skill — NEVER '/ /compact' double-slash!
							ic := IconTerminal
							switch it.Cmd {
							case "/context":
								ic = IconContext
							case "/compact":
								ic = IconBolt
							case "/image":
								ic = IconCamera
							case "/video":
								ic = IconVideo
							case "/worktree":
								ic = IconGitBranch
							case "/diff":
								ic = IconGitDiff
							case "/commit":
								ic = IconGitCommit
							case "/files":
								ic = IconFolder
							case "/browser":
								ic = IconGlobe
							case "/swarm":
								ic = IconLayers
							case "/providers", "/settings":
								ic = IconSettings
							}
							if it.Kind == "prompt" {
								ic = IconSparkles
							} else if it.Kind == "skill" {
								ic = IconBook
							}
							ui.Row(c).Grow(1).MinWidth(0).AlignItems(ui.Center).Gap(8).Children(func() {
								ui.Icon(c, ic).Size(12.5, 12.5).TextColor(p.MutedForeground)
								ui.Text(c, it.Label).Font(monoFont).FontSize(11.5).FontWeight(600).TextColor(p.Foreground).SingleLine()
								ui.Text(c, it.Desc).FontSize(11.5).TextColor(p.MutedForeground).MaxLines(1)
							})
						})
						if r.Clicked() {
							a.applySlashEntry(c, t, it)
						}
					}
				})
			})
		})
	})
}

func (a *App) renderRefAnchoredPopover(c *ui.Context, p Palette, anchor ui.Element, ws string, entries []refEntry) {
	if !a.RefPopover {
		return
	}
	anchoredPopover(c, p, anchor, &a.RefPopover, 384, true, false, func() {
		ui.Column(c).FillWidth().Children(func() {
			if a.RefTokenStart < 0 {
				popoverSearchHeader(c, p, &a.RefQuery, a.tr("Search @git-diff, @terminal, files, or sessions…", "搜索 @git-diff、@terminal、文件或会话…"), func(k ui.TextKey) bool {
					if len(entries) == 0 {
						return false
					}
					switch k.Key {
					case ui.KeyDown:
						a.RefSelected = (a.RefSelected + 1) % len(entries)
						return true
					case ui.KeyUp:
						a.RefSelected = (a.RefSelected - 1 + len(entries)) % len(entries)
						return true
					case ui.KeyEnter:
						a.applyRefEntry(entries[a.RefSelected])
						return true
					}
					return false
				})
				entries = a.buildRefEntries(ws, a.RefQuery)
			} else {
				ui.Row(c).FillWidth().Height(30).Padding(0, 11).
					BorderWidth(0, 0, 1, 0).BorderColor(p.Border).
					Justify(ui.SpaceBetween).AlignItems(ui.Center).Children(func() {
					ui.Text(c, a.tr("Reference Context (@)", "引用上下文 (@)")).FontSize(10.5).FontWeight(600).TextColor(p.MutedForeground)
					ui.Text(c, "↑↓ · Tab/↵").Font(monoFont).FontSize(10).TextColor(p.Faint)
				})
			}

			kbMoved := a.RefSelected != a.RefLastSel
			a.RefLastSel = a.RefSelected

			// Snapped height accounting for 20px category headers — zero orphaned bottom header!
			ui.Scroll(c).FillWidth().MaxHeight(234).Padding(5).Children(func() {
				ui.Column(c).FillWidth().Gap(2).Children(func() {
					if len(entries) == 0 {
						ui.Text(c, a.tr("No matching files or context", "未找到匹配的文件或上下文")).FontSize(12).TextColor(p.MutedForeground).Padding(10)
					}
					lastGroup := ""
					for idx, item := range entries {
						it := item
						grp := "WORKSPACE FILES"
						switch it.Kind {
						case "context":
							grp = "LIVE CONTEXT"
						case "file", "folder":
							grp = "WORKSPACE FILES & FOLDERS"
						case "session":
							grp = "SESSIONS"
						case "skill":
							grp = "SKILLS"
						}
						if grp != lastGroup {
							lastGroup = grp
							ui.Row(c).FillWidth().Height(20).Padding(0, 8).AlignItems(ui.Center).Children(func() {
								ui.Text(c, grp).FontSize(9.5).FontWeight(600).TextColor(p.Faint)
							})
						}
						sel := idx == a.RefSelected
						r := ui.Row(c).FillWidth().Height(28).Padding(0, 8).Radius(6).
							Justify(ui.SpaceBetween).AlignItems(ui.Center).Gap(8).Cursor(ui.CursorPointer)
						if sel || r.Hovered() {
							r.Background(p.Muted)
						}
						if sel && kbMoved {
							r.ScrollIntoView()
						}
						r.Children(func() {
							ic := IconFileCode
							switch {
							case it.Value == "@git-diff":
								ic = IconGitDiff
							case it.Value == "@terminal":
								ic = IconTerminal
							case it.Kind == "folder":
								ic = IconFolder
							case it.Kind == "skill":
								ic = IconSparkles
							case it.Kind == "session":
								ic = IconMessage
							}
							ui.Row(c).Grow(1).MinWidth(0).AlignItems(ui.Center).Gap(7).Children(func() {
								ui.Icon(c, ic).Size(12.5, 12.5).TextColor(p.MutedForeground)
								ui.Text(c, it.Title).Font(monoFont).FontSize(11.5).TextColor(p.Foreground).MaxLines(1)
							})
							ui.Text(c, it.Meta).Font(monoFont).FontSize(10).TextColor(p.Faint).SingleLine()
						})
						if r.Clicked() {
							a.applyRefEntry(it)
						}
					}
				})
			})
		})
	})
}

func humanToolInfo(rawName, rawDesc string) (category, title, desc string) {
	switch rawName {
	case "read_file":
		return "PROJECT & FILES", "Read File", "Read targeted line ranges with dedup cache"
	case "edit_file":
		return "PROJECT & FILES", "Edit File", "Apply surgical code edits in workspace"
	case "write_file":
		return "PROJECT & FILES", "Write File", "Create or overwrite files inside workspace"
	case "list_files":
		return "PROJECT & FILES", "Explore Directory", "List workspace files and structure"
	case "grep_search":
		return "PROJECT & FILES", "Search Code (ripgrep)", "Fast regex search across repository"
	case "run_shell":
		return "EXECUTION & AGENTS", "Shell Command", "Run tests, builds, and git commands"
	case "spawn_subagent":
		return "EXECUTION & AGENTS", "Parallel Sub-Agent", "Delegate scoped subtasks concurrently"
	case "read_skill":
		return "EXECUTION & AGENTS", "Load Skill Guide", "Read local SKILL.md workflows on demand"
	case "ask_user":
		return "EXECUTION & AGENTS", "Clarifying Question", "Ask structured multiple-choice questions"
	case "browser_open", "browser_read", "browser_screenshot":
		return "BROWSER & PREVIEW", strings.ReplaceAll(strings.Title(strings.ReplaceAll(rawName, "_", " ")), "Url", "URL"), rawDesc
	case "generate_image":
		return "MEDIA & ASSETS", "Generate Image", "Render UI assets & images via OpenKodo image models"
	case "generate_video":
		return "MEDIA & ASSETS", "Generate Video", "Render MP4 motion clips via OpenKodo video models"
	default:
		return "OTHER TOOLS", rawName, rawDesc
	}
}

func (a *App) renderToolsCapabilitiesPopover(c *ui.Context, p Palette, anchor ui.Element) {
	anchoredPopover(c, p, anchor, &a.ToolsPopover, 348, true, false, func() {
		ui.Column(c).FillWidth().Children(func() {
			popoverSearchHeader(c, p, &a.ToolsSearch, "Search tools, MCP, or skills…", nil)

			ui.Row(c).FillWidth().Padding(6, 10).
				BorderWidth(0, 0, 1, 0).BorderColor(p.Border).
				Justify(ui.SpaceBetween).AlignItems(ui.Center).Children(func() {
				segmentedControl(c, p, []segmentOption{
					{ID: "tools", Label: "Tools & MCP"},
					{ID: "skills", Label: "Skills"},
				}, a.ToolsTab, func(tab string) {
					a.ToolsTab = tab
				})
				if a.ToolsTab == "tools" {
					ui.Row(c).Gap(3).Children(func() {
						if toolbarPill(c, p, nil, "Select all", false, false).Clicked() {
							a.Engine.SetAllToolsEnabled(true)
						}
						if toolbarPill(c, p, nil, "Clear", false, false).Clicked() {
							a.Engine.SetAllToolsEnabled(false)
						}
					})
				}
			})

			q := strings.ToLower(strings.TrimSpace(a.ToolsSearch))
			// Exact snapped height: 12px pad + 2 headers (44px) + 6 rows * 38px (228px) + 6 * 2px gaps (12px) = 296px (zero half-clipped switches!)
			ui.Scroll(c).FillWidth().MaxHeight(296).Padding(6, 8).Children(func() {
				ui.Column(c).FillWidth().Gap(2).Children(func() {
					if a.ToolsTab == "skills" {
						if len(a.Engine.Skills) == 0 {
							ui.Text(c, "No SKILL.md files discovered in workspace or ~/.agents/skills.").
								FontSize(11.5).TextColor(p.MutedForeground).Padding(8).Wrap()
						}
						for _, sk := range a.Engine.Skills {
							if q != "" && !strings.Contains(strings.ToLower(sk.Name), q) && !strings.Contains(strings.ToLower(sk.Description), q) {
								continue
							}
							skName := sk.Name
							r := ui.Row(c).FillWidth().Height(38).Padding(0, 8).Radius(7).
								Justify(ui.SpaceBetween).AlignItems(ui.Center).Gap(8)
							if r.Hovered() {
								r.Background(p.Muted)
							}
							r.Children(func() {
								ui.Column(c).Grow(1).MinWidth(0).Gap(1).Children(func() {
									ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
										ui.Text(c, sk.Name).Font(monoFont).FontSize(11.5).FontWeight(600).TextColor(p.Foreground).SingleLine()
										ui.Text(c, sk.Source).Font(monoFont).FontSize(9.5).TextColor(p.Faint).SingleLine()
									})
									if sk.Description != "" {
										ui.Text(c, sk.Description).FontSize(10.5).TextColor(p.MutedForeground).MaxLines(1)
									}
								})
								if toolbarPill(c, p, nil, "Use", false, false).Clicked() {
									a.ComposerText = strings.TrimSpace(fmt.Sprintf("Use skill `%s`: %s", skName, a.ComposerText))
									a.ToolsPopover = false
								}
							})
						}
						return
					}

					// Human-grouped capabilities + calm 30x17 compactSwitch (zero raw snake_case dump or giant black switches!)
					lastCat := ""
					for _, td := range tools.Definitions() {
						name := td.Function.Name
						cat, humanTitle, humanDesc := humanToolInfo(name, td.Function.Description)
						if q != "" && !strings.Contains(strings.ToLower(name), q) &&
							!strings.Contains(strings.ToLower(humanTitle), q) &&
							!strings.Contains(strings.ToLower(humanDesc), q) {
							continue
						}
						if cat != lastCat {
							lastCat = cat
							ui.Row(c).FillWidth().Height(22).Padding(0, 6).AlignItems(ui.Center).Children(func() {
								ui.Text(c, cat).FontSize(9.5).FontWeight(600).TextColor(p.Faint)
							})
						}
						enabled := a.Engine.IsToolEnabled(name)
						ui.Row(c).FillWidth().Height(38).Padding(0, 6).Radius(7).
							Justify(ui.SpaceBetween).AlignItems(ui.Center).Gap(10).Children(func() {
							ui.Column(c).Grow(1).MinWidth(0).Gap(1).Children(func() {
								ui.Text(c, humanTitle).FontSize(12).FontWeight(500).TextColor(p.Foreground).SingleLine()
								ui.Text(c, humanDesc).FontSize(10.5).TextColor(p.MutedForeground).MaxLines(1)
							})
							if compactSwitch(c, p, &enabled) {
								a.Engine.ToggleTool(name)
							}
						})
					}

					if a.Engine.MCP != nil {
						mcpDefs := a.Engine.MCP.ToolDefinitions()
						if len(mcpDefs) > 0 {
							ui.Row(c).FillWidth().Height(22).Padding(0, 6).AlignItems(ui.Center).Children(func() {
								ui.Text(c, "MCP SERVERS").FontSize(9.5).FontWeight(600).TextColor(p.Faint)
							})
							for _, td := range mcpDefs {
								name := td.Function.Name
								if q != "" && !strings.Contains(strings.ToLower(name), q) {
									continue
								}
								enabled := a.Engine.IsToolEnabled(name)
								ui.Row(c).FillWidth().Height(34).Padding(0, 6).Radius(7).
									Justify(ui.SpaceBetween).AlignItems(ui.Center).Gap(10).Children(func() {
									ui.Text(c, name).Font(monoFont).FontSize(11).TextColor(p.ForegroundSoft).MaxLines(1).Grow(1)
									if compactSwitch(c, p, &enabled) {
										a.Engine.ToggleTool(name)
									}
								})
							}
						}
					}
				})
			})

			foot := ui.Row(c).FillWidth().Height(30).Padding(0, 10).
				BorderWidth(1, 0, 0, 0).BorderColor(p.Border).
				Justify(ui.SpaceBetween).AlignItems(ui.Center).Cursor(ui.CursorPointer)
			if foot.Hovered() {
				foot.Background(p.Muted)
			}
			foot.Children(func() {
				ui.Text(c, "Manage MCP Servers & Skills…").FontSize(11).TextColor(p.MutedForeground)
				ui.Icon(c, IconChevronRight).Size(11, 11).TextColor(p.Faint)
			})
			if foot.Clicked() {
				a.ToolsPopover = false
				a.SettingsSection = "mcp"
				a.SettingsOpen = true
			}
		})
	})
}

func (a *App) renderWorkspacePopover(c *ui.Context, p Palette, anchor ui.Element, t *agent.Thread, ws string) {
	anchoredPopover(c, p, anchor, &a.WorkspacePopover, 330, true, false, func() {
		ui.Column(c).FillWidth().Padding(10).Gap(8).Children(func() {
			ui.Column(c).FillWidth().Gap(2).Padding(0, 4).Children(func() {
				ui.Text(c, "Active Workspace").FontSize(10.5).FontWeight(600).TextColor(p.Faint)
				ui.Text(c, ws).Font(monoFont).FontSize(11).TextColor(p.Foreground).Wrap()
				if t != nil {
					ui.Text(c, "Branch: "+t.Branch).Font(monoFont).FontSize(10.5).TextColor(p.MutedForeground)
				}
			})

			ui.Box(c).FillWidth().Height(1).Background(p.Border)

			// Spawn isolated parallel Git worktree
			wtRow := ui.Row(c).FillWidth().Padding(7, 8).Radius(6).AlignItems(ui.Center).Gap(8).Cursor(ui.CursorPointer)
			if wtRow.Hovered() {
				wtRow.Background(p.Muted)
			}
			wtRow.Children(func() {
				ui.Icon(c, IconGitBranch).Size(13.5, 13.5).TextColor(p.Ember)
				ui.Column(c).Gap(1).Children(func() {
					ui.Text(c, "New Isolated Git Worktree Session").FontSize(12).FontWeight(500).TextColor(p.Foreground)
					ui.Text(c, "Run a parallel agent on its own branch").FontSize(10.5).TextColor(p.MutedForeground)
				})
			})
			if wtRow.Clicked() {
				a.WorkspacePopover = false
				nt := a.Engine.NewThreadInWorkspace("Worktree Session", projectGroupKey(t, ws), true)
				a.NavigateToThread(nt.ID)
				c.Toast("Spawned isolated worktree " + nt.Branch)
			}

			// Remote SSH Session
			sshRow := ui.Row(c).FillWidth().Padding(7, 8).Radius(6).AlignItems(ui.Center).Gap(8).Cursor(ui.CursorPointer)
			if sshRow.Hovered() {
				sshRow.Background(p.Muted)
			}
			sshRow.Children(func() {
				ui.Icon(c, IconServer).Size(13.5, 13.5).TextColor(p.MutedForeground)
				ui.Text(c, "Connect Remote SSH Workspace…").FontSize(12).TextColor(p.ForegroundSoft)
			})
			if sshRow.Clicked() {
				a.WorkspacePopover = false
				a.NewSessionSSH = true
				a.NewSessionOpen = true
			}

			// Recent Workspaces list
			recents := a.Engine.RecentWorkspaces()
			if len(recents) > 0 {
				ui.Text(c, "RECENT DIRECTORIES").FontSize(10).FontWeight(600).TextColor(p.Faint).Padding(4, 4, 0, 4)
				for _, dir := range recents {
					d := dir
					isCur := d == ws
					r := ui.Row(c).FillWidth().Padding(5, 8).Radius(6).Justify(ui.SpaceBetween).AlignItems(ui.Center).Cursor(ui.CursorPointer)
					if r.Hovered() || isCur {
						r.Background(p.Muted)
					}
					r.Children(func() {
						ui.Row(c).Grow(1).MinWidth(0).AlignItems(ui.Center).Gap(6).Children(func() {
							ui.Icon(c, IconFolder).Size(12.5, 12.5).TextColor(p.MutedForeground)
							ui.Text(c, filepath.Base(d)).FontSize(12).TextColor(p.Foreground).SingleLine()
						})
						if isCur {
							ui.Icon(c, IconCheck).Size(11.5, 11.5).TextColor(p.Ember)
						}
					})
					if r.Clicked() && t != nil {
						a.Engine.ChangeThreadWorkspace(t.ID, d)
						a.WorkspacePopover = false
					}
				}
			}

			// Switch to arbitrary custom folder via native macOS Finder folder picker!
			ui.Row(c).FillWidth().Gap(6).Children(func() {
				ui.Box(c).Grow(1).Children(func() {
					if secondaryBtn(c, p, "Open Local Folder…").Clicked() {
						a.WorkspacePopover = false
						a.PickDirectoryNative("Open Workspace Folder", ws, func(chosen string) {
							if t != nil && len(t.Turns) == 0 {
								a.Engine.ChangeThreadWorkspace(t.ID, chosen)
							} else {
								nt := a.Engine.NewThreadInWorkspace("New Session", chosen, a.Engine.Config.AutoWorktree)
								a.NavigateToThread(nt.ID)
							}
							a.PendingToast = "Opened " + filepath.Base(chosen)
						})
					}
				})
				if iconBtn(c, p, IconPlus, 13, false, "New session options…").Clicked() {
					a.WorkspacePopover = false
					a.NewSessionSSH = false
					a.NewSessionDir = ws
					a.NewSessionOpen = true
				}
			})
		})
	})
}

func (a *App) executeSlashCommandNoCtx(raw string, t *agent.Thread) bool {
	fields := strings.Fields(strings.TrimSpace(raw))
	if len(fields) == 0 {
		return false
	}
	cmd := strings.ToLower(fields[0])

	// Check /prompts:<name>
	if strings.HasPrefix(cmd, "/prompts:") {
		pName := strings.TrimPrefix(fields[0], "/prompts:")
		for _, pr := range a.Engine.Config.Prompts {
			if strings.EqualFold(pr.Name, pName) {
				rest := strings.TrimSpace(strings.TrimPrefix(raw, fields[0]))
				full := pr.Content
				if rest != "" {
					full += "\n\n" + rest
				}
				if t != nil {
					a.Engine.SubmitOrQueuePrompt(t.ID, full, a.AttachedFiles, a.Attachments)
					a.AttachedFiles = nil
					a.Attachments = nil
				}
				return true
			}
		}
	}

	switch cmd {
	case "/context":
		a.OpenDock(DockContext)
		return true
	case "/image":
		a.PreviewMode = "media"
		a.MediaStudioKind = "image"
		a.OpenDock(DockPreview)
		return true
	case "/video":
		a.PreviewMode = "media"
		a.MediaStudioKind = "video"
		a.OpenDock(DockPreview)
		return true
	case "/compact":
		if t != nil {
			a.Engine.CompactThread(t.ID)
			a.PendingToast = "Running prefix-preserving compaction…"
		}
		return true
	case "/clear":
		if t != nil {
			a.Engine.ClearThread(t.ID)
			a.PendingToast = "Conversation cleared"
		}
		return true
	case "/worktree":
		nt := a.Engine.NewThread("Parallel Worktree", true)
		a.NavigateToThread(nt.ID)
		a.PendingToast = "Spawned isolated git worktree: " + nt.Branch
		return true
	case "/diff", "/changes":
		a.OpenDock(DockChanges)
		return true
	case "/commit", "/git":
		a.OpenDock(DockCommit)
		return true
	case "/files":
		a.OpenDock(DockFiles)
		return true
	case "/terminal":
		a.ToggleDock(DockTerminal)
		return true
	case "/browser", "/preview":
		a.OpenDock(DockPreview)
		return true
	case "/swarm":
		a.OpenDock(DockSwarm)
		return true
	case "/providers":
		a.SettingsSection = "providers"
		a.SettingsOpen = true
		return true
	case "/settings":
		a.SettingsOpen = true
		return true
	case "/turbo":
		a.Engine.SetAutonomyMode("turbo")
		a.PendingToast = "Autonomy: Turbo"
		return true
	case "/auto":
		a.Engine.SetAutonomyMode("auto")
		a.PendingToast = "Autonomy: Smart Auto"
		return true
	case "/ask":
		a.Engine.SetAutonomyMode("ask")
		a.PendingToast = "Autonomy: Ask Every Command"
		return true
	}
	return false
}

func firstStr(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

func truncateSingle(s string, max int) string {
	s = strings.ReplaceAll(strings.TrimSpace(s), "\n", " ")
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	return string(runes[:max]) + "…"
}
