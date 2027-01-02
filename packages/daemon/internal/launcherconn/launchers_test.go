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

// Hold the first write before any bytes reach the peer. The replacement must
// interrupt it without changing membership underneath it or stalling another claim.
type errorAfterLine struct{ net.Conn }

func (c errorAfterLine) Write(line []byte) (int, error) {
	n, err := c.Conn.Write(line)
	if n == len(line) && err == nil {
		return n, net.ErrClosed
	}
	return n, err
}

func deliveredHeldLease(t *testing.T) (*Launchers, *Session, shimwire.LauncherHello, net.Conn, runtime.HarnessBoot, <-chan error) {
	t.Helper()
	d := testLaunchers()
	hello := shimwire.LauncherHello{PodUID: "pod", LauncherID: "launcher", Token: t.Name(), PreparesHarnesses: true}
	s := d.Accept(workerToken, testTree, time.Time{}, hello)
	server, peer := net.Pipe()
	t.Cleanup(func() { _ = peer.Close() })
	wire := errorAfterLine{server}
	go s.ServeLauncher(wire, bufio.NewReader(wire), shimwire.NewWriter(wire))
	receipt := shimwire.LauncherHarnessRecovery{ID: "held", StoppedGeneration: 1}
	prior := &shimwire.LauncherStartResult{ID: "failed", RetiredGeneration: 1, Error: "refused", Recovery: &receipt}
	if err := shimwire.NewWriter(peer).WriteFrame(shimwire.LauncherState{LastStart: prior, LastExit: &shimwire.LauncherExit{Generation: 1}}); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "first stopped report", s.FirstState())
	ctx := runtime.WithHarnessRecovery(t.Context(), &runtime.HarnessStartRecovery{Claim: workerToken,
		LauncherID: hello.LauncherID, PodUID: hello.PodUID, Credential: s.credential, FailedGeneration: 2,
		Receipt: receipt, PriorCommand: prior.ID, PriorPreparation: "old"})
	leases := make(chan runtime.HarnessBoot, 1)
	ctx = runtime.WithHarnessBoot(ctx, func(boot runtime.HarnessBoot) func() {
		leases <- boot
		return func() {}
	})
	cmd := shimwire.LauncherStart{ID: "retry", Generation: 3, PreparedHarness: receipt.ID, Argv: []string{"client"}}
	done := make(chan error, 1)
	go func() {
		_, _, err := d.requestSessionAnswer(ctx, s, cmd, cmd.ID, 0, cmd.Generation, nil)
		done <- err
	}()
	boot := testwait.Receive(t, "preinstalled boot callback", leases)
	if _, err := shimwire.NewReader(peer).ReadLine(); err != nil {
		t.Fatal(err)
	}
	return d, s, hello, peer, boot, done
}

func TestCompleteHeldWriteKeepsOnlyProvisionalLease(t *testing.T) {
	_, _, _, peer, boot, done := deliveredHeldLease(t)
	ctx := t.Context()
	if !boot.Valid(ctx) || !boot.Admit(func() bool { return true }) || boot.Promoted() {
		t.Fatal("complete delivery with an error lost or promoted the provisional lease")
	}
	_ = peer.Close()
	if err := testwait.Receive(t, "reply was lost", done); err == nil || errors.Is(err, ErrLauncherUnsent) || boot.Valid(ctx) || boot.Promoted() {
		t.Fatal("a lost reply cannot imply non-delivery, success or retained authority")
	}
}

type beforeFirstByte struct {
	net.Conn
	entered chan struct{}
	cut     chan struct{}
	resume  chan struct{}
}

func (c *beforeFirstByte) WriteContext(ctx context.Context, line []byte) (int, error) {
	close(c.entered)
	<-ctx.Done()
	close(c.cut)
	<-c.resume
	return 0, ctx.Err()
}

