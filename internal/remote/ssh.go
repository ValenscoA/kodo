package remote

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/OpenKodo/kodo/internal/procutil"
)

const maxSSHOutputBytes = 64 * 1024

type boundedSSHBuffer struct {
	mu      sync.Mutex
	limit   int
	headCap int
	tailCap int
	head    []byte
	tail    []byte
	tailPos int
	tailLen int
	total   int64
}

func newBoundedSSHBuffer(limit int) *boundedSSHBuffer {
	if limit < 64 {
		limit = 64
	}
	headCap := limit * 2 / 3
	tailCap := limit - headCap
	return &boundedSSHBuffer{
		limit:   limit,
		headCap: headCap,
		tailCap: tailCap,
		head:    make([]byte, 0, headCap),
		tail:    make([]byte, tailCap),
	}
}

func (b *boundedSSHBuffer) Write(p []byte) (int, error) {
	origLen := len(p)
	if origLen == 0 {
		return 0, nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.total += int64(origLen)

	if len(b.head) < b.headCap {
		need := b.headCap - len(b.head)
		if len(p) <= need {
			b.head = append(b.head, p...)
			return origLen, nil
		}
		b.head = append(b.head, p[:need]...)
		p = p[need:]
	}
	if b.tailCap <= 0 || len(p) == 0 {
		return origLen, nil
	}
	if len(p) >= b.tailCap {
		copy(b.tail, p[len(p)-b.tailCap:])
		b.tailPos = 0
		b.tailLen = b.tailCap
		return origLen, nil
	}
	first := b.tailCap - b.tailPos
	if len(p) <= first {
		copy(b.tail[b.tailPos:], p)
		b.tailPos = (b.tailPos + len(p)) % b.tailCap
	} else {
		copy(b.tail[b.tailPos:], p[:first])
		rem := len(p) - first
		copy(b.tail[0:], p[first:])
		b.tailPos = rem
	}
	b.tailLen += len(p)
	if b.tailLen > b.tailCap {
		b.tailLen = b.tailCap
	}
	return origLen, nil
}

func (b *boundedSSHBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.total == 0 {
		return ""
	}
	tailBytes := make([]byte, b.tailLen)
	if b.tailLen > 0 {
		start := (b.tailPos - b.tailLen + b.tailCap) % b.tailCap
		first := b.tailCap - start
		if first >= b.tailLen {
			copy(tailBytes, b.tail[start:start+b.tailLen])
		} else {
			copy(tailBytes, b.tail[start:])
			copy(tailBytes[first:], b.tail[:b.tailLen-first])
		}
	}
	if b.total <= int64(b.limit) {
		out := make([]byte, 0, len(b.head)+len(tailBytes))
		out = append(out, b.head...)
		out = append(out, tailBytes...)
		return string(out)
	}
	omitted := b.total - int64(len(b.head)+len(tailBytes))
	return string(b.head) + fmt.Sprintf("\n... [%d bytes omitted] ...\n", omitted) + string(tailBytes)
}

type ProbeResult struct {
	Connected bool
	LatencyMS int64
	Branch    string
	Hostname  string
	Error     string
}

func controlArgs(host string) ([]string, error) {
	return controlArgsForOS(host, runtime.GOOS)
}

func controlArgsForOS(host, goos string) ([]string, error) {
	host = strings.TrimSpace(host)
	if host == "" || strings.HasPrefix(host, "-") {
		return nil, fmt.Errorf("invalid SSH host %q", host)
	}
	if goos == "windows" {
		return []string{
			"-o", "BatchMode=yes",
			"-o", "ConnectTimeout=6",
			"--",
			host,
		}, nil
	}
	sum := sha256.Sum256([]byte(host))
	sockName := fmt.Sprintf("cm-%x.sock", sum[:8])
	home, _ := os.UserHomeDir()
	sockDir := filepath.Join(home, ".kodo", "ssh")
	ctrlPath := filepath.Join(sockDir, sockName)
	if home == "" || len(ctrlPath) > 95 {
		sockDir = filepath.Join(os.TempDir(), "kodo-ssh")
		ctrlPath = filepath.Join(sockDir, sockName)
	}
	_ = os.MkdirAll(sockDir, 0o700)
	return []string{
		"-o", "BatchMode=yes",
		"-o", "ConnectTimeout=6",
		"-o", "ControlMaster=auto",
		"-o", "ControlPersist=600",
		"-o", "ControlPath=" + ctrlPath,
		"--",
		host,
	}, nil
}

// Run executes a command on a remote SSH host inside remoteDir using ControlMaster multiplexing on Unix.
func Run(ctx context.Context, host, remoteDir, command string) (string, error) {
	if strings.TrimSpace(remoteDir) == "" {
		remoteDir = "~"
	}
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 60*time.Second)
		defer cancel()
	}
	baseArgs, err := controlArgs(host)
	if err != nil {
		return "", err
	}
	wrapped := fmt.Sprintf("cd %s && %s", shellQuoteDir(remoteDir), command)
	args := append(baseArgs, wrapped)
	cmd := exec.CommandContext(ctx, "ssh", args...)
	procutil.HideWindow(cmd)
	buf := newBoundedSSHBuffer(maxSSHOutputBytes)
	cmd.Stdout = buf
	cmd.Stderr = buf
	err = cmd.Run()
	return buf.String(), err
}

