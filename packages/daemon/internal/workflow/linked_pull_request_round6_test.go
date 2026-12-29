package workflow

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
)

func TestALinkedMergeOfAnEarlierRunOpensNoCheckWhenTheNextRunLeavesBeforeItsFirstPhase(t *testing.T) {
	t.Parallel()
	const child = "LEGION-209"
	r := newRetroRig(t)
	r.root(t, phase.Implementing)
	r.member(t, child, "LEGION-208", phase.Admitted, 0)
	firstStep(t, r.pool, r.engine, child)
	r.seq++
	mustSpend(t, "the link of "+linkedPR, r.apply("linked-6990", linkEvent(t, r.pool, child, "LEGION-208", r.seq, deployLink)))
	merge := retroOpened.Add(time.Hour)
	r.at(time.Hour + time.Minute)
	read := mergedDeployRead(child, merge, merge.Add(time.Minute))
	mustSpend(t, "the first read of "+linkedPR+", merged", r.apply("read-6990", read))

	r.at(2 * time.Hour)
	r.person(t, child, "backlog")
	r.at(3 * time.Hour)
	r.person(t, child, "todo")
	if issue := issueRecord(t, r.pool, child); issue.Phase != phase.Admitted || issue.Generation != 4 {
		t.Fatalf("premise: %s set back to todo = %+v, want its next run (generation 4) at admitted", child, issue)
	}
	r.at(4 * time.Hour)
	mustSpend(t, "the clear's read of "+linkedPR, r.apply("read-6990-again", clearsRead(t, r.pool, read)))
	if pr := storedPullRequest(t, r.pool, deployLink.Repo, deployLink.Number); pr != nil {
		t.Fatalf("premise: after the clear's read of %s the record holds %+v, want nothing: the clear deleted its merge with the run before", linkedPR, pr)
	}

	r.at(5 * time.Hour)
	r.person(t, child, "backlog")
	if issue := issueRecord(t, r.pool, child); issue.Phase != phase.Done {
		t.Fatalf("premise: after the park before its first phase %s stands in %s, want done", child, issue.Phase)
	}
	r.at(6 * time.Hour)
	r.person(t, child, "done")
	if check := productionCheck(t, r.pool, child); check != nil {
		t.Fatalf("after a person's done on %s's next run, parked before its first phase and merging nothing, its check = %+v, want none: GitHub merged %s at %s, in the run before",
			child, check, linkedPR, merge.Format(time.RFC3339))
	}
}
