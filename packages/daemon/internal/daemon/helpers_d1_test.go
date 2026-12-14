package daemon

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan" // the package's own `plan` type holds the bare name
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// servedBlock is the block of a root's spec that the news rigs' members serve, and the block their
// change sets name as changed: a holder is told only of a change to a block its task's `serves`
// cites (the daemon's holderReach).
const servedBlock = "r2"

// servesOf is the `serves` of a task that serves block of root's spec, as a plan block writes it.
func servesOf(root, block string) []string {
	return []string{dispatch.DocumentRef(root, true, "") + "#b-" + block}
}

// standsOnPlanRows says whether an issue at at stands on plan rows, where SeedAt writes the default
// plan for a generation that has none (recordtest.SeedAt): every phase but admitted, awaiting_person
// and done.
func standsOnPlanRows(at phase.Phase) bool {
	return at != phase.Admitted && at != phase.AwaitingPerson && at != phase.Done
}

// putServingPlan writes the plan of issue's generation that SeedAt would write for it, the project's
// default steps as one task waiting at no act, with that task serving serves, so its holder is told
// of a change to a block serves cites. SeedAt then places the issue in it. A generation that holds a
// plan already keeps it, as SeedAt keeps it, so a rig can record a member again in another phase.
func putServingPlan(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue, serves []string) error {
	var given bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from issue_plans where issue = $1 and generation = $2)`,
		issue.Key, int64(issue.Generation)).Scan(&given); err != nil || given {
		return err
	}
	steps := slices.Clone(record.TodaysSteps)
	for i := range steps {
		steps[i].Issue, steps[i].Generation = issue.Key, issue.Generation
	}
	version := record.PlanVersion{Issue: issue.Key, Generation: issue.Generation, Source: record.PlanSourceDefault,
		GivenAt: time.Now().UTC().Truncate(time.Microsecond)}
	task := record.PlanTask{Issue: issue.Key, Generation: issue.Generation, Task: stepplan.DefaultTask,
		BlockText: "The project's default steps.", Serves: serves, StepsByDefault: true, State: record.TaskWaiting}
	return records.PutPlan(ctx, tx, version, []record.PlanTask{task}, record.NameAgents(nil, nil, nil, steps))
}

// serveInRun gives every task of issue's plan at the generation it stands in serves, as an owner's
// plan for that run would: a run's first step that finds no owner's plan writes the project's
// default steps, which serve nothing (workflow's takeFirstPlan), so a rig member's later run would
// hear no news without it.
func serveInRun(t *testing.T, pool *store.Pool, issue string, serves []string) {
	t.Helper()
	tag, err := pool.Exec(context.Background(), `update plan_tasks set serves = $2 from issues
		where plan_tasks.issue = $1 and issues.key = $1 and plan_tasks.generation = issues.generation`, issue, serves)
	if err != nil || tag.RowsAffected() == 0 {
		t.Fatalf("give the tasks of %s's run serves %v: %v (%d rows)", issue, serves, err, tag.RowsAffected())
	}
}

// putOutboxApproval records approval: the record's cache of one design document of a tree root and
// the newest version of it a person approved.
func putOutboxApproval(t *testing.T, pool *store.Pool, records record.Store, approval record.DesignApproval) {
	t.Helper()
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutApproval(ctx, tx, approval)
	}); err != nil {
		t.Fatalf("put the approval record of %s's %s: %v", approval.Issue, approval.Step, err)
	}
}

// putOutboxTold records what issue's holder took of its tree's approved design.
func putOutboxTold(t *testing.T, pool *store.Pool, records record.Store, issue string, versions map[record.DesignStep]int) {
	t.Helper()
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.RaiseTold(context.Background(), tx, issue, record.AudienceHolder, "", raisedTo(versions), time.Now().UTC())
	}); err != nil {
		t.Fatalf("record what %s's holder took: %v", issue, err)
	}
}

// releasedMergerOf creates the merger's claim on issue as an idle release left it: suspended with
// the source `released`, its session intact, and nothing but a wake to bring its pod back. The
// claim's row goes into trees too, the store the runner reads, as a daemon's supervisor writes the
// row of every claim it holds (supervisor.Create, store.Store.AdmitClaim): a delivery wake takes
// nothing for a claim the record holds no row of (store.Store.TakeDeliveryWake), and the rig's
// supervisor writes its claims to a store of its own (outboxClaimStore).
func releasedMergerOf(t *testing.T, sup *supervisor, trees *store.Store, issue string) *supervise.Machine {
	t.Helper()
	machine, _, err := sup.Create(context.Background(), supervise.Claim{Token: mustClaimToken(t, issue, claim.RoleMerger),
		Project: "legion", Tree: issue, Issue: issue, Role: claim.RoleMerger, Generation: 1, ServingGeneration: 1,
		State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByReleased,
		Session: "ses-merger", SessionFile: t.TempDir() + "/session.jsonl"}, "")
	if err != nil {
		t.Fatalf("create the released merger's claim on %s: %v", issue, err)
	}
	if held := machine.Claim(); !held.Released() {
		t.Fatalf("the merger of %s is %s by %s, want it released", issue, held.State, held.SuspendedBy)
	}
	if err := trees.PutClaim(context.Background(), machine.Claim()); err != nil {
		t.Fatalf("record the released merger's claim on %s: %v", issue, err)
	}
	return machine
}
