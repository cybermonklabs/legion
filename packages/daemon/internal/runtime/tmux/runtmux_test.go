package tmux

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/testexec"

	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/shellprefix"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
)

func TestRunTmuxReportsTheClientsOwnExitWhenSomethingHoldsItsPipesPastIt(t *testing.T) {
	t.Parallel()
	argv := []string{"tmux", "-L", "legion-test", "list-panes"}
	heldClient := func(t *testing.T, exit int) (client, dir string) {
		t.Helper()
		dir = t.TempDir()
		owner, err := os.Open(dir)
		if err != nil {
			t.Fatalf("open the pipe holder's lifetime directory: %v", err)
		}
		t.Cleanup(func() { _ = owner.Close() })
		started := shellprefix.Literal(filepath.Join(dir, "started"))
		lifetime := shellprefix.Literal(fmt.Sprintf("/proc/%d/fd/%d", os.Getpid(), owner.Fd()))
		client = fakeTmuxClient(t, dir, "echo $$ >"+started+"; echo answered; sh -c "+shellprefix.Literal(pipeHolder)+" sh "+shellprefix.Literal(dir)+" "+lifetime+" & exit "+strconv.Itoa(exit))
		return client, dir
	}

	t.Run("an exit 3, the pipes held past the timeout", func(t *testing.T) {
		client, dir := heldClient(t, 3)
		fake := clocktest.New(time.Now())
		deadline := fake.Now().Add(time.Minute)
		r := &Runtime{tmuxPath: client, commandTimeout: time.Minute, pipeDrainDelay: testwait.Remaining(t), clock: fake, environ: []string{"PATH=" + os.Getenv("PATH")}}
		ran := startRunTmux(t, r, argv)
		t.Cleanup(func() { _ = letGo(dir) })
		proc := "/proc/" + strconv.Itoa(awaitClientStarted(t, filepath.Join(dir, "started"), ran))
		holding := filepath.Join(dir, "holding")
		testwait.Eventually(t, "the client reaped ("+proc+" gone) and its pipes held ("+holding+")", func() bool {
			unanswered(t, ran, "the row moved the fake clock past the client's deadline: nothing held its pipes past its exit, so this run proves nothing")
			_, procErr := os.Stat(proc)
			_, holdingErr := os.Stat(holding)
			return errors.Is(procErr, os.ErrNotExist) && holdingErr == nil
		})
		if armed := fake.Armed(); !slices.Contains(armed, deadline) {
			t.Fatalf("the client's deadline %s is not armed on the fake clock, which holds %v", deadline.Format(time.RFC3339Nano), armed)
		}
		fake.Set(deadline)
		if err := letGo(dir); err != nil {
			t.Fatalf("let the client's pipes go: %v", err)
		}
		got := testwait.Receive(t, "runTmux once the row let the client's pipes go", ran)

		if got.err != nil || got.res.timedOut != 0 || got.res.exitCode != 3 || strings.TrimSpace(got.res.stdout) != "answered" {
			t.Errorf("runTmux = %v, stdout %q; want exit 3, no timeout, no error, and the answer: the client exited on its own, and its deadline passed while its pipes were still held",
				got, got.res.stdout)
		}
	})

	t.Run("an exit 0 inside the timeout", func(t *testing.T) {
		client, dir := heldClient(t, 0)
		t.Cleanup(func() { _ = letGo(dir) })
		r := &Runtime{tmuxPath: client, commandTimeout: time.Minute, clock: clocktest.New(time.Now()), environ: []string{"PATH=" + os.Getenv("PATH")}}

		started := time.Now()
		res, err := r.runTmux(context.Background(), argv)
		elapsed := time.Since(started)
		holding := filepath.Join(dir, "holding")
		testwait.Eventually(t, "the mark of the child holding the client's pipes ("+holding+")", func() bool {
			_, err := os.Stat(holding)
			return err == nil
		})

		if err != nil {
			t.Fatalf("runTmux = %v after %s, want the client's own exit 0", err, elapsed)
		}
		if elapsed < pipeDrainDelay {
			t.Fatalf("runTmux returned after %s, inside pipeDrainDelay: nothing held the pipe, so this run proves nothing", elapsed)
		}
		if res.timedOut != 0 || res.exitCode != 0 || strings.TrimSpace(res.stdout) != "answered" {
			t.Errorf("runTmux = exit %d, timed out %s, stdout %q after %s; want exit 0, no timeout, and the answer: the client exited on its own inside its timeout, on a clock that never moved",
				res.exitCode, res.timedOut, res.stdout, elapsed)
		}
	})
}

