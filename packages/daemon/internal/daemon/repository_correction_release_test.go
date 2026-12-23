package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const (
	correctedRepo   = "zeta/tools"
	correctedBranch = "main"
)

func (r *idleRig) podBuiltFrom(repo string) {
	r.rt.ScriptPodRepository(r.token, repo)
}

func (r *idleRig) corrects(t *testing.T, repo, branch string) {
	t.Helper()
	correctRecord(t, r.pool, r.issues, r.issue.Key, repo, branch, time.Now().UTC())
}

// The hold: a pod built from a repository the record no longer holds is not released, however
// idle it is. The release is forced into the window the correction opens — the record has moved
// and no update round is open on the claim yet.
//
// The pod is the update round's to replace (supervision.reconcilePodUpdates, which opens a round
// naming both repositories), and the round asks every worker to push its work before the pod goes.
// The hold is what leaves the pod standing for it.
func TestRepositoryCorrectionHoldsTheIdlePodUntilTheRoundReplacesIt(t *testing.T) {
	t.Parallel()
	rig := newIdleRig(t)
	ctx := context.Background()
	rig.podBuiltFrom(rig.issue.Repo)
	if got := rig.machine.Claim(); got.InPodRound() {
		t.Fatalf("the claim is in the pod round %q, want the window before any round opened", got.UpdateRound)
	}
	rig.corrects(t, correctedRepo, correctedBranch)

	queued := rig.queuedBy(t, func() { rig.w.releaseIdlePod(ctx, rig.issue.Key) })

	if rig.marked(t) {
		t.Fatal("the pass marked a release of a pod of the repository the issue has left: the update round replaces it")
	}
	if len(queued) != 0 {
		t.Fatalf("queued rows = %v, want none: the pod is held, not released", queued)
	}
	records := rig.records(t)
	if len(records.Holds) != 1 || records.Holds[0].Reason != workflow.IdleHoldRepository.String() {
		t.Fatalf("holds = %+v, want the one %s", records.Holds, workflow.IdleHoldRepository)
	}
	rig.drain(t)
	if read, suspended := rig.rt.reads(); len(read) != 0 || suspended != 0 {
		t.Fatalf("workspace reads = %v and Sandbox teardowns = %d, want none of a pod the rule held", read, suspended)
	}
	if got := rig.machine.Claim(); got.State != supervise.StateIdle {
		t.Fatalf("the implementer = %s by %s, want it left idle in the pod the rule held", got.State, got.SuspendedBy)
	}
}
