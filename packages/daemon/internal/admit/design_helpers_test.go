package admit

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// reviewedAt is Dispatch's time of the reviews these tests deliver, and the time a root's design
// they complete was given at.
var reviewedAt = fixedNow.Add(-time.Hour)

// seedDesign completes the design of root at its current generation, as its architect's
// register_plan does: version 1 of the plan, given at at by the architect of root's tree, one
// task waiting on the project's default steps, so the root's first phase is the planner's. A tree
// root's design is complete once a plan stands at its generation (record.Store.PlansGivenAt), and
// that is the moment the line reads it from (record.LineFacts.Designed). The root must be recorded.
func seedDesign(t *testing.T, pool *pgxpool.Pool, root string, at time.Time) {
	t.Helper()
	generation := issue(t, pool, root).Generation
	inTx(t, pool, func(tx pgx.Tx) {
		if err := putDesign(context.Background(), t, tx, root, generation, at); err != nil {
			t.Fatalf("give the plan of %s at generation %d: %v", root, generation, err)
		}
	})
}

// seedDesignAhead gives the plan of root at generation 1 before root is recorded, so that a seed
// of root past admitted (putIssue) places it on that plan, as a run that took its architect's plan
// stands, rather than on the default plan the seed writes where the generation holds none: a plan
// given after such a seed would stand beside that default plan as a second task.
func seedDesignAhead(t *testing.T, pool *pgxpool.Pool, root string) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		if err := putDesign(context.Background(), t, tx, root, 1, reviewedAt); err != nil {
			t.Fatalf("give the plan of %s at generation 1: %v", root, err)
		}
	})
}

// seedDesignIn is seedDesign inside a transaction a caller holds, for a fixture that writes the
// root's own record in that same transaction: it reads the generation the record now holds and
// gives the plan at reviewedAt.
func seedDesignIn(ctx context.Context, tx pgx.Tx, t *testing.T, root string) error {
	t.Helper()
	stored, err := record.NewStore().Issue(ctx, tx, root)
	if err != nil {
		return err
	}
	if stored == nil {
		return fmt.Errorf("give the plan of %s: the record holds no such issue", root)
	}
	return putDesign(ctx, t, tx, root, stored.Generation, reviewedAt)
}

// putDesign writes the plan of root's run at generation, given at at.
func putDesign(ctx context.Context, t *testing.T, tx pgx.Tx, root string, generation uint64, at time.Time) error {
	t.Helper()
	version := record.PlanVersion{Issue: root, Generation: generation, Version: 1, ArtifactID: "plan-" + root, Source: record.PlanSourceOwner,
		GivenBy: architectClaim(t, root), GivenAt: at}
	tasks := []record.PlanTask{{Issue: root, Generation: generation, Task: "a", PlanVersion: 1, BlockText: "Build the widget.",
		StepsByDefault: true, State: record.TaskWaiting}}
	types := []plan.Type{plan.TypePlanning, plan.TypeImplementation, plan.TypeTesting, plan.TypeReview, plan.TypeReview}
	steps := make([]record.PlanStep, len(todaysDefaultRoles))
	for i, role := range todaysDefaultRoles {
		steps[i] = record.PlanStep{Issue: root, Generation: generation, Task: "a", Position: i + 1, Role: role, Type: types[i]}
	}
	steps[len(steps)-1].AgentKey = "owner"
	return record.NewStore().PutPlan(ctx, tx, version, tasks, record.NameAgents(nil, nil, nil, steps))
}

// ownersFirstPlan is register_plan's fact for the first version of root's plan at its current
// generation, as its architect gives it, the fact that completes root's design: one task, which
// names no steps, so it runs the project's default steps and the root's first phase is the
// planner's.
func ownersFirstPlan(t *testing.T, pool *pgxpool.Pool, root string) intake.PlanGiven {
	t.Helper()
	return intake.PlanGiven{Issue: root, Generation: issue(t, pool, root).Generation, GivenBy: architectClaim(t, root),
		Plan: plan.Plan{ArtifactID: "plan-" + root, Version: 1, Tasks: []plan.Task{{ID: "a", Text: "Build the widget."}}}}
}

// givePlan applies ownersFirstPlan as the route of register_plan applies it (applyOwnersCall).
func givePlan(t *testing.T, pool *pgxpool.Pool, admission *Admission, id, root string) {
	t.Helper()
	applyOwnersCall(t, pool, admission, id, ownersFirstPlan(t, pool, root))
}

// seedApproval records approval in the record's cache of Dispatch's approval state
// (record.DesignApproval): which document of a tree root is its design document of a step, and the
// newest version of it a person approved as far as the record has read. A test seeds it to bind a
// document to the root, as the approval seed's read does; the cache starts and holds no work.
func seedApproval(t *testing.T, pool *pgxpool.Pool, approval record.DesignApproval) {
	t.Helper()
	if approval.Step == "" {
		approval.Step = record.DesignStepSpec
	}
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().PutApproval(context.Background(), tx, approval); err != nil {
			t.Fatalf("seed the cached approval of %s: %v", approval.Issue, err)
		}
	})
}

func applyFact(t *testing.T, pool *pgxpool.Pool, admission *Admission, id string, fact intake.Fact) {
	t.Helper()
	if _, err := applyRankedFact(t, context.Background(), pool, "dispatch", id, fact, admission.engine, admission); err != nil {
		t.Fatalf("apply %s: %v", id, err)
	}
}

// issueNotices is every notice of kind the outbox holds for key, in the order it was queued.
func issueNotices(t *testing.T, pool *pgxpool.Pool, key string, kind record.NoticeKind) []record.Notice {
	t.Helper()
	var got []record.Notice
	for _, effect := range effects(t, pool) {
		if notice, ok := effect.payload.(record.Notice); ok && effect.issue == key && notice.Kind == kind {
			got = append(got, notice)
		}
	}
	return got
}
