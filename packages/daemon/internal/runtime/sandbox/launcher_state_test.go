package sandbox

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestLauncherWithoutInitialStateIsUncertain(t *testing.T) {
	t.Parallel()
	launchers := testLaunchers()
	launchers.accept(workerToken, testTree, shimwire.LauncherHello{PodUID: "pod", LauncherID: "launcher"})
	if state, connected := launchers.state(workerToken, "pod"); connected {
		t.Fatalf("launcher with no initial state is connected: %+v", state)
	}
}

func TestLauncherExitBeforeStartResultStaysExited(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	launchers := testLaunchers()
	session := launchers.accept(workerToken, testTree, shimwire.LauncherHello{PodUID: "pod", LauncherID: "launcher"})
	server, peer := net.Pipe()
	t.Cleanup(func() { _ = server.Close(); _ = peer.Close() })
	go session.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
	writer := shimwire.NewWriter(peer)
	if err := writer.WriteFrame(shimwire.LauncherState{}); err != nil {
		t.Fatal(err)
	}
	started := make(chan error, 1)
	go func() {
		started <- launchers.start(ctx, workerToken, session, shimwire.LauncherStart{ID: "start-7", Generation: 7, Argv: []string{"true"}})
	}()
	if _, err := shimwire.NewReader(peer).ReadLine(); err != nil {
		t.Fatal(err)
	}
	if err := writer.WriteFrame(shimwire.LauncherState{LastExit: &shimwire.LauncherExit{Generation: 7, Code: 1}}); err != nil {
		t.Fatal(err)
	}
	if err := writer.WriteFrame(shimwire.LauncherStartResult{ID: "start-7", OK: true, RunningGeneration: 7}); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the start", started); err != nil {
		t.Fatal(err)
	}
	state, connected := launchers.state(workerToken, "pod")
	if !connected || state.Child != nil || state.LastExit == nil || state.LastExit.Generation != 7 {
		t.Fatalf("start acknowledgement resurrected exited generation: connected=%t, state=%+v", connected, state)
	}
}

func TestServeLeakCheckWithoutALauncherIsNoLeakCheckRefusal(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		setting leakguard.Setting
		source  LeakCheckReader
	}{
		"a deployment that names no check": {setting: leakguard.Setting{}},
		"a deployment that names one":      {setting: testLeakCheck, source: servedLeakCheck()},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithDeadline(context.Background(), time.Now())
			defer cancel()
			launchers := testLaunchers()
			launchers.leakCheckSetting, launchers.leakCheck = tc.setting, tc.source
			prepared := false
			session, err := launchers.serveLeakCheck(ctx, workerToken, "pod", func(_ *launcherSession, served leakguard.Served) (string, error) {
				prepared = true
				return served.ManifestSHA256, nil
			})
			if session != nil || !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("serveLeakCheck with no launcher = (%p, %v), want no session and the deadline it ran out on", session, err)
			}
			if cause := runtime.LeakCheckCause(err); cause != "" {
				t.Fatalf("serveLeakCheck with no launcher failed with %v carrying the leak-check cause %q, want none", err, cause)
			}
			if prepared {
				t.Fatal("serveLeakCheck prepared a record before a launcher session existed")
			}
		})
	}
}

