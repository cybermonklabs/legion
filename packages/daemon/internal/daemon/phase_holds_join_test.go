package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The answer supervise asks for before it sends a queued task, for an issue whose task stands at
// the join `tester+reviewer` in testing (record.TaskHolds). While both steps run, the tester's and
// the reviewer's tasks hold. Once the tester's step reported (record.Store.ReportJoinedStep) the
// issue stays in testing for the reviewer, and the tester's task, one a provider error took back
// and the ladder would send again among them, holds no longer, while the reviewer's holds. A start
// that brings the tester back names its phase and run alone (a delivery with no id) and holds as
// long as the phase does.
//
// The fault it catches is a task judged by the phase alone (its control: the answer that calls
// record.PhaseHolds for every delivery), under which the tester is sent the testing it has
// reported.
func TestPhaseHoldsDropsATaskOfAJoinsStepThatReported(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	const key = "LEGION-208"
	putOutboxIssue(t, pool, records, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: key, Title: "a join", Phase: phase.Testing, Generation: 2, Status: "testing", Rank: "00000", LastDispatchSeq: 1})
	v := record.PlanVersion{Issue: key, Generation: 2, Version: 0, Source: record.PlanSourceDefault, GivenAt: time.Now().UTC()}
	tasks := []record.PlanTask{{Issue: key, Generation: 2, Task: planwords.DefaultTask, BlockText: "The project's default steps.", StepsByDefault: true,
		State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}}}
	steps := []record.PlanStep{
		{Issue: key, Generation: 2, Task: planwords.DefaultTask, Position: 1, Role: "implementer", Type: planwords.TypeImplementation, Agent: "implementer"},
		{Issue: key, Generation: 2, Task: planwords.DefaultTask, Position: 2, Role: "tester", Type: planwords.TypeTesting, Agent: "tester"},
		{Issue: key, Generation: 2, Task: planwords.DefaultTask, Position: 3, Role: "reviewer", Type: planwords.TypeReview, Agent: "reviewer", Together: true},
		{Issue: key, Generation: 2, Task: planwords.DefaultTask, Position: 4, Role: "acceptance", Type: planwords.TypeReview, AgentKey: "owner"},
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutPlan(ctx, tx, v, tasks, steps)
	}); err != nil {
		t.Fatalf("seed the plan of %s: %v", key, err)
	}
	holds := (&workflowRuntime{pool: pool, records: records}).phaseHolds
	ask := func(role claim.Role, id string) bool {
		t.Helper()
		got, err := holds(ctx, supervise.Claim{Issue: key, Role: role}, supervise.Delivery{ID: id, Phase: phase.Testing, Generation: 2})
		if err != nil {
			t.Fatalf("phaseHolds of %s's delivery %q: %v", role, id, err)
		}
		return got
	}
	for _, role := range []claim.Role{claim.RoleTester, claim.RoleReviewer} {
		if !ask(role, "task") {
			t.Fatalf("%s's task for testing = dropped while both steps of the join run, want it to hold", role)
		}
	}

	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.ReportJoinedStep(ctx, tx, key, 2, planwords.DefaultTask, 2, 0, true)
	}); err != nil {
		t.Fatalf("take the tester's report: %v", err)
	}
	if ask(claim.RoleTester, "task") {
		t.Fatal("the tester's task for testing holds after its step reported, want it dropped: the issue stays in testing for the reviewer")
	}
	if !ask(claim.RoleReviewer, "task") {
		t.Fatal("the reviewer's task for testing is dropped after the tester reported, want it to hold: its step still runs")
	}
	if !ask(claim.RoleTester, "") {
		t.Fatal("a start that brings the tester back for testing is dropped after its step reported, want it judged by the phase alone")
	}
}
