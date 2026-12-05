package workflow

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A merge that GitHub made before the run began counts for no leave of that run
// (dispatch://INFRA-5910 D6, v16), also where the run leaves before its first phase and is then set
// done. LEGION-209, a child of the running LEGION-208, starts its run and links acme/deploy#6990,
// which GitHub merges during that run; the first read of the link records the merge. A person moves
// LEGION-209 to the backlog and back to todo: its next run clears the merged row and reads the link
// again, which records the old merge once more. A person then moves it to the backlog before the
// new run starts its first phase, which leaves the record at phase done, and then sets it done: no
// check opens, as on main, where the clear deleted the merge for good.
//
// The fault it catches: a merge counted as the run's wherever the record holds no start of the run
// and the issue stands past admitted (madeInRun: run == nil and !closableAtPhase), under which the
// done after the park opens the check of the run before's merge.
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
	mustSpend(t, "the read of "+linkedPR+" again", r.apply("read-6990-again", read))
	if pr := storedPullRequest(t, r.pool, deployLink.Repo, deployLink.Number); pr == nil || pr.State != record.PullRequestMerged {
		t.Fatalf("premise: after its read again %s is %+v, want it merged", linkedPR, pr)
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

// The issue's own pull request that GitHub merged before the run began counts for no leave of that
// run either (dispatch://INFRA-5910 D6, v16), linked or not (D2). LEGION-209 starts its run with its
// own #43 open on legion/LEGION-209 and links it. A person sets LEGION-209 done while #43 is open,
// which opens no check, and GitHub then merges #43. A person sets LEGION-209 back to todo: its next
// run clears the merged row and reads its links again, which records #43's merge once more, now as
// the own pull request of a run with no plan rows. A person sets it done with no merge in the new
// run: no check opens, as on main, where the clear deleted the merge for good.
//
// The fault it catches: a leave that counts the issue's own merge whenever GitHub made it, on the
// premise that a new generation clears every pull request that is not open (checkMergeAtLeave),
// while the read of a link brings a cleared own merge back, under which the done opens the check of
// a merge made before the run began.
func TestTheOwnMergeOfAnEarlierRunOpensNoCheckInTheNextRun(t *testing.T) {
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
	if pr := storedPullRequest(t, r.pool, own.Repo, own.Number); pr != nil {
		t.Fatalf("premise: after the re-entry #43 is %+v, want its row cleared with the run before", pr)
	}
	r.at(4 * time.Hour)
	read := linkRead(child, own.Repo, own.Number, record.PullRequestMerged, "legion/"+child)
	read.HeadSHA, read.MergeSHA, read.MergedAt, read.UpdatedAt = "head-"+child, "merge-43", merge, merge.Add(time.Minute)
	mustSpend(t, "the read of #43 again", r.apply("read-43-again", read))
	if pr := storedPullRequest(t, r.pool, own.Repo, own.Number); pr == nil || pr.State != record.PullRequestMerged {
		t.Fatalf("premise: after its read again #43 is %+v, want it merged", pr)
	}

	r.at(5 * time.Hour)
	r.person(t, child, "done")
	if check := productionCheck(t, r.pool, child); check != nil {
		t.Fatalf("after a person's done on %s's next run, which merged nothing, its check = %+v, want none: GitHub merged #43 at %s, before the run began",
			child, check, merge.Format(time.RFC3339))
	}
}