func TestAuthenticatedRotationAtFirstByte(t *testing.T) {
	for _, discard := range []bool{false, true} {
		t.Run(map[bool]string{false: "held", true: "discard"}[discard], func(t *testing.T) {
			d := testLaunchers()
			hello := shimwire.LauncherHello{PodUID: "pod", LauncherID: "launcher", Token: t.Name(), PreparesHarnesses: true}
			old := d.Accept(workerToken, testTree, time.Time{}, hello)
			server, peer := net.Pipe()
			defer peer.Close()
			wall := &beforeFirstByte{server, make(chan struct{}), make(chan struct{}), make(chan struct{})}
			defer func() {
				select {
				case <-wall.resume:
				default:
					close(wall.resume)
				}
			}()
			go old.ServeLauncher(wall, bufio.NewReader(wall), shimwire.NewWriter(wall))
			receipt := shimwire.LauncherHarnessRecovery{ID: "held", StoppedGeneration: 1}
			prior := &shimwire.LauncherStartResult{ID: "refused", RetiredGeneration: 1, Error: "refused", Recovery: &receipt}
			if err := shimwire.NewWriter(peer).WriteFrame(shimwire.LauncherState{LastStart: prior, LastExit: &shimwire.LauncherExit{Generation: 1}}); err != nil {
				t.Fatal(err)
			}
			<-old.FirstState()
			ctx := runtime.WithHarnessRecovery(t.Context(), &runtime.HarnessStartRecovery{Claim: workerToken,
				LauncherID: hello.LauncherID, PodUID: hello.PodUID, Credential: old.credential, FailedGeneration: 2,
				Receipt: receipt, PriorCommand: prior.ID, PriorPreparation: "candidate"})
			returned := make(chan error, 1)
			go func() {
				if discard {
					d.DiscardHarness(ctx, old, 3, receipt.ID)
					returned <- nil
					return
				}
				cmd := shimwire.LauncherStart{ID: "retry", Generation: 3, PreparedHarness: receipt.ID, Argv: []string{"program"}}
				_, _, err := d.RequestSession(ctx, old, cmd, cmd.ID)
				returned <- err
			}()
			testwait.Receive(t, "write entered", wall.entered)
			rotated := hello
			rotated.Token += "-replacement"
			next := make(chan *Session, 1)
			go func() { next <- d.Accept(workerToken, testTree, time.Time{}, rotated) }()
			testwait.Receive(t, "write interrupted", wall.cut)
			other := make(chan *Session, 1)
			go func() { other <- d.Accept(claim.Token("other"), testTree, time.Time{}, rotated) }()
			testwait.Receive(t, "independent claim", other).Close()
			if old.ownership.Err() != nil || old.draining.Err() == nil || d.SessionFor(workerToken) != old {
				t.Fatal("membership changed during the old write")
			}
			latest := rotated
			latest.Token += "-newer"
			winner := make(chan *Session, 1)
			go func() { winner <- d.Accept(workerToken, testTree, time.Time{}, latest) }()
			testwait.Eventually(t, "latest authentication is waiting for this writer", func() bool {
				d.mu.Lock()
				defer d.mu.Unlock()
				candidate := d.accepting[workerToken]
				return candidate != nil && candidate.sequence == old.sequence+3
			})
			close(wall.resume)
			current := testwait.Receive(t, "credential installed", winner)
			if superseded := testwait.Receive(t, "superseded authentication", next); d.Current(superseded) || superseded.ownership.Err() == nil {
				t.Fatal("an overtaken rotation acquired authority")
			}
			defer current.Close()
			if err := testwait.Receive(t, "old write returned", returned); !discard && !errors.Is(err, ErrLauncherUnsent) {
				t.Fatal("interrupted attempt was not classified as unsent")
			}
			if d.SessionFor(workerToken) != current || current.MatchesCredential(old.credential) {
				t.Fatal("wrong owner installed")
			}
			if n, err := peer.Read(make([]byte, 1)); err == nil || n != 0 {
				t.Fatal("a stale byte crossed the credential change")
			}
		})
	}
}

// Hold an ordinary net.Conn before its underlying write. Let the pipe become
// writable while the deadline callback is scheduled but has not run yet.
type writableBeforeDeadline struct {
	net.Conn
	entered, allow, deadline, resume chan struct{}
}

