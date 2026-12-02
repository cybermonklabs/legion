package paneuser

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/execfile"
)

// switchTo is a Switch whose helper is the shell script body: `legion worker-shim host <op>` is
// that script, run as this process's own user, which is what a switch with no sudo runs.
func switchTo(t *testing.T, body string) Switch {
	t.Helper()
	legion := filepath.Join(t.TempDir(), "legion")
	if err := execfile.Write(legion, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	host, err := NewSwitch(Account{Name: "pane", UID: os.Getuid() + 1, GID: os.Getgid(), Home: t.TempDir()},
		[]string{"PATH=" + os.Getenv("PATH")}, "", legion)
	if err != nil {
		t.Fatal(err)
	}
	return host
}

// hosted runs the self-test op through host and answers how it ended, failing t where the call
// outlives bound: a Host that holds its caller is the defect each row below reads, so a row that
// waited for it without a bound would hold the whole run.
func hosted(t *testing.T, ctx context.Context, bound time.Duration, host Switch, answer func(line []byte) error) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- host.Host(ctx, OpSelfTest, nil, answer) }()
	select {
	case err := <-done:
		return err
	case <-time.After(bound):
		t.Fatalf("the op was still running %s after it started; a helper of the pane user's holds nothing of the daemon's", bound)
		return nil
	}
}

// Host stops at its context and bounds what it reads: the helper runs as the pane user, so how
// long it takes, how long anything it started holds its output open, and how long a line of that
// output is are all the pane user's to choose, and none of them may hold the daemon or grow its
// memory.
func TestHostStopsAtItsContext(t *testing.T) {
	t.Parallel()

	t.Run("a helper that runs on past the context's end", func(t *testing.T) {
		t.Parallel()
		host := switchTo(t, "#!/bin/sh\nsleep 30\n")
		ctx, stop := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer stop()
		started := time.Now()
		err := hosted(t, ctx, 15*time.Second, host, func([]byte) error { return nil })
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("the op answered %v, want the context's own error", err)
		}
		if took := time.Since(started); took > 5*time.Second {
			t.Errorf("the op took %s past a 200ms deadline, want its end soon after that deadline", took)
		}
	})

	t.Run("a helper whose output something it started holds open", func(t *testing.T) {
		t.Parallel()
		// The helper answers and exits at once, and leaves a process of the pane user's holding
		// its output: the daemon may signal none of them.
		host := switchTo(t, "#!/bin/sh\necho '{\"kind\":\"done\"}'\nsleep 30 &\n")
		var lines []string
		started := time.Now()
		err := hosted(t, context.Background(), 15*time.Second, host, func(line []byte) error {
			lines = append(lines, string(line))
			return nil
		})
		if err != nil {
			t.Errorf("the op answered %v, want the helper's own answer and no error", err)
		}
		if len(lines) != 1 {
			t.Errorf("the op read the lines %q, want the one the helper wrote", lines)
		}
		if took := time.Since(started); took > 10*time.Second {
			t.Errorf("the op took %s, want its end once the helper itself had gone", took)
		}
	})

	t.Run("a line past the bound", func(t *testing.T) {
		t.Parallel()
		// One line of 8 MiB and no newline in it, which the daemon must refuse rather than hold.
		host := switchTo(t, "#!/bin/sh\nyes 'xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx' | tr -d '\\n' | head -c 8388608\n")
		var read int
		err := hosted(t, context.Background(), 60*time.Second, host, func(line []byte) error {
			read += len(line)
			return nil
		})
		if err == nil || !strings.Contains(err.Error(), "line") {
			t.Errorf("the op answered %v, want a refusal naming the line it would not read", err)
		}
		if read != 0 {
			t.Errorf("the op handed %d bytes of one line to its caller, want none: a line past the bound is refused unread", read)
		}
	})
}
