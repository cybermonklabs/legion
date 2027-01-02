package launcherconn

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net"
	"os"
	goruntime "runtime"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	workerToken = claim.Token("legion-legion-legion-208-tester")
	testTree    = "LEGION-208"
)

func testLaunchers() *Launchers { return New(nil, nil, slog.New(slog.DiscardHandler)) }

func TestLauncherWithoutInitialStateIsUncertain(t *testing.T) {
	t.Parallel()
	launchers := testLaunchers()
	launchers.Accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "pod", LauncherID: "launcher"})
	if state, connected := launchers.State(workerToken, "pod"); connected {
		t.Fatalf("launcher with no initial state is connected: %+v", state)
	}
}

func TestStopAwaitingStopsALauncherThatToldItsStateWhenTheWaitForItHadEnded(t *testing.T) {
	t.Parallel()
	launchers := testLaunchers()
	session := launchers.Accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "pod", LauncherID: "launcher"})
	stops := answeredStops(t, session)
	testwait.Eventually(t, "the launcher's first state", session.Ready)
	ended, end := context.WithCancel(context.Background())
	end()
	ctx, cancel := context.WithTimeout(context.Background(), testwait.Remaining(t))
	defer cancel()
	for try := range 64 {
		id := "stop-" + strconv.Itoa(try)
		if err := launchers.StopAwaiting(ended, ctx, workerToken, "pod", shimwire.LauncherStop{ID: id, Generation: 7}); err != nil {
			t.Fatalf("try %d: StopAwaiting after its wait for the connected launcher ended = %v, want the stop sent and answered", try, err)
		}
		if got := testwait.Receive(t, "the stop the launcher read", stops); got.ID != id {
			t.Fatalf("try %d: the launcher read the stop %q, want %q", try, got.ID, id)
		}
	}
	err := launchers.StopAwaiting(ended, ctx, workerToken, "another-pod", shimwire.LauncherStop{ID: "stop-other", Generation: 7})
	if err == nil || !strings.Contains(err.Error(), "did not connect") || !errors.Is(err, context.Canceled) {
		t.Fatalf("StopAwaiting for a pod with no launcher after its wait ended = %v, want did not connect: context.Canceled", err)
	}
}

func TestAwaitWithAnEndedContextReturnsNoLauncher(t *testing.T) {
	t.Parallel()
	launchers := testLaunchers()
	session := launchers.Accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "pod", LauncherID: "launcher"})
	answeredStops(t, session)
	testwait.Eventually(t, "the launcher's first state", session.Ready)
	ended, end := context.WithCancel(context.Background())
	end()
	for try := range 64 {
		if got, err := launchers.Await(ended, workerToken, "pod"); got != nil || !errors.Is(err, context.Canceled) {
			t.Fatalf("try %d: Await with an ended context = %p, %v; want no launcher and context.Canceled", try, got, err)
		}
	}
}

func TestAwaitReturnsTheLauncherThatReplacedOneThatNeverToldItsState(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		launchers := testLaunchers()
		silent := launchers.Accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "pod", LauncherID: "silent"})
		silentServer, silentPeer := net.Pipe()
		defer func() { _ = silentServer.Close(); _ = silentPeer.Close() }()
		go silent.ServeLauncher(silentServer, bufio.NewReader(silentServer), shimwire.NewWriter(silentServer))
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		type awaited struct {
			session *Session
			err     error
		}
		result := make(chan awaited, 1)
		go func() {
			session, err := launchers.Await(ctx, workerToken, "pod")
			result <- awaited{session, err}
		}()
		synctest.Wait()
		select {
		case early := <-result:
			t.Fatalf("Await returned %p, %v before any launcher of the pod told its state", early.session, early.err)
		default:
		}

		start := time.Now()
		replacement := launchers.Accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "pod", LauncherID: "replacement"})
		server, peer := net.Pipe()
		defer func() { _ = server.Close(); _ = peer.Close() }()
		go replacement.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
		if err := shimwire.NewWriter(peer).WriteFrame(shimwire.LauncherState{}); err != nil {
			t.Fatal(err)
		}
		got := <-result
		if got.err != nil || got.session != replacement {
			t.Fatalf("Await = %p, %v; want the replacement launcher %p, which told its state", got.session, got.err, replacement)
		}
		if waited := time.Since(start); waited >= time.Second {
			t.Fatalf("Await returned the replacement launcher %v after it told its state, want at once", waited)
		}
	})
}

