package launcher

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const freezeTreeScript = `beat() { while :; do /bin/date +%s%N > "$1.tmp" && /bin/mv "$1.tmp" "$1"; /bin/sleep 0.02; done; }
beat "$TREE/child" &
echo "$!" > "$TREE/child.pid.tmp" && /bin/mv "$TREE/child.pid.tmp" "$TREE/child.pid"
echo "$$" > "$TREE/shell.pid.tmp" && /bin/mv "$TREE/shell.pid.tmp" "$TREE/shell.pid"
beat "$TREE/shell"`

// TestAFrozenGenerationStandsStillUntilItsThawAndItsStopEndsItWithinItsGrace freezes a running
// generation whose shell beats in the foreground and in a background job of its own: both stop
// where they stand and neither beats while frozen, a thaw starts both beating again, and a stop of
// the frozen generation, with a grace of 30 s, ends it at once rather than at the grace's end.
func TestAFrozenGenerationStandsStillUntilItsThawAndItsStopEndsItWithinItsGrace(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	tree := g.beatingTree(1)
	g.freezeGeneration(1, time.Minute)
	tree.requireFrozen(t, "after the freeze")
	g.thawGeneration(1)
	tree.requireRunning(t, "after the thaw")
	g.freezeGeneration(1, time.Minute)
	tree.requireFrozen(t, "after the second freeze")
	asked := time.Now()
	stop := shimwire.LauncherStop{ID: "stop-1", Generation: 1, GraceMs: 30_000}
	if got, ok := g.answer(stop).(shimwire.LauncherStopResult); !ok || !got.OK {
		t.Fatalf("stop of the frozen generation = %#v", got)
	}
	if took := time.Since(asked); took > 10*time.Second {
		t.Fatalf("the stop of the frozen generation took %s of its 30 s grace: its processes took the SIGTERM only when the grace ran out", took)
	}
	tree.requireGone(t, "after the stop")
}

// TestAFreezeEndsAtItsBoundAndWithTheDaemonConnectionThatSentIt holds that no freeze outlives
// the daemon's decision: a freeze no thaw or stop follows ends at its bound, and one whose daemon
// connection ends ends with it.
func TestAFreezeEndsAtItsBoundAndWithTheDaemonConnectionThatSentIt(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	tree := g.beatingTree(1)
	g.freezeGeneration(1, 2*time.Second)
	tree.requireFrozen(t, "after a freeze bound to 2 s")
	tree.requireRunning(t, "after the freeze's bound of 2 s")
	g.freezeGeneration(1, time.Minute)
	tree.requireFrozen(t, "after a freeze bound to a minute")
	_ = g.conn.Close()
	tree.requireRunning(t, "after the daemon connection that froze it ended")
	g.accept()
	g.stop(1)
	tree.requireGone(t, "after the stop")
}

// TestAStopOfAGroupStoppedOutsideTheLauncherWaitsOutItsGrace is the control of
// TestAFrozenGenerationStandsStillUntilItsThawAndItsStopEndsItWithinItsGrace: a generation stopped
// by a SIGSTOP the launcher did not send is ended by its stop only at the grace's end, so that
// test's bound on the stop's time can fail.
func TestAStopOfAGroupStoppedOutsideTheLauncherWaitsOutItsGrace(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	tree := g.beatingTree(1)
	if err := syscall.Kill(-tree.shell, syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	if !testwait.Holds(waitBound(t), testwait.Poll, func() bool {
		return processState(tree.shell) == "T" && processState(tree.child) == "T"
	}) {
		t.Fatalf("the case's own SIGSTOP did not stop the generation: shell in state %s, child in state %s",
			processState(tree.shell), processState(tree.child))
	}
	tree.requireFrozen(t, "after the case's own SIGSTOP of its process group")
	asked := time.Now()
	stop := shimwire.LauncherStop{ID: "stop-1", Generation: 1, GraceMs: 3_000}
	if got, ok := g.answer(stop).(shimwire.LauncherStopResult); !ok || !got.OK {
		t.Fatalf("stop of the stopped generation = %#v", got)
	}
	if took := time.Since(asked); took < 3*time.Second {
		t.Fatalf("the stop of a generation the case stopped itself took %s, less than its 3 s grace: the control cannot tell a stop that waits for its grace", took)
	}
	tree.requireGone(t, "after the stop")
}

type beatingTree struct {
	dir          string
	shell, child int
}

func (g *rig) beatingTree(generation uint64) beatingTree {
	g.t.Helper()
	dir := g.t.TempDir()
	start := shimwire.LauncherStart{ID: "start-" + strconv.FormatUint(generation, 10), Generation: generation,
		Argv: []string{"/bin/sh", "-c", freezeTreeScript}, Env: []string{"TREE=" + dir}}
	if got := g.start(start); !got.OK {
		g.t.Fatalf("start of generation %d = %#v", generation, got)
	}
	return awaitBeatingTree(g.t, dir, "generation "+strconv.FormatUint(generation, 10))
}

func awaitBeatingTree(t *testing.T, dir, what string) beatingTree {
	t.Helper()
	tree := beatingTree{dir: dir}
	read := func(name string) (int, bool) {
		body, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return 0, false
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(body)))
		return pid, err == nil
	}
	if !testwait.Holds(waitBound(t), testwait.Poll, func() bool {
		var shell, child bool
		tree.shell, shell = read("shell.pid")
		tree.child, child = read("child.pid")
		_, beatShell := read("shell")
		_, beatChild := read("child")
		return shell && child && beatShell && beatChild
	}) {
		t.Fatalf("%s never wrote both its pids and a beat of each", what)
	}
	t.Cleanup(func() { killGroupLedBy(tree.shell) })
	return tree
}

