package admit

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const (
	finishedRoot = "LEGION-1"
	planning     = "LEGION-2"
	heldTesting  = "LEGION-3"
	inRetro      = "LEGION-4"
	awaiting     = "LEGION-5"
	inAccepting  = "LEGION-6"
	finished     = "LEGION-7"
	parked       = "LEGION-8"
	unstarted    = "LEGION-9"
)

// A merged root's close waits in verifying for the rest of its tree, holding no slot, since
// verifying is past the root's own review (record.KeepsSlot). No child is disturbed, and the
// close comes at the read after the last of them leaves — here the architect parking each — and
// once the production check of the root's generation recorded its pass, which this test seeds as
// the check Legion opens in verifying. That close closes the tree, and nothing is left mid-run
// then. A pull request opened from the root's branch
// while it waits is new work and leaves the merge it waits on standing.
//
// The released child that has never started a phase holds the close too.
func TestAMergedRootWaitsForItsChildrenAndClosesWhenTheLastLeaves(t *testing.T) {
	t.Parallel()
	pool, admission, engine := seedFinishingTree(t)
	if result, err := applyRankedFact(t, context.Background(), pool, "github", "merged", intake.PullRequestMerged{Repo: "acme/widgets", Number: 1, MergeSHA: "merge-1"}, engine, admission); err != nil || result.Refusal != nil {
		t.Fatalf("merge %s = %+v, %v", finishedRoot, result.Refusal, err)
	}
	if got := issue(t, pool, finishedRoot); got.Phase != phase.Verifying {
		t.Fatalf("the merged root = %#v, want it in verifying", got)
	}
	for _, key := range []string{planning, heldTesting, inRetro, awaiting, inAccepting} {
		if got := issue(t, pool, key); got.Generation != 1 || got.Tree != finishedRoot {
			t.Fatalf("%s after its root's merge = %#v, want it untouched in %s's tree", key, got, finishedRoot)
		}
	}
	if result, err := applyRankedFact(t, context.Background(), pool, "github", "follow-up-opened", intake.PullRequestOpened{Repo: "acme/widgets", Number: 2, Branch: "legion/LEGION-1", HeadSHA: "follow-up", UpdatedAt: fixedNow.Add(time.Hour)}, engine, admission); err != nil || result.Refusal != nil {
		t.Fatalf("open a follow-up pull request from %s's branch = %+v, %v", finishedRoot, result.Refusal, err)
	}
	if got := issue(t, pool, finishedRoot); got.Phase != phase.Verifying {
		t.Fatalf("the merged root once a follow-up pull request opened = %#v, want it still in verifying", got)
	}
	inTx(t, pool, func(tx pgx.Tx) {
		pr, err := record.NewStore().PullRequestOnBranch(context.Background(), tx, finishedRoot, claim.IssueBranch(finishedRoot))
		if err != nil || pr == nil || pr.Number != 1 || pr.State != record.PullRequestMerged {
			t.Fatalf("the root's pull request once a follow-up opened = %+v, %v, want #1 merged", pr, err)
		}
	})

	// Every member leaves the root waiting, the unstarted one among them.
	park := func(seq int, key string) {
		t.Helper()
		apply(t, pool, admission, "park-"+key, intake.DispatchIssue{Key: key, ResolvedRepo: "acme/widgets", Seq: int64(seq) + 4, Type: "issue.updated", Status: "backlog", Title: key, Parent: finishedRoot, Rank: "B"}, engine)
	}
	for seq, key := range []string{planning, heldTesting, inRetro, awaiting, inAccepting, unstarted} {
		park(seq, key)
		if got := issue(t, pool, finishedRoot); got.Phase != phase.Verifying {
			t.Fatalf("the root once %s was parked = %#v, want it still waiting in verifying", key, got)
		}
	}
	inTx(t, pool, func(tx pgx.Tx) {
		opened := fixedNow.Truncate(time.Microsecond)
		if err := record.NewStore().PutProductionCheck(context.Background(), tx, record.ProductionCheck{Issue: finishedRoot, Project: "LEGION", Tree: finishedRoot,
			Repo: "acme/widgets", Number: 1, MergeSHA: "merge-1", OpenedAt: opened, BoundAt: opened.Add(time.Hour), Role: claim.RoleTester, Looks: 1,
			ClosedAt: &opened, Outcome: record.CheckRecorded, Generation: 1}); err != nil {
			t.Fatalf("seed the root's recorded production check: %v", err)
		}
	})
	if result, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "outbox", "read", intake.CloseChecksRead{Issue: finishedRoot, Generation: 1, ReadAt: fixedNow.Add(time.Second),
		Answer: &record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: finishedRoot}}}, engine, admission); err != nil || result.Refusal != nil {
		t.Fatalf("read %s's checks = %+v, %v", finishedRoot, result.Refusal, err)
	}
	settleOwedPasses(t, pool, admission)
	if got := issue(t, pool, finishedRoot); got.Phase != phase.Done {
		t.Fatalf("the root at the read after its last child left = %#v, want it done", got)
	}
	assertSlots(t, pool, nil)
}