func TestAMessageAboutATimedOutClientNamesTheTimeoutAndNoExit(t *testing.T) {
	t.Parallel()
	timedOut := result{exitCode: -1, timedOut: time.Second}
	if got := "tmux new-session" + failed(timedOut); got != "tmux new-session timed out after 1s" {
		t.Errorf("failed = %q, want the timeout and no exit", got)
	}
	if got := "list-panes" + exited(timedOut); got != "list-panes timed out after 1s" {
		t.Errorf("exited = %q, want the timeout and no exit", got)
	}
	answered := result{exitCode: 1, stderr: "no server running\n"}
	if got := "tmux new-session" + failed(answered); got != "tmux new-session failed (exit 1): no server running" {
		t.Errorf("failed = %q for a client that exited 1", got)
	}
	if got := "list-panes" + exited(answered); got != "list-panes exited 1: no server running" {
		t.Errorf("exited = %q for a client that exited 1", got)
	}
}

func TestTheCommandTimeoutRunsOnTheConfiguredClockAndOnTheWallClockWhenThereIsNone(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	started := filepath.Join(dir, "started")
	client := fakeTmuxClient(t, dir, "echo $$ >"+shellprefix.Literal(started)+"; exec sleep 300")
	argv := []string{"tmux", "-L", "legion-test", "list-panes"}
	fake := clocktest.New(time.Now())
	onFake := &Runtime{tmuxPath: client, commandTimeout: time.Minute, clock: fake, environ: []string{"PATH=" + os.Getenv("PATH")}}
	ran := startRunTmux(t, onFake, argv)
	awaitClientStarted(t, started, ran)
	got := passDeadline(t, fake, fake.Now().Add(time.Minute), "the run on the fake clock", ran)
	if got.err != nil || got.res.timedOut != time.Minute || got.res.exitCode != -1 {
		t.Errorf("the run on the fake clock = %v; want exit -1, timed out 1m, no error", got)
	}
	if message := "list-panes" + exited(got.res); message != "list-panes timed out after 1m0s" {
		t.Errorf("exited = %q for the run on the fake clock, want the timeout and no exit", message)
	}

	onWall := newFakeServerRuntime(t, staticCredential, nil).Runtime
	onWall.commandTimeout = 200 * time.Millisecond
	onWall.tmuxPath, onWall.environ = fakeTmuxClient(t, t.TempDir(), "exec sleep 300"), []string{"PATH=" + os.Getenv("PATH")}
	attempt := 0
	got = testwait.Until(t, "a run with no clock whose client started before its 200ms deadline", func() (ranTmux, bool) {
		attempt++
		res, err := onWall.runTmux(testwait.Context(t), argv)
		if err != nil && errors.Is(err, context.DeadlineExceeded) && res == (result{}) {
			t.Logf("run %d with no clock: the 200ms deadline came before the client started (%v); running again", attempt, err)
			return ranTmux{err: fmt.Errorf("start error on run %d, the 200ms deadline before the client started: %w", attempt, err)}, false
		}
		t.Logf("run %d with no clock: the client started and the run answered %v", attempt, ranTmux{res, err})
		return ranTmux{res, err}, true
	})
	if got.err != nil || got.res.timedOut != 200*time.Millisecond || got.res.exitCode != -1 {
		t.Errorf("the run with no clock = %v; want the wall clock's own timeout: exit -1, timed out 200ms, no error", got)
	}
}

type ranTmux struct {
	res result
	err error
}

func (r ranTmux) String() string {
	if r.res == (result{}) && r.err != nil {
		return "no result, error: " + r.err.Error()
	}
	return fmt.Sprintf("exit %d, timed out %s, signal %q, error %v", r.res.exitCode, r.res.timedOut, r.res.signal, r.err)
}

func startRunTmux(t *testing.T, r *Runtime, argv []string) <-chan ranTmux {
	t.Helper()
	return startCall(t, func(ctx context.Context) ranTmux {
		res, err := r.runTmux(ctx, argv)
		return ranTmux{res, err}
	})
}

func startCall[T any](t *testing.T, call func(context.Context) T) <-chan T {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	answered, joined := make(chan T, 1), make(chan struct{})
	go func() {
		defer close(joined)
		answered <- call(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the call to return once the row's cleanup cancelled its context", joined)
	})
	return answered
}

