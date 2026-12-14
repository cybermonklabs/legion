package claudebridge

import (
	"io"
	"os"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// pausedPipeRead lets the first empty-pipe read park normally, then holds the next read before
// its callback starts. A write is now in the kernel pipe but the reader has not been scheduled
// to consume it: the exact gap that a channel receive or the parked flag alone cannot observe.
type pausedPipeRead struct {
	syscall.RawConn
	entered, release chan struct{}
	calls            int
}

func (r *pausedPipeRead) Read(f func(uintptr) bool) error {
	return r.RawConn.Read(func(fd uintptr) bool {
		r.calls++
		if r.calls == 2 {
			close(r.entered)
			<-r.release
		}
		return f(fd)
	})
}

func TestADeferredStopObservesBytesBeforeTheReaderCanReadThem(t *testing.T) {
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer read.Close()
	defer write.Close()
	out, err := newClaudeOutput(read, nil)
	if err != nil {
		t.Fatal(err)
	}
	gate := &pausedPipeRead{RawConn: out.raw, entered: make(chan struct{}), release: make(chan struct{})}
	out.raw = gate
	release := sync.OnceFunc(func() { close(gate.release) })
	defer release()
	stop, ended := make(chan struct{}), make(chan struct{})
	defer close(stop)
	lines := make(chan *nativeLine)
	go out.read(func(line *nativeLine) bool { return send(lines, stop, line) }, func() { close(ended) })
	wait := func(ch <-chan struct{}, what string) {
		t.Helper()
		select {
		case <-ch:
		case <-time.After(deadlineWait(t)):
			t.Fatal("waited for " + what)
		}
	}
	wait(out.settled, "the reader to park on the empty pipe")
	if unread, err := out.unread(); unread || err != nil {
		t.Fatalf("empty pipe: unread=%t, err=%v", unread, err)
	}
	const result = `{"type":"result","subtype":"success","is_error":false}`
	if _, err := write.WriteString(result + "\n"); err != nil {
		t.Fatal(err)
	}
	wait(gate.entered, "the read callback held before consuming the result")
	if unread, err := out.unread(); !unread || err != nil {
		t.Fatalf("a complete result is still in the pipe: unread=%t, err=%v", unread, err)
	}
	release()
	select {
	case line := <-lines:
		if got := nativeString(t, line); got != result {
			t.Fatalf("read %q, want %q", got, result)
		}
	case <-time.After(deadlineWait(t)):
		t.Fatal("the reader did not hand over the result")
	}
	wait(out.settled, "the reader to park after handing over the result")
	if unread, err := out.unread(); unread || err != nil {
		t.Fatalf("result handed over: unread=%t, err=%v", unread, err)
	}
	if err := write.Close(); err != nil {
		t.Fatal(err)
	}
	wait(ended, "the pipe to end")
	if unread, err := out.unread(); unread || err != nil {
		t.Fatalf("pipe ended: unread=%t, err=%v", unread, err)
	}
}

func TestAnUnreadOutputProbeFailureNeverReportsAnEmptyPipe(t *testing.T) {
	// Each case starts from an empty pipe, which a probe that worked would report as empty.
	for _, tc := range []struct {
		name   string
		closed bool
	}{{"ioctl fails", false}, {"control fails", true}} {
		t.Run(tc.name, func(t *testing.T) {
			read, write, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer read.Close()
			defer write.Close()
			out, err := newClaudeOutput(read, nil)
			if err != nil {
				t.Fatal(err)
			}
			out.parked = true
			if tc.closed {
				if err := read.Close(); err != nil {
					t.Fatal(err)
				}
			} else {
				out.queued = func(int) (int, error) { return 0, syscall.ENOTTY }
			}
			if unread, err := out.unread(); !unread || err == nil {
				t.Fatalf("failed probe: unread=%t, err=%v; want unread with an error", unread, err)
			}
		})
	}
	t.Run("read fails", func(t *testing.T) {
		read, write, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		defer write.Close()
		out, err := newClaudeOutput(read, nil)
		if err != nil {
			_ = read.Close()
			t.Fatal(err)
		}
		if err := read.Close(); err != nil {
			t.Fatal(err)
		}
		out.read(func(*nativeLine) bool {
			t.Error("a closed pipe handed over a line")
			return true
		}, func() {})
		if unread, err := out.unread(); !unread || err == nil {
			t.Fatalf("failed read: unread=%t, err=%v; want unread with an error", unread, err)
		}
	})
}

// A line larger than bufio's read buffer, blank lines, and a final line without a newline keep
// readLines' framing. held must account for the untrimmed bytes, not only the JSON handed over.
func TestClaudeOutputKeepsItsLineFraming(t *testing.T) {
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer read.Close()
	defer write.Close()
	out, err := newClaudeOutput(read, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer out.lines.close()
	long := strings.Repeat("x", 128<<10)
	go func() {
		_, _ = write.WriteString(" \n\t" + long + " \n\n last ")
		_ = write.Close()
	}()
	var lines []string
	out.read(func(line *nativeLine) bool {
		if line.partial {
			line.close()
			return true
		}
		lines = append(lines, nativeString(t, line))
		if unread, err := out.unread(); !unread || err != nil {
			t.Errorf("line not yet handed over: unread=%t, err=%v", unread, err)
		}
		return true
	}, func() {})
	if len(lines) != 2 || lines[0] != long || lines[1] != "last" {
		t.Fatalf("got %d lines, want the long line and last", len(lines))
	}
	if out.held != 0 {
		t.Fatalf("reader still holds %d bytes", out.held)
	}
}

func nativeString(t *testing.T, line *nativeLine) string {
	t.Helper()
	defer line.close()
	data, err := io.ReadAll(line.reader())
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(data))
}
