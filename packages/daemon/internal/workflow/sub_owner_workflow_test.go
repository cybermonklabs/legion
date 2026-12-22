package workflow

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const subOwnerRoot = "LEGION-208"

func seedSubOwnerPlan(t *testing.T, pool *pgxpool.Pool, rows []record.PlanTask, steps []record.PlanStep, binding *record.SubWorkflow) {
	t.Helper()
	seedRecord(t, pool, func(tx pgx.Tx) error {
		ctx, records := t.Context(), record.NewStore()
		for i := range rows {
			rows[i].Issue, rows[i].Generation, rows[i].PlanVersion = subOwnerRoot, 1, 1
			rows[i].BlockID, rows[i].BlockText = "block-"+rows[i].Task, "Do "+rows[i].Task
		}
		for i := range steps {
			steps[i].Issue, steps[i].Generation = subOwnerRoot, 1
		}
		version := record.PlanVersion{Issue: subOwnerRoot, Generation: 1, Version: 1, ArtifactID: "sub-owner-plan", Source: record.PlanSourceOwner, GivenAt: stepClock}
		if err := records.PutPlan(ctx, tx, version, rows, steps); err != nil {
			return err
		}
		if binding != nil {
			return records.PutSubWorkflows(ctx, tx, subOwnerRoot, 1, []record.SubWorkflow{*binding})
		}
		return nil
	})
}

// Before its first run, a sub-owner has no worker to look up by role. Treating it like an ordinary
// role aborts the start at the before-run lookup; treating the planned claim as the previous worker
// starts the run but skips publishing the change in which claim works the step.
func TestTheFirstSubOwnerStartNamesItsPlanClaim(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	issue := stepRoot(t, pool, phase.Admitted)
	seedSlot(t, pool, record.Slot{Issue: issue.Key, Index: 0})
	engine := testEngine(config.DesignGateRootIssues, nil)
	var published []string
	engine.cfg.PublishRoleHolders = func(_ context.Context, _ pgx.Tx, key string, _ time.Time) error {
		published = append(published, key)
		return nil
	}
	seedSubOwnerPlan(t, pool, []record.PlanTask{{Task: "f", Owner: "planner", State: record.TaskWaiting}}, []record.PlanStep{
		{Task: "f", Position: 1, Role: "sub-owner", Agent: "sub-owner-2"},
	}, nil)

	firstStep(t, pool, engine, issue.Key)

	want := agentClaim(t, issue.Key, "sub-owner-2")
	if starts := roleStartsOf(t, pool, issue.Key, claim.RoleSubOwner); len(starts) != 1 || starts[0].PlanTask != "f" || starts[0].Claim != want {
		t.Fatalf("first sub-owner starts = %+v, want one for task f on claim %s", starts, want)
	}
	if len(published) != 1 || published[0] != issue.Key {
		t.Fatalf("role-holder publications = %v, want [%s]", published, issue.Key)
	}
}

// Releasing F's prerequisite allows F and then its part to start. Before that release, the
// part has no needs of its own; it would start if the engine ignored the containment edge.
func TestPartWaitsForItsGroupsStart(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	issue := stepRoot(t, pool, phase.Implementing)
	engine := testEngine(config.DesignGateRootIssues, nil)
	seedSubOwnerPlan(t, pool, []record.PlanTask{
		{Task: "a-part", PartOf: "f", State: record.TaskWaiting},
		{Task: "f", Owner: "planner", State: record.TaskWaiting, Needs: []string{"z-need"}},
		{Task: "z-need", State: record.TaskRunning, Place: stepPlace(1)},
	}, []record.PlanStep{
		{Task: "a-part", Position: 1, Role: "planner", Agent: "planner"},
		{Task: "f", Position: 1, Role: "sub-owner", Agent: "sub-owner"},
		{Task: "z-need", Position: 1, Role: "planner", Agent: "planner-2"},
	}, nil)
	start := func() {
		applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
			stored, err := engine.store.Plan(ctx, tx, issue.Key, issue.Generation)
			if err != nil {
				return err
			}
			return engine.startReady(ctx, tx, issue, stored, TriggerGateOpened, "")
		})
	}
	start()
	assertTask(t, tasksOf(t, pool, engine, issue.Key), "a-part", record.TaskWaiting, record.TaskPlace{})
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return engine.store.MoveTask(t.Context(), tx, storedTaskID(t, tx, engine.store, issue.Key, 1, "z-need"), stepPlace(1), record.TaskDone)
	})
	start()
	rows := tasksOf(t, pool, engine, issue.Key)
	assertTask(t, rows, "f", record.TaskRunning, stepPlace(1))
	assertTask(t, rows, "a-part", record.TaskRunning, stepPlace(1))
}

