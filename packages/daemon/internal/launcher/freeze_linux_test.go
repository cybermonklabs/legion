package launcher

import (
	"os"
	"os/exec"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const adoptedTreeScript = `beat() { while :; do /bin/date +%s%N > "$1.tmp" && /bin/mv "$1.tmp" "$1"; /bin/sleep 0.02; done; }
( beat "$TREE/child" & echo "$!" > "$TREE/child.pid.tmp" && /bin/mv "$TREE/child.pid.tmp" "$TREE/child.pid" )
echo "$$" > "$TREE/shell.pid.tmp" && /bin/mv "$TREE/shell.pid.tmp" "$TREE/shell.pid"
beat "$TREE/shell"`

// TestAFreezeOfAnAdoptedRunStopsWhatIsBelowTheLauncherAndSignalsNoGroupByItsNumber freezes the run
// of a launcher that adopts orphans (Config.ReapOrphans): its program and an orphan the program left
// stand still until the thaw, and no signal goes to a process group by its number, which another
// agent can have once the launcher has reaped the program.
func TestAFreezeOfAnAdoptedRunStopsWhatIsBelowTheLauncherAndSignalsNoGroupByItsNumber(t *testing.T) {
	if !inAnAdopter(t) {
		return
	}
	m := commandManager(t)
	m.private, m.guard, m.cfg.ReapOrphans, m.scope = t.TempDir(), &pidGuard{}, true, strayGeneration
	dir := t.TempDir()
	program := exec.Command("/bin/sh", "-c", adoptedTreeScript)
	program.Env = append(os.Environ(), "TREE="+dir)
	program.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := program.Start(); err != nil {
		t.Fatal(err)
	}
	active := &child{generation: strayGeneration, pid: program.Process.Pid, process: program.Process, dir: t.TempDir(), taskScope: true,
		unproven: make(chan struct{}), done: make(chan struct{})}
	m.child = active
	tree := awaitBeatingTree(t, dir, "the adopted run")
	m.signal = func(pid int, sig syscall.Signal) error {
		t.Errorf("signal %d went to the group %d, a number that another agent can have once the launcher reaps the program", sig, pid)
		return nil
	}
	if err := m.freezeChild(active, time.Minute); err != nil {
		t.Fatal(err)
	}
	tree.requireFrozen(t, "after the freeze of the adopted run")
	if err := m.thawChild(active, 0, "the case thaws it"); err != nil {
		t.Fatal(err)
	}
	tree.requireRunning(t, "after the thaw of the adopted run")
}

// TestAFreezeOfAMicroVMRunStopsEveryProcessInTheNamespaceTheLauncherHolds freezes a run in a microVM,
// whose role-init the launcher holds by its user namespace: role-init and an orphan it left, which is
// no longer below role-init, stand still until the thaw. Two controls: without a hold the freeze
// reaches only what is below role-init, so the orphan beats on; with a hold that failed the freeze is
// refused, and role-init, which holdLocked stopped, stays stopped.
func TestAFreezeOfAMicroVMRunStopsEveryProcessInTheNamespaceTheLauncherHolds(t *testing.T) {
	t.Parallel()
	t.Run("held", func(t *testing.T) {
		t.Parallel()
		m, active, tree := namespacedBeatingRun(t)
		user, err := os.Open("/proc/" + strconv.Itoa(active.pid) + "/ns/user")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = user.Close() })
		space := &roleSpace{init: active.pid, user: user}
		m.mu.Lock()
		m.spaces, active.space = map[*roleSpace]bool{space: true}, space
		m.mu.Unlock()
		if err := m.freezeChild(active, time.Minute); err != nil {
			t.Fatal(err)
		}
		tree.requireFrozen(t, "after the freeze of the run whose namespace the launcher holds")
		if err := m.thawChild(active, 0, "the case thaws it"); err != nil {
			t.Fatal(err)
		}
		tree.requireRunning(t, "after the thaw of the run whose namespace the launcher holds")
	})
	t.Run("control: no hold", func(t *testing.T) {
		t.Parallel()
		m, active, tree := namespacedBeatingRun(t)
		if err := m.freezeChild(active, time.Minute); err != nil {
			t.Fatal(err)
		}
		if state := processState(tree.shell); state != "T" {
			t.Fatalf("role-init %d is in state %s after the freeze, want T (stopped)", tree.shell, state)
		}
		tree.requireOrphanBeats(t, "after a freeze without the hold: it reached past what is below role-init, so the held case cannot tell the namespace from the tree")
		if err := m.thawChild(active, 0, "the case thaws it"); err != nil {
			t.Fatal(err)
		}
		tree.requireRunning(t, "after the thaw of the run without the hold")
	})
	t.Run("control: the hold failed", func(t *testing.T) {
		t.Parallel()
		m, active, tree := namespacedBeatingRun(t)
		space := &roleSpace{init: active.pid}
		m.mu.Lock()
		m.spaces, active.space = map[*roleSpace]bool{space: true}, space
		m.mu.Unlock()
		if err := syscall.Kill(active.pid, syscall.SIGSTOP); err != nil {
			t.Fatal(err)
		}
		if !testwait.Holds(waitBound(t), testwait.Poll, func() bool { return processState(tree.shell) == "T" }) {
			t.Fatalf("role-init %d is in state %s, want T after the case's SIGSTOP, as holdLocked sends it", tree.shell, processState(tree.shell))
		}
		if err := m.freezeChild(active, time.Minute); err == nil {
			t.Fatal("the freeze of a run whose namespace the launcher does not hold succeeded, want it refused")
		}
		if state := processState(tree.shell); state != "T" {
			t.Fatalf("role-init %d is in state %s after the refused freeze, want T: the freeze continued the role-init that holdLocked stopped", tree.shell, state)
		}
		tree.requireOrphanBeats(t, "after the refused freeze")
	})
}

func namespacedBeatingRun(t *testing.T) (*manager, *child, beatingTree) {
	t.Helper()
	m := commandManager(t)
	m.namespaced, m.cfg.MicroVM, m.private = true, true, t.TempDir()
	dir := t.TempDir()
	program := exec.Command("/bin/sh", "-c", adoptedTreeScript)
	program.Env = append(os.Environ(), "TREE="+dir)
	program.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Cloneflags: syscall.CLONE_NEWUSER,
		UidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}},
		GidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}}}
	if err := program.Start(); err != nil {
		skipOutsideCI(t, "start a run in a user namespace of its own: %v", err)
	}
	t.Cleanup(func() { _ = program.Wait() })
	active := &child{generation: 1, pid: program.Process.Pid, process: program.Process, dir: t.TempDir(),
		unproven: make(chan struct{}), done: make(chan struct{})}
	m.child = active
	return m, active, awaitBeatingTree(t, dir, "the run in a user namespace of its own")
}

func (tree beatingTree) requireOrphanBeats(t *testing.T, stage string) {
	t.Helper()
	child := tree.beat("child")
	if !testwait.Holds(waitBound(t), testwait.Poll, func() bool { return tree.beat("child") != child }) {
		t.Fatalf("%s: the orphan %d did not beat on, in state %s", stage, tree.child, processState(tree.child))
	}
}
