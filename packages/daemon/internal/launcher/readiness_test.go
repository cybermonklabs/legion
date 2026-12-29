package launcher

import (
	"bufio"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

type unwrittenMarker struct {
	marker string
	exit   *shimwire.LauncherExit
}

func (e *unwrittenMarker) Error() string {
	if e.exit == nil {
		return e.marker + " was never written"
	}
	return fmt.Sprintf("generation %d exited %s before it wrote %s", e.exit.Generation, exitStatus(*e.exit), e.marker)
}

func exitStatus(exit shimwire.LauncherExit) string {
	switch {
	case exit.Code == shimwire.LauncherExitSetupFailed:
		return "with setup-failed status (its role-init failed before it started the shim)"
	case exit.Signal != "":
		return "by signal " + exit.Signal
	}
	return "with code " + strconv.Itoa(exit.Code)
}

func awaitMarker(bound time.Duration, marker string, read func() (string, bool), exited func() (shimwire.LauncherExit, bool)) (string, error) {
	var said string
	var missing error
	if !testwait.Holds(bound, testwait.Poll, func() bool {
		var written bool
		if said, written = read(); written {
			return true
		}
		exit, ok := exited()
		if !ok {
			return false
		}
		if said, written = read(); !written {
			missing = &unwrittenMarker{marker: marker, exit: &exit}
		}
		return true
	}) {
		return said, &unwrittenMarker{marker: marker}
	}
	return said, missing
}

type orderedReader struct {
	arrived chan struct{}
	done    chan struct{}

	mu     sync.Mutex
	frames []orderedFrame
	ended  error
	exits  map[uint64]shimwire.LauncherExit
}

type orderedFrame struct {
	frame shimwire.Frame
	err   error
}

func (g *roleConn) readInOrder() {
	g.t.Helper()
	switch {
	case g.ordered != nil:
		g.t.Fatalf("role %s's connection is read in order already", g.hello.Role)
	case g.rawTaken:
		g.t.Fatalf("a direct reader took role %s's connection, so an ordered reader beside it would split its frames", g.hello.Role)
	}
	r := &orderedReader{arrived: make(chan struct{}, 1), done: make(chan struct{}), exits: map[uint64]shimwire.LauncherExit{}}
	g.ordered = r
	go r.read(g.reader)
	g.t.Cleanup(func() {
		_ = g.conn.Close()
		select {
		case <-r.done:
		case <-time.After(cleanupBound(g.t)):
			g.t.Errorf("the ordered reader of role %s's connection still read after the connection closed", g.hello.Role)
		}
	})
}

func (r *orderedReader) read(lines *bufio.Reader) {
	defer close(r.done)
	for {
		line, err := lines.ReadBytes('\n')
		if err != nil {
			r.mu.Lock()
			r.ended = err
			r.mu.Unlock()
			r.wake()
			return
		}
		frame, err := shimwire.Decode(line)
		r.mu.Lock()
		if state, ok := frame.(shimwire.LauncherState); ok && state.LastExit != nil {
			r.exits[state.LastExit.Generation] = *state.LastExit
		}
		r.frames = append(r.frames, orderedFrame{frame: frame, err: err})
		r.mu.Unlock()
		r.wake()
	}
}

func (r *orderedReader) wake() {
	select {
	case r.arrived <- struct{}{}:
	default:
	}
}

func (r *orderedReader) take() (orderedFrame, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.frames) > 0 {
		next := r.frames[0]
		r.frames = r.frames[1:]
		return next, true
	}
	if r.ended != nil {
		return orderedFrame{err: r.ended}, true
	}
	return orderedFrame{}, false
}

func (r *orderedReader) exitOf(generation uint64) (shimwire.LauncherExit, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	exit, ok := r.exits[generation]
	return exit, ok
}

func (g *roleConn) nextInOrder() shimwire.Frame {
	g.t.Helper()
	for {
		got, ok := g.ordered.take()
		if !ok {
			testwait.Receive(g.t, "the launcher's next frame on the connection of role "+g.hello.Role, g.ordered.arrived)
			continue
		}
		if got.err != nil {
			g.t.Fatal(got.err)
		}
		if state, ok := got.frame.(shimwire.LauncherState); ok {
			g.latest = state
		}
		return got.frame
	}
}

func (g *roleConn) inOrder() *orderedReader {
	g.t.Helper()
	if g.ordered == nil {
		g.t.Fatalf("role %s's connection is read raw, so no wait sees its generations' exits: call readInOrder after its acknowledgement and before its first start", g.hello.Role)
	}
	return g.ordered
}