func TestAwaitReturnsNoLauncherWhenItsContextEndsWhileItReadsTheLauncher(t *testing.T) {
	launchers := testLaunchers()
	session := launchers.Accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "pod", LauncherID: "launcher"})
	server, peer := net.Pipe()
	t.Cleanup(func() { _ = server.Close(); _ = peer.Close() })
	go session.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
	if err := shimwire.NewWriter(peer).WriteFrame(shimwire.LauncherState{}); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the launcher's first state", session.Ready)

	holding, endHold := context.WithCancel(context.Background())
	defer endHold()
	go func() {
		_, _, _ = launchers.RequestSession(holding, session, shimwire.LauncherStop{ID: "held", Generation: 7}, "held")
	}()
	testwait.Eventually(t, "a request that holds the launcher while its peer does not read", func() bool {
		return aGoroutineIn("launcherconn.(*Launchers).writeFrame(", "")
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	type awaited struct {
		session *Session
		err     error
	}
	result := make(chan awaited, 1)
	go func() {
		session, err := launchers.Await(ctx, workerToken, "pod")
		result <- awaited{session, err}
	}()
	testwait.Eventually(t, "Await waiting for the launcher the request holds", func() bool {
		return aGoroutineIn("launcherconn.(*Launchers).Await(", "sync.Mutex.Lock")
	})
	cancel()
	if _, err := shimwire.NewReader(peer).ReadLine(); err != nil {
		t.Fatal(err)
	}
	got := testwait.Receive(t, "the return of Await", result)
	if got.session != nil || !errors.Is(got.err, context.Canceled) {
		t.Fatalf("Await whose context ended while it read the launcher = %p, %v; want no launcher and context.Canceled", got.session, got.err)
	}
}

func TestRequestSessionWithAnEndedContextWritesNothing(t *testing.T) {
	t.Parallel()
	launchers := testLaunchers()
	session := launchers.Accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "pod", LauncherID: "launcher"})
	stops := answeredStops(t, session)
	testwait.Eventually(t, "the launcher's first state", session.Ready)
	ended, end := context.WithCancel(context.Background())
	end()
	for try := range 64 {
		id := "ended-" + strconv.Itoa(try)
		if _, _, err := launchers.RequestSession(ended, session, shimwire.LauncherStop{ID: id, Generation: 7}, id); !errors.Is(err, context.Canceled) {
			t.Fatalf("try %d: RequestSession with an ended context = %v, want context.Canceled", try, err)
		}
	}
	if _, _, err := launchers.RequestSession(t.Context(), session, shimwire.LauncherStop{ID: "live", Generation: 7}, "live"); err != nil {
		t.Fatalf("RequestSession with a live context = %v", err)
	}
	if got := testwait.Receive(t, "the first stop the launcher read", stops); got.ID != "live" {
		t.Fatalf("the launcher read the stop %q, which was sent with an ended context; want only the stop %q", got.ID, "live")
	}
}

func aGoroutineIn(frame, state string) bool {
	buffer := make([]byte, 16<<20)
	stacks := string(buffer[:goruntime.Stack(buffer, true)])
	for stack := range strings.SplitSeq(stacks, "\n\n") {
		head, _, _ := strings.Cut(stack, "\n")
		if strings.Contains(stack, frame) && strings.Contains(head, state) {
			return true
		}
	}
	return false
}