// A step-less reference records a binding start, not a branch or a step in the parent. The
// neighboring runnable task is the control: the same readiness pass has to start its line.
func TestBoundReferenceStartsWithoutAParentLine(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	issue := stepRoot(t, pool, phase.Implementing)
	engine := testEngine(config.DesignGateRootIssues, nil)
	const child = "LEGION-209"
	seedSubOwnerPlan(t, pool, []record.PlanTask{
		{Task: "f", Owner: "architect", State: record.TaskWaiting},
		{Task: "neighbor", State: record.TaskWaiting},
	}, []record.PlanStep{{Task: "neighbor", Position: 1, Role: "planner", Agent: "planner"}}, &record.SubWorkflow{
		Issue: issue.Key, Generation: issue.Generation, Task: "f", Child: child, Owner: "architect",
	})
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		stored, err := engine.store.Plan(ctx, tx, issue.Key, issue.Generation)
		if err != nil {
			return err
		}
		if err := engine.startReady(ctx, tx, issue, stored, TriggerGateOpened, ""); err != nil {
			return err
		}
		binding, found, err := engine.store.SubWorkflowForTask(ctx, tx, issue.Key, issue.Generation, "f")
		if err != nil {
			return err
		}
		if !found || !binding.Started {
			t.Fatalf("binding after starting F: %+v (found %t); want started", binding, found)
		}
		runs, err := engine.store.OpenRuns(ctx, tx, []string{issue.Key})
		for _, run := range runs {
			if run.Ref.Place().Task == "f" {
				t.Fatalf("reference has an open parent run: %+v", run)
			}
		}
		return err
	})
	rows := tasksOf(t, pool, engine, issue.Key)
	assertTask(t, rows, "f", record.TaskWaiting, record.TaskPlace{})
	assertTask(t, rows, "neighbor", record.TaskRunning, stepPlace(1))
	if rows["f"].Branch != "" {
		t.Fatal("a step-less bound reference was assigned a branch")
	}
	if got := planWrites(t, pool, issue.Key); len(got) != 1 {
		t.Fatalf("promotion with a runnable neighbor queued %d plan records, want one", len(got))
	}
}