func (w *writableBeforeDeadline) Write(b []byte) (int, error) {
	close(w.entered)
	<-w.allow
	return w.Conn.Write(b)
}

func (w *writableBeforeDeadline) SetWriteDeadline(d time.Time) error {
	if !d.IsZero() && !d.After(time.Now()) {
		close(w.deadline)
		<-w.resume
	}
	return w.Conn.SetWriteDeadline(d)
}

func TestRotationWaitsForWritableSocket(t *testing.T) {
	for _, discard := range []bool{false, true} {
		t.Run(map[bool]string{false: "held", true: "discard"}[discard], func(t *testing.T) {
			d := testLaunchers()
			hello := shimwire.LauncherHello{PodUID: "pod", LauncherID: "launcher", Token: t.Name(), PreparesHarnesses: true}
			old := d.Accept(workerToken, testTree, time.Time{}, hello)
			server, peer := net.Pipe()
			defer peer.Close()
			wall := &writableBeforeDeadline{server, make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})}
			defer func() {
				for _, ch := range []chan struct{}{wall.allow, wall.resume} {
					select {
					case <-ch:
					default:
						close(ch)
					}
				}
			}()
			go old.ServeLauncher(wall, bufio.NewReader(wall), shimwire.NewWriter(wall))
			receipt := shimwire.LauncherHarnessRecovery{ID: "held", StoppedGeneration: 1}
			prior := &shimwire.LauncherStartResult{ID: "refused", RetiredGeneration: 1, Error: "refused", Recovery: &receipt}
			if err := shimwire.NewWriter(peer).WriteFrame(shimwire.LauncherState{LastStart: prior, LastExit: &shimwire.LauncherExit{Generation: 1}}); err != nil {
				t.Fatal(err)
			}
			<-old.FirstState()
			ctx := runtime.WithHarnessRecovery(t.Context(), &runtime.HarnessStartRecovery{Claim: workerToken,
				LauncherID: hello.LauncherID, PodUID: hello.PodUID, Credential: old.credential, FailedGeneration: 2,
				Receipt: receipt, PriorCommand: prior.ID, PriorPreparation: "candidate"})
			returned := make(chan error, 1)
			go func() {
				if discard {
					d.DiscardHarness(ctx, old, 3, receipt.ID)
					returned <- nil
					return
				}
				cmd := shimwire.LauncherStart{ID: "retry", Generation: 3, PreparedHarness: receipt.ID, Argv: []string{"program"}}
				_, _, err := d.RequestSession(ctx, old, cmd, cmd.ID)
				returned <- err
			}()
			testwait.Receive(t, "write entered", wall.entered)
			rotated := hello
			rotated.Token += "-replacement"
			next := make(chan *Session, 1)
			go func() { next <- d.Accept(workerToken, testTree, time.Time{}, rotated) }()
			testwait.Receive(t, "deadline request pending", wall.deadline)
			close(wall.allow)
			if err := peer.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
				t.Fatal(err)
			}
			line, err := shimwire.NewReader(peer).ReadLine()
			if err != nil {
				t.Fatal(err)
			}
			frame, err := shimwire.Decode(line)
			_, start := frame.(shimwire.LauncherStart)
			_, drop := frame.(shimwire.LauncherDiscardHarness)
			if err != nil || start == discard || drop != discard || old.ownership.Err() != nil || d.SessionFor(workerToken) != old {
				t.Fatal("delivery must finish under the original authority")
			}
			close(wall.resume)
			winner := testwait.Receive(t, "rotation after complete write", next)
			defer winner.Close()
			if d.SessionFor(workerToken) != winner || old.ownership.Err() == nil {
				t.Fatal("old owner survived completed rotation")
			}
			if err := testwait.Receive(t, "reply loss after complete write", returned); !discard && (err == nil || errors.Is(err, ErrLauncherUnsent)) {
				t.Fatal("a completed start was misclassified")
			}
		})
	}
}

