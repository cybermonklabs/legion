package workflow

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestARelinkedMergeOfAnEarlierRunOpensNoCheck(t *testing.T) {
	t.Parallel()
	const child = "LEGION-209"
	r := newRetroRig(t)
	r.root(t, phase.Implementing)
	r.member(t, child, "LEGION-208", phase.Admitted, 43)
	firstStep(t, r.pool, r.engine, child)
	r.seq++
	own := intake.PullRequestLink{Repo: "sjawhar/legion", Number: 43}
	mustSpend(t, "the link of #43", r.apply("linked-43", linkEvent(t, r.pool, child, "LEGION-208", r.seq, own)))
	if pr := storedPullRequest(t, r.pool, own.Repo, own.Number); pr == nil || !pr.Linked || pr.State != record.PullRequestOpen {
		t.Fatalf("premise: #43 is %+v, want it open and linked", pr)
	}

	r.at(time.Hour)
	r.person(t, child, "done")
	if check := productionCheck(t, r.pool, child); check != nil {
		t.Fatalf("premise: after a person's done with #43 open the check of %s = %+v, want none", child, check)
	}
	merge := retroOpened.Add(2 * time.Hour)
	r.at(2 * time.Hour)
	mustSpend(t, "the merge of #43 after the done", r.apply("merged-43", intake.PullRequestMerged{Repo: own.Repo, Number: own.Number,
		MergeSHA: "merge-43", HeadSHA: "head-" + child, Base: "main", MergedAt: merge}))

	r.at(3 * time.Hour)
	r.person(t, child, "todo")
	nextChangeOf43(t, r.pool)
	r.at(4 * time.Hour)
	read := linkRead(child, own.Repo, own.Number, record.PullRequestMerged, "legion/"+child)
	read.HeadSHA, read.MergeSHA, read.MergedAt, read.UpdatedAt = "head-"+child, "merge-43", merge, merge.Add(time.Minute)
	mustSpend(t, "the clear's read of #43", r.apply("read-43-again", clearsRead(t, r.pool, read)))
	if pr := storedPullRequest(t, r.pool, own.Repo, own.Number); pr != nil {
		t.Fatalf("premise: after the clear's read of #43 the record holds %+v, want nothing: the clear deleted its merge with the run before", pr)
	}
	firstStep(t, r.pool, r.engine, child)
	if issue := issueRecord(t, r.pool, child); issue.Phase == phase.Admitted || !InWorkflow(*issue) {
		t.Fatalf("premise: after its first step %s = %+v, want its next run started", child, issue)
	}

	r.at(4*time.Hour + 20*time.Minute)
	r.seq = issueRecord(t, r.pool, child).LastDispatchSeq + 1
	mustSpend(t, "the removal of the link of #43", r.apply("unlinked-43", linkEvent(t, r.pool, child, "LEGION-208", r.seq)))
	r.seq++
	mustSpend(t, "the link of #43 again", r.apply("relinked-43", linkEvent(t, r.pool, child, "LEGION-208", r.seq, own)))
	r.at(4*time.Hour + 30*time.Minute)
	again := read
	again.Cleared = false
	mustSpend(t, "the read of the new link of #43", r.apply("read-43-relinked", again))
	if pr := storedPullRequest(t, r.pool, own.Repo, own.Number); pr != nil {
		t.Fatalf("premise: after the read of the new link of #43 the record holds %+v, want nothing: GitHub merged #43 before the run began", pr)
	}

	r.at(5 * time.Hour)
	r.person(t, child, "done")
	if check := productionCheck(t, r.pool, child); check != nil {
		t.Fatalf("after a person's done on %s's next run, which merged nothing, its check = %+v, want none: GitHub merged #43 at %s, before the run began",
			child, check, merge.Format(time.RFC3339))
	}
}