func TestAnIssuePublishesItsPlanWhenOnlyItsBoundReferenceStarts(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	issue := stepRoot(t, pool, phase.Admitted)
	engine := testEngine(config.DesignGateRootIssues, nil)
	const child = "LEGION-209"
	seedSubOwnerPlan(t, pool, []record.PlanTask{
		{Task: "f", Owner: "architect", State: record.TaskWaiting},
		{Task: "neighbor", State: record.TaskWaiting, Needs: []string{"f"}},
	}, []record.PlanStep{{Task: "neighbor", Position: 1, Role: "planner", Agent: "planner"}}, &record.SubWorkflow{
		Issue: issue.Key, Generation: issue.Generation, Task: "f", Child: child, Owner: "architect",
	})
	promote := func() {
		t.Helper()
		applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
			stored, err := engine.store.Plan(ctx, tx, issue.Key, issue.Generation)
			if err != nil {
				return err
			}
			if err := engine.startReady(ctx, tx, issue, stored, TriggerGateOpened, ""); err != nil {
				return err
			}
			binding, found, err := engine.store.SubWorkflowForTask(ctx, tx, issue.Key, issue.Generation, "f")
			if err == nil && (!found || !binding.Started) {
				t.Fatalf("binding after first-phase promotion = %+v, want started", binding)
			}
			return err
		})
	}
	promote()
	rows := tasksOf(t, pool, engine, issue.Key)
	assertTask(t, rows, "f", record.TaskWaiting, record.TaskPlace{})
	assertTask(t, rows, "neighbor", record.TaskWaiting, record.TaskPlace{})

	nodes := planWrites(t, pool, issue.Key)
	if len(nodes) != 1 || len(nodes[0].Tasks) != 2 || nodes[0].Tasks[0].ID != "f" ||
		nodes[0].Tasks[0].Issue != child || len(nodes[0].Tasks[0].Steps) != 0 {
		t.Fatalf("first-phase promotion plan records = %+v, want one plan with the step-less f linked to %s", nodes, child)
	}
	promote()
	if got := planWrites(t, pool, issue.Key); len(got) != 1 {
		t.Fatalf("repeated promotion queued %d plan records, want one", len(got))
	}
}

// The caller alone differs between two sign-offs of F. The parent architect must be refused
// before acceptance is written; the same visit takes the sub-owner's sign-off.
func TestOnlyTheSubOwnerCanSignOffItsTask(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	issue := stepRoot(t, pool, phase.Accepting)
	engine := testEngine(config.DesignGateRootIssues, nil)
	seedSubOwnerPlan(t, pool, []record.PlanTask{{Task: "f", Owner: "planner", State: record.TaskRunning, Place: stepPlace(2)}}, []record.PlanStep{
		{Task: "f", Position: 1, Role: "sub-owner", Agent: "sub-owner"},
		{Task: "f", Position: 2, Role: "acceptance", AgentKey: "owner"},
	}, nil)
	by := claim.Token(treeRoleToken(t, issue.Key, claim.RoleArchitect))
	// Open the same acceptance run the route reads before judging the sign-off.
	onTask(t, pool, engine, issue.Key, "f", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		return engine.startStandingStep(ctx, tx, s, taskPull{})
	})
	var entry record.StepEntry
	seedRecord(t, pool, func(tx pgx.Tx) error {
		var err error
		entry, err = engine.store.OpenStep(t.Context(), tx, issue.Key, issue.Generation, "f")
		return err
	})
	fact := intake.SignOff{Issue: issue.Key, Task: "f", By: by, Generation: issue.Generation, Entry: entry}
	judge := func() *intake.Refusal {
		t.Helper()
		var refusal *intake.Refusal
		if err := pgx.BeginTxFunc(t.Context(), pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
			var err error
			refusal, _, err = engine.SignOffRefusal(t.Context(), tx, fact)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return refusal
	}
	if refusal := judge(); refusal == nil || refusal.Code != "SIGN_OFF_NOT_THE_OWNER" || !strings.Contains(refusal.Message, "f") {
		t.Fatalf("the parent architect's sign-off was refused %+v; want SIGN_OFF_NOT_THE_OWNER naming F", refusal)
	}
	apply := func() intake.Result {
		t.Helper()
		result, err := intake.ApplyFact(t.Context(), corePool(pool), "api", "sub-owner-signoff", fact, engine, admissionStub{})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	if result := apply(); result.Refusal == nil || result.Refusal.Code != "SIGN_OFF_NOT_THE_OWNER" || !result.Unspent {
		t.Fatalf("the parent architect's fact returned %+v; want SIGN_OFF_NOT_THE_OWNER without spending the key", result)
	}
	assertTask(t, tasksOf(t, pool, engine, issue.Key), "f", record.TaskRunning, stepPlace(2))
	fact.By = agentClaim(t, issue.Key, "sub-owner")
	if refusal := judge(); refusal != nil {
		t.Fatalf("the same sign-off from the task owner was refused %+v", refusal)
	}
	if result := apply(); result.Refusal != nil || result.Duplicate {
		t.Fatalf("the task owner's fact could not take the unchanged acceptance: %+v", result)
	}
	if row := tasksOf(t, pool, engine, issue.Key)["f"]; row.State == record.TaskRunning && row.Place == stepPlace(2) {
		t.Fatal("the successful sign-off left F at its acceptance")
	}
}

// The same open child holds a sign-off before it is bound as the view of F, but not after.
func TestAnOpenBoundViewDoesNotHoldTheTasksSignOff(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	issue := stepRoot(t, pool, phase.Accepting)
	engine := testEngine(config.DesignGateRootIssues, nil)
	const child = "LEGION-209"
	seedBeneath(t, pool, child, issue.Tree, issue.Key, phase.Implementing, "in_progress")
	seedSubOwnerPlan(t, pool, []record.PlanTask{{Task: "f", Owner: "planner", State: record.TaskRunning, Place: stepPlace(2)}}, []record.PlanStep{
		{Task: "f", Position: 1, Role: "sub-owner", Agent: "sub-owner"},
		{Task: "f", Position: 2, Role: "acceptance", AgentKey: "owner"},
	}, nil)
	judge := func() *intake.Refusal {
		t.Helper()
		var refusal *intake.Refusal
		seedRecord(t, pool, func(tx pgx.Tx) error {
			var err error
			refusal, _, err = engine.coreEvents.JudgeSignOff(t.Context(), tx, issue.Key, "f")
			return err
		})
		return refusal
	}
	if refusal := judge(); refusal == nil || refusal.Code != "SIGNOFF_CHILD_IN_WORKFLOW" {
		t.Fatalf("the open ordinary child gave refusal %+v; want SIGNOFF_CHILD_IN_WORKFLOW", refusal)
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return engine.store.PutSubWorkflowBinding(t.Context(), tx, issue.Key, issue.Generation, "f", child, 1)
	})
	if refusal := judge(); refusal != nil {
		t.Fatalf("the open view still holds F's acceptance: %+v", refusal)
	}
}

