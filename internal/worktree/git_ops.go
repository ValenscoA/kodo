package worktree

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

type GitFileChange struct {
	Path   string
	Name   string
	Dir    string
	Code   string // "M", "A", "D", "R", "?"
	Staged bool
}

type CommitEntry struct {
	Hash         string
	Short        string
	Subject      string
	Author       string
	RelativeTime string
}

type DetailedGitStatus struct {
	IsRepo   bool
	Branch   string
	Branches []string
	Ahead    int
	Behind   int
	Staged   []GitFileChange
	Unstaged []GitFileChange
	Stashes  []string
	Commits  []CommitEntry
}

// InspectGitStatus gathers complete staged/unstaged changes, branches, stashes, and recent commits for the Dock's Commit tab.
func InspectGitStatus(dir string) DetailedGitStatus {
	if !IsGitRepo(dir) {
		return DetailedGitStatus{Branch: filepath.Base(dir)}
	}
	st := DetailedGitStatus{
		IsRepo: true,
		Branch: CurrentBranch(dir),
	}

	// Local branches
	if bOut, err := runGit(dir, "for-each-ref", "--format=%(refname:short)", "refs/heads/"); err == nil {
		for _, b := range strings.Split(strings.TrimSpace(bOut), "\n") {
			b = strings.TrimSpace(b)
			if b != "" && !strings.HasPrefix(b, "kodo/") {
				st.Branches = append(st.Branches, b)
			}
		}
	}
	if len(st.Branches) == 0 && st.Branch != "" {
		st.Branches = []string{st.Branch}
	}

	// Ahead / behind upstream
	if abOut, err := runGit(dir, "rev-list", "--left-right", "--count", "HEAD...@{upstream}"); err == nil {
		fields := strings.Fields(strings.TrimSpace(abOut))
		if len(fields) == 2 {
			st.Ahead, _ = strconv.Atoi(fields[0])
			st.Behind, _ = strconv.Atoi(fields[1])
		}
	}

	// Porcelain status (-z emits unquoted NUL-delimited paths, preserving spaces and non-ASCII filenames)
	if pOut, err := runGit(dir, "-c", "core.quotepath=false", "status", "--porcelain=v1", "-z", "-uall"); err == nil {
		records := strings.Split(pOut, "\x00")
		for i := 0; i < len(records); i++ {
			rec := records[i]
			if len(rec) < 4 {
				continue
			}
			x := rec[0]
			y := rec[1]
			rel := rec[3:]
			if x == 'R' || x == 'C' || y == 'R' || y == 'C' {
				// Renames/copies emit `XY new_path\0old_path\0`; consume old_path.
				if i+1 < len(records) {
					i++
				}
			}
			if rel == "" || strings.HasPrefix(rel, ".kodo-worktrees/") {
				continue
			}
			base := filepath.Base(rel)
			parent := filepath.Dir(rel)
			if parent == "." {
				parent = ""
			}

			if x == '?' && y == '?' {
				st.Unstaged = append(st.Unstaged, GitFileChange{
					Path: rel, Name: base, Dir: parent, Code: "?", Staged: false,
				})
				continue
			}
			if x != ' ' && x != '?' {
				st.Staged = append(st.Staged, GitFileChange{
					Path: rel, Name: base, Dir: parent, Code: string(x), Staged: true,
				})
			}
			if y != ' ' && y != '?' {
				st.Unstaged = append(st.Unstaged, GitFileChange{
					Path: rel, Name: base, Dir: parent, Code: string(y), Staged: false,
				})
			}
		}
	}

	// Stashes
	if sOut, err := runGit(dir, "stash", "list", "-n", "8"); err == nil && strings.TrimSpace(sOut) != "" {
		for _, l := range strings.Split(strings.TrimSpace(sOut), "\n") {
			if strings.TrimSpace(l) != "" {
				st.Stashes = append(st.Stashes, strings.TrimSpace(l))
			}
		}
	}

	st.Commits = RecentCommits(dir, 14)
	return st
}

func StageFile(dir, relPath string) error {
	if !IsGitRepo(dir) {
		return fmt.Errorf("not a git repo")
	}
	_, err := runGit(dir, "add", "--", relPath)
	return err
}

