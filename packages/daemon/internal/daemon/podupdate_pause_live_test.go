package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestALiveRoundKeepsThePodForTheLaunchAPauseOwesWhetherOrNotItKeepsItsSession(t *testing.T) {
	t.Parallel()
	const stopped = pauseStoppedRole
	for _, forgot := range []bool{false, true} {
		name := "with its session"
		if forgot {
			name = "with its session forgotten"
		}
		t.Run(name, func(t *testing.T) {
			rig := newPodUpdateRig(t, suspendedRole(stopped, supervise.SuspendedByReleased), readyWorker(claim.RoleTester))
			rig.recordPause(store.PausePodHoldResumed, stopped)
			rig.drifts(podUpdateDrift)
			token := rig.tokens[stopped]
			hold, holding := holdInRuntime(t)
			if forgot {
				rig.scriptForgottenSession(stopped, hold)
			} else {
				rig.rt.OnResume = hold
			}

			rig.tick()
			rig.awaitAsked(claim.RoleTester, podUpdateRound)
			rig.awaitRound(stopped, podUpdateRound)

			m, _ := rig.sup.Machine(token)
			rig.heldStartUntilHeld(stopped, holding)
			if c := m.View().Claim; c.State != supervise.StateLaunching || c.Locator != nil || (c.Session == "") != forgot {
				t.Fatalf("the %s is %s recording session %q and process %+v, want launching with no process and its session forgotten: %t",
					stopped, c.State, c.Session, c.Locator, forgot)
			}

			rig.signal(claim.RoleTester, "a1b2c3d")
			tester, _ := rig.sup.Machine(rig.tokens[claim.RoleTester])
			for range 3 {
				testwait.Returns(t, "the tester's machine's decisions in flight to end", tester.Wait)
				testwait.Eventually(t, "the tester to be deciding nothing", func() bool { return tester.Deciding() == nil })
				rig.tick()
			}
			if calls := rig.replacements(); len(calls) != 0 {
				t.Fatalf("the pod was replaced %d times while the project's pause owes the %s a launch and no process of it runs in the pod", len(calls), stopped)
			}
		})
	}
}
