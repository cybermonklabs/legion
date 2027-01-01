package daemon

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/taskway"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func podlessBreakingRound(t *testing.T) *podUpdateRig {
	t.Helper()
	rig := newPodUpdateRig(t, podUpdateRole{role: claim.RoleImplementer, state: supervise.StateQueued, session: true,
		contract: api.DaemonAPIVersion(), round: podUpdateRound, reasons: roundBreakingDrift, unasked: true})
	rig.drifts(roundBreakingDrift)
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	return rig
}

func TestAReplacementByIssueThatALaunchOvertakesSettlesOneTarget(t *testing.T) {
	t.Parallel()
	rig := podlessBreakingRound(t)
	rig.rt.RoundPodEnds = rig.s.roundPodEndsAtLaunch
	launched := false
	rig.rt.HoldReplaceIssuePod(func() {
		if launched {
			return
		}
		launched = true
		if records := rig.replacementRecords(); records != 1 {
			t.Errorf("the store holds %d records while the replacement by issue waits for the pod's launch turn, want its own", records)
		}
		rig.intoRoundPod(claim.RoleImplementer)
		rig.handle(claim.RoleImplementer, supervise.RequestSpawn{Claim: rig.tokens[claim.RoleImplementer], Exempt: true})
	})
	rig.tick()
	if !launched {
		t.Fatal("the sweep asked for no replacement by issue, so this case proves nothing")
	}
	if asked := rig.byIssueAsks(); len(asked) != 1 || asked[0].Method != "ReplaceIssuePodNoPod" {
		t.Fatalf("the replacement by issue was asked %+v, want one that found the launch's replacement in its place", asked)
	}
	if replaced := rig.rt.CallsOf("ReplaceRoundPodAtLaunch"); len(replaced) != 1 || replaced[0].PodUID != podUpdatePod {
		t.Fatalf("the launch replaced %+v, want the round's pod %s once", replaced, podUpdatePod)
	}
	pod := podOf(rig.claimOf(claim.RoleImplementer).Locator)
	if pod == "" || pod == podUpdatePod {
		t.Fatalf("the launch started the implementer in pod %q, want the pod in place of the round's %s", pod, podUpdatePod)
	}
	rig.registerInto(claim.RoleImplementer, pod)
	rig.awaitSwept(claim.RoleImplementer, "its round to end as the launch's replacement", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	if records := rig.replacementRecords(); records != 0 {
		t.Fatalf("pending records after the launch took the round's pod = %d, want none", records)
	}
}

func TestALaunchThatFailsBeforeSuspensionLetsTheRoundReplaceItsPod(t *testing.T) {
	t.Parallel()
	rig := podlessBreakingRound(t)
	if ends, err := rig.s.roundPodEndsAtLaunch(rig.ctx, rig.tokens[claim.RoleImplementer], podUpdatePod, roundTestRepository); err != nil || !ends {
		t.Fatalf("the launch's reading of the round = %t, %v; want the pod replaced", ends, err)
	}
	if records := rig.replacementRecords(); records != 1 {
		t.Fatalf("the store holds %d records once the launch's reading answered, want the launch's", records)
	}
	rig.awaitSwept(claim.RoleImplementer, "its round to end with the replacement by issue", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	if replaced := rig.issueReplacements(); len(replaced) != 1 || replaced[0].PodUID != podUpdatePod {
		t.Fatalf("the pod was replaced by issue %+v, want the round's pod %s once", replaced, podUpdatePod)
	}
	if records := rig.replacementRecords(); records != 0 {
		t.Fatalf("pending records after the round replaced its pod = %d, want none", records)
	}
}

// A launch into the pod of an update round leaves the pod in place while the launching claim's last run
// ended its process owing the end of a turn there: its launcher keeps that turn's report on the pod's
// disk, and the claim's next run in that pod sends it.
func TestALaunchKeepsThePodWhileItsOwnLastRunOwesTheEndOfATurn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		owes bool
	}{{name: "the last run owes no end", owes: false}, {name: "the last run owes the end of a turn", owes: true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newPodUpdateRig(t, podUpdateRole{role: claim.RoleImplementer, state: supervise.StateQueued, session: true, inPod: true,
				contract: api.DaemonAPIVersion(), round: podUpdateRound, reasons: roundBreakingDrift, unasked: true})
			rig.drifts(roundBreakingDrift)
			rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
			launching := rig.claimOf(claim.RoleImplementer)
			runs := unreadLauncherRuns(nil)
			runs.runs.Ordered(launching.Token, taskway.Run{Generation: launching.Generation, PodUID: podUpdatePod})
			if tc.owes {
				runs.agents.Took(launching.Token, taskway.AgentState{Connection: 1, Generation: launching.Generation, Turn: "turn-1"})
			}
			runs.agents.Took(launching.Token, taskway.AgentState{Connection: 1, Generation: launching.Generation})
			// The run's process ended, and the claim goes on: its next launch is this one.
			runs.Forgot(launching.Token, true)
			rig.s.plan.agentRuns = runs
			ends, err := rig.s.roundPodEndsAtLaunch(rig.ctx, launching.Token, podUpdatePod, roundTestRepository)
			if err != nil || ends == tc.owes {
				t.Fatalf("the launch's reading of the round = %t, %v; want the pod replaced: %t", ends, err, !tc.owes)
			}
		})
	}
}