func (g *roleConn) raw() *bufio.Reader {
	g.t.Helper()
	if g.ordered != nil {
		g.t.Fatalf("role %s's connection is read in order, so a direct read beside its ordered reader would split its frames", g.hello.Role)
	}
	g.rawTaken = true
	return g.reader
}

type readinessRig struct {
	await func(bound time.Duration) (string, error)
	write func(said string)
	live  func(generation uint64)
	exit  func(exit shimwire.LauncherExit)
}

var readinessFixtures = []struct {
	name  string
	build func(t *testing.T, generation uint64) readinessRig
}{
	{"fleet", fleetReadiness},
	{"peer", peerReadiness},
}

func orderedFleet(t *testing.T, roles ...string) (*fleet, map[string]*shimwire.Writer) {
	t.Helper()
	f := &fleet{t: t, rolesDir: t.TempDir(), temp: t.TempDir(), stderr: &lockedBuffer{}, conns: map[string]*roleConn{}}
	launchers := map[string]*shimwire.Writer{}
	for _, role := range roles {
		daemon, launcher := net.Pipe()
		t.Cleanup(func() { _ = launcher.Close() })
		conn := &roleConn{t: t, conn: daemon, reader: bufio.NewReader(daemon), writer: shimwire.NewWriter(daemon), hello: shimwire.LauncherHello{Role: role}}
		conn.readInOrder()
		f.conns[role] = conn
		launchers[role] = shimwire.NewWriter(launcher)
		if err := os.MkdirAll(filepath.Dir(f.roleTmp(role, "ready")), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return f, launchers
}

func reportState(t *testing.T, launcher *shimwire.Writer, state shimwire.LauncherState) {
	t.Helper()
	if err := launcher.WriteFrame(state); err != nil {
		t.Fatal(err)
	}
}

func reportExit(t *testing.T, f *fleet, launcher *shimwire.Writer, role string, exit shimwire.LauncherExit) {
	t.Helper()
	reportState(t, launcher, shimwire.LauncherState{LastExit: &exit})
	testwait.Eventually(t, fmt.Sprintf("role %s's ordered reader to record the exit of generation %d", role, exit.Generation), func() bool {
		_, ok := f.role(role).inOrder().exitOf(exit.Generation)
		return ok
	})
}

func sayMarker(t *testing.T, path, said string) {
	t.Helper()
	if err := os.WriteFile(path+".tmp", []byte(said), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".tmp", path); err != nil {
		t.Fatal(err)
	}
}

func fleetReadiness(t *testing.T, generation uint64) readinessRig {
	t.Helper()
	f, launchers := orderedFleet(t, "tester")
	ready := f.roleTmp("tester", "ready")
	return readinessRig{
		await: func(bound time.Duration) (string, error) { return f.roleFileWithin("tester", generation, ready, bound) },
		write: func(said string) { sayMarker(t, ready, said) },
		live: func(running uint64) {
			reportState(t, launchers["tester"], shimwire.LauncherState{Child: &shimwire.LauncherChild{Generation: running, PID: os.Getpid()}})
		},
		exit: func(exit shimwire.LauncherExit) { reportExit(t, f, launchers["tester"], "tester", exit) },
	}
}

func peerReadiness(t *testing.T, generation uint64) readinessRig {
	t.Helper()
	g := &peerGeneration{t: t, writerRig: &writerRig{m: &manager{}, rolesDir: t.TempDir(), log: &lockedBuffer{}}, generation: generation, temp: t.TempDir()}
	saw := g.roleTmp(peerAgentSaw)
	if err := os.MkdirAll(filepath.Dir(saw), 0o755); err != nil {
		t.Fatal(err)
	}
	return readinessRig{
		await: func(bound time.Duration) (string, error) { return g.saidWithin(peerAgentSaw, bound) },
		write: func(said string) { sayMarker(t, saw, said) },
		live: func(running uint64) {
			g.m.mu.Lock()
			defer g.m.mu.Unlock()
			g.m.child = &child{generation: running}
		},
		exit: func(exit shimwire.LauncherExit) {
			g.m.mu.Lock()
			defer g.m.mu.Unlock()
			g.m.child, g.m.lastExit = nil, &exit
		},
	}
}

func requireBoundReached(t *testing.T, said string, err error, began time.Time, bound time.Duration) {
	t.Helper()
	waited := time.Since(began)
	var missing *unwrittenMarker
	if !errors.As(err, &missing) || missing.exit != nil {
		t.Fatalf("the wait answered %q, %v after %s; want it to reach its bound of %s with no exit of its own generation", said, err, waited, bound)
	}
	if waited < bound {
		t.Fatalf("the wait gave up after %s, before its bound of %s", waited, bound)
	}
}

func TestAReadinessWaitFailsAtOnceWhenItsGenerationExitsWithoutItsMarker(t *testing.T) {
	t.Parallel()
	for _, fixture := range readinessFixtures {
		t.Run(fixture.name, func(t *testing.T) {
			t.Parallel()
			rig := fixture.build(t, 1)
			rig.live(1)
			type answer struct {
				said string
				err  error
			}
			answered := make(chan answer, 1)
			bound := waitBound(t)
			go func() {
				said, err := rig.await(bound)
				answered <- answer{said, err}
			}()
			setupFailed := shimwire.LauncherExit{Generation: 1, Code: shimwire.LauncherExitSetupFailed}
			rig.exit(setupFailed)
			got := testwait.Receive(t, "the readiness wait's answer once its generation failed setting up", answered)
			var missing *unwrittenMarker
			if !errors.As(got.err, &missing) || missing.exit == nil || *missing.exit != setupFailed {
				t.Fatalf("the wait answered %q, %v; want the failure that names generation 1's setup failure", got.said, got.err)
			}
		})
	}
}

func TestAReadinessWaitHoldsItsBoundWhileItsGenerationRunsWithoutItsMarker(t *testing.T) {
	t.Parallel()
	const bound = 300 * time.Millisecond
	for _, fixture := range readinessFixtures {
		t.Run(fixture.name, func(t *testing.T) {
			t.Parallel()
			rig := fixture.build(t, 1)
			rig.live(1)
			began := time.Now()
			said, err := rig.await(bound)
			requireBoundReached(t, said, err, began, bound)
		})
	}
}

func TestAReadinessWaitIsNotEndedByAnotherGenerationsOrRolesExit(t *testing.T) {
	t.Parallel()
	const bound = 300 * time.Millisecond
	earlier := shimwire.LauncherExit{Generation: 1, Code: shimwire.LauncherExitSetupFailed}
	for _, fixture := range readinessFixtures {
		t.Run("an earlier generation of the role, "+fixture.name, func(t *testing.T) {
			t.Parallel()
			rig := fixture.build(t, 2)
			rig.exit(earlier)
			rig.live(2)
			began := time.Now()
			said, err := rig.await(bound)
			requireBoundReached(t, said, err, began, bound)
		})
	}
	t.Run("the same generation of another role, fleet", func(t *testing.T) {
		t.Parallel()
		f, launchers := orderedFleet(t, "tester", "reviewer")
		reportState(t, launchers["tester"], shimwire.LauncherState{Child: &shimwire.LauncherChild{Generation: 1, PID: os.Getpid()}})
		reportExit(t, f, launchers["reviewer"], "reviewer", earlier)
		began := time.Now()
		said, err := f.roleFileWithin("tester", 1, f.roleTmp("tester", "ready"), bound)
		requireBoundReached(t, said, err, began, bound)
	})
}

func TestAReadinessWaitReturnsTheMarkerItsGenerationWroteBeforeItExited(t *testing.T) {
	t.Parallel()
	exited := shimwire.LauncherExit{Generation: 1}
	for _, fixture := range readinessFixtures {
		t.Run("written, then exited, "+fixture.name, func(t *testing.T) {
			t.Parallel()
			rig := fixture.build(t, 1)
			rig.live(1)
			rig.write("ready")
			rig.exit(exited)
			if said, err := rig.await(waitBound(t)); err != nil || said != "ready" {
				t.Fatalf("the wait answered %q, %v; want the marker its generation wrote before it exited", said, err)
			}
		})
	}
	t.Run("written between the wait's read and its exit, fleet", func(t *testing.T) {
		t.Parallel()
		f, launchers := orderedFleet(t, "tester")
		reportExit(t, f, launchers["tester"], "tester", exited)
		reads := 0
		said, err := f.untilRole("tester", 1, waitBound(t), "ready", func() (string, bool) {
			reads++
			if reads == 1 {
				return "", false
			}
			return "ready", true
		})
		if err != nil || said != "ready" {
			t.Fatalf("the wait answered %q, %v after %d reads; want the marker that was there once it saw its generation's exit", said, err, reads)
		}
	})
}