// An owner-run retro beside the merge uses the same claim that owned the work. The same retro
// on a task without a sub-owner uses the issue's architect.
func TestRetroBesideMergeUsesTheTaskOwner(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, owner, role string }{
		{"inline owner", "planner", "sub-owner"},
		{"issue owner", "", "planner"},
	} {
		t.Run(test.name, func(t *testing.T) {
			pool := migratedPool(t)
			issue := stepRoot(t, pool, phase.Merging)
			engine := testEngine(config.DesignGateRootIssues, nil)
			seedSubOwnerPlan(t, pool, []record.PlanTask{
				{Task: "f", Owner: test.owner, Needs: []string{"need"}, Merges: true, State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceMerge}},
				{Task: "need", State: record.TaskDone, Place: stepPlace(1)},
			}, []record.PlanStep{
				{Task: "f", Position: 1, Role: test.role, Agent: claim.Agent(test.role)},
				{Task: "need", Position: 1, Role: "planner", Agent: "planner-2"},
			}, nil)
			seedRecord(t, pool, func(tx pgx.Tx) error {
				return engine.store.MarkRunStarted(t.Context(), tx, issue.Key, issue.Generation, issue.Tree, stepClock, true)
			})
			want := claim.Token(treeRoleToken(t, issue.Key, claim.RoleArchitect))
			if test.owner != "" {
				want = agentClaim(t, issue.Key, "sub-owner")
			}
			onTask(t, pool, engine, issue.Key, "f", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
				if !s.walk.RetroBesideMerge {
					t.Fatal("fixture does not have a retro beside the merge")
				}
				_, worker, err := engine.retroAgent(ctx, tx, s)
				if err == nil && worker != want {
					t.Errorf("retro worker = %s, want %s", worker, want)
				}
				return err
			})
		})
	}
}