func TestTwoLaunchesThatDeleteOneRetainedVolumeSettleBothRecords(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
	first := volumeResetTaken(rig, "launch-reset-1", podUpdatePod)
	if err := rig.s.recordLaunchTakes(rig.ctx, first); err != nil {
		t.Fatalf("record the first launch's delete of the Sandbox: %v", err)
	}
	rig.rt.ScriptSuspendedOver(podUpdatePod)
	for range roundSweeps {
		rig.tick()
	}
	if records := rig.replacementRecords(); records != 1 {
		t.Fatalf("the store holds %d records while the Sandbox and its kept volume stand, want the first launch's", records)
	}

	second := volumeResetTaken(rig, "launch-reset-2", "")
	if err := rig.s.recordLaunchTakes(rig.ctx, second); err != nil {
		t.Fatalf("record the second launch's delete of the Sandbox: %v", err)
	}
	rig.rt.ScriptSandboxGone(keptSandboxUID)
	rig.s.tellLaunchTook(rig.ctx, second)
	if records := rig.replacementRecords(); records != 0 {
		t.Fatalf("pending records after the second launch deleted the Sandbox = %d, want none", records)
	}
}

func TestALaunchsVolumeDeletionFinishesTheRoundOfItsLivePod(t *testing.T) {
	t.Parallel()
	rig := podlessBreakingRound(t)
	taken := runtime.TakenPod{Operation: "launch-volume-1", Claim: rig.tokens[claim.RoleImplementer], Issue: podUpdateIssue, PodUID: podUpdatePod,
		Why: "the issue's Sandbox has a disk shape that this launch does not render", Act: runtime.VolumeAct(keptSandboxUID), WithPod: true}
	launched := false
	rig.rt.HoldReplaceIssuePod(func() {
		if launched {
			return
		}
		launched = true
		if err := rig.s.recordLaunchTakes(rig.ctx, taken); err != nil {
			t.Errorf("record the launch's act: %v", err)
		}
		rig.rt.ScriptSuspendedOver(podUpdatePod)
		rig.rt.ScriptSandboxGone(keptSandboxUID)
		rig.s.tellLaunchTook(rig.ctx, taken)
	})
	rig.awaitSwept(claim.RoleImplementer, "its round to end once the launch took its pod", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	if !launched {
		t.Fatal("the sweep asked for no replacement by issue, so this case proves nothing")
	}
	for range roundSweeps {
		rig.tick()
	}
	if records := rig.replacementRecords(); records != 0 {
		t.Fatalf("pending records after the launch deleted the Sandbox and its pod = %d, want none", records)
	}
}

func TestAReplacementThroughAProcessThatALaunchOvertakesSettlesOneTarget(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
	token := rig.tokens[claim.RoleImplementer]
	launched := false
	rig.rt.HoldReplacePod(func() {
		if launched {
			return
		}
		launched = true
		if ends, err := rig.s.roundPodEndsAtLaunch(rig.ctx, token, podUpdatePod, roundTestRepository); err != nil || !ends {
			t.Errorf("the launch's reading of the round = %t, %v; want the pod replaced", ends, err)
		}
		rig.rt.ScriptSuspendedOver(podUpdatePod)
	})
	rig.answerRound(roundBreakingDrift, claim.RoleImplementer)
	testwait.Eventually(t, "the replacement through the process to find the launch's in its place", func() bool {
		if len(rig.rt.CallsOf("ReplacePodNoPod")) > 0 {
			return true
		}
		rig.tick()
		return len(rig.rt.CallsOf("ReplacePodNoPod")) > 0
	})
	rig.displacedInto(claim.RoleImplementer, podUpdateReplacementPod)
	rig.awaitSwept(claim.RoleImplementer, "its round to end as the launch's replacement", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	if records := rig.replacementRecords(); records != 0 {
		t.Fatalf("pending records after the launch replaced the round's pod = %d, want none", records)
	}
}

func TestTwoRecordsOfOneTargetAtOneSweepEndTheRoundOnce(t *testing.T) {
	t.Parallel()
	rig := podlessBreakingRound(t)
	replace := podReplacement{issue: podUpdateIssue, pod: podUpdatePod, round: podUpdateRound, reasons: roundBreakingDrift, by: viaIssue}
	for range 2 {
		if _, ok := rig.s.recordRoundReplacement(rig.ctx, replace); !ok {
			t.Fatal("record the round's replacement")
		}
	}
	rig.rt.ScriptSuspendedOver(podUpdatePod)
	rig.awaitSwept(claim.RoleImplementer, "its round to end as the replacement its records name", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	for range roundSweeps {
		rig.tick()
	}
	if over := loggedLines(t, rig.logs.String(), podUpdateReplacedLine); len(over) != 1 {
		t.Errorf("the round was logged over %d times, want once: %+v", len(over), over)
	}
	if records := rig.replacementRecords(); records != 0 {
		t.Fatalf("pending records after reconciling the same target = %d, want none", records)
	}
}
