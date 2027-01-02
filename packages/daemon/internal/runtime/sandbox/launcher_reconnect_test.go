package sandbox

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/launcherconn"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const reconnectBoot = 15 * time.Second

func requireLauncherDisconnect(t *testing.T, err error, beforeWrite bool) {
	t.Helper()
	var failure *fault.Error
	if !errors.As(err, &failure) || failure.Boundary != fault.WorkerRuntimeBoundary || failure.Op != fault.LaunchWorker ||
		failure.Class != fault.Transient || failure.Code != "LauncherDisconnected" ||
		!strings.Contains(err.Error(), "start through its authenticated launcher: "+failure.Error()) {
		t.Fatalf("Spawn = %v, want a transient launcher disconnect at the authenticated start", err)
	}
	want := "launcher connection closed before its answer"
	if beforeWrite {
		want = "launcher connection closed"
	}
	var disconnected launcherconn.RequestDisconnected
	var unwritten launcherconn.RequestNotWritten
	if !errors.As(failure.Err, &disconnected) || disconnected.Error() != want || errors.As(failure.Err, &unwritten) != beforeWrite {
		t.Fatalf("start failure = %T %v, want RequestDisconnected %q with RequestNotWritten = %t", failure.Err, failure.Err, want, beforeWrite)
	}
	if absent := errors.Is(err, runtime.ErrNoProcessStarted); absent != beforeWrite {
		t.Fatalf("start failure = %v, proof of no process = %t, want %t", err, absent, beforeWrite)
	}
}

func TestALaunchStartsItsRoleOnALauncherThatReconnectsDuringIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		running uint64
		want    string
	}{
		{name: "a launcher process that restarted", running: 0, want: "start 2"},
		{name: "a launcher whose connection alone dropped", running: 1, want: "stop 1, start 2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newRig(t, nil, withOptions(func(o *Options) { o.BootTimeout = reconnectBoot }))
			first := g.spawn(workerSpec(t))
			dropLauncher(t, g, workerToken)
			if _, connected := g.r.launchers.State(workerToken, first.Sandbox.PodUID); connected {
				t.Fatal("the tester's launcher still reads connected after its connection dropped")
			}

			g.clearActions()
			result := spawnAsync(g, nextGeneration(workerSpec(t), 2))
			binding := roleSecretName(first.Sandbox.Name, claim.RoleTester)
			testwait.Eventually(t, "the launch to read the tester's launcher binding", func() bool {
				return slices.ContainsFunc(g.requests(), func(a action) bool {
					return a.verb == "get" && a.resource == "secrets" && a.name == binding
				})
			})
			select {
			case early := <-result:
				t.Fatalf("the launch returned before the launcher reconnected: %+v, %v", early.loc, early.err)
			default:
			}
			redialed := redial(t, g, workerToken, tc.running, false)

			done := awaitLaunch(t, result)
			if done.err != nil {
				t.Fatalf("the launch failed after its launcher reconnected: %v", done.err)
			}
			if done.loc.Sandbox.PodUID != first.Sandbox.PodUID || done.loc.Sandbox.Generation != 2 {
				t.Fatalf("the launch answered %+v, want generation 2 in the kept pod %s", done.loc.Sandbox, first.Sandbox.PodUID)
			}
			if got := redialed.commands(); got != tc.want {
				t.Fatalf("the reconnected launcher was sent %q, want %q", got, tc.want)
			}
			if got := commandsOf(g.sent(workerToken)); got != "start 1" {
				t.Fatalf("the connection that dropped was sent %q, want generation 1's start alone, from before the drop", got)
			}
		})
	}
}

