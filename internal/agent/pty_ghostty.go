package agent

import (
	"os"
	"strings"
	"time"

	"github.com/OpenKodo/kodo/internal/terminal"
	ghostty "github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"
)

func resolveGhosttyFontFamily(codeFont string) string {
	switch codeFont {
	case "sf-mono":
		return "monospace"
	case "jetbrains":
		return "JetBrains Mono, Menlo, monospace"
	default:
		return "Menlo, monospace"
	}
}

// GhosttyLightTheme provides a low-glare, high-legibility light terminal theme matching Kodo's warm paper palette.
func GhosttyLightTheme() *ghostty.Theme {
	return &ghostty.Theme{
		Foreground:    ui.Hex("#1f2024"),
		Background:    ui.Hex("#fcfcfd"),
		Cursor:        ui.Hex("#1f2024"),
		CursorText:    ui.Hex("#fcfcfd"),
		Selection:     ui.RGBA(37, 99, 235, 0.16),
		SelectionText: ui.Hex("#1f2024"),
		Palette: [16]ui.Color{
			ui.Hex("#1f2024"), ui.Hex("#c92a2a"), ui.Hex("#1b7f4b"), ui.Hex("#9c6500"),
			ui.Hex("#1d4ed8"), ui.Hex("#862e9c"), ui.Hex("#0b7285"), ui.Hex("#646670"),
			ui.Hex("#7c7f8c"), ui.Hex("#dc2626"), ui.Hex("#16a34a"), ui.Hex("#ca8a04"),
			ui.Hex("#2563eb"), ui.Hex("#9333ea"), ui.Hex("#0891b2"), ui.Hex("#e5e6eb"),
		},
	}
}

// GhosttyDarkTheme provides a calm obsidian dark terminal theme with balanced ANSI contrast.
func GhosttyDarkTheme() *ghostty.Theme {
	return &ghostty.Theme{
		Foreground:    ui.Hex("#e5e6eb"),
		Background:    ui.Hex("#141518"),
		Cursor:        ui.Hex("#e5e6eb"),
		CursorText:    ui.Hex("#141518"),
		Selection:     ui.RGBA(96, 165, 250, 0.24),
		SelectionText: ui.Hex("#f4f5f8"),
		Palette: [16]ui.Color{
			ui.Hex("#1e2025"), ui.Hex("#f87171"), ui.Hex("#4ade80"), ui.Hex("#facc15"),
			ui.Hex("#60a5fa"), ui.Hex("#c084fc"), ui.Hex("#38bdf8"), ui.Hex("#d5d7df"),
			ui.Hex("#717582"), ui.Hex("#fca5a5"), ui.Hex("#86efac"), ui.Hex("#fde047"),
			ui.Hex("#93c5fd"), ui.Hex("#d8b4fe"), ui.Hex("#7dd3fc"), ui.Hex("#ffffff"),
		},
	}
}

func newPTYTab(id, title, dir string, dark bool, codeFont string, onInvalidate func()) *PTYTab {
	resolved := dir
	if resolved != "" {
		if info, err := os.Stat(resolved); err != nil || !info.IsDir() {
			resolved = ""
		}
	}
	if resolved == "" {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			resolved = home
		} else {
			resolved = "/"
		}
	}

	tab := &PTYTab{
		ID:    id,
		Title: title,
	}

	gt, err := ghostty.New(ghostty.Options{
		Dir:              resolved,
		ShellIntegration: true,
		Theme:            GhosttyLightTheme(),
		DarkTheme:        GhosttyDarkTheme(),
		Font: ghostty.Font{
			Family: resolveGhosttyFontFamily(codeFont),
			Size:   12.5,
			Weight: 400,
		},
		Padding:    ghostty.Padding{X: 12, Y: 10},
		RightClick: ghostty.RightClickContextMenu,
	})
	if err == nil && gt != nil {
		if dark {
			gt.UseTheme(GhosttyDarkTheme())
		} else {
			gt.UseTheme(GhosttyLightTheme())
		}
		tab.Ghostty = gt
		return tab
	}

	// Fallback for headless test containers where libghostty-vt is unavailable
	if sess, serr := terminal.Start(resolved, onInvalidate); serr == nil {
		tab.Session = sess
	}
	return tab
}

// ghosttyCloseWait bounds how long Close waits for the shell to exit after
// the terminal hangs it up. mygo kills a program that ignores the hangup after
// 2s, so 3s covers that and the process teardown.
const ghosttyCloseWait = 3 * time.Second

func (tab *PTYTab) Close() {
	if tab == nil {
		return
	}
	if tab.Ghostty != nil {
		gt := tab.Ghostty
		tab.Ghostty = nil
		_ = gt.Close()
		// Terminal.Close returns as soon as it hangs the process up; the shell
		// can still write to $HOME (e.g. macOS zsh session history) while it
		// exits. Wait for it so teardown cannot race those writes.
		select {
		case <-gt.Done():
		case <-time.After(ghosttyCloseWait):
		}
	}
	if tab.Session != nil {
		tab.Session.Close()
		tab.Session = nil
	}
}

func (tab *PTYTab) SendCommand(line string) {
	if tab == nil {
		return
	}
	if tab.Ghostty != nil {
		tab.Ghostty.Send([]byte(line + "\n"))
		return
	}
	if tab.Session != nil {
		_ = tab.Session.WriteCommand(line)
	}
}

func (tab *PTYTab) Interrupt() {
	if tab == nil {
		return
	}
	if tab.Ghostty != nil {
		tab.Ghostty.Send([]byte{0x03})
		return
	}
	if tab.Session != nil {
		tab.Session.Interrupt()
	}
}

func (tab *PTYTab) Clear() {
	if tab == nil {
		return
	}
	if tab.Ghostty != nil {
		if !tab.Ghostty.ClearScreen() {
			tab.Ghostty.Send([]byte{0x0c})
		}
		tab.Ghostty.ClearScrollback()
		return
	}
	if tab.Session != nil {
		tab.Session.Clear()
	}
}

func (tab *PTYTab) TailText(maxChars int) string {
	if tab == nil {
		return ""
	}
	if tab.Ghostty != nil {
		txt := strings.TrimSpace(tab.Ghostty.Text())
		if len(txt) > maxChars {
			txt = txt[len(txt)-maxChars:]
		}
		return txt
	}
	if tab.Session != nil {
		return tab.Session.Tail(maxChars)
	}
	return ""
}

func (tab *PTYTab) SyncTheme(dark bool, codeFont string) {
	if tab == nil || tab.Ghostty == nil {
		return
	}
	if dark != tab.lastDark {
		tab.lastDark = dark
		if dark {
			tab.Ghostty.UseTheme(GhosttyDarkTheme())
		} else {
			tab.Ghostty.UseTheme(GhosttyLightTheme())
		}
	}
	fam := resolveGhosttyFontFamily(codeFont)
	if fam != tab.lastFont {
		tab.lastFont = fam
		tab.Ghostty.SetFont(ghostty.Font{
			Family: fam,
			Size:   12.5,
			Weight: 400,
		})
	}
}
