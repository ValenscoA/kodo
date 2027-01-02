package worktree

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/OpenKodo/kodo/internal/config"
	"github.com/OpenKodo/kodo/internal/procutil"
)

type DiffStat struct {
	Path       string
	Status     string // "M", "A", "D", "?"
	Insertions int
	Deletions  int
}

type Checkpoint struct {
	ID               string    `json:"id"`
	Label            string    `json:"label"`
	CreatedAt        time.Time `json:"created_at"`
	RefHash          string    `json:"ref_hash,omitempty"`
	TreeHash         string    `json:"tree_hash,omitempty"`
	BackupDir        string    `json:"backup_dir,omitempty"` // fallback for non-git workspaces
	IsStash          bool      `json:"is_stash,omitempty"`
	TurnIndex        int       `json:"turn_index"`
	MessageCount     int       `json:"message_count"`
	IndexBackup      string    `json:"index_backup,omitempty"`      // pre-turn .git/index copy restored on rollback
	IgnoredFiles     []string  `json:"ignored_files,omitempty"`     // ignored files present before the turn
	IgnoredTruncated bool      `json:"ignored_truncated,omitempty"` // ignored list incomplete: skip destructive cleanup
}

// IsGitRepo reports whether dir sits inside a git work tree.
func IsGitRepo(dir string) bool {
	out, err := runGit(dir, "rev-parse", "--is-inside-work-tree")
	return err == nil && strings.TrimSpace(out) == "true"
}