func TestALaunchWhoseLauncherReconnectsBeforeItsStartIsWrittenFailsAndTheNextTryStarts(t *testing.T) {
	t.Parallel()
	var g *rig
	var armed atomic.Bool
	dropped, redialed := make(chan struct{}), make(chan struct{})
	g = newRig(t, nil, withOptions(func(o *Options) {
		o.BootTimeout = reconnectBoot
	}))
	g.r.launchers.beforeStart = func(ctx context.Context, _ claim.Token) {
		if armed.CompareAndSwap(true, false) {
			if session := launcherSessionOf(g, workerToken); session != nil {
				session.Close()
			}
			close(dropped)
			select {
			case <-redialed:
			case <-ctx.Done():
			}
		}
	}
	first := g.spawn(workerSpec(t))

	armed.Store(true)
	result := spawnAsync(g, nextGeneration(workerSpec(t), 2))
	select {
	case <-dropped:
	case early := <-result:
		t.Fatalf("the launch returned before it reached its start: %+v, %v", early.loc, early.err)
	case <-time.After(90 * time.Second):
		t.Fatal("hang guard: the launch never reached its start")
	}
	again := redial(t, g, workerToken, 0, false)
	close(redialed)

	done := awaitLaunch(t, result)
	t.Logf("Spawn of generation 2, its launcher reconnected before the Start was written: locator %+v, error %v", done.loc.Sandbox, done.err)
	requireLauncherDisconnect(t, done.err, true)
	if got := commandsOf(g.sent(workerToken)); got != "start 1, stop 1" {
		t.Fatalf("the connection that dropped was sent %q, want generation 1 started and stopped, and no start of generation 2", got)
	}
	if got := again.commands(); got != "" {
		t.Fatalf("the reconnected launcher was sent %q, want no command for generation 2 because its Start was never written", got)
	}

	retried := retryLaunch(t, g, first, 3)
	if got := again.commands(); got != "start 3" {
		t.Fatalf("after the next try the reconnected launcher was sent %q, want generation 3 started (%+v)", got, retried.Sandbox)
	}
}

func TestALaunchWhoseLauncherDropsAfterReadingItsStartFailsAndTheNextTryStarts(t *testing.T) {
	t.Parallel()
	t.Run("ordinary", func(t *testing.T) { checkStartReplyLost(t, false) })
	t.Run("native_task", func(t *testing.T) { checkStartReplyLost(t, true) })
}

func checkStartReplyLost(t *testing.T, native bool) {
	t.Helper()
	g := newRig(t, nil, withOptions(func(o *Options) { o.BootTimeout = reconnectBoot }))
	first := g.spawn(workerSpec(t))
	dropLauncher(t, g, workerToken)
	hangs := redial(t, g, workerToken, 0, true)

	spec := nextGeneration(workerSpec(t), 2)
	if native {
		spec.PrepareTaskPodStart = func(context.Context, runtime.Locator) error { return nil }
	}
	result := spawnAsync(g, spec)
	select {
	case <-hangs.hungUp:
	case early := <-result:
		t.Fatalf("the launch returned before its Start reached the launcher: %+v, %v", early.loc, early.err)
	case <-time.After(90 * time.Second):
		t.Fatal("hang guard: the launch never sent its Start")
	}
	again := redial(t, g, workerToken, 2, false)

	done := awaitLaunch(t, result)
	t.Logf("Spawn of generation 2, its launcher dropped after reading the Start: locator %+v, error %v", done.loc.Sandbox, done.err)
	requireLauncherDisconnect(t, done.err, false)
	if errors.Is(done.err, runtime.ErrTaskPreparation) {
		t.Fatalf("generation 2 reached the launcher and lost its reply, but was classified as a pre-issue refusal: %v", done.err)
	}
	if got := hangs.commands(); got != "start 2" {
		t.Fatalf("the connection that dropped was sent %q, want generation 2's start", got)
	}
	if got := again.commands(); got != "stop 2" {
		t.Fatalf("the reconnected launcher was sent %q, want the stop of the generation the unanswered Start may have begun", got)
	}

	retried := retryLaunch(t, g, first, 3)
	if got := again.commands(); got != "stop 2, start 3" {
		t.Fatalf("after the next try the reconnected launcher was sent %q, want generation 3 started (%+v)", got, retried.Sandbox)
	}
}