func (g *rig) freezeGeneration(generation uint64, bound time.Duration) {
	g.t.Helper()
	id := "freeze-" + strconv.FormatInt(time.Now().UnixNano(), 10)
	got, ok := g.answer(shimwire.LauncherFreeze{ID: id, Generation: generation, BoundMs: int(bound.Milliseconds())}).(shimwire.LauncherFreezeResult)
	if !ok || !got.OK || got.ID != id {
		g.t.Fatalf("freeze of generation %d = %#v", generation, got)
	}
}

func (g *rig) thawGeneration(generation uint64) {
	g.t.Helper()
	id := "thaw-" + strconv.FormatInt(time.Now().UnixNano(), 10)
	got, ok := g.answer(shimwire.LauncherThaw{ID: id, Generation: generation}).(shimwire.LauncherFreezeResult)
	if !ok || !got.OK || got.ID != id {
		g.t.Fatalf("thaw of generation %d = %#v", generation, got)
	}
}

func processState(pid int) string {
	body, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		return "gone"
	}
	_, after, ok := strings.Cut(string(body), ") ")
	if !ok || after == "" {
		return "unread"
	}
	return after[:1]
}

func (tree beatingTree) beat(name string) string {
	body, _ := os.ReadFile(filepath.Join(tree.dir, name))
	return strings.TrimSpace(string(body))
}

func (tree beatingTree) requireFrozen(t *testing.T, stage string) {
	t.Helper()
	for _, pid := range []int{tree.shell, tree.child} {
		if state := processState(pid); state != "T" {
			t.Fatalf("%s: process %d of the generation is in state %s, want T (stopped)", stage, pid, state)
		}
	}
	shell, child := tree.beat("shell"), tree.beat("child")
	time.Sleep(300 * time.Millisecond)
	if tree.beat("shell") != shell || tree.beat("child") != child {
		t.Fatalf("%s: the generation beat on while frozen: shell %s then %s, child %s then %s", stage, shell, tree.beat("shell"), child, tree.beat("child"))
	}
}

func (tree beatingTree) requireRunning(t *testing.T, stage string) {
	t.Helper()
	shell, child := tree.beat("shell"), tree.beat("child")
	if !testwait.Holds(waitBound(t), testwait.Poll, func() bool {
		return tree.beat("shell") != shell && tree.beat("child") != child
	}) {
		t.Fatalf("%s: the generation did not beat again: shell in state %s at %s, child in state %s at %s", stage,
			processState(tree.shell), tree.beat("shell"), processState(tree.child), tree.beat("child"))
	}
}

func (tree beatingTree) requireGone(t *testing.T, stage string) {
	t.Helper()
	for _, pid := range []int{tree.shell, tree.child} {
		if !gone(t, pid) {
			t.Fatalf("%s: process %d of the generation still runs, in state %s", stage, pid, processState(pid))
		}
	}
}