func awaitClientStarted(t *testing.T, marker string, ran <-chan ranTmux) int {
	t.Helper()
	return testwait.Until(t, "the tmux client running (it writes its pid to "+marker+")", func() (int, bool) {
		raw, err := os.ReadFile(marker)
		if line, whole := strings.CutSuffix(string(raw), "\n"); err == nil && whole {
			if pid, err := strconv.Atoi(line); err == nil {
				return pid, true
			}
		}
		unanswered(t, ran, "its client started")
		return 0, false
	})
}

func unanswered(t *testing.T, ran <-chan ranTmux, before string) {
	t.Helper()
	select {
	case got := <-ran:
		t.Fatalf("runTmux answered %v before %s", got, before)
	default:
	}
}

func passDeadline[T any](t *testing.T, fake *clocktest.Fake, deadline time.Time, what string, returned <-chan T) T {
	t.Helper()
	at := deadline.Format(time.RFC3339Nano)
	testwait.Until(t, what+": its deadline at "+at+" armed on the fake clock", func() ([]time.Time, bool) {
		select {
		case got := <-returned:
			t.Fatalf("%s answered %+v before its deadline at %s was armed and passed", what, got, at)
		default:
		}
		armed := fake.Armed()
		return armed, slices.Contains(armed, deadline)
	})
	fake.Set(deadline)
	return testwait.Receive(t, what+" once the fake clock passed "+at, returned)
}

func TestRunTmuxReadsAClientASignalEndedAsAFailedRunNamingTheSignal(t *testing.T) {
	t.Parallel()
	client := fakeTmuxClient(t, t.TempDir(), "echo 'no server running on /tmp/tmux-1000/legion-test' >&2; kill -KILL $$")
	r := &Runtime{tmuxPath: client, commandTimeout: time.Minute, clock: clock.Real(), environ: []string{"PATH=" + os.Getenv("PATH")}}

	res, err := r.runTmux(context.Background(), []string{"tmux", "-L", "legion-test", "list-panes"})

	if err != nil || res.exitCode != -1 || res.signal != "signal: killed" {
		t.Fatalf("runTmux = %+v, %v; want a result with exit -1 and the signal, and no error", res, err)
	}
	if want := "tmux list-panes was ended by signal: killed: no server running on /tmp/tmux-1000/legion-test"; "tmux list-panes"+failed(res) != want {
		t.Errorf("failed = %q, want %q", "tmux list-panes"+failed(res), want)
	}
	if want := " was ended by signal: killed: no server running on /tmp/tmux-1000/legion-test"; exited(res) != want {
		t.Errorf("exited = %q, want %q", exited(res), want)
	}
}

func TestAStopsWaitOutlivesAListingASignalEnded(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	seen := filepath.Join(dir, "seen")
	client := fakeTmuxClient(t, dir, "if [ -e "+shellprefix.Literal(seen)+" ]; then echo \"can't find pane: %1\" >&2; exit 1; fi\n: >"+shellprefix.Literal(seen)+"; kill -KILL $$")
	r := &Runtime{tmuxPath: client, socket: "legion-test", commandTimeout: time.Minute, clock: clock.Real(), environ: []string{"PATH=" + os.Getenv("PATH")}}
	r.run = r.runTmux

	v, err := r.awaitNotRunning(context.Background(), "%1", incarnation{pid: 4242, ticks: 1}, 10*time.Second)

	if err != nil || v.reason != reasonPaneGone {
		t.Errorf("awaitNotRunning = %+v, %v; want the pane gone and no error", v, err)
	}
}

func TestAPaneStillTheServersForkIsGivenUpOnWhenTheCommandTimeoutRunsOut(t *testing.T) {
	t.Parallel()
	const bound = 100 * 365 * 24 * time.Hour
	fake := clocktest.New(time.Now())
	var reads atomic.Int64
	r := &Runtime{commandTimeout: bound, clock: fake, readProc: func(path string) ([]byte, error) {
		reads.Add(1)
		switch path {
		case "/proc/4242/stat":
			return []byte("4242 (tmux: server) S 100 4242 4242 0 -1"), nil
		case "/proc/100/stat":
			return []byte("100 (tmux: server) S 1 100 100 0 -1"), nil
		}
		return nil, fmt.Errorf("the row reads no %s", path)
	}}
	waited := startCall(t, func(ctx context.Context) error {
		return r.awaitPaneCommand(ctx, paneReport{window: "@1", pane: "%1", pid: 4242})
	})
	testwait.Eventually(t, "the wait reading the pane five times while the fake clock stands still", func() bool {
		select {
		case err := <-waited:
			t.Fatalf("awaitPaneCommand answered %v before the clock moved past its %s bound", err, bound)
		default:
		}
		return reads.Load() >= 10
	})
	fake.Advance(bound + time.Nanosecond)
	err := testwait.Receive(t, "awaitPaneCommand once the clock passed its "+bound.String()+" bound", waited)
	if want := "pane %1 pid 4242 did not start its command within " + bound.String(); err == nil || err.Error() != want {
		t.Errorf("awaitPaneCommand = %v, want %q", err, want)
	}
}