func TestALaunchWhoseLauncherDroppedAfterReadingItsStartWaitsToStopItUntilLaunchersCanNoLongerConnect(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		shut bool
	}{
		{name: "a launcher that reconnects after the daemon's supervision ended gets the stop"},
		{name: "the launch ends once launchers can no longer connect", shut: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			launchersClosed := make(chan struct{})
			g := newRig(t, nil, withWaitsToTheirSpan(), withOptions(func(o *Options) { o.LaunchersClosed = launchersClosed }))
			g.spawn(workerSpec(t))
			dropLauncher(t, g, workerToken)
			hangs := redial(t, g, workerToken, 0, true)

			result := spawnAsyncIn(t.Context(), g, nextGeneration(workerSpec(t), 2))
			select {
			case <-hangs.hungUp:
			case early := <-result:
				t.Fatalf("the launch returned before its Start reached the launcher: %+v, %v", early.loc, early.err)
			case <-time.After(90 * time.Second):
				t.Fatal("hang guard: the launch never sent its Start")
			}

			if tc.shut {
				close(launchersClosed)
				done := testwait.ReceiveWithin(t, 5*time.Second, "the launch's return once launchers could no longer connect",
					"no launcher can reconnect for the stop of the unanswered Start, so that stop must not hold the launch for its boot timeout", result)
				t.Logf("Spawn of generation 2 after launchers could no longer connect: locator %+v, error %v", done.loc.Sandbox, done.err)
				if done.err == nil || !strings.Contains(done.err.Error(), "start through its authenticated launcher") ||
					!strings.Contains(done.err.Error(), "stop generation 2, which its unanswered Start may have begun") ||
					!strings.Contains(done.err.Error(), "did not connect") {
					t.Fatalf("Spawn = %+v, %v; want it failed with the stop of generation 2 sent to no launcher", done.loc.Sandbox, done.err)
				}
				if got := hangs.commands(); got != "start 2" {
					t.Fatalf("the connection that dropped was sent %q, want generation 2's start", got)
				}
				return
			}

			testwait.Eventually(t, "the close of the session that hung up, which fails the Start before the rig's lifetime ends", func() bool {
				return launcherSessionOf(g, workerToken) == nil
			})
			g.stop()
			again := redial(t, g, workerToken, 2, false)
			done := awaitLaunch(t, result)
			t.Logf("Spawn of generation 2, its launcher reconnected after the daemon's supervision ended: locator %+v, error %v", done.loc.Sandbox, done.err)
			requireLauncherDisconnect(t, done.err, false)
			if strings.Contains(done.err.Error(), "stop generation 2") {
				t.Fatalf("Spawn = %+v, %v; want it failed on the connection that closed before its answer, with generation 2 stopped", done.loc.Sandbox, done.err)
			}
			if got := again.commands(); got != "stop 2" {
				t.Fatalf("the launcher that reconnected after the daemon's supervision ended was sent %q, want the stop of generation 2", got)
			}
		})
	}
}

func retryLaunch(t *testing.T, g *rig, first runtime.Locator, generation uint64) runtime.Locator {
	t.Helper()
	next := awaitLaunch(t, spawnAsync(g, nextGeneration(workerSpec(t), generation)))
	if next.err != nil {
		t.Fatalf("the next try at generation %d failed: %v", generation, next.err)
	}
	if next.loc.Sandbox.PodUID != first.Sandbox.PodUID || next.loc.Sandbox.Generation != generation {
		t.Fatalf("the next try answered %+v, want generation %d in the kept pod %s", next.loc.Sandbox, generation, first.Sandbox.PodUID)
	}
	return next.loc
}

type launched struct {
	loc runtime.Locator
	err error
}

func spawnAsync(g *rig, spec runtime.SpawnSpec) <-chan launched {
	return spawnAsyncIn(g.ctx, g, spec)
}

func spawnAsyncIn(ctx context.Context, g *rig, spec runtime.SpawnSpec) <-chan launched {
	result := make(chan launched, 1)
	go func() {
		loc, err := g.r.Spawn(ctx, spec)
		result <- launched{loc, err}
	}()
	return result
}

