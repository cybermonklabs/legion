package launcher

import (
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"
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