func TestStartPreparedForAReplacedLauncherSessionRefuses(t *testing.T) {
	t.Parallel()
	launchers := testLaunchers()
	old := launchers.accept(workerToken, testTree, shimwire.LauncherHello{PodUID: "pod", LauncherID: "old"})
	replacement := launchers.accept(workerToken, testTree, shimwire.LauncherHello{PodUID: "pod", LauncherID: "replacement"})
	if replacement == old {
		t.Fatal("the replacement launcher reused the previous session")
	}
	server, peer := net.Pipe()
	t.Cleanup(func() { _ = server.Close(); _ = peer.Close() })
	go replacement.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
	if err := shimwire.NewWriter(peer).WriteFrame(shimwire.LauncherState{}); err != nil {
		t.Fatal(err)
	}
	received := make(chan []byte, 1)
	go func() {
		line, err := shimwire.NewReader(peer).ReadLine()
		if err == nil {
			received <- line
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := launchers.start(ctx, workerToken, old,
		shimwire.LauncherStart{ID: "start-1", Generation: 1, Argv: []string{"true"}}); err == nil {
		t.Fatal("a start prepared for a replaced launcher session succeeded")
	}
	select {
	case line := <-received:
		t.Fatalf("the replacement launcher received %q, a start prepared for its predecessor", line)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestLauncherClosesAnOversizedUnterminatedFrame(t *testing.T) {
	t.Parallel()
	launchers := testLaunchers()
	session := launchers.accept(workerToken, testTree, shimwire.LauncherHello{PodUID: "pod", LauncherID: "launcher"})
	server, peer := net.Pipe()
	t.Cleanup(func() { _ = server.Close(); _ = peer.Close() })
	done := make(chan struct{})
	go func() {
		defer close(done)
		session.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
	}()
	go func() { _, _ = peer.Write(bytes.Repeat([]byte{'x'}, shimwire.MaxFrameBytes+1)) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("launcher buffered an oversized frame waiting for a newline")
	}
}

func TestLauncherFromPreviousPodCannotAnswerForReplacement(t *testing.T) {
	t.Parallel()
	launchers := testLaunchers()
	old := launchers.accept(workerToken, testTree, shimwire.LauncherHello{PodUID: "old-pod", LauncherID: "old-launcher"})
	old.state.Child = &shimwire.LauncherChild{Generation: 7}
	close(old.ready)
	if state, connected := launchers.state(workerToken, "new-pod"); connected {
		t.Fatalf("replacement pod inherited old launcher state: %+v", state)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if got, err := launchers.await(ctx, workerToken, "new-pod"); err == nil || got != nil {
		t.Fatalf("replacement launch was routed to the old pod: session=%p, err=%v", got, err)
	}
	current := launchers.accept(workerToken, testTree, shimwire.LauncherHello{PodUID: "new-pod", LauncherID: "new-launcher"})
	close(current.ready)
	if got, err := launchers.await(context.Background(), workerToken, "new-pod"); err != nil || got != current {
		t.Fatalf("replacement launcher not selected: session=%p, err=%v", got, err)
	}
}

func TestLauncherCommandWriteHonorsItsDeadline(t *testing.T) {
	t.Parallel()
	launchers := testLaunchers()
	session := launchers.accept(workerToken, testTree, shimwire.LauncherHello{PodUID: "pod", LauncherID: "launcher"})
	server, peer := net.Pipe()
	t.Cleanup(func() { _ = server.Close(); _ = peer.Close() })
	go session.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
	if err := shimwire.NewWriter(peer).WriteFrame(shimwire.LauncherState{}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- launchers.start(ctx, workerToken, session, shimwire.LauncherStart{ID: "start-1", Generation: 1, Argv: []string{"true"}})
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a launcher that reads no commands acknowledged a start")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a launcher that does not read its command held the daemon past the request deadline")
	}
}

func TestAnEarlierLaunchersRestoreReportIsDroppedAndLeavesTheConnection(t *testing.T) {
	t.Parallel()
	logs := &bytes.Buffer{}
	launchers := newLaunchers(testLeakCheck, nil, nil, nil, nil, slog.New(slog.NewTextHandler(logs, nil)))
	session := launchers.accept(workerToken, testTree, shimwire.LauncherHello{PodUID: "pod", LauncherID: "launcher"})
	server, peer := net.Pipe()
	t.Cleanup(func() { _ = server.Close(); _ = peer.Close() })
	go session.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
	writer := shimwire.NewWriter(peer)
	for _, report := range []shimwire.LauncherRestored{
		{ID: "restore-sequence-1", Release: 9, OK: true},
		{ID: "restore-sequence-2", Release: 10, Error: "the saved work's base commit is gone"},
	} {
		if err := writer.WriteFrame(report); err != nil {
			t.Fatalf("write the earlier launcher's restore report: %v", err)
		}
	}
	if err := writer.WriteFrame(shimwire.LauncherState{Child: &shimwire.LauncherChild{Generation: 4}}); err != nil {
		t.Fatalf("write the state frame after the reports: %v", err)
	}
	if !testwait.Holds(5*time.Second, 5*time.Millisecond, func() bool {
		state, connected := launchers.state(workerToken, "pod")
		return connected && state.Child != nil && state.Child.Generation == 4
	}) {
		state, connected := launchers.state(workerToken, "pod")
		t.Fatalf("after an earlier launcher's restore reports the launcher is connected=%t state=%+v, want the connection still serving", connected, state)
	}
	const line = "an earlier launcher reported a restore of a released workspace's saved work"
	if said := strings.Count(logs.String(), line); said != 2 {
		t.Errorf("the daemon logged %d lines saying %q, want one for each of the two reports: %s", said, line, logs.String())
	}
	if warned := strings.Count(logs.String(), "level=WARN"); warned != 1 {
		t.Errorf("the daemon logged %d warnings, want one, for the restore that failed: %s", warned, logs.String())
	}
}

// A launcher takes its state snapshot under its lock and writes it after, so a snapshot that names
// generation 7 running can reach the daemon after the frame that reported 7's exit. The exit stands:
// the connected state reads 7 exited with no child, and a close hands the exit on.
func TestAnExitIsKeptPastAnOlderSnapshotThatArrivesAfterIt(t *testing.T) {
	t.Parallel()
	launchers := testLaunchers()
	reports := make(chan struct{}, 4)
	launchers.reported = func(claim.Token) { reports <- struct{}{} }
	lost := make(chan shimwire.LauncherExit, 1)
	launchers.lost = func(_ claim.Token, _ string, exit shimwire.LauncherExit) { lost <- exit }
	session := launchers.accept(workerToken, testTree, shimwire.LauncherHello{PodUID: "pod", LauncherID: "launcher"})
	server, peer := net.Pipe()
	t.Cleanup(func() { _ = server.Close(); _ = peer.Close() })
	go session.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
	writer := shimwire.NewWriter(peer)
	for _, frame := range []shimwire.LauncherState{
		{LastExit: &shimwire.LauncherExit{Generation: 7, Code: 1}},
		{Child: &shimwire.LauncherChild{Generation: 7, PID: 41}},
	} {
		if err := writer.WriteFrame(frame); err != nil {
			t.Fatal(err)
		}
		testwait.Receive(t, "the daemon's reading of the state frame", reports)
	}
	state, connected := launchers.state(workerToken, "pod")
	if !connected || state.Child != nil || state.LastExit == nil || state.LastExit.Generation != 7 {
		t.Fatalf("after generation 7's exit and then an older snapshot of it running, the launcher reads connected=%t state child=%+v exit=%+v, want 7 exited and no child",
			connected, state.Child, state.LastExit)
	}
	_ = peer.Close()
	if exit := testwait.Receive(t, "the exit handed on when the route drops", lost); exit.Generation != 7 || exit.Code != 1 {
		t.Fatalf("the route's close handed on %+v, want generation 7's exit with code 1", exit)
	}
}

// A launcher's snapshot can reach the daemon after frames taken later: it releases its lock between
// taking a snapshot and writing it, and publishes an exit after it lets the next start go. Whatever
// order the frames arrive in, the session keeps the newest exit and the newest child, and a child is
// gone only once an exit of its generation or a later one is known.
func TestALateLauncherSnapshotLeavesTheNewestChildAndExit(t *testing.T) {
	t.Parallel()
	exit := func(generation uint64) *shimwire.LauncherExit {
		return &shimwire.LauncherExit{Generation: generation, Code: 1}
	}
	child := func(generation uint64) *shimwire.LauncherChild {
		return &shimwire.LauncherChild{Generation: generation, PID: 40 + int(generation)}
	}
	for _, tc := range []struct {
		what      string
		frames    []shimwire.LauncherState
		wantChild uint64
		wantExit  uint64
	}{
		{what: "8 runs after 7 exited, then a snapshot of 7's exit with no child",
			frames: []shimwire.LauncherState{{LastExit: exit(7), Child: child(8)}, {LastExit: exit(7)}}, wantChild: 8, wantExit: 7},
		{what: "8 runs after 7 exited, then a snapshot of 7 running after 6 exited",
			frames: []shimwire.LauncherState{{LastExit: exit(7), Child: child(8)}, {LastExit: exit(6), Child: child(7)}}, wantChild: 8, wantExit: 7},
		{what: "7 exited, then a snapshot of 7 running",
			frames: []shimwire.LauncherState{{LastExit: exit(7)}, {Child: child(7)}}, wantExit: 7},
		{what: "8 runs after 7 exited, then 8 exits",
			frames: []shimwire.LauncherState{{LastExit: exit(7), Child: child(8)}, {LastExit: exit(8)}}, wantExit: 8},
		{what: "7 exited and may still run",
			frames: []shimwire.LauncherState{{LastExit: exit(7), Child: child(7)}}, wantChild: 7, wantExit: 7},
		{what: "7 exited and may still run, then a snapshot of 7 running",
			frames: []shimwire.LauncherState{{LastExit: exit(7), Child: child(7)}, {Child: child(7)}}, wantChild: 7, wantExit: 7},
		{what: "7 exited with nothing left, then a snapshot of 7 exited that may still run",
			frames: []shimwire.LauncherState{{LastExit: exit(7)}, {LastExit: exit(7), Child: child(7)}}, wantExit: 7},
	} {
		t.Run(tc.what, func(t *testing.T) {
			t.Parallel()
			launchers := testLaunchers()
			reports := make(chan struct{}, len(tc.frames))
			launchers.reported = func(claim.Token) { reports <- struct{}{} }
			session := launchers.accept(workerToken, testTree, shimwire.LauncherHello{PodUID: "pod", LauncherID: "launcher"})
			server, peer := net.Pipe()
			t.Cleanup(func() { _ = server.Close(); _ = peer.Close() })
			go session.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
			writer := shimwire.NewWriter(peer)
			for _, frame := range tc.frames {
				if err := writer.WriteFrame(frame); err != nil {
					t.Fatal(err)
				}
				testwait.Receive(t, "the daemon's reading of the state frame", reports)
			}
			state, connected := launchers.state(workerToken, "pod")
			var gotChild, gotExit uint64
			if state.Child != nil {
				gotChild = state.Child.Generation
			}
			if state.LastExit != nil {
				gotExit = state.LastExit.Generation
			}
			if !connected || gotChild != tc.wantChild || gotExit != tc.wantExit {
				t.Fatalf("the launcher reads connected=%t, child generation %d, exit generation %d; want child %d (0 for none) and exit %d",
					connected, gotChild, gotExit, tc.wantChild, tc.wantExit)
			}
		})
	}
}

// A frame the old connection had already read can be taken in after a later hello closed that
// session, and after the close handed on what the session held then. An exit it carries is handed
// on all the same.
func TestAnExitReadBeforeAHelloClosedItsSessionIsHandedOn(t *testing.T) {
	t.Parallel()
	launchers := testLaunchers()
	lost := make(chan shimwire.LauncherExit, 2)
	launchers.lost = func(_ claim.Token, _ string, exit shimwire.LauncherExit) { lost <- exit }
	old := launchers.accept(workerToken, testTree, shimwire.LauncherHello{PodUID: "pod", LauncherID: "launcher"})
	launchers.accept(workerToken, testTree, shimwire.LauncherHello{PodUID: "pod", LauncherID: "launcher"})
	old.report(shimwire.LauncherState{LastExit: &shimwire.LauncherExit{Generation: 7, Code: 1}})
	select {
	case exit := <-lost:
		if exit.Generation != 7 || exit.Code != 1 {
			t.Fatalf("the closed session handed on %+v, want generation 7's exit with code 1", exit)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the exit read on a session a later hello closed was not handed on, want generation 7's exit handed on")
	}
}
