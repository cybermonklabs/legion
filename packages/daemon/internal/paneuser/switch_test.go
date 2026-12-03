package paneuser_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/paneuser/paneusertest"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
)

// switchTo is a Switch whose helper is the shell script body: `legion worker-shim host <op>` is
// that script, run as this process's own user, which is what a switch with no sudo runs, and the
// end of a helper that does not stop is the real one (paneusertest.StandIn).
func switchTo(t *testing.T, body string) paneuser.Switch {
	t.Helper()
	return paneusertest.StandIn(t, paneuser.Account{Name: "pane", UID: os.Getuid() + 1, GID: os.Getgid(), Home: t.TempDir()}, body).Switch
}

// hosted runs the self-test op through host and answers how it ended, failing t where the call
// outlives bound: a Host that holds its caller is the defect each row below reads, so a row that
// waited for it without a bound would hold the whole run.
func hosted(t *testing.T, ctx context.Context, bound time.Duration, host paneuser.Switch, answer func(line []byte) error) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- host.Host(ctx, paneuser.OpSelfTest, nil, answer) }()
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
		host := switchTo(t, "sleep 30\n")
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
		host := switchTo(t, "echo '{\"kind\":\"done\"}'\nsleep 30 &\n")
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
		host := switchTo(t, "yes 'xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx' | tr -d '\\n' | head -c 8388608\n")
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

	t.Run("a helper that does not stop, whose end answers a megabyte of error", func(t *testing.T) {
		t.Parallel()
		// The end helper is the pane user's too, so what it answers it could not end is that
		// user's to write: the op's error carries a bounded part of it and names the bytes cut.
		const mark = "pane-chose:"
		const long = 1 << 20
		dir := t.TempDir()
		pid, legion := filepath.Join(dir, "pid"), filepath.Join(dir, "legion")
		script := "#!/bin/sh\n" +
			"if [ \"$3\" = " + paneuser.OpEnd + " ]; then\n" +
			"printf '{\"kind\":\"" + paneuser.LineDone + "\",\"error\":\"" + mark + "'\n" +
			"head -c " + strconv.Itoa(long) + " /dev/zero | tr '\\0' Q\n" +
			"printf '\"}\\n'\n" +
			"exit 0\n" +
			"fi\n" +
			"echo $$ >" + shellprefix.Literal(pid) + "\n" + paneusertest.Stops()
		if err := execfile.Write(legion, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		host, err := paneuser.NewSwitch(paneuser.Account{Name: "pane", UID: os.Getuid() + 1, GID: os.Getgid(), Home: t.TempDir()}, []string{"PATH=" + os.Getenv("PATH")}, "", legion)
		if err != nil {
			t.Fatal(err)
		}
		// The end answered it ended nothing, so the stopped helper is still there: the row kills it.
		t.Cleanup(func() {
			if read, err := os.ReadFile(pid); err == nil {
				if stopped, err := strconv.Atoi(strings.TrimSpace(string(read))); err == nil && stopped > 0 {
					_ = syscall.Kill(stopped, syscall.SIGKILL)
				}
			}
		})
		ctx, stop := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer stop()

		err = hosted(t, ctx, time.Minute, host, func([]byte) error { return nil })

		if err == nil {
			t.Fatal("the op answered no error, want the end of its context and what the end answered")
		}
		paneusertest.CutToTheBound(t, err.Error(), mark, "Q", len(mark)+long)
	})
}