func TestRotationCannotSplitAdmission(t *testing.T) {
	d, old, hello, peer, proof, done := deliveredHeldLease(t)
	defer peer.Close()
	entered, release := make(chan struct{}), make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	finished := make(chan bool, 1)
	go func() {
		finished <- proof.Admit(func() bool {
			close(entered)
			<-release
			return proof.Revoked.Err() == nil && d.SessionFor(workerToken) == old
		})
	}()
	testwait.Receive(t, "entered admission", entered)
	next := make(chan *Session, 1)
	hello.Token += "-new"
	go func() { next <- d.Accept(workerToken, testTree, time.Time{}, hello) }()
	testwait.Receive(t, "writer interruption", old.draining.Done())
	other := make(chan *Session, 1)
	go func() { other <- d.Accept(claim.Token("unrelated"), testTree, time.Time{}, hello) }()
	testwait.Receive(t, "other claim progressed during admission", other).Close()
	close(release)
	if !testwait.Receive(t, "completed admission", finished) {
		t.Fatal("authority revoked between admission and callback")
	}
	winner := testwait.Receive(t, "rotation", next)
	defer winner.Close()
	if err := testwait.Receive(t, "lost reply after admission", done); err == nil {
		t.Fatal("lost result became success")
	}
	if proof.Revoked.Err() == nil || proof.Admit(func() bool { return true }) {
		t.Fatal("late callback admitted under displaced authority")
	}
}

func TestLauncherWithoutInitialStateIsUncertain(t *testing.T) {
	t.Parallel()
	launchers := testLaunchers()
	launchers.Accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "pod", LauncherID: "launcher"})
	if state, connected := launchers.State(workerToken, "pod"); connected {
		t.Fatalf("launcher with no initial state is connected: %+v", state)
	}
}

func TestPreparedStartReadsTheExactLaunchersLaterConnection(t *testing.T) {
	t.Parallel()
	const generation = 3
	for _, tc := range []struct {
		name      string
		connect   string
		state     *shimwire.LauncherState
		wantFound bool
		wantMiss  bool
	}{
		{name: "same connection", state: &shimwire.LauncherState{}},
		{name: "reconnected without state", connect: "original"},
		{name: "empty on reconnect", connect: "original", state: &shimwire.LauncherState{}, wantMiss: true},
		{name: "previous exit", connect: "original", state: &shimwire.LauncherState{LastExit: &shimwire.LauncherExit{Generation: generation - 1}}, wantMiss: true},
		{name: "its child", connect: "original", state: &shimwire.LauncherState{Child: &shimwire.LauncherChild{Generation: generation, PID: 42}}, wantFound: true},
		{name: "its exit", connect: "original", state: &shimwire.LauncherState{LastExit: &shimwire.LauncherExit{Generation: generation}}, wantFound: true},
		{name: "newer exit", connect: "original", state: &shimwire.LauncherState{LastExit: &shimwire.LauncherExit{Generation: generation + 1}}},
		{name: "newer child", connect: "original", state: &shimwire.LauncherState{Child: &shimwire.LauncherChild{Generation: generation + 1, PID: 42}}},
		{name: "different launcher", connect: "replacement", state: &shimwire.LauncherState{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			launchers := testLaunchers()
			hello := shimwire.LauncherHello{PodUID: "pod", LauncherID: "original"}
			session := launchers.Accept(workerToken, testTree, time.Time{}, hello)
			preparedOn := session.ConnectionIdentity()
			if tc.connect != "" {
				hello.LauncherID = tc.connect
				session = launchers.Accept(workerToken, testTree, time.Time{}, hello)
			}
			if tc.state != nil {
				server, peer := net.Pipe()
				t.Cleanup(func() { _ = server.Close(); _ = peer.Close() })
				go session.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
				if err := shimwire.NewWriter(peer).WriteFrame(*tc.state); err != nil {
					t.Fatal(err)
				}
				testwait.Eventually(t, "the launcher state to arrive", session.Ready)
			}
			if running, exited, empty := launchers.PreparedTaskStart(workerToken, "pod", generation, &preparedOn); (running || exited) != tc.wantFound || (empty != nil) != tc.wantMiss {
				t.Fatalf("prepared generation %d: running %t, exited %t, empty connection %t, want found %t and empty %t",
					generation, running, exited, empty != nil, tc.wantFound, tc.wantMiss)
			}
		})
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

func TestLauncherRefusalSnapshotsStartedGenerationBeforeAnotherReply(t *testing.T) {
	t.Parallel()
	for _, previous := range []uint64{0, 7, 9} {
		d := testLaunchers()
		s := d.Accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "pod", LauncherID: "launcher"})
		cmd := shimwire.LauncherStart{ID: "start", Generation: 7}
		replies := make(chan launcherReply, 1)
		s.waiters[cmd.ID] = launcherWaiter{request: cmd, answer: replies}
		if previous != 0 {
			s.deliver("earlier", shimwire.LauncherStartResult{ID: "earlier", OK: true, RunningGeneration: previous})
		}
		s.deliver(cmd.ID, shimwire.LauncherStartResult{ID: cmd.ID, Disposition: shimwire.StartNotStarted, Error: "refused"})
		s.deliver("later", shimwire.LauncherStartResult{ID: "later", OK: true, RunningGeneration: 10})
		reply := testwait.Receive(t, "refusal", replies)
		if reply.startedGeneration != previous || s.startedGeneration != 10 || s.state.Child != nil {
			t.Fatal("lost ordered process evidence or synthesized an unconfirmed child")
		}
		if _, ok := <-replies; ok {
			t.Fatal("more than one answer")
		}
	}
}