func gitTopLevel(dir string) (string, error) {
	out, err := runGit(dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

func gitDirPath(dir string) (string, error) {
	out, err := runGit(dir, "rev-parse", "--git-dir")
	if err != nil {
		return "", err
	}
	p := strings.TrimSpace(out)
	if !filepath.IsAbs(p) {
		p = filepath.Join(dir, p)
	}
	return p, nil
}

// CurrentBranch returns the current git branch or folder name if not a git repo.
func CurrentBranch(dir string) string {
	out, err := runGit(dir, "symbolic-ref", "--short", "HEAD")
	if err == nil && strings.TrimSpace(out) != "" {
		return strings.TrimSpace(out)
	}
	out, err = runGit(dir, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil || strings.TrimSpace(out) == "" {
		return filepath.Base(dir)
	}
	return strings.TrimSpace(out)
}

// SpawnWorktree creates an isolated git worktree under <repo>/.kodo-worktrees/<slug>.
func SpawnWorktree(repoDir, slug string) (wtPath string, branch string, isolated bool, err error) {
	if !IsGitRepo(repoDir) {
		return repoDir, filepath.Base(repoDir), false, nil
	}
	root, err := gitTopLevel(repoDir)
	if err != nil {
		return repoDir, CurrentBranch(repoDir), false, nil
	}
	baseDir := filepath.Join(root, ".kodo-worktrees")
	if err := os.MkdirAll(baseDir, 0o755); err != nil {
		return "", "", false, err
	}

	safeSlug := sanitizeSlug(slug)
	branch = "kodo/" + safeSlug
	wtPath = filepath.Join(baseDir, safeSlug)

	if _, err := runGit(root, "worktree", "add", "-b", branch, wtPath, "HEAD"); err != nil {
		if _, err2 := runGit(root, "worktree", "add", wtPath, branch); err2 != nil {
			return "", "", false, fmt.Errorf("git worktree add failed: %w", err)
		}
	}
	return wtPath, branch, true, nil
}

// RemoveWorktree cleanly removes a previously spawned isolated worktree and its temporary branch.
func RemoveWorktree(repoDir, wtPath, branch string) error {
	if !IsGitRepo(repoDir) || wtPath == "" || wtPath == repoDir {
		return nil
	}
	if _, err := runGit(repoDir, "worktree", "remove", "--force", wtPath); err != nil {
		return err
	}
	if strings.HasPrefix(branch, "kodo/") {
		_, _ = runGit(repoDir, "branch", "-D", branch)
	}
	return nil
}

// SquashMergeToMain commits any dirty changes inside the isolated worktree and squash-merges
// them cleanly into the primary repository's current branch.
func SquashMergeToMain(repoDir, wtPath, branch, message string) error {
	if !IsGitRepo(repoDir) || !IsGitRepo(wtPath) || wtPath == repoDir {
		return fmt.Errorf("not an isolated git worktree")
	}
	if strings.TrimSpace(message) == "" {
		message = "kodo: merge " + branch
	}
	if status, err := runGit(wtPath, "status", "--porcelain"); err == nil && strings.TrimSpace(status) != "" {
		if _, err := runGit(wtPath, "add", "-A"); err != nil {
			return err
		}
		if _, err := runGit(wtPath, "commit", "-m", message); err != nil {
			return err
		}
	}
	if _, err := runGit(repoDir, "merge", "--squash", branch); err != nil {
		return fmt.Errorf("merge conflict or error: %w", err)
	}
	if _, err := runGit(repoDir, "commit", "-m", message); err != nil {
		return fmt.Errorf("commit squashed changes failed: %w", err)
	}
	return nil
}

// DiffSummary returns modified + untracked files with insertion/deletion counts.
func DiffSummary(dir string) ([]DiffStat, int, int) {
	if !IsGitRepo(dir) {
		return nil, 0, 0
	}
	out, err := runGit(dir, "diff", "HEAD", "--numstat")
	if err != nil {
		out, _ = runGit(dir, "diff", "--numstat")
	}
	seen := map[string]bool{}
	var stats []DiffStat
	totalAdd, totalDel := 0, 0
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if line == "" {
			continue
		}
		parts := strings.Split(line, "\t")
		if len(parts) < 3 {
			continue
		}
		add, _ := strconv.Atoi(parts[0])
		del, _ := strconv.Atoi(parts[1])
		p := parts[2]
		seen[p] = true
		totalAdd += add
		totalDel += del
		st := "M"
		if del == 0 && add > 0 {
			st = "M"
		}
		stats = append(stats, DiffStat{Path: p, Status: st, Insertions: add, Deletions: del})
	}

	// Include untracked non-ignored files so newly created files appear in Diff & Turn Summary
	untracked, err := runGit(dir, "ls-files", "--others", "--exclude-standard")
	if err == nil {
		for _, rel := range strings.Split(strings.TrimSpace(untracked), "\n") {
			rel = strings.TrimSpace(rel)
			if rel == "" || seen[rel] || strings.HasPrefix(rel, ".kodo-worktrees/") {
				continue
			}
			lines := countTextFileLines(filepath.Join(dir, rel))
			totalAdd += lines
			stats = append(stats, DiffStat{
				Path:       rel,
				Status:     "A",
				Insertions: lines,
				Deletions:  0,
			})
		}
	}
	return stats, totalAdd, totalDel
}

func countTextFileLines(fullPath string) int {
	info, err := os.Stat(fullPath)
	if err != nil || info.IsDir() || info.Size() > 512*1024 {
		return 0
	}
	data, err := os.ReadFile(fullPath)
	if err != nil || bytes.IndexByte(data, 0) >= 0 {
		return 0
	}
	trimmed := bytes.TrimRight(data, "\n")
	if len(trimmed) == 0 {
		return 0
	}
	return bytes.Count(trimmed, []byte{'\n'}) + 1
}

// PreviewRollbackChanges returns the exact files that will be reverted, restored, or removed
// when rolling back `dir` to `cp`, so the confirmation dialog can show a clear impact list.
func PreviewRollbackChanges(dir string, cp Checkpoint) []DiffStat {
	if !IsGitRepo(dir) {
		return nil
	}
	root, err := gitTopLevel(dir)
	if err != nil || cp.TreeHash == "" {
		stats, _, _ := DiffSummary(dir)
		var out []DiffStat
		for _, s := range stats {
			code := s.Status
			if code == "A" {
				code = "D" // newly created file will be removed on rollback
			}
			out = append(out, DiffStat{Path: s.Path, Status: code, Insertions: s.Insertions, Deletions: s.Deletions})
		}
		return out
	}

	var out []DiffStat
	seen := map[string]bool{}
	keepSet := map[string]bool{}
	if lsOut, err := runGit(root, "ls-tree", "-r", "--name-only", cp.TreeHash); err == nil {
		for _, line := range strings.Split(strings.TrimSpace(lsOut), "\n") {
			line = strings.TrimSpace(line)
			if line != "" {
				keepSet[line] = true
			}
		}
	} else {
		stats, _, _ := DiffSummary(dir)
		for _, s := range stats {
			code := s.Status
			if code == "A" {
				code = "D"
			}
			out = append(out, DiffStat{Path: s.Path, Status: code, Insertions: s.Insertions, Deletions: s.Deletions})
		}
		return out
	}

	if nsOut, err := runGit(root, "diff", "--name-status", cp.TreeHash); err == nil {
		for _, line := range strings.Split(strings.TrimSpace(nsOut), "\n") {
			parts := strings.Fields(line)
			if len(parts) < 2 {
				continue
			}
			st := parts[0][:1]
			p := parts[len(parts)-1]
			seen[p] = true
			action := "M"
			if st == "A" {
				action = "D" // added after snapshot -> will be removed
			} else if st == "D" {
				action = "A" // deleted after snapshot -> will be restored
			}
			out = append(out, DiffStat{Path: p, Status: action})
		}
	}
	if untracked, err := runGit(root, "ls-files", "--others", "--exclude-standard"); err == nil {
		for _, rel := range strings.Split(strings.TrimSpace(untracked), "\n") {
			rel = strings.TrimSpace(rel)
			if rel == "" || seen[rel] || keepSet[rel] || strings.HasPrefix(rel, ".kodo-worktrees/") {
				continue
			}
			out = append(out, DiffStat{Path: rel, Status: "D"})
		}
	}
	return out
}

// UnifiedDiff returns the current working tree diff (capped to avoid memory spikes).
func UnifiedDiff(dir string, maxBytes int) string {
	out, err := runGit(dir, "diff", "HEAD", "--no-color")
	if err != nil {
		out, _ = runGit(dir, "diff", "--no-color")
	}
	if maxBytes > 0 && len(out) > maxBytes {
		return out[:maxBytes] + "\n... [diff truncated]"
	}
	return out
}

// CreatePreTurnSnapshot captures a full pre-turn workspace tree snapshot (including untracked files)
// without mutating the user's real .git/index or working tree. Falls back to file backup outside git.
func CreatePreTurnSnapshot(dir, threadID, label string, turnIdx, msgCount int) (Checkpoint, error) {
	if IsGitRepo(dir) {
		root, err := gitTopLevel(dir)
		if err == nil && root != "" {
			return createGitTreeSnapshot(root, threadID, label, turnIdx, msgCount)
		}
	}
	return createDirBackupSnapshot(dir, threadID, label, turnIdx, msgCount)
}

func createGitTreeSnapshot(root, threadID, label string, turnIdx, msgCount int) (Checkpoint, error) {
	gitDir, err := gitDirPath(root)
	if err != nil {
		return Checkpoint{}, err
	}
	tmpIdx := filepath.Join(os.TempDir(), fmt.Sprintf("kodo-snap-idx-%d", time.Now().UnixNano()))
	defer os.Remove(tmpIdx)

	realIdx := filepath.Join(gitDir, "index")
	indexBackup := ""
	if data, err := os.ReadFile(realIdx); err == nil {
		_ = os.WriteFile(tmpIdx, data, 0o600)
		backupDir := filepath.Join(config.DataDir(), "snapshots", sanitizeSlug(threadID))
		if os.MkdirAll(backupDir, 0o700) == nil {
			backup := filepath.Join(backupDir, fmt.Sprintf("index-%d.idx", time.Now().UnixNano()))
			if os.WriteFile(backup, data, 0o600) == nil {
				indexBackup = backup
			}
		}
	}

	env := []string{"GIT_INDEX_FILE=" + tmpIdx}
	// Stage all tracked edits, deletions, AND untracked non-ignored files into the temporary index
	if _, err := runGitEnv(root, env, "add", "-A"); err != nil {
		return Checkpoint{}, fmt.Errorf("snapshot git add failed: %w", err)
	}
	treeOut, err := runGitEnv(root, env, "write-tree")
	if err != nil {
		return Checkpoint{}, fmt.Errorf("snapshot write-tree failed: %w", err)
	}
	treeHash := strings.TrimSpace(treeOut)
	if treeHash == "" {
		return Checkpoint{}, fmt.Errorf("empty tree hash")
	}

	// Pin treeHash via commit-tree + refs/kodo/snapshots/* so git gc never prunes it
	commitHash := treeHash
	if cOut, err := runGit(root, "commit-tree", treeHash, "-m", "kodo snapshot: "+label); err == nil {
		commitHash = strings.TrimSpace(cOut)
		shortRef := commitHash
		if len(shortRef) > 10 {
			shortRef = shortRef[:10]
		}
		_, _ = runGit(root, "update-ref", fmt.Sprintf("refs/kodo/snapshots/%d-%s", time.Now().Unix(), shortRef), commitHash)
	}

	short := treeHash
	if len(short) > 7 {
		short = short[:7]
	}
	ignored, ignoredTruncated := snapshotIgnoredPaths(root)
	return Checkpoint{
		ID:               "#" + short,
		Label:            label,
		CreatedAt:        time.Now(),
		RefHash:          commitHash,
		TreeHash:         treeHash,
		TurnIndex:        turnIdx,
		MessageCount:     msgCount,
		IndexBackup:      indexBackup,
		IgnoredFiles:     ignored,
		IgnoredTruncated: ignoredTruncated,
	}, nil
}

const maxSnapshotIgnoredPaths = 5000

// snapshotIgnoredPaths records ignored files and ignored directories (trailing "/")
// present at snapshot time so rollback can tell them apart from paths created during the
// turn. --directory collapses ignored directories (node_modules/, target/, .venv/) to a
// single entry, and -z keeps names with spaces or non-ASCII characters unquoted.
func snapshotIgnoredPaths(root string) ([]string, bool) {
	out, err := runGit(root, "ls-files", "--others", "--ignored", "--exclude-standard", "--directory", "-z")
	if err != nil {
		return nil, false
	}
	var paths []string
	for _, entry := range strings.Split(out, "\x00") {
		if entry == "" {
			continue
		}
		if len(paths) >= maxSnapshotIgnoredPaths {
			return nil, true
		}
		paths = append(paths, entry)
	}
	return paths, false
}

// RollbackCheckpoint restores the working directory to the exact captured snapshot state,
// reverting modified files, restoring deleted files, and removing newly created untracked files.
func RollbackCheckpoint(dir string, cp Checkpoint) error {
	if cp.BackupDir != "" {
		return rollbackDirBackupSnapshot(dir, cp.BackupDir)
	}
	if !IsGitRepo(dir) {
		return fmt.Errorf("not a git repository and no directory backup available")
	}
	root, err := gitTopLevel(dir)
	if err != nil {
		return err
	}

	// Full tree-hash snapshot (exact pre-turn rollback including untracked files)
	if cp.TreeHash != "" {
		lsOut, err := runGit(root, "ls-tree", "-r", "--name-only", cp.TreeHash)
		if err != nil {
			return fmt.Errorf("cannot read snapshot tree %s: %w", cp.TreeHash, err)
		}
		keepSet := map[string]bool{}
		for _, line := range strings.Split(strings.TrimSpace(lsOut), "\n") {
			line = strings.TrimSpace(line)
			if line != "" {
				keepSet[line] = true
			}
		}
		var ignoredDirPrefixes []string
		for _, rel := range cp.IgnoredFiles {
			if strings.HasSuffix(rel, "/") {
				ignoredDirPrefixes = append(ignoredDirPrefixes, rel)
			} else {
				keepSet[rel] = true
			}
		}
		shouldKeep := func(rel string) bool {
			if keepSet[rel] {
				return true
			}
			for _, prefix := range ignoredDirPrefixes {
				if strings.HasPrefix(rel, prefix) {
					return true
				}
			}
			return false
		}

		// 1. Delete untracked non-ignored files added after the snapshot.
		// When the ignored-file list was truncated we cannot distinguish pre-existing
		// ignored files from new ones, so skip the destructive cleanup entirely.
		if !cp.IgnoredTruncated {
			if untracked, err := runGit(root, "ls-files", "--others", "--exclude-standard"); err == nil {
				for _, rel := range strings.Split(strings.TrimSpace(untracked), "\n") {
					rel = strings.TrimSpace(rel)
					if rel == "" || strings.HasPrefix(rel, ".kodo-worktrees/") || shouldKeep(rel) {
						continue
					}
					removeFileAndEmptyParents(root, filepath.Join(root, rel))
				}
			}

			// 2. Delete tracked files that were not present in the snapshot
			if tracked, err := runGit(root, "ls-files"); err == nil {
				for _, rel := range strings.Split(strings.TrimSpace(tracked), "\n") {
					rel = strings.TrimSpace(rel)
					if rel == "" || shouldKeep(rel) {
						continue
					}
					removeFileAndEmptyParents(root, filepath.Join(root, rel))
				}
			}
		}

		// 3. Materialize every file from cp.TreeHash into the working directory via temp index
		tmpIdx := filepath.Join(os.TempDir(), fmt.Sprintf("kodo-restore-idx-%d", time.Now().UnixNano()))
		defer os.Remove(tmpIdx)
		env := []string{"GIT_INDEX_FILE=" + tmpIdx}
		if _, err := runGitEnv(root, env, "read-tree", cp.TreeHash); err != nil {
			return fmt.Errorf("restore read-tree failed: %w", err)
		}
		if _, err := runGitEnv(root, env, "checkout-index", "-a", "-f"); err != nil {
			return fmt.Errorf("restore checkout-index failed: %w", err)
		}

		// 4. Restore the real .git/index to its pre-turn state so staged changes survive rollback.
		// The backup is kept so rolling back to the same checkpoint again is idempotent.
		if cp.IndexBackup != "" {
			if idx, rerr := os.ReadFile(cp.IndexBackup); rerr == nil {
				if gitDir, gerr := gitDirPath(root); gerr == nil {
					tmpIdxPath := filepath.Join(gitDir, "index.kodo.tmp")
					if os.WriteFile(tmpIdxPath, idx, 0o600) == nil && os.Rename(tmpIdxPath, filepath.Join(gitDir, "index")) == nil {
						return nil
					}
					_ = os.Remove(tmpIdxPath)
				}
			}
		}
		// Fallback when there was no pre-turn index (fresh repo / unborn HEAD): reset to HEAD
		// when it exists, otherwise drop the index so the next git command rebuilds it cleanly.
		if _, err := runGit(root, "rev-parse", "--verify", "HEAD"); err == nil {
			_, _ = runGit(root, "read-tree", "HEAD")
		} else if gitDir, err := gitDirPath(root); err == nil {
			_ = os.Remove(filepath.Join(gitDir, "index"))
		}
		return nil
	}

	// Legacy stash fallback for older sessions.json checkpoints
	if cp.RefHash == "" {
		return fmt.Errorf("invalid checkpoint")
	}
	if _, err := runGit(root, "reset", "--hard", "HEAD"); err != nil {
		return err
	}
	if cp.IsStash {
		if _, err := runGit(root, "stash", "apply", "--index", cp.RefHash); err != nil {
			if _, err2 := runGit(root, "stash", "apply", cp.RefHash); err2 != nil {
				return fmt.Errorf("rollback apply failed: %w", err2)
			}
		}
	}
	return nil
}

func removeFileAndEmptyParents(root, target string) {
	_ = os.Remove(target)
	dir := filepath.Dir(target)
	for dir != root && strings.HasPrefix(dir, root+string(filepath.Separator)) {
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) > 0 {
			break
		}
		_ = os.Remove(dir)
		dir = filepath.Dir(dir)
	}
}

type backupManifest struct {
	Files     []string `json:"files"`
	Existing  []string `json:"existing,omitempty"`
	Truncated bool     `json:"truncated,omitempty"`
}

func createDirBackupSnapshot(dir, threadID, label string, turnIdx, msgCount int) (Checkpoint, error) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		home = os.TempDir()
	}
	id := fmt.Sprintf("snap-%d", time.Now().UnixNano())
	snapRoot := filepath.Join(home, ".kodo", "snapshots", sanitizeSlug(threadID), id)
	filesRoot := filepath.Join(snapRoot, "files")
	if err := os.MkdirAll(filesRoot, 0o700); err != nil {
		return Checkpoint{}, err
	}

	const maxBackupFiles = 400
	const maxExistingEntries = 10000
	var manifest backupManifest
	count := 0
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		name := d.Name()
		if d.IsDir() {
			if name == ".git" || name == "node_modules" || name == "dist" || name == "target" || name == ".next" || name == ".kodo-worktrees" {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := d.Info()
		if err != nil || !info.Mode().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return nil
		}
		if len(manifest.Existing) >= maxExistingEntries {
			manifest.Truncated = true
			return filepath.SkipAll
		}
		manifest.Existing = append(manifest.Existing, rel)
		if count < maxBackupFiles && info.Size() <= 2*1024*1024 {
			dst := filepath.Join(filesRoot, rel)
			if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
				return nil
			}
			if copySmallFile(p, dst, info.Mode()) == nil {
				manifest.Files = append(manifest.Files, rel)
				count++
			}
		}
		return nil
	})
	mBytes, _ := json.Marshal(manifest)
	_ = os.WriteFile(filepath.Join(snapRoot, "manifest.json"), mBytes, 0o600)

	short := id
	if len(short) > 11 {
		short = short[len(short)-6:]
	}
	return Checkpoint{
		ID:           "#" + short,
		Label:        label,
		CreatedAt:    time.Now(),
		BackupDir:    snapRoot,
		TurnIndex:    turnIdx,
		MessageCount: msgCount,
	}, nil
}

