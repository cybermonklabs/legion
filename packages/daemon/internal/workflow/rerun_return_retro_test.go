package workflow

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A task leaves its merge when the workflow core returns it from there: its stale review step runs
// again in place at the merge (INFRA-3570 S3), and a request for changes of that rerun returns the
// work to implementing (the core's settleRound, Q2), a move back the engine counts through its door
// for the core's moves back (RecordPass) and enters through EnterStep. That move out of merging ends
// the open retro beside the merge of the run stopped, as a return, as the engine's own move back out
// of merging does (transition, endRetroBesideMerge, record.RetroEndReturn): the run_retros row ends
// stopped by the return, and the retro's step row ends stopped with no rating. LEGION-208 walks
// `implementer reviewer` into its merge, approved at headOne (approvedAtItsMerge), which opens the
// retro beside the merge; a head move with new work at the merge resets the approval and runs the
// reviewer again at step 2 (moveHeadAtMerge); the reviewer completes at headTwo, and a person with
// write access requests changes there.
//
// The fault it catches is a move the core makes out of merging that leaves the retro beside the merge
// open (its control: RecordPass without the end of that retro, the code before this test's fix, under
// which the run's retro is still open after the return).
func TestARerunsRequestForChangesThatReturnsTheTaskFromItsMergeEndsTheRetroBesideIt(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	r := approvedAtItsMerge(t, key)
	if row, found := runRetroOf(t, r.pool, key, 1); !found || !row.open() {
		t.Fatalf("premise: the run_retros row of %s run 1 at its merge = %+v (found %t), want the retro beside the merge open", key, row, found)
	}
	moveHeadAtMerge(t, r)
	stale := taskOf(t, r.pool, r.engine, key)
	if stale.Place.Kind != record.PlaceMerge || len(stale.Reruns) != 1 || stale.Reruns[0] != 2 || reviewerRunAt(t, r, key, 2) != "open" {
		t.Fatalf("premise: after the head move task a is at %+v with reruns %v, want it at its merge with the reviewer rerunning at step 2",
			stale.Place, stale.Reruns)
	}

	r.at(2 * time.Hour)
	complete(t, r.pool, r.engine, "rerun-review", intake.HandoffComplete{Generation: 1, Issue: key, Role: claim.RoleReviewer,
		Claim: wakeTokenOf(t, key, claim.RoleReviewer), Summary: "reviewed again", Commit: headTwo, HandoffRecord: "review-2", HandoffVersion: 1})
	back := lastOutboxID(t, r.pool)
	if result := r.apply("rerun-changes-requested", intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 900001,
		State: "changes_requested", CommitID: headTwo, HeadSHA: headTwo, Author: "a-person", AuthorCanWrite: true,
		SubmittedAt: r.engine.Now()}); result.Refusal != nil {
		t.Fatalf("the request for changes was refused: %+v", result.Refusal)
	}
	assertWalksAt(t, r.pool, r.engine, key, phase.Implementing, stepPlace(1))
	if got := taskOf(t, r.pool, r.engine, key).Reruns; len(got) != 0 {
		t.Fatalf("premise: the task the core returned from its merge keeps reruns %v, want none", got)
	}

	row, found := runRetroOf(t, r.pool, key, 1)
	if !found || row.open() || row.ended == nil || row.outcome != record.RetroOutcomeStopped || row.endedBy != record.RetroEndReturn {
		t.Fatalf("the run_retros row after the core's return out of the merge = %+v (found %t), want ended stopped by %q", row, found, record.RetroEndReturn)
	}
	if starts, ends, rated := retroStepsSince(t, r.pool, key, back); len(starts) != 0 || len(ends) != 1 || resultOf(ends[0]) != string(ResultStopped) || len(rated) != 0 {
		t.Fatalf("the retro's step records at the return: starts %+v, ends %+v, ratings %+v; want one stopped end and no rating", starts, ends, rated)
	}
}