func TestStartRefusalsUseTheAnsweringSessionsOrderedProcessEvidence(t *testing.T) {
	t.Parallel()
	const generation = 7
	const oldRefusal = `{"type":"launcher_start_result","id":"start-7","ok":false,"error":"could not write launch files"}`
	empty := shimwire.LauncherState{}
	child := shimwire.LauncherState{Child: &shimwire.LauncherChild{Generation: generation, PID: 42}}
	exit := shimwire.LauncherState{LastExit: &shimwire.LauncherExit{Generation: generation, Code: 1}}
	olderExit := shimwire.LauncherState{LastExit: &shimwire.LauncherExit{Generation: generation - 1, Code: 1}}
	for _, tc := range []struct {
		name   string
		states []shimwire.LauncherState
		reply  string
		absent bool
	}{
		{name: "typed refusal", reply: `{"type":"launcher_start_result","id":"start-7","ok":false,"error":"could not write launch files","disposition":"not-started"}`, absent: true},
		{name: "typed uncertain refusal", states: []shimwire.LauncherState{empty}, reply: `{"type":"launcher_start_result","id":"start-7","ok":false,"error":"could not end setup","disposition":"may-have-run"}`},
		{name: "a wait for a report", reply: `{"type":"launcher_start_result","id":"start-7","ok":false,"error":"generation 7 waits: the report r1","waitsFor":"the report r1","disposition":"not-started"}`, absent: true},
		{name: "legacy refusal with no reported state", reply: oldRefusal},
		{name: "legacy refusal after the initial state", states: []shimwire.LauncherState{empty}, reply: oldRefusal},
		{name: "legacy refusal after an earlier exit", states: []shimwire.LauncherState{olderExit}, reply: oldRefusal},
		{name: "legacy refusal after its child", states: []shimwire.LauncherState{empty, child}, reply: oldRefusal},
		{name: "legacy refusal after its exit", states: []shimwire.LauncherState{empty, exit}, reply: oldRefusal},
		{name: "legacy refusal after its child and a stale state", states: []shimwire.LauncherState{empty, child, empty}, reply: oldRefusal},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			launchers := testLaunchers()
			session := launchers.Accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "pod", LauncherID: "launcher"})
			server, peer := net.Pipe()
			t.Cleanup(func() { _ = server.Close(); _ = peer.Close() })
			go session.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
			testwait.Eventually(t, "the launcher connection to accept requests", func() bool {
				session.mu.Lock()
				defer session.mu.Unlock()
				return session.write != nil
			})
			ctx := testwait.Context(t)
			started := make(chan error, 1)
			go func() {
				started <- launchers.Start(ctx, workerToken, session, shimwire.LauncherStart{ID: "start-7", Generation: generation, Argv: []string{"true"}})
			}()
			if _, err := shimwire.NewReader(peer).ReadLine(); err != nil {
				t.Fatal(err)
			}
			writer := shimwire.NewWriter(peer)
			for _, state := range tc.states {
				if err := writer.WriteFrame(state); err != nil {
					t.Fatal(err)
				}
			}
			if err := writer.WriteLine([]byte(tc.reply)); err != nil {
				t.Fatal(err)
			}
			err := testwait.Receive(t, "the refused Start", started)
			var refused StartRefusal
			if !errors.As(err, &refused) || errors.Is(err, runtime.ErrNoProcessStarted) != tc.absent {
				t.Fatalf("Start = %v, want refusal with proof of no process = %t", err, tc.absent)
			}
		})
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