func UnstageFile(dir, relPath string) error {
	if !IsGitRepo(dir) {
		return fmt.Errorf("not a git repo")
	}
	if _, err := runGit(dir, "rev-parse", "--verify", "HEAD"); err == nil {
		_, err := runGit(dir, "reset", "HEAD", "--", relPath)
		return err
	}
	_, err := runGit(dir, "rm", "--cached", "--", relPath)
	return err
}

func StageAll(dir string) error {
	if !IsGitRepo(dir) {
		return fmt.Errorf("not a git repo")
	}
	_, err := runGit(dir, "add", "-A")
	return err
}

func UnstageAll(dir string) error {
	if !IsGitRepo(dir) {
		return fmt.Errorf("not a git repo")
	}
	if _, err := runGit(dir, "rev-parse", "--verify", "HEAD"); err == nil {
		_, err := runGit(dir, "reset", "HEAD")
		return err
	}
	_, err := runGit(dir, "rm", "-r", "--cached", ".")
	return err
}

func DiscardFile(dir, relPath string) error {
	if !IsGitRepo(dir) {
		return fmt.Errorf("not a git repo")
	}
	// Check if file is tracked
	if _, err := runGit(dir, "ls-files", "--error-unmatch", "--", relPath); err == nil {
		_, err := runGit(dir, "checkout", "HEAD", "--", relPath)
		if err != nil {
			_, err = runGit(dir, "checkout", "--", relPath)
		}
		return err
	}
	// Untracked file -> remove safely inside workspace
	root, err := gitTopLevel(dir)
	if err != nil {
		root = dir
	}
	full := filepath.Join(dir, relPath)
	removeFileAndEmptyParents(root, full)
	return nil
}

// CommitStaged commits staged changes, or stages all changes first if nothing is staged yet.
func CommitStaged(dir, message string) error {
	if !IsGitRepo(dir) {
		return fmt.Errorf("not a git repo")
	}
	message = strings.TrimSpace(message)
	if message == "" {
		return fmt.Errorf("commit message is required")
	}
	// Check if index has staged changes
	cachedDiff, _ := runGit(dir, "diff", "--cached", "--name-only")
	if strings.TrimSpace(cachedDiff) == "" {
		if _, err := runGit(dir, "add", "-A"); err != nil {
			return err
		}
	}
	_, err := runGit(dir, "commit", "-m", message)
	return err
}

func SwitchOrCreateBranch(dir, branch string, createNew bool) error {
	if !IsGitRepo(dir) {
		return fmt.Errorf("not a git repo")
	}
	branch = strings.TrimSpace(branch)
	if branch == "" {
		return fmt.Errorf("branch name required")
	}
	if createNew {
		_, err := runGit(dir, "checkout", "-b", branch)
		return err
	}
	_, err := runGit(dir, "checkout", branch)
	return err
}

func GitPull(dir string) (string, error) {
	return runGit(dir, "pull", "--ff-only")
}

func GitPush(dir string) (string, error) {
	return runGit(dir, "push")
}

func StashSave(dir, msg string) error {
	args := []string{"stash", "push", "-u"}
	if strings.TrimSpace(msg) != "" {
		args = append(args, "-m", strings.TrimSpace(msg))
	}
	_, err := runGit(dir, args...)
	return err
}

func StashPop(dir string) error {
	_, err := runGit(dir, "stash", "pop")
	return err
}

func RecentCommits(dir string, limit int) []CommitEntry {
	if limit <= 0 {
		limit = 12
	}
	out, err := runGit(dir, "log", fmt.Sprintf("-n%d", limit), "--pretty=format:%H%x09%h%x09%s%x09%an%x09%cr")
	if err != nil || strings.TrimSpace(out) == "" {
		return nil
	}
	var list []CommitEntry
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		parts := strings.Split(line, "\t")
		if len(parts) < 5 {
			continue
		}
		list = append(list, CommitEntry{
			Hash:         parts[0],
			Short:        parts[1],
			Subject:      parts[2],
			Author:       parts[3],
			RelativeTime: parts[4],
		})
	}
	return list
}