func awaitLaunch(t *testing.T, result <-chan launched) launched {
	t.Helper()
	select {
	case done := <-result:
		return done
	case <-time.After(90 * time.Second):
		t.Fatal("hang guard: the launch never returned")
		return launched{}
	}
}

func dropLauncher(t *testing.T, g *rig, token claim.Token) {
	t.Helper()
	session := launcherSessionOf(g, token)
	if session == nil {
		t.Fatalf("no launcher of %s is connected to drop", token)
	}
	session.Close()
}

type redialedLauncher struct {
	mu     sync.Mutex
	got    []shimwire.Frame
	hungUp chan struct{}
}

func redial(t *testing.T, g *rig, token claim.Token, running uint64, hangUp bool) *redialedLauncher {
	t.Helper()
	_, agent, ok := token.Cut()
	role := claim.Role(agent)
	if !ok {
		t.Fatalf("%s names no role", token)
	}
	name := SandboxName(token)
	pod := g.pod(name)
	if pod == nil || g.secret(roleSecretName(name, role)) == nil {
		t.Fatalf("%s has no pod or no launcher Secret to say hello from", token)
	}
	handler, _, reason := g.r.LauncherResolver()(rigLauncherHello(g, name, string(pod.UID), role))
	if handler == nil {
		t.Fatalf("the resolver refused %s's launcher saying hello again from pod %s: %s", token, pod.UID, reason)
	}
	server, client := net.Pipe()
	t.Cleanup(func() { _ = client.Close() })
	go handler.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
	l := &redialedLauncher{hungUp: make(chan struct{})}
	go l.serve(client, running, hangUp)
	return l
}

func redialWaiting(t *testing.T, g *rig, token claim.Token, running uint64, hangUp, waits bool) *redialedLauncher {
	t.Helper()
	_, agent, ok := token.Cut()
	role := claim.Role(agent)
	if !ok {
		t.Fatalf("%s names no role", token)
	}
	name := SandboxName(token)
	pod := g.pod(name)
	if pod == nil || g.secret(roleSecretName(name, role)) == nil {
		t.Fatalf("%s has no pod or no launcher Secret to say hello from", token)
	}
	hello := rigLauncherHello(g, name, string(pod.UID), role)
	hello.CredentialWait = waits
	handler, _, reason := g.r.LauncherResolver()(hello)
	if handler == nil {
		t.Fatalf("the resolver refused %s's launcher saying hello again from pod %s: %s", token, pod.UID, reason)
	}
	server, client := net.Pipe()
	t.Cleanup(func() { _ = client.Close() })
	go handler.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
	l := &redialedLauncher{hungUp: make(chan struct{})}
	go l.serve(client, running, hangUp)
	return l
}

func (l *redialedLauncher) serve(conn net.Conn, running uint64, hangUp bool) {
	writer := shimwire.NewWriter(conn)
	if writer.WriteFrame(launcherFirstState(running)) != nil {
		return
	}
	frames := shimwire.NewReader(conn)
	for {
		line, err := frames.ReadLine()
		if err != nil {
			return
		}
		frame, err := shimwire.Decode(line)
		if err != nil {
			return
		}
		l.mu.Lock()
		l.got = append(l.got, frame)
		l.mu.Unlock()
		if _, start := frame.(shimwire.LauncherStart); start && hangUp {
			_ = conn.Close()
			close(l.hungUp)
			return
		}
		answers, _ := answerGeneration(frame, &running)
		for _, answer := range answers {
			_ = writer.WriteFrame(answer)
		}
	}
}

func (l *redialedLauncher) commands() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return commandsOf(l.got)
}

func commandsOf(frames []shimwire.Frame) string {
	var named []string
	for _, frame := range frames {
		switch command := frame.(type) {
		case shimwire.LauncherStart:
			named = append(named, fmt.Sprintf("start %d", command.Generation))
		case shimwire.LauncherStop:
			named = append(named, fmt.Sprintf("stop %d", command.Generation))
		}
	}
	return strings.Join(named, ", ")
}
