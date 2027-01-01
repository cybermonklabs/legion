package daemon

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func holdsNotice(notices []record.Notice, kind record.NoticeKind, role claim.Role) bool {
	return slices.ContainsFunc(notices, func(notice record.Notice) bool { return notice.Kind == kind && notice.Role == role })
}

// A child's architect whose relaunches the runtime refuses spends the hour's launch budget. It stays
// launching with its launch held and its session kept, and nothing launches it during the hold, not
// even a later notice of its child. When the failure hour ends it is resumed once on its own session.
// A second fault inside the next hour launches it no more often than the hour's budget before it is
// held again.
func TestAChildsArchitectWhoseLaunchesSpendTheHoursBudgetIsResumedOnItsSessionWhenTheFailureHourEnds(t *testing.T) {
	t.Parallel()
	t.Run("the failure hour ends", func(t *testing.T) {
		t.Parallel()
		rig, machine, booted, held := holdTheChildsArchitect(t)
		called := len(rig.rt.Calls())
		endTheLaunchHold(rig, machine, held)
		launches := launchesSince(rig.rt, booted.Token, called)
		if len(launches) != 1 || launches[0].Method != "Resume" || launches[0].Spec.ResumeSessionFile != booted.SessionFile {
			t.Fatalf("the end of the failure hour launched the child's architect %+v, want one resume of its session file %s", launches, booted.SessionFile)
		}
		resumed := machine.Claim()
		if resumed.State != supervise.StateLaunching || resumed.Session != booted.Session || resumed.SessionFile != booted.SessionFile ||
			machine.View().WakeWaiting != nil {
			t.Fatalf("the child's architect after the end of its failure hour = %+v waiting on %+v, want it launching on its session %s with no hold",
				resumed, machine.View().WakeWaiting, booted.Session)
		}
		rig.boot(doorChild, claim.RoleArchitect, booted.Session)
		rig.drain()
		if ready := machine.Claim(); ready.State != supervise.StateReady || ready.Session != booted.Session {
			t.Fatalf("the child's architect after its resume's boot = %s on session %q, want ready on its session %s", ready.State, ready.Session, booted.Session)
		}
	})

	t.Run("a second fault inside the next hour", func(t *testing.T) {
		t.Parallel()
		rig, machine, booted, held := holdTheChildsArchitect(t)
		limit := rig.sup.deps.Limits.LaunchFailures
		for range limit + 2 {
			rig.rt.ScriptResume(fake.SpawnResult{Err: errors.New("the pod did not start again")})
		}
		called := len(rig.rt.Calls())
		endTheLaunchHold(rig, machine, held)
		launches := launchesSince(rig.rt, booted.Token, called)
		if len(launches) != limit || slices.ContainsFunc(launches, func(call fake.Call) bool {
			return call.Method != "Resume" || call.Spec.ResumeSessionFile != booted.SessionFile
		}) {
			t.Fatalf("the refused relaunches after the end of the failure hour = %+v, want %d resumes of the session file %s, the hour's launch budget",
				launches, limit, booted.SessionFile)
		}
		again := machine.View().WakeWaiting
		if again == nil || again.Kind != supervise.WakeLaunchHeld || !again.At.After(held.At) {
			t.Fatalf("the child's architect after a second fault waits on %+v, want its launch held again past %s", again, held.At)
		}
		if refused := machine.Claim(); refused.State != supervise.StateLaunching || refused.Session != booted.Session || refused.Failure != "" {
			t.Fatalf("the child's architect after a second fault = %+v, want it launching on its session %s without a failure", refused, booted.Session)
		}
		rig.sup.deps.Clock.(*hourClock).pass(50 * time.Minute)
		rig.drain()
		testwait.Returns(t, "the decisions of the child's architect in flight to end", machine.Wait)
		if more := launchesSince(rig.rt, booted.Token, called); len(more) != limit {
			t.Fatalf("the child's architect was launched %d times inside the hour after its second fault, want no more than the hour's budget of %d", len(more), limit)
		}
	})

	t.Run("control: the hold's timer never fires", func(t *testing.T) {
		t.Parallel()
		rig, machine, booted, _ := holdTheChildsArchitect(t)
		called := len(rig.rt.Calls())
		rig.sup.deps.Clock.(*hourClock).pass(2 * time.Hour)
		rig.drain()
		testwait.Returns(t, "the decisions of the child's architect in flight to end", machine.Wait)
		if launches := launchesSince(rig.rt, booted.Token, called); len(launches) != 0 {
			t.Fatalf("the child's architect was launched %+v without the end of its hold, want only the hold's end to launch it", launches)
		}
		if waiting := machine.View().WakeWaiting; waiting == nil || waiting.Kind != supervise.WakeLaunchHeld {
			t.Fatalf("the child's architect waits on %+v without the end of its hold, want its launch still held", waiting)
		}
	})
}