func answeredStops(t *testing.T, session *Session) <-chan shimwire.LauncherStop {
	t.Helper()
	server, peer := net.Pipe()
	t.Cleanup(func() { _ = server.Close(); _ = peer.Close() })
	go session.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
	reader, writer := shimwire.NewReader(peer), shimwire.NewWriter(peer)
	stops := make(chan shimwire.LauncherStop, 1)
	go func() {
		for {
			line, err := reader.ReadLine()
			if err != nil {
				return
			}
			frame, err := shimwire.Decode(line)
			stop, ok := frame.(shimwire.LauncherStop)
			if err != nil || !ok {
				continue
			}
			select {
			case stops <- stop:
			case <-t.Context().Done():
				return
			}
			if writer.WriteFrame(shimwire.LauncherStopResult{ID: stop.ID, OK: true}) != nil {
				return
			}
		}
	}()
	if err := writer.WriteFrame(shimwire.LauncherState{}); err != nil {
		t.Fatal(err)
	}
	return stops
}

func TestLauncherExitBeforeStartResultStaysExited(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	launchers := testLaunchers()
	session := launchers.Accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "pod", LauncherID: "launcher"})
	server, peer := net.Pipe()
	t.Cleanup(func() { _ = server.Close(); _ = peer.Close() })
	go session.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
	writer := shimwire.NewWriter(peer)
	if err := writer.WriteFrame(shimwire.LauncherState{}); err != nil {
		t.Fatal(err)
	}
	started := make(chan error, 1)
	go func() {
		started <- launchers.Start(ctx, workerToken, session, shimwire.LauncherStart{ID: "start-7", Generation: 7, Argv: []string{"true"}})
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
	state, connected := launchers.State(workerToken, "pod")
	if !connected || state.Child != nil || state.LastExit == nil || state.LastExit.Generation != 7 {
		t.Fatalf("start acknowledgement resurrected exited generation: connected=%t, state=%+v", connected, state)
	}
}

func TestStartPreparedForAReplacedLauncherSessionRefuses(t *testing.T) {
	t.Parallel()
	launchers := testLaunchers()
	old := launchers.Accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "pod", LauncherID: "old"})
	replacement := launchers.Accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "pod", LauncherID: "replacement"})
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
	if err := launchers.Start(ctx, workerToken, old,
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
	session := launchers.Accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "pod", LauncherID: "launcher"})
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
	old := launchers.Accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "old-pod", LauncherID: "old-launcher"})
	old.state.Child = &shimwire.LauncherChild{Generation: 7}
	close(old.ready)
	if state, connected := launchers.State(workerToken, "new-pod"); connected {
		t.Fatalf("replacement pod inherited old launcher state: %+v", state)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if got, err := launchers.Await(ctx, workerToken, "new-pod"); err == nil || got != nil {
		t.Fatalf("replacement launch was routed to the old pod: session=%p, err=%v", got, err)
	}
	current := launchers.Accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "new-pod", LauncherID: "new-launcher"})
	close(current.ready)
	if got, err := launchers.Await(context.Background(), workerToken, "new-pod"); err != nil || got != current {
		t.Fatalf("replacement launcher not selected: session=%p, err=%v", got, err)
	}
}

func TestLauncherCommandWriteHonorsItsDeadline(t *testing.T) {
	t.Parallel()
	launchers := testLaunchers()
	session := launchers.Accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "pod", LauncherID: "launcher"})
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
		done <- launchers.Start(ctx, workerToken, session, shimwire.LauncherStart{ID: "start-1", Generation: 1, Argv: []string{"true"}})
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

