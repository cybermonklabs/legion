package workflow

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The issue's own merge that GitHub made before the run began counts for no leave of that run
// (dispatch://INFRA-5910 D6, v16), also where a person removes the link and adds it again: such a
// link is a new link, and its read records nothing of a pull request GitHub merged before the run
// began (decision dispatch://INFRA-5910/comment/4247e846-a1ee-4a26-98d5-7ea34578bc64, in place of
// 8ab5708d's "its read records what GitHub shows" for such a pull request). LEGION-209 starts its
// run with its own #43 open on legion/LEGION-209 and links it. A person sets LEGION-209 done while
// #43 is open, which opens no check, and GitHub then merges #43 into main. A person sets LEGION-209
// back to todo: its work merged, so the todo starts one next change of it rather than a new run
// (dispatch://INFRA-6369 R1; StartNextChange). The change's start clears the generation before
// (record.Store.ClearChangeGeneration), which deletes the merged row, and the read of the link that
// the clear queues records nothing of it. The change starts its first phase, which begins its run.
// A person then removes the link of #43 in Dispatch and adds it again, and the read of the new link
// records nothing of #43 either, since GitHub merged it before the change's run began. A person
// sets LEGION-209 done with no merge in the change: no check opens.
//
// The faults it catches: a read of the new link that records the merge GitHub made before the run
// began, and a leave that counts the issue's own merge whenever GitHub made it (mergesOfRun),
// under which the done opens the check of a merge made before the run began.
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
