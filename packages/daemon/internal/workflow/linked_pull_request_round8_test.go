package workflow

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A run the record holds no start of, one that leaves before its first phase, counts the issue's
// own merge whenever GitHub made it, as main does (dispatch://INFRA-5910 D6; decision
// dispatch://INFRA-5910/comment/8ab5708d-fe20-45ad-b097-165781bcf5ef: "A run with no start, one that
// left before its first phase, keeps main's rule: its own merge counts"). LEGION-209 stands admitted,
// its run not started, with its own #43 open on legion/LEGION-209. GitHub merges #43, and a person
// sets LEGION-209 done: its production check is of #43's merge.
//
// The fault it catches: a rule that counts the own merge only where the record holds a start of
// the run (madeInRun's own term), under which the done opens no check of the issue's own merge.
func TestTheOwnMergeOfARunWithNoStartOpensItsCheckAtADone(t *testing.T) {
	t.Parallel()
	const child = "LEGION-209"
	r := newRetroRig(t)
	r.root(t, phase.Implementing)
	r.member(t, child, "LEGION-208", phase.Admitted, 43)

	merge := retroOpened.Add(time.Hour)
	r.at(time.Hour)
	mustSpend(t, "the merge of #43 before the run starts", r.apply("merged-43", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 43,
		MergeSHA: "merge-43", HeadSHA: "head-" + child, MergedAt: merge}))
	if pr := storedPullRequest(t, r.pool, "sjawhar/legion", 43); pr == nil || pr.State != record.PullRequestMerged {
		t.Fatalf("premise: after its merge #43 is %+v, want it merged", pr)
	}
	if issue := issueRecord(t, r.pool, child); issue.Phase != phase.Admitted {
		t.Fatalf("premise: after the merge of #43 %s = %+v, want it still admitted, its run not started", child, issue)
	}

	r.at(2 * time.Hour)
	r.person(t, child, "done")
	if check := productionCheck(t, r.pool, child); check == nil || check.Number != 43 || check.MergeSHA != "merge-43" {
		t.Fatalf("after a person's done on %s, whose run has no start, its check = %+v, want the check of its own #43 at merge-43", child, check)
	}
}