func TestALauncherStartRefusalCarriesItsSessionVerdict(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		result shimwire.LauncherStartResult
		want   error
		other  error
	}{
		"a session the table does not hold": {
			result: shimwire.LauncherStartResult{Error: "resume session /s.jsonl: the session table holds no such session", Session: shimwire.SessionGone},
			want:   runtime.ErrSessionFileMissing,
			other:  runtime.ErrSessionStore,
		},
		"a store that could not be asked": {
			result: shimwire.LauncherStartResult{Error: "resume session /s.jsonl: the session store could not be asked: connection refused", Session: shimwire.SessionStoreUnreachable},
			want:   runtime.ErrSessionStore,
			other:  runtime.ErrSessionFileMissing,
		},
		"a report of the run before": {
			result: shimwire.LauncherStartResult{Error: "generation 4 waits: the report r1", WaitsFor: "the report r1"},
			want:   runtime.ErrReportsWait,
			other:  runtime.ErrSessionFileMissing,
		},
		"any other refusal": {
			result: shimwire.LauncherStartResult{Error: "generation 3 is still running"},
			other:  runtime.ErrSessionFileMissing,
		},
	} {
		t.Run(name, func(t *testing.T) {
			refused := StartRefusal{token: claim.Token("legion-legion-209-tester"), generation: 4, reason: tc.result.Error,
				session: tc.result.Session, waitsFor: tc.result.WaitsFor}

			if tc.want != nil && !errors.Is(refused, tc.want) {
				t.Errorf("the refusal %v is not %v, so the supervisor cannot act on it", refused, tc.want)
			}
			if errors.Is(refused, tc.other) {
				t.Errorf("the refusal %v reads as %v, which is the other verdict", refused, tc.other)
			}
			if tc.want == nil && (errors.Is(refused, runtime.ErrSessionStore) || errors.Is(refused, runtime.ErrReportsWait)) {
				t.Errorf("the refusal %v reads as a session fault or a wait, want a plain refusal", refused)
			}
			if got := refused.Error(); !strings.Contains(got, tc.result.Error) {
				t.Errorf("the refusal reads %q, want it to carry the launcher's own sentence %q", got, tc.result.Error)
			}
		})
	}
}

func TestARequestCancelledWhileItsFrameIsUntakenEndsWithTheCancel(t *testing.T) {
	t.Parallel()
	launchers := testLaunchers()
	session := launchers.Accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "pod", LauncherID: "launcher"})
	server, peer := net.Pipe()
	t.Cleanup(func() { _ = server.Close(); _ = peer.Close() })
	go session.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
	if err := shimwire.NewWriter(peer).WriteFrame(shimwire.LauncherState{}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	time.AfterFunc(50*time.Millisecond, cancel)
	began := time.Now()
	_, _, err := launchers.RequestSession(ctx, session, shimwire.LauncherStart{ID: "start-1", Generation: 1}, "start-1")
	took := time.Since(began)
	if !errors.Is(err, context.Canceled) || !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("the request cancelled while the launcher took none of its frame = %v, want the cancel and the cut write's timeout", err)
	}
	if bound := writeBound / 3; took >= bound {
		t.Fatalf("the request cancelled after 50ms ended after %s, want it cut at the cancel, well before %s (writeBound is %s)", took, bound, writeBound)
	}
}

// A start on a launcher session that closed before its frame went out is marked not sent
// (ErrNotSent), so the owner records no restart of it. The control is a start that the launcher read
// and refused, which went out and is not marked.
func TestAStartThatNeverWentOutIsMarkedNotSent(t *testing.T) {
	t.Parallel()
	launchers := testLaunchers()
	session := launchers.Accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "pod", LauncherID: "launcher"})
	server, peer := net.Pipe()
	t.Cleanup(func() { _ = server.Close(); _ = peer.Close() })
	go session.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
	writer := shimwire.NewWriter(peer)
	if err := writer.WriteFrame(shimwire.LauncherState{}); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the launcher's first state", session.Ready)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	refused := make(chan error, 1)
	go func() {
		refused <- launchers.Start(ctx, workerToken, session, shimwire.LauncherStart{ID: "start-1", Generation: 1, Argv: []string{"true"}})
	}()
	if _, err := shimwire.NewReader(peer).ReadLine(); err != nil {
		t.Fatal(err)
	}
	if err := writer.WriteFrame(shimwire.LauncherStartResult{ID: "start-1", Error: "the agent program did not start"}); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the refused start", refused); err == nil || errors.Is(err, ErrNotSent) {
		t.Fatalf("control: a start the launcher read and refused = %v, want an error not marked ErrNotSent", err)
	}
	session.Close()
	if err := launchers.Start(ctx, workerToken, session, shimwire.LauncherStart{ID: "start-2", Generation: 2, Argv: []string{"true"}}); !errors.Is(err, ErrNotSent) {
		t.Fatalf("a start on a closed session = %v, want ErrNotSent", err)
	}
}
