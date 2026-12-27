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
	"testing/synctest"
	"time"

	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestLauncherWithoutInitialStateIsUncertain(t *testing.T) {
	t.Parallel()
	launchers := testLaunchers()
	launchers.accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "pod", LauncherID: "launcher"})
	if state, connected := launchers.state(workerToken, "pod"); connected {
		t.Fatalf("launcher with no initial state is connected: %+v", state)
	}
}

func TestLauncherExitBeforeStartResultStaysExited(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	launchers := testLaunchers()
	session := launchers.accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "pod", LauncherID: "launcher"})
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

func TestPreparedRefusalRequiresEvidence(t *testing.T) {
	t.Parallel()
	recovery := shimwire.LauncherHarnessRecovery{ID: "executable", StoppedGeneration: 1,
		Harness: shimwire.HarnessIdentity{Tool: "omp", Version: "1.2.3", SHA256: strings.Repeat("a", 64)}}
	for _, tc := range []struct {
		name    string
		running uint64
		result  shimwire.LauncherStartResult
		want    string
	}{
		{"stop signal failed with live prior", 1, shimwire.LauncherStartResult{Error: "signal failed"}, "unknown"},
		{"missing session without a stop receipt", 0, shimwire.LauncherStartResult{Session: shimwire.SessionGone, Error: "missing"}, "unknown"},
		{"absent preserved client", 0, shimwire.LauncherStartResult{PreservedGeneration: 1, Error: "refused"}, "unknown"},
		{"wrong prior", 3, shimwire.LauncherStartResult{PreservedGeneration: 1, Error: "refused"}, "unknown"},
		{"recovery contradicts a live client", 1, shimwire.LauncherStartResult{Recovery: &recovery, Error: "refused"}, "unknown"},
		{"two owners", 1, shimwire.LauncherStartResult{Recovery: &recovery, PreservedGeneration: 1, Error: "refused"}, "unknown"},
		{"running and failed", 0, shimwire.LauncherStartResult{Recovery: &recovery, RunningGeneration: 2, Error: "refused"}, "unknown"},
		{"unmatched stopped generation", 0, shimwire.LauncherStartResult{StoppedGeneration: 3, Recovery: &recovery, Error: "refused"}, "unknown"},
		{"confirmed prior", 1, shimwire.LauncherStartResult{PreservedGeneration: 1, Error: "refused"}, "preserved"},
		{"confirmed retirement", 0, shimwire.LauncherStartResult{Recovery: &recovery, Error: "refused"}, "recovery"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := testLaunchers()
			s := d.accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "pod", LauncherID: "owner", PreparesHarnesses: true})
			server, peer := net.Pipe()
			t.Cleanup(func() { server.Close(); peer.Close() })
			go s.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
			w := shimwire.NewWriter(peer)
			if err := w.WriteFrame(launcherFirstState(1)); err != nil {
				t.Fatal(err)
			}
			testwait.Receive(t, "first state", s.ready)
			c := shimwire.LauncherStart{ID: "attempt", Generation: 2, PreparedHarness: "candidate", Argv: []string{"agent"}, Replace: &shimwire.LauncherStop{ID: "stop", Generation: 1}}
			published := false
			ctx := runtime.WithHarnessCredential(t.Context(), func(context.Context) error { published = true; return nil })
			done := make(chan error, 1)
			go func() { done <- d.start(ctx, workerToken, s, c) }()
			if _, err := shimwire.NewReader(peer).ReadLine(); err != nil {
				t.Fatal(err)
			}
			if err := w.WriteFrame(launcherFirstState(tc.running)); err != nil {
				t.Fatal(err)
			}
			answer := tc.result
			answer.ID = c.ID
			if err := w.WriteFrame(answer); err != nil {
				t.Fatal(err)
			}
			err := testwait.Receive(t, "delivered refusal", done)
			if published || (tc.want == "preserved") != errors.As(err, new(*runtime.HarnessStartPreserved)) ||
				(tc.want == "recovery") != errors.As(err, new(*runtime.HarnessStartRecovery)) ||
				(tc.want == "unknown") != errors.Is(err, runtime.ErrHarnessUnconfirmed) {
				t.Fatalf("wanted %s without publication, got %v (published=%t)", tc.want, err, published)
			}
		})
	}
}

func TestNoReconnectCannotConfirmAPreparedStart(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		d := testLaunchers()
		session := d.accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "pod", LauncherID: "owner", PreparesHarnesses: true})
		server, peer := net.Pipe()
		defer peer.Close()
		go session.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
		if err := shimwire.NewWriter(peer).WriteFrame(launcherFirstState(1)); err != nil {
			t.Fatal(err)
		}
		<-session.ready
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() {
			done <- d.start(ctx, workerToken, session, shimwire.LauncherStart{ID: "candidate", Generation: 2, Argv: []string{"agent"}, PreparedHarness: "verified", Replace: &shimwire.LauncherStop{ID: "old", Generation: 1}})
		}()
		if _, err := shimwire.NewReader(peer).ReadLine(); err != nil {
			t.Fatal(err)
		}
		cancel()
		if err := <-done; !errors.Is(err, runtime.ErrHarnessUnconfirmed) || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("without a reconnect neither client can be presumed alive: %v", err)
		}
	})
}

