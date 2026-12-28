package daemon

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func turnAskRig(t *testing.T) (*podUpdateRig, *supervise.Machine, *displacementLaunch) {
	t.Helper()
	rig := newPodUpdateRig(t, heldStartRole(claim.RoleImplementer), readyWorker(claim.RoleTester))
	rig.reportsNothingRunning(claim.RoleTester)
	launch := newDisplacementLaunch(rig, claim.RoleImplementer, true)
	launch.generation = rig.claimOf(claim.RoleImplementer).Generation + 1
	return rig, rig.heldMachine(claim.RoleTester), launch
}

func wantLaunchWaits(t *testing.T, rig *podUpdateRig, launch *displacementLaunch, when string) {
	t.Helper()
	if err := launch.ask(rig.ctx); !errors.Is(err, runtime.ErrDisplacementWaits) {
		t.Fatalf("%s: the daemon answered the launch %v, want it held while the tester may start a turn of its own", when, err)
	}
}

func wantLaunchGoes(t *testing.T, rig *podUpdateRig, launch *displacementLaunch, when string) {
	t.Helper()
	if err := launch.ask(rig.ctx); err != nil {
		t.Fatalf("%s: the daemon answered the launch %v, want it let go", when, err)
	}
}

func TestATurnTheDaemonLetsASiblingStartHoldsTheLaunch(t *testing.T) {
	t.Parallel()
	rig, tester, launch := turnAskRig(t)
	if !tester.AskTurn(tester.Claim(), "envoy:own-turn") {
		t.Fatal("premise: the idle tester was refused a turn of its own with no launch in its pod")
	}
	wantLaunchWaits(t, rig, launch, "the tester was let start a turn that has not begun")
	launch.want(t, "while the tester's turn may begin", 1, 0)
	if c := rig.claimOf(claim.RoleTester); c.PodReplacement != (supervise.PodReplacementHold{}) {
		t.Fatalf("the held launch left the tester held for a replacement of its pod (%+v), want its hold released", c.PodReplacement)
	}
	rig.handle(claim.RoleTester, supervise.StreamTurnStart{Claim: rig.tokens[claim.RoleTester]})
	testwait.Returns(t, "the tester's decisions in flight to end", tester.Wait)
	wantLaunchWaits(t, rig, launch, "the tester's turn runs")
	launch.want(t, "while the tester's turn runs", 2, 0)
}

func TestAnAllowedTurnThatNeverBeginsHoldsTheLaunchOnlyForTheBound(t *testing.T) {
	t.Parallel()
	rig, tester, launch := turnAskRig(t)
	if !tester.AskTurn(tester.Claim(), "envoy:own-turn") {
		t.Fatal("premise: the idle tester was refused a turn of its own with no launch in its pod")
	}
	rig.clock.advance(supervise.TurnAskBound - time.Second)
	wantLaunchWaits(t, rig, launch, "a second before the bound")
	rig.clock.advance(time.Second)
	wantLaunchGoes(t, rig, launch, "at the bound, with no turn begun")
	launch.want(t, "once the bound passed", 2, 1)
}

func TestTheSameAskAgainDoesNotStretchTheBound(t *testing.T) {
	t.Parallel()
	rig, tester, launch := turnAskRig(t)
	for i, at := range []time.Duration{0, 40 * time.Second} {
		rig.clock.advance(at)
		if !tester.AskTurn(tester.Claim(), "envoy:own-turn") {
			t.Fatalf("ask %d of the same turn was refused, want it let start again: its first answer may have been lost", i+1)
		}
	}
	rig.clock.advance(supervise.TurnAskBound - 40*time.Second)
	wantLaunchGoes(t, rig, launch, "the bound of the first answer passed, with no turn begun")
}

func TestATurnRefusedUnderTheHoldStartsOnceTheHoldIsReleased(t *testing.T) {
	t.Parallel()
	rig, tester, launch := turnAskRig(t)
	var refused bool
	var hold supervise.PodReplacementHold
	launch.set(func(l *displacementLaunch) {
		l.afterGo = func(context.Context) {
			refused = !tester.AskTurn(tester.Claim(), "envoy:own-turn")
			hold = tester.Claim().PodReplacement
		}
	})
	wantLaunchGoes(t, rig, launch, "the tester runs nothing")
	if !refused || hold == (supervise.PodReplacementHold{}) {
		t.Fatalf("the tester's ask under the launch's hold (%+v) was refused %t, want it refused", hold, refused)
	}
	rig.s.releaseSiblings(rig.ctx, []heldSibling{{token: rig.tokens[claim.RoleTester], hold: hold}})
	rig.awaitPosted(claim.RoleTester)
	testwait.Returns(t, "the tester's decisions in flight to end", tester.Wait)
	starts := 0
	if tester.AskTurn(tester.Claim(), "envoy:own-turn") {
		starts++
		rig.handle(claim.RoleTester, supervise.StreamTurnStart{Claim: rig.tokens[claim.RoleTester]})
		testwait.Returns(t, "the tester's decisions in flight to end", tester.Wait)
	}
	if c := rig.claimOf(claim.RoleTester); starts != 1 || c.State != supervise.StateWorking {
		t.Fatalf("the tester started %d turns once the launch let its hold go and is %s, want one turn, working", starts, c.State)
	}
}