func checkCanceledSessionAdmission(t *testing.T, session *Session, loc runtime.Locator) {
	t.Helper()
	session.mu.Lock()
	session.reported = session.state
	bound := session.observationLocked(loc, runtime.HarnessObservation{})
	session.mu.Unlock()
	for _, proof := range []runtime.HarnessObservation{session.owner.WatchGeneration(loc), bound} {
		if proof.AdmitContext == nil || !proof.Current() {
			t.Fatal("missing launch observation")
		}
		p := &runtime.HelloPermit{Claim: loc.Claim, Generation: loc.Sandbox.Generation,
			Revoked: proof.Revoked, Admit: proof.Admit, AdmitContext: proof.AdmitContext}
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		acquired := make(chan struct{})
		ctx = runtime.WithSecretWrite(runtime.WithHelloPermit(ctx, p), func(_ context.Context, apply func() error) error {
			close(acquired)
			return apply()
		})
		session.mu.Lock()
		called := make(chan struct{}, 1)
		result := make(chan error, 1)
		go func() {
			result <- runtime.WriteSecret(ctx, p, func() error { called <- struct{}{}; return nil })
		}()
		select {
		case <-acquired:
		case <-time.After(time.Second):
			session.mu.Unlock()
			cancel()
			t.Fatal("did not reach claim guard")
		}
		select {
		case err := <-result:
			session.mu.Unlock()
			cancel()
			if !errors.Is(err, context.DeadlineExceeded) || len(called) != 0 || !p.Current() {
				t.Fatal("canceled launcher wait affected a later admission", err)
			}
		case <-time.After(time.Second):
			session.mu.Unlock()
			cancel()
			t.Fatal("launcher retained the claim past deadline")
		}
	}
}

func TestLauncherFromPreviousPodCannotAnswerForReplacement(t *testing.T) {
	t.Parallel()
	launchers := testLaunchers()
	old := launchers.Accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "old-pod", LauncherID: "old-launcher"})
	old.state.Child = &shimwire.LauncherChild{Generation: 7}
	close(old.ready)
	loc := runtime.Locator{Claim: workerToken, Sandbox: &runtime.SandboxLocator{PodUID: old.PodUID, Generation: 7}}
	checkCanceledSessionAdmission(t, old, loc)
	proof := launchers.WatchGeneration(loc)
	applied := false
	if !proof.Current() || !proof.Admit(func() bool {
		if old.mu.TryLock() {
			old.mu.Unlock()
			t.Fatal("incumbent callback ran outside the launcher lock")
		}
		return true
	}) {
		t.Fatal("live incumbent refused")
	}
	if state, connected := launchers.State(workerToken, "new-pod"); connected {
		t.Fatalf("replacement pod inherited old launcher state: %+v", state)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if got, err := launchers.Await(ctx, workerToken, "new-pod"); err == nil || got != nil {
		t.Fatalf("replacement launch was routed to the old pod: session=%p, err=%v", got, err)
	}
	current := launchers.Accept(workerToken, testTree, time.Time{}, shimwire.LauncherHello{PodUID: "new-pod", LauncherID: "new-launcher"})
	if proof.Admit(func() bool { applied = true; return true }) || applied || proof.Current() {
		t.Fatal("displaced launcher admitted the checked incumbent")
	}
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