// holdTheChildsArchitect boots the child's architect, has the runtime refuse its relaunch after its
// process is gone, and returns it with its launch held for the hour of its failed launches. A later
// notice of the child and most of the hour pass without a launch.
func holdTheChildsArchitect(t *testing.T) (*childArchitectRig, *supervise.Machine, supervise.Claim, supervise.WakeWaiting) {
	t.Helper()
	rig := newTaskNativeChildArchitectRig(t)
	rig.personMoves("release", childAt("todo", 2), doorRootArchitect)
	rig.drain()
	machine := rig.boot(doorChild, claim.RoleArchitect, "ses-child-architect")
	rig.drain()
	booted := machine.Claim()
	if booted.State != supervise.StateReady || booted.Session != "ses-child-architect" || booted.Locator == nil {
		t.Fatalf("the child's architect after its boot = %+v, want it ready on the session it registered", booted)
	}
	called := len(rig.rt.Calls())
	rig.rt.ScriptResume(fake.SpawnResult{Err: errors.New("the pod did not start")})
	if err := machine.Handle(rig.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{Locator: *booted.Locator, Kind: runtime.Gone, At: time.Now()}}); err == nil {
		t.Fatal("the death whose relaunch the runtime refused answered nil, want the refusal")
	}
	rig.drain()
	held, waiting := machine.Claim(), machine.View().WakeWaiting
	if limit := rig.sup.deps.Limits.LaunchFailures; held.State != supervise.StateLaunching || held.Budgets.LaunchFailures < limit ||
		held.Failure != "" || held.Session != booted.Session || held.SessionFile != booted.SessionFile || len(held.LaunchFailureTimes) == 0 {
		t.Fatalf("the child's architect after its refused relaunch = %+v, want it launching with the hour's %d launch failures spent and its session kept", held, limit)
	}
	if waiting == nil || waiting.Kind != supervise.WakeLaunchHeld || !waiting.At.Equal(held.LaunchFailureTimes[0].Add(time.Hour)) {
		t.Fatalf("the child's architect after its refused relaunch waits on %+v, want its launch held until an hour after its first failed launch at %v",
			waiting, held.LaunchFailureTimes)
	}
	rig.apply("planner-session-lost", intake.SessionLost{Issue: doorChild, Role: claim.RolePlanner, Detail: "the session file is gone"})
	rig.drain()
	rig.sup.deps.Clock.(*hourClock).pass(50 * time.Minute)
	rig.drain()
	testwait.Returns(t, "the decisions of the child's architect in flight to end", machine.Wait)
	if launches := launchesSince(rig.rt, booted.Token, called); len(launches) != 1 || launches[0].Method != "Resume" {
		t.Fatalf("the child's architect was launched %+v during its hold, want only the one refused resume", launches)
	}
	return rig, machine, booted, *waiting
}

// endTheLaunchHold moves the rig's clock to the end of the hold and fires the hold's timer.
func endTheLaunchHold(rig *childArchitectRig, machine *supervise.Machine, held supervise.WakeWaiting) {
	rig.t.Helper()
	rig.sup.deps.Clock.(*hourClock).passTheHold(held.At)
	testwait.Returns(rig.t, "the decisions of the child's architect in flight to end", machine.Wait)
	rig.drain()
	testwait.Returns(rig.t, "the decisions of the child's architect in flight to end", machine.Wait)
}

func TestFailedMergerNotifiesTheTasksOwnArchitect(t *testing.T) {
	t.Parallel()
	rig := newChildArchitectRig(t)
	rig.put(rig.member(doorChild, doorRoot, phase.Merging, "merging", "V"))
	holdSlot(t, rig.pool, doorChild)
	architectClaim(t, rig.sup, doorChild, supervise.StateWorking)
	failed := supervise.Claim{Token: mustClaimToken(t, doorChild, claim.RoleMerger), Project: "legion",
		Issue: doorChild, Tree: doorRoot, Role: claim.RoleMerger, Generation: 1, State: supervise.StateFailed,
		FailureCause: supervise.CauseNeverRegistered, Failure: "the merger did not register"}
	workflow := workflowRuntime{pool: rig.pool, handlers: rig.handlers}
	if err := workflow.applyTerminal(rig.ctx, failed, failed.State); err != nil {
		t.Fatal(err)
	}
	rig.drain()
	child, parent := rig.noticesTo(doorChild), rig.noticesTo(doorRoot)
	if !holdsNotice(child, "worker-died", claim.RoleMerger) ||
		holdsNotice(parent, "worker-died", claim.RoleMerger) {
		t.Fatalf("merger failure notices to the child's architect = %+v, parent's = %+v; want the child's own architect alone", child, parent)
	}
}
