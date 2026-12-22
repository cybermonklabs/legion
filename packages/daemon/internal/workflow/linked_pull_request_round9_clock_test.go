package workflow

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A merge event with no merged_at counts in the run. The head's last update is not its merge
// time. The same accepted merge must remain eligible at a leave, also when it is linked rather
// than the issue's own pull request and has no own merge snapshot.
func TestALinkedMergeWithNoMergeTimeOpensItsCheckAtADone(t *testing.T) {
	t.Parallel()
	const child = "LEGION-209"
	r := newRetroRig(t)
	r.root(t, phase.Implementing)
	r.member(t, child, "LEGION-208", phase.Admitted, 43)
	r.runTo(t, child, phase.Merging)
	r.seq++
	mustSpend(t, "the link of "+linkedPR, r.apply("link-6990", linkEvent(t, r.pool, child, "LEGION-208", r.seq, deployLink)))
	mustSpend(t, "the read of "+linkedPR+" open at an older head", r.apply("read-6990", linkRead(child, deployLink.Repo, deployLink.Number, record.PullRequestOpen, "legion/"+child)))

	r.at(time.Hour)
	mustSpend(t, "the merge event without merged_at", r.apply("merge-6990-no-time", deployMerged))
	if pr := storedPullRequest(t, r.pool, deployLink.Repo, deployLink.Number); pr == nil || pr.State != record.PullRequestMerged || !pr.MergedAt.IsZero() {
		t.Fatalf("premise: the event left %+v, want the linked pull request recorded merged without a known merge time", pr)
	}
	r.at(2 * time.Hour)
	r.person(t, child, "done")
	if check := productionCheck(t, r.pool, child); check == nil || check.Repo != deployLink.Repo || check.Number != deployLink.Number || check.MergeSHA != deployMerged.MergeSHA {
		t.Fatalf("after a done with one accepted linked merge and no own merge, check=%+v, want %s at %s; its older head update must not turn the accepted merge into an earlier-run merge", check, linkedPR, deployMerged.MergeSHA)
	}
}
