package sandbox

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const reconnectBoot = 15 * time.Second

// A launch into a kept pod whose role launcher's connection dropped before the launch began
// starts the role on that launcher once it says hello again during the launch, from the same pod
// on a new connection: the launch waits for it (awaitRoleLauncher), and the Start goes to the
// reconnected launcher alone, never to the connection that dropped. A launcher process that
// restarted reports no child; one whose connection alone dropped reports the generation it still
// runs, which the launch stops first (TestANewGenerationStopsTheEarlierOneFirst).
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
			if _, connected := g.r.launchers.state(workerToken, first.Sandbox.PodUID); connected {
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

// A launch whose role launcher reconnects after the launch chose its session — serveLeakCheck has
// returned and the Start is not written yet — sends that Start to no launcher: the start stays on
// the session it was prepared for (launchers.start), which has closed, so Spawn fails naming the
// closed connection, having stopped the Start's generation on the reconnected launcher in case the
// Start began it (stopIssuedChild). The supervisor's next try, at the next generation, starts the
// role on the reconnected launcher. The drop comes from launchers.beforeStart, run where a step
// between the session's choice and the Start's write would run (this daemon reads no saved work
// there): armed, it drops the connection and waits until the launcher has said hello again.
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
				session.close()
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
	if done.err == nil || !strings.Contains(done.err.Error(), "start through its authenticated launcher: launcher connection closed") {
		t.Fatalf("Spawn = %+v, %v; want it failed on the closed session its start was prepared for", done.loc.Sandbox, done.err)
	}
	if got := commandsOf(g.sent(workerToken)); got != "start 1, stop 1" {
		t.Fatalf("the connection that dropped was sent %q, want generation 1 started and stopped, and no start of generation 2", got)
	}
	if got := again.commands(); got != "stop 2" {
		t.Fatalf("the reconnected launcher was sent %q, want the stop of the generation the unwritten Start named", got)
	}

	retried := retryLaunch(t, g, first, 3)
	if got := again.commands(); got != "stop 2, start 3" {
		t.Fatalf("after the next try the reconnected launcher was sent %q, want generation 3 started (%+v)", got, retried.Sandbox)
	}
}

// A launch whose role launcher's connection drops once the Start has crossed it, before the
// launcher answers, fails naming the connection that closed before its answer. The launcher may
// have begun the generation, so the launch stops it on the launcher that says hello again
// (stopIssuedChild), which here reports that generation running, as a launcher that began it before
// its connection dropped does. The supervisor's next try, at the next generation, starts the role
// on that launcher.
func TestALaunchWhoseLauncherDropsAfterReadingItsStartFailsAndTheNextTryStarts(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withOptions(func(o *Options) { o.BootTimeout = reconnectBoot }))
	first := g.spawn(workerSpec(t))
	dropLauncher(t, g, workerToken)
	hangs := redial(t, g, workerToken, 0, true)

	result := spawnAsync(g, nextGeneration(workerSpec(t), 2))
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
	if done.err == nil || !strings.Contains(done.err.Error(), "start through its authenticated launcher: launcher connection closed before its answer") {
		t.Fatalf("Spawn = %+v, %v; want it failed on the connection that closed before its answer", done.loc.Sandbox, done.err)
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
	result := make(chan launched, 1)
	go func() {
		loc, err := g.r.Spawn(g.ctx, spec)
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
	session.close()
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
