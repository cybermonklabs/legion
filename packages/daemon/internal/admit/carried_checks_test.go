package admit

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The tree a linger hands a child of over in these tests (dispatch://INFRA-3320, R2 and R8): the
// old root LEGION-208, done and lingering, and LEGION-209, the child the hand-over makes a root of
// its own.
const (
	carryRoot  = "LEGION-208"
	carryChild = "LEGION-209"
)

// seedCarry records the old root done and lingering, its child mid-merge in its tree with the
// hand-over fence that the linger's expiry wrote, and then what child writes of the child.
func seedCarry(t *testing.T, pool *pgxpool.Pool, child func(context.Context, pgx.Tx, *record.Postgres) error) {
	t.Helper()
	until := fixedNow.Add(time.Hour)
	parent := carryRoot
	inTx(t, pool, func(tx pgx.Tx) {
		ctx, records := context.Background(), record.NewStore()
		puts := []error{
			seedPut(ctx, tx, records, record.Issue{Key: carryRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Tree: carryRoot, Project: testProject, Title: carryRoot, Phase: phase.Done, Generation: 1, Status: "done", LingerUntil: &until}),
			seedPut(ctx, tx, records, record.Issue{Key: carryChild, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Tree: carryRoot, Project: testProject, Title: carryChild, Parent: &parent, Phase: phase.Merging, Generation: 1, Status: "retro",
				Rank: "B", LastDispatchSeq: 1}),
			records.PutPullRequest(ctx, tx, record.PullRequest{Issue: carryChild, Repo: "acme/widgets", Number: 42, Branch: "legion/" + carryChild,
				HeadSHA: "head-42", Generation: 1, State: record.PullRequestOpen}),
			records.PutHandover(ctx, tx, record.Handover{Issue: carryChild, Tree: carryRoot, Generation: 1}),
		}
		if child != nil {
			puts = append(puts, child(ctx, tx, records))
		}
		for _, put := range puts {
			if put != nil {
				t.Fatalf("seed the lingering tree: %v", put)
			}
		}
	})
}

// handOver applies the daemon's own todo of the child, which the linger's hand-over writes, and
// fails the test unless the child became a root of its own at generation 2.
func handOver(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
	t.Helper()
	apply(t, pool, admission, "handover", intake.DispatchIssue{Key: carryChild, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
		Status: "todo", Title: carryChild, Parent: carryRoot, Rank: "B", HandedOver: true, DaemonActor: true}, admission.engine)
	if got := issue(t, pool, carryChild); got.Tree != carryChild || got.Generation != 2 {
		t.Fatalf("the handed-over child = %#v, want its own tree at generation 2", got)
	}
}

// A carried hand-over moves all checks of its run, including a recorded pass and a closed
// not_run that still holds the close. A generation-zero check belongs to no carried run.
func TestACarriedHandOverKeepsItsOpenProductionChecksInTheClose(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 1)
	opened := fixedNow.Add(-time.Minute).Truncate(time.Microsecond)
	merge := record.Merge{Number: 42, SHA: "carried-merge", Base: "main", Repo: "acme/widgets", MergedAt: opened}
	seedCarry(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		issue, err := records.Issue(ctx, tx, carryChild)
		if err != nil {
			return err
		}
		issue.Status = "testing"
		if err := seedIssueAt(ctx, tx, records, *issue, phase.Verifying); err != nil {
			return err
		}
		if _, err := records.PutMergeSnapshot(ctx, tx, carryChild, merge); err != nil {
			return err
		}
		for i, generation := range []uint64{1, 1, 1, 0, 1} {
			check := record.ProductionCheck{Issue: carryChild, Project: testProject, Tree: carryRoot, Generation: generation,
				Repo: merge.Repo, Number: merge.Number + i, MergeSHA: merge.SHA, Role: claim.RoleTester,
				OpenedAt: opened.Add(time.Duration(i) * time.Second), BoundAt: opened.Add(time.Hour), Looks: 1, LookOpen: true}
			if i != 0 {
				check.MergeSHA = "earlier-merge"
			}
			if i == 2 {
				check.ClosedAt, check.Outcome, check.LookOpen = &opened, record.CheckRecorded, false
			}
			if i == 4 {
				check.ClosedAt, check.Outcome, check.LookOpen = &opened, record.CheckNotRun, false
			}
			if err := records.PutProductionCheck(ctx, tx, check); err != nil {
				return err
			}
		}
		return nil
	})
	handOver(t, pool, admission)
	admitted := issue(t, pool, carryChild)
	if admitted.Phase != phase.Verifying || admitted.Merge.SHA != merge.SHA {
		t.Fatalf("carried issue = %+v, want to retain verifying and its merge", admitted)
	}
	inTx(t, pool, func(tx pgx.Tx) {
		ctx, records := t.Context(), record.NewStore()
		checks, err := records.ProductionChecksOf(ctx, tx, carryChild, admitted.Generation)
		if err != nil {
			t.Fatal(err)
		}
		if len(checks) != 4 || !checks[0].OpenedAt.Equal(opened) || checks[0].Tree != carryChild || checks[1].Tree != carryChild {
			t.Fatalf("checks of the carried generation = %+v, want all four checks in the new tree", checks)
		}
		for _, c := range checks[:2] {
			if !c.Open() || !c.LookOpen || c.Looks != 1 {
				t.Fatalf("carried check = %+v, want look 1 still open", c)
			}
		}
		facts := record.CloseFacts{Merge: admitted.Merge, Generation: admitted.Generation, Production: checks, ProductionOn: true}
		wait := record.CloseWaitOf(facts)
		if wait.Production != record.ProductionOpen {
			t.Fatalf("production term = %q, want the carried checks to hold the close", wait.Production)
		}
		for i, outcome := range map[int]record.CheckOutcome{2: record.CheckRecorded, 4: record.CheckNotRun} {
			closed, err := records.ProductionCheckAt(ctx, tx, carryChild, opened.Add(time.Duration(i)*time.Second))
			if err != nil || closed == nil || closed.Generation != admitted.Generation || closed.Outcome != outcome || closed.Tree != carryChild {
				t.Fatalf("closed check at opening %d = %+v, %v, want %s in the carried generation", i, closed, err, outcome)
			}
		}
		for i := range facts.Production[:2] {
			facts.Production[i].ClosedAt, facts.Production[i].Outcome = &opened, record.CheckRecorded
		}
		if wait := record.CloseWaitOf(facts); wait.Production != record.ProductionNotRun {
			t.Fatalf("production term after both open checks pass = %q, want the carried not_run to hold", wait.Production)
		}
		facts.Production[3].Outcome = record.CheckRecorded
		if wait := record.CloseWaitOf(facts); wait.Production != "" {
			t.Fatalf("production term after the carried not_run also passes = %q, want no production hold", wait.Production)
		}
		legacy, err := records.ProductionCheckAt(ctx, tx, carryChild, opened.Add(3*time.Second))
		if err != nil || legacy == nil || legacy.Generation != 0 || legacy.Tree != carryRoot {
			t.Fatalf("unbound legacy check = %+v, %v, want it unchanged", legacy, err)
		}
	})
}
