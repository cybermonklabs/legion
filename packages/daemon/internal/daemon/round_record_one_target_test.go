package daemon

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const launchReadCommit = "5a7c9e1b3d5f7a9c8c2e4a6b0d1f3e5a7c9b1d3f"

func podlessBreakingRound(t *testing.T) *podUpdateRig {
	t.Helper()
	rig := newPodUpdateRig(t, podUpdateRole{role: claim.RoleImplementer, state: supervise.StateSuspended, session: true,
		contract: api.DaemonAPIVersion(), suspendedBy: supervise.SuspendedByDaemon, round: podUpdateRound, reasons: roundBreakingDrift, unasked: true})
	rig.drifts(roundBreakingDrift)
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	rig.rt.ScriptWorkspaceWork(podUpdateIssue, roundUnpushed)
	return rig
}

func TestAReplacementByIssueThatALaunchsReplacementOvertookTellsTheArchitectOnce(t *testing.T) {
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
		rig.rt.ScriptWorkspaceWork(podUpdateIssue, runtime.WorkspaceWork{Head: passedOverHead, Commits: []string{launchReadCommit}, Count: 1})
		rig.intoRoundPod(claim.RoleImplementer)
		rig.handle(claim.RoleImplementer, supervise.RequestResume{Claim: rig.tokens[claim.RoleImplementer], By: supervise.SuspendedByOperator})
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
	rig.wantToldOnceNaming("once the launch replaced the round's pod, told from the launcher's read at the launch", launchReadCommit)
	if records := rig.replacementRecords(); records != 0 {
		t.Fatalf("the store holds %d records of the round's pod once its notice is queued, want none", records)
	}
}