func rollbackDirBackupSnapshot(dir, snapRoot string) error {
	mBytes, err := os.ReadFile(filepath.Join(snapRoot, "manifest.json"))
	if err != nil {
		return err
	}
	var manifest backupManifest
	if err := json.Unmarshal(mBytes, &manifest); err != nil {
		return err
	}
	keep := map[string]bool{}
	for _, rel := range manifest.Files {
		keep[rel] = true
	}
	for _, rel := range manifest.Existing {
		keep[rel] = true
	}

	// Remove regular files created after snapshot only when the manifest is complete.
	// When truncated, skipping deletion prevents wiping pre-existing files outside the backup cap.
	if !manifest.Truncated {
		_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			name := d.Name()
			if d.IsDir() {
				if name == ".git" || name == "node_modules" || name == "dist" || name == "target" || name == ".next" || name == ".kodo-worktrees" {
					return filepath.SkipDir
				}
				return nil
			}
			info, err := d.Info()
			if err != nil || !info.Mode().IsRegular() || info.Size() > 2*1024*1024 {
				return nil
			}
			rel, err := filepath.Rel(dir, p)
			if err == nil && !keep[rel] {
				removeFileAndEmptyParents(dir, p)
			}
			return nil
		})
	}

	filesRoot := filepath.Join(snapRoot, "files")
	for _, rel := range manifest.Files {
		src := filepath.Join(filesRoot, rel)
		dst := filepath.Join(dir, rel)
		info, err := os.Stat(src)
		if err != nil {
			continue
		}
		_ = os.MkdirAll(filepath.Dir(dst), 0o755)
		_ = copySmallFile(src, dst, info.Mode())
	}
	return nil
}

func copySmallFile(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	closeErr := out.Close()
	if err != nil {
		return err
	}
	return closeErr
}

func sanitizeSlug(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' {
			b.WriteRune(r)
		} else if r == ' ' || r == '_' || r == '/' {
			b.WriteByte('-')
		}
	}
	res := strings.Trim(b.String(), "-")
	if res == "" {
		return fmt.Sprintf("task-%d", time.Now().Unix()%10000)
	}
	if len(res) > 28 {
		res = res[:28]
	}
	return res
}

func runGit(dir string, args ...string) (string, error) {
	return runGitEnv(dir, nil, args...)
}

func runGitEnv(dir string, extraEnv []string, args ...string) (string, error) {
	// Trim any accidental leading space in command verb
	if len(args) > 0 {
		args[0] = strings.TrimSpace(args[0])
	}
	cmd := exec.Command("git", args...)
	procutil.HideWindow(cmd)
	cmd.Dir = dir
	if len(extraEnv) > 0 {
		cmd.Env = append(os.Environ(), extraEnv...)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}
