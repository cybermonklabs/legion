package workflow

import (
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// seedPlanOfTheReleaseBefore writes the plan of key at generation as a release before this one
// wrote it and as the upgrade leaves it, which drops the columns of its task tree (20261207052831)
// and the round counts (20261217084908):
// one version, given by source (an owner's version 1 of planArtifact by the architect of
// LEGION-208, or the default version 0 with no document and no giver), and one task, waiting at
// no act, with steps, each with the type of its role. The block of the task names its steps where
// stepsByDefault is false, and none where it is true. Each step holds the name of its agent as the
// upgrade names every row it finds (20261128145833, the name record.NameAgents gives), since no
// stored step but the key owner's is left with none.
func seedPlanOfTheReleaseBefore(t *testing.T, pool *pgxpool.Pool, key string, generation uint64, source, task, text string,
	stepsByDefault bool, steps []plan.Step) {
	t.Helper()
	version, artifact, givenBy := 1, planArtifact, treeRoleToken(t, "LEGION-208", claim.RoleArchitect)
	if source == record.PlanSourceDefault {
		version, artifact, givenBy = 0, "", ""
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
			values ($1, $2, $3, $4, $5, $6, $7)`, key, int64(generation), version, source, artifact, givenBy, stepClock); err != nil {
			return err
		}
		if _, err := tx.Exec(t.Context(), `insert into plan_tasks (issue, generation, task, plan_version, block_text, needs,
			merges, steps_by_default, state, stopped_reason, running_kind, position, pass, backward_moves)
			values ($1, $2, $3, $4, $5, '{}', false, $6, 'waiting', '', '', 0, 0, '{}')`,
			key, int64(generation), task, version, text, stepsByDefault); err != nil {
			return err
		}
		named := make([]record.PlanStep, len(steps))
		for i, step := range steps {
			named[i] = record.PlanStep{Issue: key, Generation: generation, Task: task, Position: i + 1, Role: step.Role,
				Type: record.BuiltinDeployment.Roles[step.Role].Type, AgentKey: step.Key}
		}
		for _, step := range record.NameAgents(nil, nil, nil, named) {
			if _, err := tx.Exec(t.Context(), `insert into plan_steps (issue, generation, task, position, role, type, agent_key, agent)
				values ($1, $2, $3, $4, $5, $6, $7, $8)`, key, int64(generation), task, step.Position, step.Role, step.Type, step.AgentKey, step.Agent); err != nil {
				return err
			}
		}
		return nil
	})
}

// A plan a release before this one stored has no document read of it here (no plan given through
// this test's apply wrote it), so the plan in force reads as blocks that name no parent, part or
// owner (heldAsRead, intake.PlanGiven.Held), and it compares as its owner gave it.
//
// Task a of an owner's plan runs at its first step: a version that changes only a's text is taken,
// and a keeps its place and its counts. A version that gives a a parent is taken too, as any
// change of a running task is, and a goes on at its step on its steps with its counts.
//
// The task default, stored as the default steps the issue runs where its owner gave no plan, runs
// its planner: an owner's version whose one task block is default, with three blocks of the
// planner under it, holds the one task default and three elements of it, and it is taken as a
// change of the text of default, which goes on at its step.
func TestAPlanStoredByTheReleaseBeforeComparesAsItWasGiven(t *testing.T) {
	t.Parallel()
	t.Run("an owner's task takes a text alone and a parent", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		apply := applyFacts(t, pool, engine)
		root := stepRoot(t, pool, phase.Admitted)
		key, gen := root.Key, root.Generation
		steps := givenTask(t, "", "implementer", "tester", "reviewer").Steps
		seedPlanOfTheReleaseBefore(t, pool, key, gen, record.PlanSourceOwner, "a", "Build the widget.", false, steps)
		move(t, pool, engine, key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
		before := planStandingOf(t, pool, engine, key, gen)
		if task := before.task(t); task.State != record.TaskRunning || task.Place != (record.TaskPlace{Kind: record.PlaceStep, Position: 1}) {
			t.Fatalf("task a of the release before after its gate opened = %+v, want it running at step 1", task)
		}

		retexted := givenTask(t, "Build the widget, and its manual.", "implementer", "tester", "reviewer")
		mustTake(t, "version 2 with a's text alone changed", apply(planID(key, gen, 2), ownersPlan(t, key, gen, 2, retexted)))
		kept := planStandingOf(t, pool, engine, key, gen)
		if task, was := kept.task(t), before.task(t); task.State != record.TaskRunning || task.Place != was.Place ||
			!sameReturnCounts(task.Counts, was.Counts) || task.BlockText != retexted.Text || !reflect.DeepEqual(kept.plan.Steps, before.plan.Steps) {
			t.Fatalf("task a after version 2 = %+v, want it running at %+v on its steps with version 2's text and its counts", task, was.Place)
		}

		moved := givenTask(t, retexted.Text, "implementer", "tester", "reviewer")
		moved.ParentRef = requirementOne
		mustTake(t, "version 3, a under a parent", apply(planID(key, gen, 3), ownersPlan(t, key, gen, 3, moved)))
		parented := planStandingOf(t, pool, engine, key, gen)
		if task, was := parented.task(t), kept.task(t); task.State != record.TaskRunning || task.Place != was.Place ||
			!sameReturnCounts(task.Counts, was.Counts) || task.PlanVersion != 3 || !reflect.DeepEqual(parented.plan.Steps, kept.plan.Steps) {
			t.Fatalf("task a after version 3 = %+v, want it running at %+v on its steps with its counts, of version 3", task, was.Place)
		}
	})

	t.Run("the default task takes a version that holds the planner's blocks under it", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		apply := applyFacts(t, pool, engine)
		root := stepRoot(t, pool, phase.Admitted)
		key, gen := root.Key, root.Generation
		// The release before's serial default steps, which this release also keeps by default.
		// An already-stored join is independent of the current project's defaults.
		seedPlanOfTheReleaseBefore(t, pool, key, gen, record.PlanSourceDefault, plan.DefaultTask, "The project's default steps.", true,
			[]plan.Step{{Role: "planner"}, {Role: "implementer"}, {Role: "tester"}, {Role: "reviewer"}, {Role: "acceptance", Key: "owner"}})
		move(t, pool, engine, key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
		before := planStandingOf(t, pool, engine, key, gen)
		if task := before.task(t); task.Task != plan.DefaultTask || task.State != record.TaskRunning || before.issue.Phase != phase.Planning {
			t.Fatalf("the default task of the release before after its gate opened = %+v in %s, want default running in planning", task, before.issue.Phase)
		}

		const document = "dispatch://ACME-1/artifact/plan-md"
		blocks := []plan.Block{{ID: plan.DefaultTask, Type: plan.TaskBlockType, Text: "Plan the widget, then build it."}}
		for _, id := range []string{"t1", "t2", "t3"} {
			blocks = append(blocks, plan.Block{ID: id, Type: plan.TaskBlockType, Text: "The planner's " + id + ".",
				Attributes: map[string]string{"parent": document + "#b-default", "serves": requirementOne}})
		}
		given, err := plan.FromBlocks(planArtifact, document, 1, blocks)
		if err != nil {
			t.Fatalf("read version 1 from its blocks: %v", err)
		}
		if len(given.Tasks) != 1 || given.Tasks[0].ID != plan.DefaultTask || len(given.Elements) != 3 {
			t.Fatalf("version 1 holds the tasks %+v and the elements %+v, want default alone and its three elements", given.Tasks, given.Elements)
		}
		fact := ownersPlan(t, key, gen, 1)
		fact.Plan = given
		mustTake(t, "version 1, default with the planner's blocks under it", apply(planID(key, gen, 1), fact))

		after := planStandingOf(t, pool, engine, key, gen)
		task, was := after.task(t), before.task(t)
		if task.Task != plan.DefaultTask || task.State != record.TaskRunning || task.Place != was.Place || task.BlockText != given.Tasks[0].Text ||
			!sameReturnCounts(task.Counts, was.Counts) || !reflect.DeepEqual(after.plan.Steps, before.plan.Steps) {
			t.Fatalf("the task after version 1 = %+v, want default running at %+v on its steps with version 1's text", task, was.Place)
		}
		if !reflect.DeepEqual(after.versions, []string{"0 default", "1 owner"}) || after.issue.Phase != phase.Planning {
			t.Fatalf("after version 1 the versions are %v and %s stands in %s, want the default and version 1, still in planning", after.versions, key, after.issue.Phase)
		}
	})
}
