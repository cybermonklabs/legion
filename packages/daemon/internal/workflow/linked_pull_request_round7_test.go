package workflow

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// What a clear deletes does not come back at a later read either, the boot's among them
// (dispatch://INFRA-5910 D3, v17; decision dispatch://INFRA-5910/comment/512298e9-4147-4624-81b8-6838d96cd4c7).
// LEGION-209 starts its run with its own #43 open on legion/LEGION-209 and links it. A person sets
// LEGION-209 done while #43 is open, which opens no check, and GitHub then merges #43 into main. A
// person sets LEGION-209 back to todo: its work merged, so the todo starts one next change of it
// rather than a new run (dispatch://INFRA-6369 R1; StartNextChange). The change's start clears the
// generation before (record.Store.ClearChangeGeneration), which deletes the merged row, and the
// read of the link that the clear queues records nothing of it and marks the link read. The daemon
// then restarts, and the boot reads the link again and finds #43 merged, as GitHub shows it. A
// person sets LEGION-209 done with no merge in the change: no check opens, at the boot or at the
// done.
//
// The fault it catches: a boot read that records the merged #43 again over a link a clear's read
// marked (record.PullRequestLink.ClearedRead), which a leave that counts the issue's own merge
// whenever GitHub made it (mergesOfRun) takes as the run's, under which the done opens the
// check of a merge made before the run began.
func TestABootReadBringsBackNoClearedMerge(t *testing.T) {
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
	if links := storedLinks(t, r.pool, child); len(links) != 1 || !links[0].ClearedRead {
		t.Fatalf("premise: after the clear's read of #43 the links of %s are %+v, want #43 marked read by the clear's read", child, links)
	}

	r.at(4*time.Hour + 30*time.Minute)
	boot := read
	boot.Cleared = false
	seq := issueRecord(t, r.pool, child).LastDispatchSeq
	mustSpend(t, "the boot", r.apply("boot-after-clear", intake.DaemonBooted{Boot: 1, Links: &intake.BootLinks{
		Issues: map[string]intake.IssueLinks{child: {Seq: seq, Links: []intake.PullRequestLink{own}}},
		Reads:  []intake.PullRequestLinkReadDone{boot}}}))
	if check := productionCheck(t, r.pool, child); check != nil {
		t.Fatalf("after the boot's read of %s's link of #43 its check = %+v, want none: GitHub merged #43 at %s, before the run began",
			child, check, merge.Format(time.RFC3339))
	}

	r.at(5 * time.Hour)
	if issue := issueRecord(t, r.pool, child); InWorkflow(*issue) {
		r.person(t, child, "done")
	}
	if check := productionCheck(t, r.pool, child); check != nil {
		t.Fatalf("after the boot's read of #43 (the record holds %+v) and a person's done on %s's next run, which merged nothing, its check = %+v, want none: GitHub merged #43 at %s, before the run began",
			storedPullRequest(t, r.pool, own.Repo, own.Number), child, check, merge.Format(time.RFC3339))
	}
}
