package config

import (
	"path/filepath"
	"runtime"
	"strings"
)

// TokenizeSingleCommand parses a shell command string into argv tokens ONLY if it is a single,
// non-chained, non-redirected, non-expanding command with balanced quotes.
// Any shell metacharacter (; & | > < ` $ ( ) { } \ * ? [ ] ! #), newline, control character,
// leading ENV=val override, or path-qualified binary in argv[0] is rejected.
func TokenizeSingleCommand(raw string) ([]string, bool) {
	return tokenizeSingleCommandForOS(raw, runtime.GOOS)
}

func tokenizeSingleCommandForOS(raw, goos string) ([]string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, false
	}

	var (
		tokens   []string
		cur      strings.Builder
		hasToken bool
		inSingle bool
		inDouble bool
	)

	for _, r := range s {
		if (r < 0x20 && r != '\t') || r == 0x7f {
			return nil, false
		}
		switch {
		case inSingle:
			if r == '\'' {
				inSingle = false
			} else {
				cur.WriteRune(r)
			}
		case inDouble:
			switch r {
			case '"':
				inDouble = false
			case '$', '`', '\\':
				// Command/parameter expansion and escapes execute inside double quotes in /bin/sh.
				return nil, false
			case '%':
				// cmd.exe expands %VAR% even inside double quotes.
				if goos == "windows" {
					return nil, false
				}
				cur.WriteRune(r)
			default:
				cur.WriteRune(r)
			}
		default:
			switch r {
			case ' ', '\t':
				if hasToken {
					tokens = append(tokens, cur.String())
					cur.Reset()
					hasToken = false
				}
			case '\'':
				inSingle = true
				hasToken = true
			case '"':
				inDouble = true
				hasToken = true
			case ';', '&', '|', '>', '<', '`', '$', '(', ')', '{', '}', '\\', '*', '?', '[', ']', '!', '#':
				return nil, false
			case '%', '^':
				// Block cmd.exe %VAR% expansion and ^ escape metacharacters on Windows.
				if goos == "windows" {
					return nil, false
				}
				cur.WriteRune(r)
				hasToken = true
			case '~':
				// Reject tilde expansion at the start of a token or after '=' / ':' (e.g. --out=~/x).
				if !hasToken {
					return nil, false
				}
				prev := cur.String()
				if strings.HasSuffix(prev, "=") || strings.HasSuffix(prev, ":") {
					return nil, false
				}
				cur.WriteRune(r)
			default:
				cur.WriteRune(r)
				hasToken = true
			}
		}
	}

	if inSingle || inDouble {
		return nil, false
	}
	if hasToken {
		tokens = append(tokens, cur.String())
	}
	if len(tokens) == 0 {
		return nil, false
	}

	bin := tokens[0]
	if bin == "" || strings.HasPrefix(bin, "-") || strings.Contains(bin, "=") || strings.ContainsAny(bin, `/\`) {
		return nil, false
	}
	return tokens, true
}

// HasDangerousCommandFlags reports whether a tokenized single command carries flags or arguments
// capable of arbitrary code execution, file deletion, or out-of-workspace file writes/reads.
func HasDangerousCommandFlags(tokens []string) bool {
	if len(tokens) == 0 {
		return true
	}
	bin := strings.ToLower(tokens[0])

	for i, tok := range tokens[1:] {
		lower := strings.ToLower(tok)
		flagName := lower
		if eq := strings.IndexByte(flagName, '='); eq >= 0 {
			flagName = flagName[:eq]
		}

		switch flagName {
		case "-exec", "--exec", "-execdir", "--execdir", "-ok", "-okdir",
			"-toolexec", "--toolexec", "-vettool", "--vettool",
			"--pre", "--pre-glob",
			"--ext-diff", "--textconv", "--upload-pack", "--receive-pack", "--exec-path",
			"-delete", "-fprint", "-fprint0", "-fprintf", "-fls",
			"--output":
			return true
		}

		// Block `go test/build/vet -o <target>` or `-c` binary output writes during auto-approval.
		if bin == "go" && (flagName == "-o" || strings.HasPrefix(lower, "-o/") || strings.HasPrefix(lower, "-o.")) {
			return true
		}
		if bin == "go" && flagName == "-c" && i >= 1 && strings.EqualFold(tokens[1], "test") {
			return true
		}
	}

	switch bin {
	case "git":
		// Require subcommand directly at tokens[1] — blocks `git -c core.pager=...`, `git -C /etc`, `git --git-dir=...`.
		if len(tokens) < 2 || strings.HasPrefix(tokens[1], "-") {
			return true
		}
		sub := strings.ToLower(tokens[1])
		for _, arg := range tokens[2:] {
			lower := strings.ToLower(arg)
			if lower == "--no-index" || strings.HasPrefix(lower, "--no-index=") {
				return true
			}
		}
		if sub == "branch" && isDangerousGitBranch(tokens[2:]) {
			return true
		}
	case "find":
		// Reject absolute or parent-traversal search roots before the first predicate flag.
		for _, arg := range tokens[1:] {
			if strings.HasPrefix(arg, "-") {
				break
			}
			if isOutsideRelativeOperand(arg) {
				return true
			}
		}
	case "cat", "head", "tail", "wc", "ls", "rg", "grep":
		afterDoubleDash := false
		for _, arg := range tokens[1:] {
			if !afterDoubleDash && arg == "--" {
				afterDoubleDash = true
				continue
			}
			if !afterDoubleDash && strings.HasPrefix(arg, "-") {
				continue
			}
			if isOutsideRelativeOperand(arg) {
				return true
			}
		}
	}

	return false
}

func isDangerousGitBranch(args []string) bool {
	listMode := false
	expectFilterValue := false

	for _, arg := range args {
		if arg == "--" {
			// `--` can introduce positional branch names for creation/deletion.
			return true
		}
		if strings.HasPrefix(arg, "-") {
			expectFilterValue = false
			lower := strings.ToLower(arg)
			flagName := lower
			hasEq := false
			if eq := strings.IndexByte(flagName, '='); eq >= 0 {
				flagName = flagName[:eq]
				hasEq = true
			}

			if strings.HasPrefix(arg, "--") {
				switch flagName {
				case "--delete", "--force", "--move", "--copy",
					"--set-upstream-to", "--unset-upstream",
					"--edit-description", "--track", "--no-track",
					"--create-reflog":
					return true
				case "--list":
					listMode = true
				case "--contains", "--no-contains", "--merged", "--no-merged", "--points-at",
					"--sort", "--format", "--abbrev", "--color", "--column":
					if !hasEq {
						expectFilterValue = true
					}
				}
			} else {
				for _, r := range arg[1:] {
					switch r {
					case 'd', 'D', 'f', 'F', 'm', 'M', 'c', 'C', 'u', 'U', 't':
						return true
					case 'l':
						listMode = true
					}
				}
			}
			continue
		}

		if expectFilterValue {
			expectFilterValue = false
			continue
		}
		if listMode {
			continue
		}
		// Any non-flag positional argument outside read-only filters creates or mutates a branch.
		return true
	}
	return false
}

func isOutsideRelativeOperand(arg string) bool {
	if arg == "" {
		return false
	}
	if filepath.IsAbs(arg) || strings.HasPrefix(arg, "/") || strings.HasPrefix(arg, `\`) {
		return true
	}
	if len(arg) >= 2 && arg[1] == ':' {
		return true
	}
	cleaned := filepath.ToSlash(filepath.Clean(arg))
	return cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.Contains(cleaned, "/../")
}

// IsValidAllowlistPrefix verifies that an allowlist prefix is a clean, metacharacter-free command prefix.
func IsValidAllowlistPrefix(prefix string) bool {
	tokens, ok := TokenizeSingleCommand(prefix)
	if !ok || len(tokens) == 0 {
		return false
	}
	if strings.EqualFold(tokens[0], "git") && len(tokens) == 1 {
		// Bare "git" is too broad; require a specific subcommand such as "git status" or "git diff".
		return false
	}
	return !HasDangerousCommandFlags(tokens)
}

// IsSafeAllowlistedCommand checks whether cmd is a single, metacharacter-free command without dangerous
// flags whose leading argv tokens match at least one prefix in allowedPrefixes.
func IsSafeAllowlistedCommand(cmd string, allowedPrefixes []string) bool {
	cmdTokens, ok := TokenizeSingleCommand(cmd)
	if !ok || HasDangerousCommandFlags(cmdTokens) {
		return false
	}
	for _, rawPrefix := range allowedPrefixes {
		pTokens, pok := TokenizeSingleCommand(rawPrefix)
		if !pok || len(pTokens) == 0 || len(cmdTokens) < len(pTokens) {
			continue
		}
		if HasDangerousCommandFlags(pTokens) {
			continue
		}
		matched := true
		for i := range pTokens {
			if !strings.EqualFold(cmdTokens[i], pTokens[i]) {
				matched = false
				break
			}
		}
		if matched {
			return true
		}
	}
	return false
}
