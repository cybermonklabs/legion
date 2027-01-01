//go:build linux

package executor

import (
	"errors"
	"os/exec"
	"syscall"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/reaper"
)

// An executor with no delegated cgroup subtree records the cgroup it is itself in. That cgroup
// holds this executor, every session it serves and whatever else the machine put there, so it is
// never this session's to kill. Two sessions of one such executor share it, and a group kill of
// either is refused rather than ending the other's work or the executor itself.
func TestASharedCgroupIsNeverASessionsKillTarget(t *testing.T) {
	t.Parallel()
	first := newRig(t)
	second := newRigIn(t, t.TempDir(), nil)

	// A process outside either session, which a group kill of a shared cgroup would end. It is
	// in the same cgroup as both, because nothing here has a delegation to put it elsewhere.
	outside := exec.Command("/bin/sleep", "300")
	if err := outside.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = outside.Process.Kill(); _ = outside.Wait() })

	first.run("one", `true`)
	second.run("two", `true`)
	if res := first.result("one"); res.Status != event.StatusOK {
		t.Fatalf("the first session's tool did not run: %+v", res)
	}
	if res := second.result("two"); res.Status != event.StatusOK {
		t.Fatalf("the second session's tool did not run: %+v", res)
	}

	one := first.e.sessionState(first.sid).gen
	two := second.e.sessionState(second.sid).gen
	if one == nil || two == nil {
		t.Fatalf("a session ran a tool without an open generation: %+v, %+v", one, two)
	}
	if one.scope != scopeShared || two.scope != scopeShared {
		t.Fatalf("scopes are %q and %q; an executor with no delegated subtree has neither of its own", one.scope, two.scope)
	}
	if one.cgroupID != two.cgroupID {
		t.Fatalf("two sessions of one undelegated executor recorded cgroups %d and %d; this case cannot prove sharing", one.cgroupID, two.cgroupID)
	}
	own, err := reaper.ReadOwnCgroup()
	if err != nil {
		t.Fatalf("read this process's own cgroup: %v", err)
	}
	if one.cgroupID != own.ID {
		t.Fatalf("the sessions recorded cgroup %d; this executor is in cgroup %d (read via %s)", one.cgroupID, own.ID, own.Via)
	}
	if one.instance != nil || two.instance != nil {
		t.Fatal("a shared scope holds a descriptor of a cgroup it may never act on")
	}
	// The log holds the same identity the generation does: the persisted start, not this
	// process's memory of it, is what a later stop reads.
	for _, call := range []struct {
		r    *rig
		name string
		want uint64
	}{{first, "one", one.cgroupID}, {second, "two", two.cgroupID}} {
		if started, ok := call.r.log.started(t, call.r.sid, call.name); !ok || started.CgroupID != call.want {
			t.Fatalf("the log started %s as %+v (found %v); want cgroup %d", call.name, started, ok, call.want)
		}
	}

	for name, gen := range map[string]*generation{"first": one, "second": two} {
		if err := gen.killGroup(); !errors.Is(err, ErrSharedCgroup) {
			t.Fatalf("the %s session killed its shared cgroup as a group: %v", name, err)
		}
		if gen.groupRetirable() {
			t.Fatalf("the %s session would ask the log to retire a shared cgroup as a group", name)
		}
	}

	// Nothing was killed: the outside process, and both executors, are still running.
	if err := outside.Process.Signal(syscall.Signal(0)); err != nil {
		t.Fatalf("the process outside both sessions did not survive: %v", err)
	}
	first.run("one-after", `true`)
	second.run("two-after", `true`)
	for _, after := range []struct {
		r    *rig
		call string
	}{{first, "one-after"}, {second, "two-after"}} {
		if res := after.r.result(after.call); res.Status != event.StatusOK {
			t.Fatalf("a session could not run a tool after the refused group kill: %+v", res)
		}
	}
}
