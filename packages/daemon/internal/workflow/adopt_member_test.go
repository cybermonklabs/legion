package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

func TestAnAdoptedHeldMemberRunsItsHeldTaskAgainWhereItStands(t *testing.T) {
	t.Parallel()
	const closedRoot, member, generation = "LEGION-500", "LEGION-501", 3
	pool := migratedPool(t)
	live := seedAdmittedTree(t, pool, 1)
	seedAt(t, pool, record.Issue{Key: closedRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: closedRoot, Project: "LEGION", Title: "Closed root", Phase: phase.Done, Generation: generation, Status: record.DoneStatus, Rank: "W"}, phase.Done)
	parent := closedRoot
	adopted := record.Issue{Key: member, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: closedRoot, Project: "LEGION", Title: "Closed tree's member", Parent: &parent, Phase: phase.Held,
		Hold: &record.Hold{From: phase.Reviewing, Reason: record.HoldEscalated}, Generation: generation, Status: "in_progress", Rank: "X"}
	seedIssue(t, pool, adopted)
	seedTasks(t, pool, member, generation,
		planTask{id: "a", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer", "reviewer"}, state: record.TaskRunning, place: stepPlace(2)})
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		return recordtest.SeedHeldTask(t.Context(), tx, storedTaskID(t, tx, records, member, generation, "a"), record.HoldEscalated)
	})

	engine := testEngine(config.DesignGateRootIssues, nil)
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		return engine.AdoptMember(ctx, tx, adopted, live, intake.AdoptedChild{Issue: member, Parent: live.Key})
	})

	var left *record.StoredPlan
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		left, err = engine.store.Plan(ctx, tx, member, generation)
		return err
	})
	if left == nil || len(left.Tasks) != 1 {
		t.Fatalf("the plan of %s at generation %d = %+v, want its one task", member, generation, left)
	}
	if task := left.Tasks[0]; task.State != record.TaskRunning || task.Place != stepPlace(2) || task.HoldReason != "" {
		t.Fatalf("task a of the run %s left is %s at %+v for %q, want it running at step 2 with no hold reason", member, task.State, task.Place, task.HoldReason)
	}
}