func CommitDiff(dir, hash string) []FileDiff {
	if !IsGitRepo(dir) || strings.TrimSpace(hash) == "" {
		return nil
	}
	raw, err := runGit(dir, "show", "--no-color", "--format=", "-U3", hash)
	if err != nil || strings.TrimSpace(raw) == "" {
		return nil
	}
	return ParseUnifiedString(raw)
}

// ExplorerEntry represents a directory or file row in the Dock's Files Explorer.
type ExplorerEntry struct {
	RelPath  string
	Name     string
	Depth    int
	IsDir    bool
	Expanded bool
	Size     int64
	Lines    int
}

// BuildExplorerEntries walks the workspace respecting collapsed folders, hidden-file toggle, and filter query.
func BuildExplorerEntries(root string, collapsed map[string]bool, showHidden bool, filter string) []ExplorerEntry {
	if root == "" {
		return nil
	}
	q := strings.ToLower(strings.TrimSpace(filter))
	var out []ExplorerEntry
	maxEntries := 450

	var walk func(absDir, relDir string, depth int)
	walk = func(absDir, relDir string, depth int) {
		if len(out) >= maxEntries || depth > 7 {
			return
		}
		items, err := os.ReadDir(absDir)
		if err != nil {
			return
		}
		// Directories first, then alphabetical
		sort.Slice(items, func(i, j int) bool {
			di, dj := items[i].IsDir(), items[j].IsDir()
			if di != dj {
				return di
			}
			return strings.ToLower(items[i].Name()) < strings.ToLower(items[j].Name())
		})

		for _, it := range items {
			if len(out) >= maxEntries {
				return
			}
			name := it.Name()
			if name == ".git" || name == "node_modules" || name == ".kodo-worktrees" {
				continue
			}
			if !showHidden && strings.HasPrefix(name, ".") && name != ".env.example" && name != ".gitignore" {
				continue
			}
			rel := name
			if relDir != "" {
				rel = filepath.Join(relDir, name)
			}
			full := filepath.Join(absDir, name)

			if it.IsDir() {
				if q != "" {
					// When filtering, flatten matching files inside subdirectories
					walk(full, rel, depth+1)
					continue
				}
				isExp := !collapsed[rel]
				out = append(out, ExplorerEntry{
					RelPath:  rel,
					Name:     name,
					Depth:    depth,
					IsDir:    true,
					Expanded: isExp,
				})
				if isExp {
					walk(full, rel, depth+1)
				}
				continue
			}

			if q != "" && !strings.Contains(strings.ToLower(rel), q) {
				continue
			}
			var sz int64
			if info, err := it.Info(); err == nil {
				sz = info.Size()
			}
			out = append(out, ExplorerEntry{
				RelPath: rel,
				Name:    name,
				Depth:   depth,
				IsDir:   false,
				Size:    sz,
				Lines:   countTextFileLines(full),
			})
		}
	}

	walk(root, "", 0)
	return out
}

// ReadPreviewFile reads up to maxLines of a workspace text file for the Dock's Files Explorer preview pane.
func ReadPreviewFile(root, relPath string, maxLines int) (content string, totalLines int, isBinary bool, err error) {
	if maxLines <= 0 {
		maxLines = 400
	}
	full := filepath.Join(root, relPath)
	info, err := os.Stat(full)
	if err != nil {
		return "", 0, false, err
	}
	if info.IsDir() {
		return "", 0, false, fmt.Errorf("is a directory")
	}
	if info.Size() > 1024*1024 {
		return fmt.Sprintf("[File size %.1f MB — open in editor or @ mention line range]", float64(info.Size())/(1024*1024)), 0, false, nil
	}
	data, err := os.ReadFile(full)
	if err != nil {
		return "", 0, false, err
	}
	if bytes.IndexByte(data, 0) >= 0 {
		return "", 0, true, nil
	}
	rawText := strings.TrimRight(string(data), "\r\n")
	if rawText == "" {
		return "", 0, false, nil
	}
	lines := strings.Split(rawText, "\n")
	totalLines = len(lines)
	if len(lines) > maxLines {
		lines = lines[:maxLines]
	}
	return strings.Join(lines, "\n"), totalLines, false, nil
}
