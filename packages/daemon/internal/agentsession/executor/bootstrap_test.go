//go:build linux

package executor

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The bootstrap binds a generation's inside fork rights to the reaper, which is a different live
// process from the executor that started it. This runs the real chain against the real log: the
// executor consumes the reaper's own right with its own identity, starts the reaper binary, reads
// the reaper's identity from the live process, and hands the right off to it. Afterwards an
// inside right is granted to the reaper's tuple and refused to the executor's, with both tuples
// taken from processes that actually exist rather than from fixture values.
func TestAnInsideRightIsTheReapersAndNotTheExecutors(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	if r.e.cfg.Reaper == "" {
		t.Skip("no reaper binary is configured for this rig")
	}
	ctx := testwait.Context(t)
	gen, err := r.e.openGeneration(ctx, r.e.sessionState(r.sid), r.sid, r.epoch)
	if err != nil {
		t.Fatal(err)
	}
	if gen.launcher == nil || gen.reaper == nil {
		t.Fatal("the generation opened without a running reaper, so there is nothing to bind a right to")
	}
	executorTuple := r.e.forker()
	if gen.forker.PID == executorTuple.PID {
		t.Fatalf("the reaper and the executor are the same process %d; this test cannot tell their rights apart", gen.forker.PID)
	}
	if gen.forker.PID != gen.reaper.Process.Pid {
		t.Fatalf("the generation is bound to pid %d; the reaper it started is %d", gen.forker.PID, gen.reaper.Process.Pid)
	}
	for name, field := range map[string]any{"start ticks": gen.forker.StartTicks, "boot id": gen.forker.BootID, "pid namespace": gen.forker.PIDNamespace, "cgroup namespace": gen.forker.CgroupNamespace} {
		if field == int64(0) || field == "" || field == uint64(0) {
			t.Fatalf("the reaper's recorded identity names no %s, so a reused pid could match it", name)
		}
	}

	reporter, err := r.e.credential()
	if err != nil {
		t.Fatal(err)
	}
	// Two calls, each planned and admitted, so the two consumes are independent and neither can
	// pass or fail because of the other.
	for _, tc := range []struct {
		name   string
		call   string
		tuple  sessionlog.Forker
		expect bool
	}{
		{"the executor's own identity", "executor-tuple", executorTuple, false},
		{"the reaper's identity", "reaper-tuple", gen.forker, true},
	} {
		r.log.plan(t, r.sid, tc.call)
		scope := launchScope{
			session: r.sid, incarnation: reporter.Incarnation, generation: gen.number,
			kind: "call", instance: gen.cgroupID, call: tc.call,
		}
		request := sessionlog.LaunchRequest{
			AttemptID: scope.attempt(), LaunchKind: "call", CallID: tc.call,
			Generation: gen.number, CgroupID: gen.cgroupID, LauncherID: scope.launcher(), WorkspaceDir: r.work,
		}
		if _, err := r.log.ReserveToolAttempt(ctx, r.sid, reporter, r.epoch, request); err != nil {
			t.Fatalf("reserve %s: %v", tc.call, err)
		}
		granted, err := r.log.ConsumeLaunchTicket(ctx, r.sid, reporter, request.AttemptID, request.LauncherID, tc.tuple)
		if err != nil {
			t.Fatalf("consume %s with %s: %v", tc.call, tc.name, err)
		}
		if granted != tc.expect {
			t.Fatalf("consuming an inside right with %s was granted=%v; want %v", tc.name, granted, tc.expect)
		}
	}
}

// A generation whose reaper never started must not leave its consumed right open: the executor
// took the right to clone the reaper and has no child to hand it to, so it closes it explicitly
// rather than leaving a right that holds the drain.
func TestAnUnstartedReaperClosesItsRight(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.e.cfg.Reaper = filepath.Join(t.TempDir(), "no-such-reaper")
	ctx := testwait.Context(t)
	if _, err := r.e.openGeneration(ctx, r.e.sessionState(r.sid), r.sid, r.epoch); err == nil {
		t.Fatal("a generation opened although its reaper binary does not exist")
	}
	// The right was consumed and then closed by the abort, so it cannot be taken again: asking
	// for the same generation is refused for the closed right rather than hanging on an open
	// one. A generation that got this far needs a new reservation, which only a later
	// incarnation provides.
	_, err := r.e.openGeneration(ctx, r.e.sessionState(r.sid), r.sid, r.epoch)
	if err == nil {
		t.Fatal("a second generation opened on a right that was already consumed and closed")
	}
	if !strings.Contains(err.Error(), "did not grant") {
		t.Fatalf("the second attempt was refused for %v; want the closed right", err)
	}
}