func TestPreparedOutcomeAfterRequestDeadlineUsesOnlyTheSameLauncher(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		kind  string
		child uint64
	}{
		{"old writer still running", "preserved", 1},
		{"stopped writer held", "recovery", 0},
		{"successful replacement", "started", 2},
		{"different launcher", "unknown", 1},
		{"stale receipt", "unknown", 0},
		{"no active child or receipt", "unknown", 0},
		{"contradictory stop receipt", "unknown", 1},
		{"contradictory success", "unknown", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := testLaunchers()
			connect := func(id string, state shimwire.LauncherState) (*launcherSession, net.Conn) {
				s := d.accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "pod", LauncherID: id, PreparesHarnesses: true})
				server, peer := net.Pipe()
				t.Cleanup(func() { _ = server.Close(); _ = peer.Close() })
				go s.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
				if err := shimwire.NewWriter(peer).WriteFrame(state); err != nil {
					t.Fatal(err)
				}
				testwait.Receive(t, "launcher state", s.ready)
				return s, peer
			}
			s, peer := connect("owner", launcherFirstState(1))
			command := shimwire.LauncherStart{ID: "replacement", Generation: 2, Argv: []string{"agent"}, PreparedHarness: "held",
				Replace: &shimwire.LauncherStop{ID: "stop", Generation: 1}}
			ctx, cancel := context.WithCancelCause(t.Context())
			done := make(chan error, 1)
			go func() { done <- d.start(ctx, workerToken, s, command) }()
			if _, err := shimwire.NewReader(peer).ReadLine(); err != nil {
				t.Fatal(err)
			}
			cancel(context.DeadlineExceeded)
			if _, err := shimwire.NewReader(peer).ReadLine(); err == nil {
				t.Fatal("the old transport sent another command")
			}
			id := "owner"
			if tc.name == "different launcher" {
				id = "other"
			}
			state := launcherFirstState(tc.child)
			if tc.kind == "recovery" || tc.name == "stale receipt" {
				state.LastStart = &shimwire.LauncherStartResult{ID: command.ID, Error: "startup failed", Recovery: &shimwire.LauncherHarnessRecovery{
					ID: "held-old", StoppedGeneration: 1, Harness: shimwire.HarnessIdentity{Tool: "omp", Version: "1.2.3", SHA256: strings.Repeat("a", 64)}}}
				if tc.name == "stale receipt" {
					state.LastStart.ID = "unrelated"
				}
			}
			if tc.kind == "started" {
				state.LastStart = &shimwire.LauncherStartResult{ID: command.ID, OK: true, RunningGeneration: 2}
			}
			if tc.name == "contradictory stop receipt" {
				state.LastStart = &shimwire.LauncherStartResult{ID: command.ID, Recovery: &shimwire.LauncherHarnessRecovery{ID: "held", StoppedGeneration: 1}}
			}
			if tc.name == "contradictory success" {
				state.LastStart = &shimwire.LauncherStartResult{ID: command.ID, OK: true, RunningGeneration: 2, PreservedGeneration: 1}
			}
			connect(id, state)
			err := testwait.Receive(t, "reconcile old generation", done)
			var old *runtime.HarnessStartPreserved
			var recover *runtime.HarnessStartRecovery
			if (tc.kind == "preserved") != errors.As(err, &old) || (tc.kind == "recovery") != errors.As(err, &recover) ||
				(tc.kind == "started") != (err == nil) || (tc.kind == "unknown") != errors.Is(err, runtime.ErrHarnessUnconfirmed) {
				t.Fatalf("expected %s, got %v", tc.kind, err)
			}
		})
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
	old := launchers.accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "pod", LauncherID: "old"})
	replacement := launchers.accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "pod", LauncherID: "replacement"})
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
	session := launchers.accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "pod", LauncherID: "launcher"})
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
	old := launchers.accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "old-pod", LauncherID: "old-launcher"})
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
	current := launchers.accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "new-pod", LauncherID: "new-launcher"})
	close(current.ready)
	if got, err := launchers.await(context.Background(), workerToken, "new-pod"); err != nil || got != current {
		t.Fatalf("replacement launcher not selected: session=%p, err=%v", got, err)
	}
}

func TestLauncherCommandWriteHonorsItsDeadline(t *testing.T) {
	t.Parallel()
	launchers := testLaunchers()
	session := launchers.accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "pod", LauncherID: "launcher"})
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
	launchers := newLaunchers(testLeakCheck, nil, nil, nil, nil, nil, slog.New(slog.NewTextHandler(logs, nil)))
	session := launchers.accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "pod", LauncherID: "launcher"})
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
