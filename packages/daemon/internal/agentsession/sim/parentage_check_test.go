package sim

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// heldChild starts a real process tree in this PID namespace: a parent shell that forks one child,
// prints the child's pid, and stays alive; the child blocks until the test creates its release
// file. It answers the parent's and the child's pids, and a release func. Both are killed at the
// end of the test.
func heldChild(t *testing.T) (parent, child int, release func()) {
	t.Helper()
	dir := t.TempDir()
	gate := filepath.Join(dir, "go")
	// The parent execs sh, which forks the child and waits for it, so the child's real parent is
	// the shell, not this test process.
	cmd := exec.Command("sh", "-c", `sh -c 'while [ ! -e "$1" ]; do sleep 0.02; done' sh `+gate+` & echo $!; wait`)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	buf := make([]byte, 32)
	n, err := out.Read(buf)
	if err != nil {
		t.Fatal(err)
	}
	child = atoiOrFail(t, strings.TrimSpace(string(buf[:n])))
	return cmd.Process.Pid, child, func() {
		if err := os.WriteFile(gate, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func atoiOrFail(t *testing.T, s string) int {
	t.Helper()
	var n int
	for _, c := range s {
		if c < '0' || c > '9' {
			t.Fatalf("the shell printed %q, not a pid", s)
		}
		n = n*10 + int(c-'0')
	}
	if n == 0 {
		t.Fatalf("the shell printed %q, not a pid", s)
	}
	return n
}

// A real child's parent is read from /proc while the child is held alive, and the identity is the
// parent's pid, its start time and the boot id.
func TestParentOfAHeldChildIsItsRealParent(t *testing.T) {
	parent, child, release := heldChild(t)
	defer release()
	got, err := observeParent(child)
	if err != nil {
		t.Fatal(err)
	}
	want, err := identify(parent)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("the child's parent is %+v; its real parent is %+v", got, want)
	}
	if got.StartTime == 0 || got.BootID == "" {
		t.Fatalf("the parent's identity is incomplete: %+v", got)
	}
}

// The negative control: a child this process forked itself, with the real parent's identity
// supplied as the expectation. The metadata matches; the parentage does not.
func TestDirectForkFailsTheParentageCheck(t *testing.T) {
	realParent, _, release := heldChild(t)
	defer release()
	direct := exec.Command("sleep", "30")
	if err := direct.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = direct.Process.Kill()
		_ = direct.Wait()
	})
	want, err := identify(realParent)
	if err != nil {
		t.Fatal(err)
	}
	err = checkParentage(direct.Process.Pid, want)
	if err == nil {
		t.Fatalf("a child forked by this process passed the parentage check against parent %+v", want)
	}
	if !errors.Is(err, errWrongParent) {
		t.Fatalf("a direct fork failed with %v; want errWrongParent", err)
	}
}

// A child that has exited is not counted live, whoever its parent was.
func TestAnExitedChildIsNotCountedLive(t *testing.T) {
	parent, child, release := heldChild(t)
	want, err := identify(parent)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkParentage(child, want); err != nil {
		t.Fatalf("the held child did not pass before it exited: %v", err)
	}
	release()
	deadline := time.Now().Add(10 * time.Second)
	var last error
	for time.Now().Before(deadline) {
		if last = checkParentage(child, want); last != nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !errors.Is(last, errNotLive) {
		t.Fatalf("an exited child answered %v; want errNotLive", last)
	}
}

// A run that observed no child is unverified, never a pass: an empty set satisfies "every child
// had the right parent" for free.
func TestNoChildrenIsUnverified(t *testing.T) {
	parent, child, release := heldChild(t)
	defer release()
	want, err := identify(parent)
	if err != nil {
		t.Fatal(err)
	}
	if err := checkEveryChild(nil, want); !errors.Is(err, errNoChildren) {
		t.Fatalf("a run with no observed child answered %v; want errNoChildren", err)
	}
	if err := checkEveryChild([]int{child}, want); err != nil {
		t.Fatalf("the one held child did not verify: %v", err)
	}
}

// The parent's pid alone is not an identity. A check that holds a child to its parent's pid with
// another start time must fail, which is what stops a dead reaper's reused number from passing.
func TestAParentPidWithAnotherStartTimeFails(t *testing.T) {
	parent, child, release := heldChild(t)
	defer release()
	want, err := identify(parent)
	if err != nil {
		t.Fatal(err)
	}
	stale := want
	stale.StartTime++
	if err := checkParentage(child, stale); !errors.Is(err, errWrongParent) {
		t.Fatalf("a child passed against its parent's pid with another start time: %v", err)
	}
	another := want
	another.BootID = "00000000-0000-0000-0000-000000000000"
	if err := checkParentage(child, another); !errors.Is(err, errWrongParent) {
		t.Fatalf("a child passed against another boot: %v", err)
	}
}
