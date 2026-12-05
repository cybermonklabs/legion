package workflow

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The issue's own merge that GitHub made before the run began counts for no leave of that run
// (dispatch://INFRA-5910 D6, v16), also where a link the person removes and adds again records it
// once more (decision dispatch://INFRA-5910/comment/8ab5708d-fe20-45ad-b097-165781bcf5ef: such a
// link is a new link, and its read records what GitHub shows). LEGION-209 starts its run with its
// own #43 open on legion/LEGION-209 and links it. A person sets LEGION-209 done while #43 is open,
// which opens no check, and GitHub then merges #43. A person sets LEGION-209 back to todo: its next
// run clears the merged row, and the read of the link that the clear queues records nothing of
// it. The new run starts its first phase. A person then removes the link of #43 in Dispatch and
// adds it again, and the read of the new link records #43 merged, as GitHub shows it. A person
// sets LEGION-209 done with no merge in the new run: no check opens.
//
// The fault it catches: a leave that counts the issue's own merge whenever GitHub made it
// (checkMergeAtLeave), under which the done opens the check of a merge made before the run began.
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
		MergeSHA: "merge-43", HeadSHA: "head-" + child, MergedAt: merge}))

	r.at(3 * time.Hour)
	r.person(t, child, "todo")
	if issue := issueRecord(t, r.pool, child); issue.Phase != phase.Admitted || issue.Generation != 4 {
		t.Fatalf("premise: %s set back to todo = %+v, want its next run (generation 4) at admitted", child, issue)
	}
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
	if pr := storedPullRequest(t, r.pool, own.Repo, own.Number); pr == nil || pr.State != record.PullRequestMerged {
		t.Fatalf("premise: after the read of the new link of #43 the record holds %+v, want #43 merged: a link added again is a new link, whose read records what GitHub shows", pr)
	}

	r.at(5 * time.Hour)
	r.person(t, child, "done")
	if check := productionCheck(t, r.pool, child); check != nil {
		t.Fatalf("after a person's done on %s's next run, which merged nothing, its check = %+v, want none: GitHub merged #43 at %s, before the run began",
			child, check, merge.Format(time.RFC3339))
	}
}