func TestALaunchThatFailedBeforeItsSuspensionLeavesOneNoticeOfTheReplacement(t *testing.T) {
	t.Parallel()
	rig := podlessBreakingRound(t)
	if ends, err := rig.s.roundPodEndsAtLaunch(rig.ctx, rig.tokens[claim.RoleImplementer], podUpdatePod); err != nil || !ends {
		t.Fatalf("the launch's reading of the round = %t, %v; want the pod replaced", ends, err)
	}
	if records := rig.replacementRecords(); records != 1 {
		t.Fatalf("the store holds %d records once the launch's reading answered, want the launch's", records)
	}
	rig.awaitSwept(claim.RoleImplementer, "its round to end with the replacement by issue", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	if replaced := rig.issueReplacements(); len(replaced) != 1 || replaced[0].PodUID != podUpdatePod {
		t.Fatalf("the pod was replaced by issue %+v, want the round's pod %s once", replaced, podUpdatePod)
	}
	rig.wantToldOnce("once the replacement by issue took the pod whose launch had failed")
	if records := rig.replacementRecords(); records != 0 {
		t.Fatalf("the store holds %d records of the round's pod once its notice is queued, want none", records)
	}
}

func TestTwoLaunchesThatDeleteOneKeptVolumeTellTheArchitectOnce(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
	first := volumeResetTaken(rig, "launch-reset-1", podUpdatePod)
	first.Work, first.Err = roundUnpushed, nil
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
	rig.wantToldOnceNaming("once the second launch deleted the Sandbox", keptSandboxUID)
	if records := rig.replacementRecords(); records != 0 {
		t.Fatalf("the store holds %d records of the Sandbox once its notice is queued, want none", records)
	}
}

// The Legion reviewer's Important 1 on #5285 at acda4d1e: a launch whose act deletes the issue's
// Sandbox and the kept volume it owns (runtime.VolumeAct), over a live pod of that Sandbox, takes
// the pod with the volume. A replacement by issue has recorded its own act on that pod and waits
// for the pod's launch turn, which the launch holds; the launch records its act, takes the pod and
// the Sandbox, and tells the architect. The replacement by issue then finds the pod taken. The
// architect is told once, by the launch, which says what was taken; the round's record of the pod
// tells nothing more.
func TestALaunchsVolumeActOverTheLivePodOfARoundsRecordTellsTheArchitectOnce(t *testing.T) {
	t.Parallel()
	rig := podlessBreakingRound(t)
	taken := runtime.TakenPod{Operation: "launch-volume-1", Claim: rig.tokens[claim.RoleImplementer], Issue: podUpdateIssue, PodUID: podUpdatePod,
		Why: "the issue's Sandbox has a disk shape that this launch does not render", Act: runtime.VolumeAct(keptSandboxUID), WithPod: true,
		Work: runtime.WorkspaceWork{Head: passedOverHead, Commits: []string{launchReadCommit}, Count: 1}}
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
	told := rig.architectNotices(record.WorkspaceTakenNotice)
	if len(told) != 1 || !strings.Contains(told[0].Reason, "deleted the Sandbox") || !strings.Contains(told[0].Reason, launchReadCommit) {
		t.Fatalf("the architect was told %+v, want one workspace-taken notice, the launch's, naming the Sandbox it deleted and the commit %s its read found",
			told, launchReadCommit)
	}
	if records := rig.replacementRecords(); records != 0 {
		t.Fatalf("the store holds %d records once the notice is queued, want none", records)
	}
}

// The Legion reviewer's Important 2 on #5285 at acda4d1e: the replacement through a process has
// recorded its act over a read that found nothing and waits for the pod's launch turn. The
// implementer's process has committed in that wait, and a launch of it into the round's pod reads
// the commit, replaces the pod as the round's own replacement and records its act. The replacement
// through the process then finds the pod taken and asks no last word. The round ends as the
// launch's replacement, and the architect is told once of the commit the launch's read found.
func TestAReplacementThroughAProcessThatALaunchOvertookTellsTheLaunchsRead(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
	rig.rt.ScriptWorkspaceWork(podUpdateIssue, roundClean)
	token := rig.tokens[claim.RoleImplementer]
	launched := false
	rig.rt.HoldReplacePod(func() {
		if launched {
			return
		}
		launched = true
		rig.rt.ScriptWorkspaceWork(podUpdateIssue, roundUnpushed)
		if ends, err := rig.s.roundPodEndsAtLaunch(rig.ctx, token, podUpdatePod); err != nil || !ends {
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
	rig.wantToldOnceNaming("once the launch replaced the round's pod, told from the launch's read", passedOverCommit)
	if records := rig.replacementRecords(); records != 0 {
		t.Fatalf("the store holds %d records of the round's pod once its notice is queued, want none", records)
	}
}

// The Legion reviewer's Important 3 on #5285 at acda4d1e: two records of one target stand at one
// sweep, each written over a read of its own before the act that took the pod. The sweep finishes
// the target once: the round ends once, on one "the round is over" line, and the architect is told
// once, from the newer read: both reads found work, and of reads that weigh the same the newest
// tells (tellingRecord).
func TestTwoRecordsOfOneTargetAtOneSweepEndTheRoundOnceFromTheNewerRead(t *testing.T) {
	t.Parallel()
	rig := podlessBreakingRound(t)
	for _, work := range []runtime.WorkspaceWork{
		{Head: passedOverHead, Commits: []string{launchReadCommit}, Count: 1},
		roundUnpushed,
	} {
		read := workspaceRead{round: podUpdateRound, by: viaIssue, at: rig.clock.Now(), work: work}
		if _, err := rig.s.recordRoundReplacement(rig.ctx, podUpdateIssue, podUpdateRound, podUpdatePod, roundBreakingDrift, read); err != nil {
			t.Fatalf("record the round's replacement: %v", err)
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
	told := rig.architectNotices(record.WorkspaceTakenNotice)
	if len(told) != 1 || !strings.Contains(told[0].Reason, passedOverCommit) || strings.Contains(told[0].Reason, launchReadCommit) {
		t.Fatalf("the architect was told %+v, want one workspace-taken notice naming the newer read's commit %s and not the older's %s",
			told, passedOverCommit, launchReadCommit)
	}
	if records := rig.replacementRecords(); records != 0 {
		t.Fatalf("the store holds %d records once the notice is queued, want none", records)
	}
}
