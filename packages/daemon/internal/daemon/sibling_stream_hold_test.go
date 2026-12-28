package daemon

import (
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestALaunchWaitsWhileARestoredIdleSiblingsAgentIsInATurnTheDaemonDidNotSee(t *testing.T) {
	t.Parallel()
	rig, _, launch := turnAskRig(t)
	agent := rig.workers[claim.RoleTester]
	agent.SetStreaming(true)
	wantLaunchWaits(t, rig, launch, "the restored tester's agent is in a turn that began while the daemon restarted")
	agent.SetStreaming(false)
	agent.FailGetState(errors.New("the shim does not answer"))
	wantLaunchWaits(t, rig, launch, "the restored tester's agent does not say whether it is in a turn")
	agent.FailGetState(nil)
	wantLaunchGoes(t, rig, launch, "the restored tester's agent says it is in no turn")
	launch.want(t, "once the tester's agent is in no turn", 3, 1)
}

func TestASiblingsAgentThatDoesNotAnswerHoldsTheLaunchOnlyForTheBound(t *testing.T) {
	t.Parallel()
	rig, _, launch := turnAskRig(t)
	rig.clock.advance(0)
	rig.workers[claim.RoleTester].FailGetState(errors.New("the shim does not answer"))
	wantLaunchWaits(t, rig, launch, "the tester's agent first does not answer")
	rig.clock.advance(supervise.TurnAskBound - time.Second)
	wantLaunchWaits(t, rig, launch, "a second before the bound")
	rig.clock.advance(time.Second)
	wantLaunchGoes(t, rig, launch, "the tester's agent has not answered for the bound")
}

func TestASilenceSeenLongBeforeDoesNotShortenTheBoundOfANewOne(t *testing.T) {
	t.Parallel()
	rig, _, launch := turnAskRig(t)
	rig.clock.advance(0)
	rig.workers[claim.RoleTester].FailGetState(errors.New("the shim does not answer"))
	wantLaunchWaits(t, rig, launch, "the tester's agent first does not answer")
	rig.clock.advance(2 * supervise.TurnAskBound)
	wantLaunchWaits(t, rig, launch, "the tester's agent does not answer two bounds after the launch last asked")
	rig.clock.advance(supervise.TurnAskBound - time.Second)
	wantLaunchWaits(t, rig, launch, "a second before the bound of the new silence")
	rig.clock.advance(time.Second)
	wantLaunchGoes(t, rig, launch, "the tester's agent has not answered for the bound of the new silence")
}

func TestASiblingWithNoSessionDoesNotHoldTheLaunch(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, heldStartRole(claim.RoleImplementer),
		podUpdateRole{role: claim.RoleTester, state: supervise.StateReady, inPod: true, contract: api.DaemonAPIVersion()})
	rig.reportsNothingRunning(claim.RoleTester)
	if _, connected := rig.conns.Conn(rig.tokens[claim.RoleTester]); connected {
		t.Fatal("premise: the tester has a connection to its agent")
	}
	launch := newDisplacementLaunch(rig, claim.RoleImplementer, true)
	launch.generation = rig.claimOf(claim.RoleImplementer).Generation + 1
	wantLaunchGoes(t, rig, launch, "the tester has no session to say whether it is in a turn")
}
