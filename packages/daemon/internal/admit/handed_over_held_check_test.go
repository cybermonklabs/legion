package admit

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// A child handed over from its tree at the end of that tree's linger carries its merge (readmit's
// carry), and the production check of that merge opens, and starts its first look, when the child
// closes in its own tree (dispatch://INFRA-5910 D6 and the architect's decision of round 4: no
// merge opens a check while the issue is in the workflow, and the issue's leave opens the check of
// the newest merge of its set). LEGION-209, a child of LEGION-208, whose linger has ended, stands
// in merging at generation 1: its own #42 merged, its link of acme/deploy#6990, open, holds its
// close, and no check of #42's merge is open, so the linger's close has none to wait on and the
// child is handed over. The hand-over admits it as its own tree at generation 2, carrying #42.
// Then the link is removed in Dispatch, and the child closes on #42's merge.
//
// The fault it catches: a merge that opens a check while a link holds the close, which the child
// carries over the hand-over at a lower generation, and a leave that then closes it as not run
// (closeCheckOfARunThatLeft: ranAgain, and checksMerge of the carried merge) while openCheck finds
// the check of that same merge closed and opens nothing ("not opened again"); or a close of the
// handed-over child that opens no check of its carried merge. Under either the merge of #42 is
// never checked.
func TestAHandedOverChildsHeldCheckStartsItsFirstLookAtItsClose(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(),
		Linger: time.Hour, Clock: func() time.Time { return fixedNow }, ProductionCheckRole: claim.RoleTester, ProductionCheckBound: 48 * time.Hour}, nil, workflowtest.Core)
	const root, child = "LEGION-208", "LEGION-209"
	// The linger has ended: the hand-over row stands only once it has (workflow's lingerExpired).
	until := fixedNow.Add(-time.Hour)
	parent := root
	inTx(t, pool, func(tx pgx.Tx) {
		records, ctx := record.NewStore(), context.Background()
		for _, put := range []error{
			seedPut(ctx, tx, records, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: testProject,
				Title: root, Phase: phase.Done, Generation: 1, Status: "done", LingerUntil: &until}),
			seedPut(ctx, tx, records, record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: testProject,
				Title: child, Parent: &parent, Phase: phase.Merging, Generation: 1, Status: "retro", Rank: "B", LastDispatchSeq: 1}),
			records.PutPullRequest(ctx, tx, record.PullRequest{Issue: child, Repo: "acme/widgets", Number: 42, Branch: "legion/LEGION-209", Base: "main",
				HeadSHA: "head-42", MergeSHA: "merge-42", Generation: 1, State: record.PullRequestMerged}, record.PullRequestWritePut),
			records.PutPullRequest(ctx, tx, record.PullRequest{Issue: child, Repo: "acme/deploy", Number: 6990, Branch: "fix/deploy", Base: "main",
				HeadSHA: "head-6990", Generation: 1, State: record.PullRequestOpen}, record.PullRequestWritePut),
			records.ReplacePullRequestLinks(ctx, tx, child, []record.PullRequestLink{{Issue: child, Repo: "acme/deploy", Number: 6990}}),
			records.PutHandover(ctx, tx, record.Handover{Issue: child, Tree: root, Generation: 1}),
		} {
			if put != nil {
				t.Fatalf("seed: %v", put)
			}
		}
	})
	readCheck := func() *record.ProductionCheck {
		t.Helper()
		var check *record.ProductionCheck
		inTx(t, pool, func(tx pgx.Tx) {
			var err error
			if check, err = record.NewStore().NewestProductionCheck(context.Background(), tx, child); err != nil {
				t.Fatalf("read the check of %s: %v", child, err)
			}
		})
		return check
	}

	apply(t, pool, admission, "handover", intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo",
		Title: child, Parent: root, Rank: "B", HandedOver: true, DaemonActor: true}, engine)
	handed := issue(t, pool, child)
	if handed.Tree != child || handed.Generation != 2 || handed.Phase != phase.Merging {
		t.Fatalf("premise: the handed-over child = %#v, want its own tree at generation 2 in merging", handed)
	}
	if check := readCheck(); check != nil {
		t.Fatalf("premise: after the hand-over the check of %s = %+v, want none while it is in the workflow", child, check)
	}

	apply(t, pool, admission, "unlinked", intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.updated", Status: handed.Status,
		Title: child, Parent: root, Rank: "B", LinksKnown: true}, engine)
	done := issue(t, pool, child)
	if done.Phase != phase.Verifying {
		t.Fatalf("premise: after the removal of its link %s stands in %s at %s, want verifying on #42's merge", child, done.Phase, done.Status)
	}
	read := intake.CloseChecksRead{Issue: child, Generation: done.Generation, ReadAt: fixedNow.Add(time.Second),
		Answer: &record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: child}}}
	if result, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "outbox", "close-read", read, engine, admission); err != nil || result.Refusal != nil {
		t.Fatalf("apply the read of %s's checks = %+v, %v", child, result.Refusal, err)
	}
	done = issue(t, pool, child)
	check := readCheck()
	if check == nil || !check.Open() || check.Number != 42 || check.MergeSHA != "merge-42" {
		t.Fatalf("after the close of %s the check of #42's merge = %+v, want it open: the carried merge was never checked", child, check)
	}
	runs := 0
	for _, start := range roleStarts(t, pool, child, claim.RoleTester) {
		if start.CheckLook > 0 && record.WhyLookDoesNotHold(&done, check, supervise.CheckLook{Look: start.CheckLook, OpenedAt: start.CheckOpenedAt}, start.LookID) == "" {
			runs++
		}
	}
	if runs == 0 {
		t.Fatalf("after the close of %s no start of the first look of the check of #42's merge is queued that the outbox would run (check %+v)", child, check)
	}
}
