package terminal

import (
	"io"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestTailAndTrimUTF8Safety(t *testing.T) {
	s := &Session{}
	s.buf.WriteString("\x1b[32m✓\x1b[0m 你好世界🚀")
	tail := s.Tail(4)
	if !utf8.ValidString(tail) || tail != "好世界🚀" {
		t.Fatalf("expected valid UTF-8 tail '好世界🚀', got %q", tail)
	}
	if got := []rune(tail); len(got) != 4 {
		t.Fatalf("expected last 4 runes, got %d (%q)", len(got), tail)
	}

	// Verify trimBufferToUTF8Boundary never splits multi-byte runes.
	longUTF8 := strings.Repeat("🚀", 2000)
	trimmed := trimBufferToUTF8Boundary(longUTF8, 1001)
	if !utf8.ValidString(trimmed) {
		t.Fatalf("trimBufferToUTF8Boundary split a UTF-8 rune!")
	}
}

func TestReadLoopMarksClosedOnEOF(t *testing.T) {
	pr, pw := io.Pipe()
	updated := make(chan struct{}, 4)
	s := &Session{
		waitDone: make(chan struct{}),
		onUpdate: func() {
			select {
			case updated <- struct{}{}:
			default:
			}
		},
	}
	go s.readLoop(pr)

	_, _ = pw.Write([]byte("hello pty\n"))
	_ = pw.Close()

	select {
	case <-s.waitDone:
	case <-time.After(time.Second):
		t.Fatal("readLoop did not exit after EOF")
	}

	s.mu.Lock()
	closed := s.closed
	out := s.buf.String()
	s.mu.Unlock()
	if !closed {
		t.Fatal("expected Session.closed == true after io.EOF")
	}
	if !strings.Contains(out, "hello pty") || !strings.Contains(out, "[terminal closed]") {
		t.Fatalf("unexpected buffer output after EOF: %q", out)
	}
}
