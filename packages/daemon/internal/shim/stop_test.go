package shim_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func commandBudget(t *testing.T) time.Duration { return testwait.Remaining(t) + time.Minute }

func commandBudgetMillis(t *testing.T) int { return int(commandBudget(t).Milliseconds()) }

func useCommandBudget(t *testing.T) {
	t.Helper()
	waitDelay := procgroup.WaitDelayBound
	procgroup.WaitDelayBound = testwait.Remaining(t)
	t.Cleanup(func() { procgroup.WaitDelayBound = waitDelay })
}

func TestTheShimsCommandEndsWithTheShimsStop(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		workspace func(t *testing.T) string
		request   shimwire.Frame
	}{
		{
			name:      "the workspace read",
			workspace: func(t *testing.T) string { return t.TempDir() },
			request: shimwire.WorkspaceWork{
				ID: "read-1", Issue: workIssue, TimeoutMs: commandBudgetMillis(t),
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, _, record, _ := shimRunningACommand(t, tc.workspace(t), tc.request)

			r.cancel()
			r.awaitExit(t)
			for _, want := range []string{"the jj caught SIGTERM\n", "its child caught SIGTERM\n"} {
				testwait.Until(t, "the request's jj to record "+strings.TrimSpace(want)+": the stop signals the command's whole process group", func() (string, bool) {
					got := recorded(t, record)
					return "recorded: " + got, strings.Contains(got, want)
				})
			}
		})
	}

	t.Run("the daemon's shutdown, which reaches the shim as a frame and not as a signal", func(t *testing.T) {
		t.Parallel()
		r, p, record, _ := shimRunningACommand(t, t.TempDir(), shimwire.WorkspaceWork{
			ID: "read-2", Issue: workIssue, TimeoutMs: commandBudgetMillis(t),
		})

		p.send(t, shimwire.Shutdown{})
		r.awaitExit(t)
		for _, want := range []string{"the jj caught SIGTERM\n", "its child caught SIGTERM\n"} {
			if !strings.Contains(recorded(t, record), want) {
				t.Errorf("the request's jj recorded\n%swant a line %q by the time the shim returned: the stop of the command's whole process group is this process's own to send, and after it has returned there is nobody left to send it",
					recorded(t, record), want)
			}
		}
	})

	t.Run("the daemon's shutdown, with an agent that takes its whole grace", func(t *testing.T) {
		t.Parallel()
		r, p, record, clock := shimRunningACommand(t, t.TempDir(), shimwire.WorkspaceWork{
			ID: "read-3", Issue: workIssue, TimeoutMs: commandBudgetMillis(t),
		}, "FAKE_OMP_IGNORE_SIGTERM=1", "HANGING_JJ_IGNORE_SIGTERM=1")

		p.send(t, shimwire.Shutdown{})
		p.expectRaw(t, "fake_sigterm")
		terminated := time.Now()
		expired := clock.next(t, grace)
		for _, want := range []string{"the jj caught SIGTERM\n", "its child caught SIGTERM\n"} {
			testwait.Until(t, "the request's jj to record "+strings.TrimSpace(want)+" while the agent is still in its grace: the command is ended when the agent is told to stop, not when it has been reaped", func() (string, bool) {
				got := recorded(t, record)
				return "recorded: " + got + "; log: " + r.log.String(), strings.Contains(got, want)
			})
		}
		if r.exited() {
			t.Fatalf("the shim returned before the agent's grace ran out; log:\n%s", r.log)
		}

		ended := time.Since(terminated)
		expired.elapse()
		span := procgroup.StopGrace + procgroup.WaitDelay
		drain := clock.nextAny(t, "the drain of the commands the daemon asked for")
		if left := max(span-ended, 0); drain.d >= span || drain.d > left {
			t.Errorf("the shim bounded the commands' drain by %v, want at most %v and under procgroup's whole stop span %v: the commands had been ended for %v by the time the agent was killed, and that is span this wait must not spend over again; log:\n%s",
				drain.d, left, span, ended, r.log)
		}
		drain.elapse()
		r.awaitExit(t)
		if n := r.log.count("a command the daemon asked for is still running"); n != 1 {
			t.Errorf("the shim logged %d time(s) that a command the daemon asked for is still running, want once: its drain's bound ran out with the command's jj still in flight; log:\n%s", n, r.log)
		}
	})

	t.Run("the daemon's shutdown, with the one command returned inside the agent's grace", func(t *testing.T) {
		t.Parallel()
		r, p, _, clock := shimRunningACommand(t, t.TempDir(), shimwire.WorkspaceWork{
			ID: "read-4", Issue: workIssue, TimeoutMs: commandBudgetMillis(t),
		}, "FAKE_OMP_IGNORE_SIGTERM=1")

		p.send(t, shimwire.Shutdown{})
		for seen := false; !seen; {
			switch frame := p.next(t).(type) {
			case shimwire.Raw:
				if frame.Type != "fake_sigterm" {
					t.Fatalf("the shim sent a %s frame, want the agent's notice of its SIGTERM or the read's answer", frame.Type)
				}
			case shimwire.WorkspaceWorkResult:
				if frame.ID != "read-4" {
					t.Fatalf("the shim answered %#v, want the result of read-4", frame)
				}
				seen = true
			default:
				t.Fatalf("the shim sent %#v, want the agent's notice of its SIGTERM or the read's answer", frame)
			}
		}
		clock.next(t, grace).elapse()
		r.awaitExit(t)

		clock.idle(t)
		if n := r.log.count("a command the daemon asked for is still running"); n != 0 {
			t.Errorf("the shim logged %d time(s) that a command the daemon asked for is still running; the one command it answered returned while the agent was still in its grace; log:\n%s", n, r.log)
		}
	})
}

