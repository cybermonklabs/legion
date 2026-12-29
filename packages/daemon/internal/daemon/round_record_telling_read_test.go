package daemon

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func TestTheNoticeOfOneActTellsAnOlderReadThatFoundWorkOverANewerOneThatFailed(t *testing.T) {
	t.Parallel()
	rig := podlessBreakingRound(t)
	taken := movedFacetTaken(rig, "launch-pod-1", runtime.WorkspaceWork{Head: passedOverHead, Commits: []string{launchReadCommit}, Count: 1}, nil)
	if err := rig.s.recordLaunchTakes(rig.ctx, taken); err != nil {
		t.Fatalf("record the launch's act: %v", err)
	}
	rig.recordRoundOverAFailedRead()

	next := rig.restart()
	next.rt.ScriptSuspendedOver(podUpdatePod)
	next.rt.ScriptIssuePod(podUpdateIssue, "")
	next.awaitSwept(claim.RoleImplementer, "its round to end as the replacement its records name", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	next.wantToldOnceNaming("after the restart, from the older read, which found the commit", launchReadCommit)
	if records := next.replacementRecords(); records != 0 {
		t.Fatalf("the store holds %d records once the notice is queued, want none", records)
	}
}

const keepingDriftTold = "The round was over a drift that the roles can keep working under. The read that the round made found nothing that is not on a branch at origin, so the round replaced the pod. The read that this notice tells of was made for another act on the same pod."

func TestARoundOverADriftTheRolesKeepWorkingUnderTellsAnotherActsReadThatFoundWork(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, podUpdateRole{role: claim.RoleImplementer, state: supervise.StateQueued, session: true,
		contract: api.DaemonAPIVersion(), round: podUpdateRound, reasons: podUpdateDrift, unasked: true})
	rig.drifts(podUpdateDrift)
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	rig.rt.ScriptWorkspaceWork(podUpdateIssue, roundClean)
	taken := movedFacetTaken(rig, "launch-pod-1", runtime.WorkspaceWork{Head: passedOverHead, Commits: []string{launchReadCommit}, Count: 1}, nil)
	if err := rig.s.recordLaunchTakes(rig.ctx, taken); err != nil {
		t.Fatalf("record the launch's act: %v", err)
	}
	read := workspaceRead{round: podUpdateRound, by: viaIssue, at: rig.clock.Now(), work: roundClean}
	if _, ok := rig.s.recordRoundReplacement(rig.ctx, podUpdateIssue, podUpdateRound, podUpdatePod, podUpdateDrift, read); !ok {
		t.Fatal("record the round's replacement by issue")
	}

	next := rig.restart()
	next.rt.ScriptSuspendedOver(podUpdatePod)
	next.rt.ScriptIssuePod(podUpdateIssue, "")
	next.awaitSwept(claim.RoleImplementer, "its round to end as the replacement its records name", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	next.wantToldOnceNaming("after the restart, from the launch's read, which found the commit", launchReadCommit)
	reason := next.architectNotices(record.WorkspaceTakenNotice)[0].Reason
	if !strings.Contains(reason, keepingDriftTold) || strings.Contains(reason, "breaks the pod") {
		t.Fatalf("the architect was told %q, want the round's notice of a drift the roles can keep working under, which says that the read it tells of is another act's on the same pod and names no drift that breaks the pod", reason)
	}
	if records := next.replacementRecords(); records != 0 {
		t.Fatalf("the store holds %d records once the notice is queued, want none", records)
	}
}