// roleStarts is each start of role on issue that effects retains, in order.
func roleStarts(t *testing.T, pool *pgxpool.Pool, issue string, role claim.Role) []record.SuperviseRequest {
	t.Helper()
	var starts []record.SuperviseRequest
	for _, effect := range effects(t, pool) {
		if request, ok := effect.payload.(record.SuperviseRequest); ok && effect.issue == issue && request.Op == "start" && request.Role == role {
			starts = append(starts, request)
		}
	}
	return starts
}

// phaseStarts is how many starts of role on issue at phase at the outbox holds.
func phaseStarts(t *testing.T, pool *pgxpool.Pool, issue string, role claim.Role, at phase.Phase) int {
	t.Helper()
	starts := 0
	for _, start := range roleStarts(t, pool, issue, role) {
		if start.Phase == at {
			starts++
		}
	}
	return starts
}

// Parking closes the runtime tree without moving its members to other trees. Reopening the root
// must still be able to resume their work.
func TestARootReopenedAfterItsCloseKeepsItsChildren(t *testing.T) {
	t.Parallel()
	pool, admission, engine := seedFinishingTree(t)
	apply(t, pool, admission, "root-parked", intake.DispatchIssue{Key: finishedRoot, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "backlog", Title: finishedRoot, Rank: "A", HandedOver: true}, engine)
	if closes := superviseOps(t, pool, finishedRoot, "tree_close"); closes == 0 {
		t.Fatalf("parking %s queued no tree close", finishedRoot)
	}
	for _, key := range []string{planning, heldTesting, inRetro, awaiting, inAccepting, finished, parked, unstarted} {
		if got := issue(t, pool, key); got.Tree != finishedRoot || got.Generation != 1 {
			t.Fatalf("%s after the tree closed = %+v, want it in %s at generation 1", key, got, finishedRoot)
		}
	}
	apply(t, pool, admission, "root-closed", intake.DispatchIssue{Key: finishedRoot, ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.closed", Status: "done", Title: finishedRoot, Rank: "A", HandedOver: true}, engine)
	// The root closed with no merge in its record: a person confirmed that its work never merged
	// (D17), so its todo re-admits its tree as today.
	confirmNeverMerged(t, pool, finishedRoot)
	apply(t, pool, admission, "root-reopened", intake.DispatchIssue{Key: finishedRoot, ResolvedRepo: "acme/widgets", Seq: 4, Type: "issue.updated", Status: "todo", Title: finishedRoot, Rank: "A", HandedOver: true}, engine)
	if root := issue(t, pool, finishedRoot); root.Generation != 2 {
		t.Fatalf("the reopened root = %#v, want generation 2", root)
	}
	if got := issue(t, pool, planning); got.Tree != finishedRoot || got.Phase != phase.Planning {
		t.Fatalf("the reopened root's child = %#v, want it still in %s's tree, in planning", got, finishedRoot)
	}
}

func seedFinishingTree(t *testing.T) (*pgxpool.Pool, *Admission, intake.Handler) {
	t.Helper()
	pool := migratedPool(t)
	admission := newAdmission(t, 3, slog.New(slog.NewTextHandler(io.Discard, nil)))
	engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), ProductionCheckRole: claim.RoleTester, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
	seedSlotted(t, pool, finishedRoot, "A")
	parent := finishedRoot
	child := func(key string, at phase.Phase, status string) record.Issue {
		return record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: finishedRoot, Project: testProject, Title: key, Parent: &parent, Phase: at, Generation: 1, Status: status, DispatchStatus: status, Rank: "B", LastDispatchSeq: 3}
	}
	held := child(heldTesting, phase.Held, "testing")
	held.Hold = &record.Hold{From: phase.Testing}
	inTx(t, pool, func(tx pgx.Tx) {
		records, ctx := record.NewStore(), context.Background()
		root, err := records.Issue(ctx, tx, finishedRoot)
		if err != nil {
			t.Fatalf("read root: %v", err)
		}
		root.Phase = phase.Merging
		for _, put := range []error{
			seedPut(ctx, tx, records, *root),
			records.PutPhase(ctx, tx, record.PhaseRow{Issue: finishedRoot, Role: claim.RoleMerger, Claim: "root-merger", HandoffCommit: "head-1", Summary: "READY #1 at head-1"}),
			records.PutPullRequest(ctx, tx, record.PullRequest{Issue: finishedRoot, Repo: "acme/widgets", Number: 1, Branch: "legion/LEGION-1", HeadSHA: "head-1", Generation: 1, State: record.PullRequestOpen}),
			seedPut(ctx, tx, records, child(planning, phase.Planning, "in_progress")),
			seedPut(ctx, tx, records, held),
			seedPut(ctx, tx, records, child(inRetro, phase.Retro, "retro")),
			seedPut(ctx, tx, records, child(awaiting, phase.Merging, "retro")),
			seedPut(ctx, tx, records, child(inAccepting, phase.Accepting, "needs_review")),
			seedPut(ctx, tx, records, child(finished, phase.Done, "done")),
			seedPut(ctx, tx, records, child(parked, phase.Done, "backlog")),
			seedPut(ctx, tx, records, child(unstarted, phase.Admitted, "todo")),
		} {
			if put != nil {
				t.Fatalf("seed: %v", put)
			}
		}
	})
	return pool, admission, engine
}