func TestKillUnrecordedNamesItsTimeoutNotAnExit(t *testing.T) {
	t.Parallel()
	r := &Runtime{socket: "legion-test", run: func(context.Context, []string) (result, error) {
		return result{exitCode: -1, timedOut: 10 * time.Second}, nil
	}}

	err := r.killUnrecorded(context.Background(), paneReport{pane: "%1", pid: 42})

	if want := "kill pane %1, whose process pid 42 was never recorded: tmux timed out after 10s"; err == nil || err.Error() != want {
		t.Errorf("killUnrecorded = %v, want %q", err, want)
	}
}

func TestATmuxClientThatFailsAfterThePaneOpensLeavesNoUnownedPane(t *testing.T) {
	t.Parallel()
	runner := func(dies string, exits bool, calls *[]string) func(context.Context, []string) (result, error) {
		return func(_ context.Context, argv []string) (result, error) {
			command := verb(argv)
			if command == "kill-window" {
				command += " " + argv[len(argv)-1]
			}
			*calls = append(*calls, command)
			switch {
			case command == dies && exits:
				return result{exitCode: 1, stderr: "can't find window"}, nil
			case command == dies:
				return result{exitCode: -1, signal: "signal: killed", stderr: "lost server"}, nil
			case command == "new-window":
				return result{stdout: "@7 %9 4242\n"}, nil
			case command == "split-window":
				return result{stdout: "%9 4242\n"}, nil
			}
			return result{}, nil
		}
	}
	bootstrap := "kill-window legion-test:" + bootstrapWindow
	for _, exits := range []bool{false, true} {
		t.Run(fmt.Sprintf("the bootstrap window's cleanup, exiting %t", exits), func(t *testing.T) {
			var calls []string
			r := &Runtime{socket: "legion-test", run: runner(bootstrap, exits, &calls)}
			if _, err := r.openWindowIn(context.Background(), "tree", []string{"true"}, true, runtime.SpawnSpec{}); err == nil {
				t.Error("openWindowIn = nil, want the cleanup's failure")
			}
			if want := []string{"new-window", bootstrap, "kill-window @7"}; !slices.Equal(calls, want) {
				t.Errorf("tmux ran %q, want %q: the window new-window opened is left open", calls, want)
			}
		})
	}
	t.Run("the window ownership marker", func(t *testing.T) {
		var calls []string
		r := &Runtime{socket: "legion-test", run: runner("set-option", false, &calls)}
		_, err := r.openWindowIn(context.Background(), "tree", []string{"true"}, false, runtime.SpawnSpec{})
		if want := "tmux window ownership marker was ended by signal: killed: lost server"; err == nil || err.Error() != want {
			t.Errorf("openWindowIn = %v, want %q", err, want)
		}
		if want := []string{"new-window", "set-option", "kill-window @7"}; !slices.Equal(calls, want) {
			t.Errorf("tmux ran %q, want %q: the window the marker could not own is left open", calls, want)
		}
	})
	t.Run("a kill of the opened window a signal ended, its launch's context gone", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		var calls []string
		r := &Runtime{socket: "legion-test", run: func(ctx context.Context, argv []string) (result, error) {
			if ctx.Err() != nil {
				return result{}, ctx.Err()
			}
			command := verb(argv)
			calls = append(calls, command)
			switch command {
			case "has-session":
				return result{}, nil
			case "new-window":
				return result{stdout: "@7 %9 4242\n"}, nil
			case "set-option":
				cancel()
				return result{}, context.Canceled
			}
			return result{exitCode: -1, signal: "signal: killed", stderr: "lost server"}, nil
		}}
		_, err := r.openWindow(ctx, "tree", []string{"true"}, runtime.SpawnSpec{})
		if want := "context canceled\nkill window @7, which the failed launch opened: tmux was ended by signal: killed: lost server"; err == nil || err.Error() != want {
			t.Errorf("openWindow = %v, want it to say %q", err, want)
		}
		if want := []string{"has-session", "new-window", "set-option", "kill-window"}; !slices.Equal(calls, want) {
			t.Errorf("tmux ran %q, want %q: the kill must run once the launch's context ended", calls, want)
		}
	})
	t.Run("a kill of the opened window a signal ended, its second session check failing", func(t *testing.T) {
		var calls []string
		sessions := 0
		r := &Runtime{socket: "legion-test", run: func(_ context.Context, argv []string) (result, error) {
			command := verb(argv)
			calls = append(calls, command)
			switch command {
			case "has-session":
				sessions++
				if sessions > 1 {
					return result{exitCode: 1, stderr: "can't find session"}, nil
				}
				return result{}, nil
			case "new-window":
				return result{stdout: "@7 %9 4242\n"}, nil
			case "set-option":
				return result{exitCode: 1, stderr: "invalid option"}, nil
			case "new-session":
				return result{exitCode: 1, stderr: "create window failed"}, nil
			}
			return result{exitCode: -1, signal: "signal: killed", stderr: "lost server"}, nil
		}}
		_, err := r.openWindow(context.Background(), "tree", []string{"true"}, runtime.SpawnSpec{})
		want := "tmux window ownership marker failed (exit 1): invalid option\n" +
			"kill window @7, which the failed launch opened: tmux was ended by signal: killed: lost server\n" +
			"tmux new-session failed (exit 1): create window failed"
		if err == nil || err.Error() != want {
			t.Errorf("openWindow = %v, want %q", err, want)
		}
		if want := []string{"has-session", "new-window", "set-option", "kill-window", "has-session", "new-session"}; !slices.Equal(calls, want) {
			t.Errorf("tmux ran %q, want %q", calls, want)
		}
	})
	t.Run("the issue parked while the tmux session was checked", func(t *testing.T) {
		refused := errors.New("the architect no longer has a slot")
		var calls []string
		r := &Runtime{socket: "legion-test", run: func(_ context.Context, argv []string) (result, error) {
			calls = append(calls, verb(argv))
			return result{}, nil
		}}
		_, err := r.openWindow(t.Context(), "tree", []string{"true"}, runtime.SpawnSpec{CheckProcessStart: func(context.Context) error {
			if !slices.Equal(calls, []string{"has-session"}) {
				t.Fatalf("the final authorization saw tmux calls %v, want only session discovery", calls)
			}
			return refused
		}})
		if !errors.Is(err, refused) || !slices.Equal(calls, []string{"has-session"}) {
			t.Fatalf("tmux ran %v and returned %v, want session discovery and the refusal without a new window", calls, err)
		}
	})
	t.Run("select-layout after a split", func(t *testing.T) {
		var calls []string
		var logs strings.Builder
		r := &Runtime{socket: "legion-test", run: runner("select-layout", false, &calls), log: slog.New(slog.NewTextHandler(&logs, nil))}
		report, err := r.splitWindow(context.Background(), "@7", []string{"true"}, runtime.SpawnSpec{})
		if err != nil || report != (paneReport{window: "@7", pane: "%9", pid: 4242}) {
			t.Errorf("splitWindow = %+v, %v; want the split pane and no error: an error leaves the pane unowned", report, err)
		}
		if !strings.Contains(logs.String(), "select-layout failed after a split") || !strings.Contains(logs.String(), "signal: killed") {
			t.Errorf("logged %q, want the select-layout failure with its signal", logs.String())
		}
	})
	t.Run("select-layout that cannot run after a split", func(t *testing.T) {
		var logs strings.Builder
		r := &Runtime{socket: "legion-test", log: slog.New(slog.NewTextHandler(&logs, nil)), run: func(_ context.Context, argv []string) (result, error) {
			if verb(argv) == "select-layout" {
				return result{}, context.DeadlineExceeded
			}
			return result{stdout: "%9 4242\n"}, nil
		}}
		report, err := r.splitWindow(context.Background(), "@7", []string{"true"}, runtime.SpawnSpec{})
		if err != nil || report != (paneReport{window: "@7", pane: "%9", pid: 4242}) {
			t.Errorf("splitWindow = %+v, %v; want the split pane and no error: an error leaves the pane unowned", report, err)
		}
		if !strings.Contains(logs.String(), "context deadline exceeded") {
			t.Errorf("logged %q, want the select-layout failure", logs.String())
		}
	})
}

func fakeTmuxClient(t *testing.T, dir, body string) string {
	t.Helper()
	path := filepath.Join(dir, "tmux")
	if err := testexec.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil {
		t.Fatalf("write the fake tmux client: %v", err)
	}
	return path
}

const pipeHolder = `{ :; } >"$1/holding" || exit 2; while [ ! -e "$1/release" ] && [ "$1" -ef "$2" ]; do sleep 0.01; done`

func letGo(dir string) error {
	return os.WriteFile(filepath.Join(dir, "release"), nil, 0o600)
}