// Probe verifies SSH reachability, measures round-trip latency, and reads remote git branch.
func Probe(ctx context.Context, host, remoteDir string) ProbeResult {
	start := time.Now()
	out, err := Run(ctx, host, remoteDir, "hostname && (git rev-parse --abbrev-ref HEAD 2>/dev/null || basename \"$PWD\")")
	lat := time.Since(start).Milliseconds()
	if err != nil {
		return ProbeResult{LatencyMS: lat, Error: strings.TrimSpace(out + " " + err.Error())}
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	res := ProbeResult{Connected: true, LatencyMS: lat}
	if len(lines) >= 1 {
		res.Hostname = strings.TrimSpace(lines[0])
	}
	if len(lines) >= 2 {
		res.Branch = strings.TrimSpace(lines[1])
	}
	return res
}

func validateRemoteRelPath(rel string) (string, error) {
	rel = strings.TrimSpace(rel)
	if rel == "" {
		return "", errors.New("empty path")
	}
	if strings.ContainsRune(rel, '\x00') {
		return "", errors.New("invalid NUL byte in path")
	}
	if strings.HasPrefix(rel, "/") || strings.HasPrefix(rel, `\`) || strings.HasPrefix(rel, "~") {
		return "", errors.New("path escapes remote workspace boundary")
	}
	if len(rel) >= 2 && ((rel[0] >= 'a' && rel[0] <= 'z') || (rel[0] >= 'A' && rel[0] <= 'Z')) && rel[1] == ':' {
		return "", errors.New("path escapes remote workspace boundary")
	}
	norm := strings.ReplaceAll(rel, `\`, "/")
	for _, seg := range strings.Split(norm, "/") {
		if seg == ".." {
			return "", errors.New("path escapes remote workspace boundary")
		}
	}
	cleaned := path.Clean(norm)
	if cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.HasPrefix(cleaned, "/") {
		return "", errors.New("path escapes remote workspace boundary")
	}
	return cleaned, nil
}

// ExecuteTool runs Kodo's core tools transparently over SSH on a remote workspace.
func ExecuteTool(ctx context.Context, host, remoteDir, name string, args map[string]any) (string, error) {
	str := func(k, def string) string {
		if v, ok := args[k].(string); ok && v != "" {
			return v
		}
		return def
	}
	switch name {
	case "list_files":
		rel, err := validateRemoteRelPath(str("path", "."))
		if err != nil {
			return "", err
		}
		return Run(ctx, host, remoteDir, fmt.Sprintf("ls -1a -- %s | head -n 120", shellQuote(rel)))
	case "read_file":
		rel, err := validateRemoteRelPath(str("path", ""))
		if err != nil {
			return "", err
		}
		start, end := 1, 250
		if v, ok := args["start_line"].(float64); ok && int(v) > 0 {
			start = int(v)
		}
		if v, ok := args["end_line"].(float64); ok && int(v) > 0 {
			end = int(v)
		}
		return Run(ctx, host, remoteDir, fmt.Sprintf("nl -ba -- %s | sed -n '%d,%dp'", shellQuote(rel), start, end))
	case "grep_search":
		q := str("query", "")
		rel, err := validateRemoteRelPath(str("path", "."))
		if err != nil {
			return "", err
		}
		return Run(ctx, host, remoteDir, fmt.Sprintf("(command -v rg >/dev/null && rg -n --max-count 40 -e %s -- %s || grep -rn -e %s -- %s | head -n 40)",
			shellQuote(q), shellQuote(rel), shellQuote(q), shellQuote(rel)))
	case "edit_file":
		rel, err := validateRemoteRelPath(str("path", ""))
		if err != nil {
			return "", err
		}
		target := str("target", "")
		repl := str("replacement", "")
		t64 := base64.StdEncoding.EncodeToString([]byte(target))
		r64 := base64.StdEncoding.EncodeToString([]byte(repl))
		py := fmt.Sprintf(`python3 -c 'import base64, os, sys
p = sys.argv[1]
t = base64.b64decode(sys.argv[2]).decode()
r = base64.b64decode(sys.argv[3]).decode()
root = os.path.realpath(os.getcwd())
target_real = os.path.realpath(p)
if target_real != root and not target_real.startswith(root + os.sep):
    raise ValueError("path escapes workspace boundary")
if not os.path.exists(p):
    if t != "":
        raise FileNotFoundError(p)
    d = os.path.dirname(p)
    if d:
        os.makedirs(d, exist_ok=True)
    with open(target_real, "w") as f:
        f.write(r)
    print("created", p)
else:
    with open(target_real, "r") as f:
        s = f.read()
    if t == "" or t not in s:
        raise ValueError("target not found")
    cnt = s.count(t)
    if cnt > 1:
        raise ValueError(f"target snippet matched {cnt} locations; include more surrounding context")
    with open(target_real, "w") as f:
        f.write(s.replace(t, r, 1))
    print("edited", p)' %s %s %s`,
			shellQuote(rel), shellQuote(t64), shellQuote(r64))
		return Run(ctx, host, remoteDir, py)
	case "run_shell":
		return Run(ctx, host, remoteDir, str("command", ""))
	default:
		return "", fmt.Errorf("unsupported remote tool: %s", name)
	}
}

func shellQuoteDir(dir string) string {
	dir = strings.TrimSpace(dir)
	if dir == "" || dir == "~" {
		return `"$HOME"`
	}
	if strings.HasPrefix(dir, "~/") {
		return `"$HOME"/` + shellQuote(strings.TrimPrefix(dir, "~/"))
	}
	return shellQuote(dir)
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
