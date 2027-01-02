package remote

import (
	"bytes"
	"strings"
	"testing"
)

func TestShellQuoteDir(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"", `"$HOME"`},
		{"~", `"$HOME"`},
		{"~/my app", `"$HOME"/'my app'`},
		{"/opt/work", `'/opt/work'`},
	}
	for _, tc := range cases {
		if got := shellQuoteDir(tc.in); got != tc.want {
			t.Errorf("shellQuoteDir(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestValidateRemoteRelPath(t *testing.T) {
	valid := []string{".", "src/main.go", "dir/sub/file.txt", `a\b.txt`}
	for _, p := range valid {
		if _, err := validateRemoteRelPath(p); err != nil {
			t.Errorf("expected valid relative path %q, got err=%v", p, err)
		}
	}

	invalid := []string{"", "/etc/passwd", `\server\share`, "~/secret", `C:\Windows\win.ini`, "../secret", "a/../../secret", "a\x00b"}
	for _, p := range invalid {
		if _, err := validateRemoteRelPath(p); err == nil {
			t.Errorf("expected validateRemoteRelPath(%q) to fail", p)
		}
	}
}

func TestControlArgsForOS(t *testing.T) {
	winArgs, err := controlArgsForOS("dev@example.com", "windows")
	if err != nil {
		t.Fatalf("controlArgsForOS(windows) failed: %v", err)
	}
	joinedWin := strings.Join(winArgs, " ")
	if strings.Contains(joinedWin, "ControlMaster") || strings.Contains(joinedWin, "ControlPath") {
		t.Fatalf("expected Windows SSH args to omit ControlMaster/ControlPath, got %v", winArgs)
	}

	unixArgs, err := controlArgsForOS("very-long-user@some-very-long-internal-hostname.example.internal:2222", "linux")
	if err != nil {
		t.Fatalf("controlArgsForOS(linux) failed: %v", err)
	}
	var ctrlPath string
	for _, a := range unixArgs {
		if strings.HasPrefix(a, "ControlPath=") {
			ctrlPath = strings.TrimPrefix(a, "ControlPath=")
		}
	}
	if ctrlPath == "" || !strings.Contains(ctrlPath, "cm-") || !strings.HasSuffix(ctrlPath, ".sock") {
		t.Fatalf("expected short hashed ControlPath on Unix, got %q (args=%v)", ctrlPath, unixArgs)
	}
	if len(ctrlPath) >= 104 {
		t.Fatalf("expected ControlPath under 104-byte sun_path limit, got len=%d (%q)", len(ctrlPath), ctrlPath)
	}
}

func TestBoundedSSHBufferCapsOutput(t *testing.T) {
	buf := newBoundedSSHBuffer(128)
	if _, err := buf.Write(bytes.Repeat([]byte("A"), 100)); err != nil {
		t.Fatal(err)
	}
	if _, err := buf.Write(bytes.Repeat([]byte("B"), 200)); err != nil {
		t.Fatal(err)
	}
	if _, err := buf.Write(bytes.Repeat([]byte("C"), 60)); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if !strings.Contains(out, "bytes omitted") || !strings.HasPrefix(out, strings.Repeat("A", 85)) || !strings.HasSuffix(out, strings.Repeat("C", 43)) {
		t.Fatalf("unexpected bounded SSH buffer output: %q", out)
	}
}