func shimRunningACommand(t *testing.T, workspace string, request shimwire.Frame, env ...string) (*running, *peer, string, *fakeClock) {
	t.Helper()
	record, hold, jj := hangingJJ(t)
	path := socketPath(t)
	daemon := listen(t, path)
	child := newOMP(t)
	cfg := config(t, path, child)
	cfg.Env = append(fixtureenv.Isolated(t.TempDir()), fakeOMPEnv+"=1", "FAKE_OMP_MARKER="+child.marker,
		"FAKE_OMP_LOG="+child.log, "LEGION_WORKSPACE="+workspace, "HANGING_JJ_RECORD="+record,
		"HANGING_JJ_HOLD="+hold, "HANGING_JJ_PROGRAM="+jj)
	cfg.Env = append(cfg.Env, env...)
	clock := newClock()
	r := run(t, cfg, clock)
	p := daemon.accept(t)
	p.open(t)

	p.send(t, request)
	testwait.Eventually(t, "the jj of the request and its child to be running", func() bool {
		return strings.Count(recorded(t, record), "running\n") == 2
	})
	return r, p, record, clock
}

func hangingJJ(t *testing.T) (record, hold, jj string) {
	t.Helper()
	dir := t.TempDir()
	record = filepath.Join(dir, "jj-record")
	hold = filepath.Join(dir, "hold")
	if err := syscall.Mkfifo(hold, 0o600); err != nil {
		t.Fatal(err)
	}
	held, err := os.OpenFile(hold, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = held.Close() })
	jj = filepath.Join(dir, "jj")
	script := `#!/bin/sh
exec 3<"$HANGING_JJ_HOLD" || exit 2
if [ "$1" = "--the-jjs-own-child" ]; then
  trap 'printf "its child caught SIGTERM\n" >>"$HANGING_JJ_RECORD"; [ "$HANGING_JJ_IGNORE_SIGTERM" = 1 ] || exit 0; interrupted=yes' TERM
  printf 'the child is running\n' >>"$HANGING_JJ_RECORD"
else
  trap 'printf "the jj caught SIGTERM\n" >>"$HANGING_JJ_RECORD"; [ "$HANGING_JJ_IGNORE_SIGTERM" = 1 ] || exit 0; interrupted=yes' TERM
  "$0" --the-jjs-own-child &
  printf 'the jj is running\n' >>"$HANGING_JJ_RECORD"
fi
while :; do
  interrupted=
  read -r hold <&3
  [ "$interrupted" = yes ] || break
done
`
	if err := execfile.Write(jj, []byte(script), 0o700); err != nil {
		t.Fatalf("write the hanging jj: %v", err)
	}
	return record, hold, jj
}

func installFixtureTools() (string, error) {
	dir, err := os.MkdirTemp("", "shim-test-tools-")
	if err != nil {
		return "", err
	}
	if err := installHangingJJ(dir); err != nil {
		return dir, fmt.Errorf("write the fixture jj: %w", err)
	}
	return dir, os.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func installHangingJJ(dir string) error {
	real, err := exec.LookPath("jj")
	if err != nil {
		return err
	}
	if strings.Contains(real, "'") {
		return fmt.Errorf("%s cannot be quoted in the fixture jj", real)
	}
	script := "#!/bin/sh\nif [ -n \"$HANGING_JJ_PROGRAM\" ]; then exec \"$HANGING_JJ_PROGRAM\" \"$@\"; fi\nexec '" + real + "' \"$@\"\n"
	return execfile.Write(filepath.Join(dir, "jj"), []byte(script), 0o700)
}

func recorded(t *testing.T, record string) string {
	t.Helper()
	body, err := os.ReadFile(record)
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("read the jj's record: %v", err)
	}
	return string(body)
}
