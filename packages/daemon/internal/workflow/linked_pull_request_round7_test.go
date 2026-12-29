package workflow

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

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
