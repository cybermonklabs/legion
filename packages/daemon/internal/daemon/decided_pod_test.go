package daemon

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const podDriftUnreadLine = "supervise: read whether this issue's pod has drifted"

func TestADecidedPodStandsAndNoSweepOpensASecondRoundOverIt(t *testing.T) {
	t.Parallel()
	rig := podlessBreakingRound(t)
	rig.clockAt(podUpdateBound)
	rig.awaitIssueReplacement("at the bound")
	if pod, read := rig.rt.IssuePod(podUpdateIssue); !read || pod != podUpdatePod {
		t.Fatalf("the runtime holds pod %q, read %t, after the round's decision; want %s standing until the next launch evicts it", pod, read, podUpdatePod)
	}
	records := rig.replacementRecords()
	for range 3 {
		rig.tick()
		rig.s.reconcilePodReplacementHolds(rig.ctx, rig.snapshot())
	}
	if asked := rig.byIssueAsks(); len(asked) != 1 {
		t.Fatalf("the sweeps after the decision asked the runtime %+v, want the one replacement that decided the pod", asked)
	}
	if now := rig.replacementRecords(); now > records {
		t.Fatalf("the sweeps after the decision hold %d replacement records, want no more than the %d of the round that decided the pod", now, records)
	}
	if round := rig.claimOf(claim.RoleImplementer).UpdateRound; round != "" {
		t.Fatalf("a sweep after the decision opened the round %s over the decided pod, want none", round)
	}
	if logs := rig.logs.String(); strings.Contains(logs, podDriftUnreadLine) {
		t.Fatalf("a sweep after the decision could not read the pod's drift, want the decided pod read as decided: %s", logs)
	}
}

func TestTheSweepsBetweenTheDecisionAndTheEvictionKeepAMembersHold(t *testing.T) {
	t.Parallel()
	worker := claim.RoleImplementer
	rig := newPodUpdateRig(t, readyWorker(worker))
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	rig.drifts(podUpdateDrift)
	rig.tick()
	rig.awaitRound(worker, podUpdateRound)
	rig.deliveredInATurn(worker, "outbox:42", "push work 2")
	rig.clockAt(podUpdateBound)
	rig.awaitReplacement(1, "at the bound")
	rig.awaitClaim(worker, "the replacement to finish its round", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	if pod, read := rig.rt.IssuePod(podUpdateIssue); !read || pod != podUpdatePod {
		t.Fatalf("the runtime holds pod %q, read %t, after the round's decision; want %s standing until the next launch evicts it", pod, read, podUpdatePod)
	}
	for range 3 {
		rig.s.reconcilePodReplacementHolds(rig.ctx, rig.snapshot())
		rig.tick()
	}
	if logs := rig.logs.String(); strings.Contains(logs, podDriftUnreadLine) {
		t.Fatalf("a sweep between the decision and the eviction could not read the pod's drift, want the decided pod read as decided: %s", logs)
	}
	rig.dyingTurnEnds(worker, "outbox:42")
	if p := rig.claimOf(worker).Pending; p == nil || p.ID != "outbox:42" {
		t.Fatalf("the sweeps between the round's decision and the eviction released the member's hold, and its turn's end retired its task: %+v", p)
	}
	rig.wantRelaunchedWith(worker, "push work 2")
}
