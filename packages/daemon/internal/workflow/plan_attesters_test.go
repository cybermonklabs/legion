package workflow

import (
	"context"
	"reflect"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// The plan node written at the gate's opening of a run that takes task attestations carries the
// attesters that run's completions will require: the run's start writes its mode before the node
// is written (arrive's markRunStarted, then writePlanOn), so the node reads it. In the plan a
// `implementer reviewer` and b `tester`, b needing a, a is attested by its own reviewer and b's
// tester, and b by no step. A run of legacy mode writes none (TestThePlanNodeHoldsEachTask).
func TestThePlanNodeAtTheGateOfAnAttestingRunNamesItsAttesters(t *testing.T) {
	t.Parallel()
	pool, engine := attestationPool(t), returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer", "reviewer"}, state: record.TaskWaiting},
		planTask{id: "b", steps: []string{"tester"}, agents: []claim.Agent{"tester"}, needs: []string{"a"}, attests: []string{"a"}, state: record.TaskWaiting})

	firstStep(t, pool, engine, root.Key)
	assertAttestationRun(t, pool, root.Key, root.Generation)

	nodes := planWrites(t, pool, root.Key)
	if len(nodes) != 1 || len(nodes[0].Tasks) != 2 {
		t.Fatalf("the plan nodes of %s at its gate's opening = %+v, want one node of tasks a and b", root.Key, nodes)
	}
	want := map[string][]record.PlanAttester{"a": {{Task: "a", Place: 2}, {Task: "b", Place: 1}}, "b": {}}
	for _, task := range nodes[0].Tasks {
		if task.Attesters == nil || !reflect.DeepEqual(*task.Attesters, want[task.ID]) {
			t.Errorf("task %s of the node carries attesters %v, want %v", task.ID, task.Attesters, want[task.ID])
		}
	}
}

// The plan node carries each task's attesters as the run's stored plan answers them
// (record.StoredPlan.PlanAttesters), every task of the node with a list of its own, [] for a task
// no step attests in a run that takes task attestations. A run that takes none, or has no stored
// plan, writes no attesters, which Dispatch reads as not recorded and its check refuses: an empty
// list there would read as none required and let its pull requests through with no attestation.
// The lists are copies, so a later change to one never reaches another.
func TestThePlanNodeCarriesEachTasksAttesters(t *testing.T) {
	t.Parallel()
	issue := record.Issue{Key: "LEGION-208", Generation: 1}
	stored := &record.StoredPlan{TaskAttestations: true, Tasks: []record.PlanTask{{Task: "a"}, {Task: "c", Needs: []string{"a"}, Attests: []string{"a"}}},
		Steps: map[string][]record.PlanStep{
			"a": {{Position: 1, Role: "implementer", Type: "implementation"}, {Position: 2, Role: "reviewer", Type: "review"}},
			"c": {{Position: 1, Role: "tester", Type: "testing"}},
		}}

	walks := walksOf(issue.Key, stored)
	written := planNode(issue, walks, stored)
	want := [][]record.PlanAttester{{{Task: "a", Place: 2}, {Task: "c", Place: 1}}, {}}
	if len(written.Tasks) != len(want) {
		t.Fatalf("plan node has %d tasks, want %d", len(written.Tasks), len(want))
	}
	for i, task := range written.Tasks {
		if task.Attesters == nil || !reflect.DeepEqual(*task.Attesters, want[i]) {
			t.Fatalf("task %s of the node carries attesters %v, want %v", task.ID, task.Attesters, want[i])
		}
	}
	(*written.Tasks[0].Attesters)[0].Place = 9
	again := planNode(issue, walks, stored)
	if got := again.Tasks[0].Attesters; got == nil || !reflect.DeepEqual(*got, want[0]) {
		t.Fatalf("a change to one node's attesters reached the next: %v, want %v", got, want[0])
	}

	legacy := *stored
	legacy.TaskAttestations = false
	for _, plan := range []*record.StoredPlan{&legacy, nil} {
		written := planNode(issue, walks, plan)
		if len(written.Tasks) != len(want) {
			t.Fatalf("unattested plan node has %d tasks, want %d", len(written.Tasks), len(want))
		}
		for _, task := range written.Tasks {
			if task.Attesters != nil {
				t.Errorf("task %s of a run that takes no task attestations (stored plan %v) carries attesters %v, want none, not recorded",
					task.ID, plan != nil, *task.Attesters)
			}
		}
	}
}

func TestAttesterChecksJoinedWorkWhileAnotherInputIsBackInImplementation(t *testing.T) {
	t.Parallel()
	pool := attestationPool(t)
	engine := returnEngine()
	issue := stepRoot(t, pool, phase.Testing)
	seedRunningPlan(t, pool, issue.Key, issue.Generation, 2, "implementer:k", "tester:k", "reviewer")
	seedRunClaim(t, pool, issue.Key, claim.RoleImplementer, issue.Generation, string(supervise.StateReady), "", "keyed-session")
	ctx := t.Context()
	seedRecord(t, pool, func(tx pgx.Tx) error {
		if err := engine.store.MarkRunStarted(ctx, tx, issue.Key, issue.Generation, issue.Tree, stepClock, true); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update plan_steps set agent = 'implementer'
			where issue = $1 and generation = $2 and task = 'a' and agent_key = 'k'`, issue.Key, int64(issue.Generation)); err != nil {
			return err
		}
		_, err := engine.store.StartRun(ctx, tx, storedTaskID(t, tx, engine.store, issue.Key, issue.Generation, "a"), stepPlace(1),
			record.RunStart{Claim: claim.Token(treeRoleToken(t, issue.Key, claim.RoleImplementer)), StartedAt: stepClock,
				Record: func(ref record.StepRef) record.StepRecord {
					return record.StepRecord{ID: StepID(issue.Key, issue.Generation, ref.Place(), ref.Starts()),
						Task: "a", Step: 1, Kind: record.PlaceStep, Generation: issue.Generation,
						Role: "implementer", Type: "implementation", StartedAt: new(stepClock)}
				}})
		return err
	})
	var checked []string
	engine.cfg.CompareAttesterHistory = func(_ context.Context, _ ghrepo.Repository, h record.AttesterHistory) (bool, error) {
		checked = h.Inputs
		// The comparison has found the candidate's implementation below
		// the task's base, at the previously joined head of the returned input.
		return slices.Contains(h.Inputs, headEarlier), nil
	}
	var assigned claim.Agent
	err := intake.TransactSettling(ctx, testpg.ForProject(pool), "prepare the returned-input test", nil, func(ctx context.Context, tx pgx.Tx, _ func(context.Context, pgx.Tx) error) error {
		s, err := engine.scopeOf(ctx, tx, issue, "a")
		if err != nil {
			return err
		}
		s.walk.Place = stepPlace(2)
		step, ok := s.walk.stepAt(s.walk.Place)
		if !ok || !s.plan.MayReplaceAttester(step) || step.AgentName() != "implementer" {
			t.Fatalf("invalid control premise: the named tester did not share the implementation claim: %+v", step)
		}
		s.plan.Tasks[0].Needs = []string{"returned", "ready"}
		s.plan.Tasks[0].Attests = []string{"returned", "ready"}
		s.plan.Tasks[0].JoinedInputs = map[string]string{"returned": headEarlier, "read:a": headThree}
		s.plan.Tasks = append(s.plan.Tasks,
			record.PlanTask{Task: "returned", State: record.TaskRunning},
			record.PlanTask{Task: "ready", State: record.TaskPassed, PassedHead: headOne})
		s.plan.Steps["returned"] = []record.PlanStep{{Role: "implementer", Type: "implementation", Position: 1}}
		s.plan.Steps["ready"] = []record.PlanStep{{Role: "implementer", Type: "implementation", Position: 1}}
		pull := taskPull{row: &record.PullRequest{State: record.PullRequestOpen, HeadSHA: headTwo, Base: "stack-base"}}
		if err := engine.assignIndependentAttester(ctx, tx, &s, &pull, record.OwnerImplementationReport{}); err != nil {
			return err
		}
		step, _ = s.walk.stepAt(s.walk.Place)
		assigned = step.IndependentAgent
		return nil
	})
	if err != nil || assigned == "" || !slices.Equal(checked, []string{headOne, headEarlier}) {
		t.Fatalf("attestation with a returned input: compared %v, assigned %q, error %v; want both input heads and a fresh agent", checked, assigned, err)
	}
}

func TestNamedInputAtAnEarlyReviewKeepsANonAuthor(t *testing.T) {
	t.Parallel()
	testNamedAttesterHistory(t, true, false)
}

func TestNamedAttesterDoesNotReadOtherNeeds(t *testing.T) {
	t.Parallel()
	testNamedAttesterHistory(t, false, true)
}

func testNamedAttesterHistory(t *testing.T, beforeImplementation, needsAuthorWork bool) {
	t.Helper()
	pool := attestationPool(t)
	engine := returnEngine()
	issue := stepRoot(t, pool, phase.Step)
	steps := []string{"reviewer:k"}
	agents := []claim.Agent{"implementer"}
	needs := []string{"b"}
	if beforeImplementation {
		steps = append(steps, "implementer", "reviewer")
		agents = append(agents, "implementer-2", "reviewer")
	}
	if needsAuthorWork {
		needs = append(needs, "a")
	}
	seedTasks(t, pool, issue.Key, issue.Generation,
		planTask{id: "a", steps: []string{"implementer:k"}, agents: []claim.Agent{"implementer"}, state: record.TaskPassed},
		planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-3"}, state: record.TaskPassed},
		planTask{id: "c", steps: steps, agents: agents, needs: needs, attests: []string{"b"}, state: record.TaskRunning, place: stepPlace(1)})
	const session = "keyed-session"
	token := claim.Token(treeRoleToken(t, issue.Key, claim.RoleImplementer))
	seedRunClaim(t, pool, issue.Key, claim.RoleImplementer, issue.Generation, string(supervise.StateReady), "", session)
	ctx := t.Context()
	seedRecord(t, pool, func(tx pgx.Tx) error {
		if err := engine.store.MarkRunStarted(ctx, tx, issue.Key, issue.Generation, issue.Tree, stepClock, true); err != nil {
			return err
		}
		if beforeImplementation {
			if _, err := tx.Exec(ctx, `update plan_steps set role = 'critic'
				where issue = $1 and generation = $2 and task = 'c' and position = 1`, issue.Key, int64(issue.Generation)); err != nil {
				return err
			}
		}
		_, err := engine.store.StartRun(ctx, tx, storedTaskID(t, tx, engine.store, issue.Key, issue.Generation, "a"), stepPlace(1),
			record.RunStart{Claim: token, StartedAt: stepClock, Record: func(ref record.StepRef) record.StepRecord {
				return record.StepRecord{ID: StepID(issue.Key, issue.Generation, ref.Place(), ref.Starts()), Task: "a", Step: 1,
					Kind: record.PlaceStep, Generation: issue.Generation, Role: "implementer", Type: "implementation", StartedAt: new(stepClock)}
			}})
		return err
	})
	var checked []string
	engine.cfg.CompareAttesterHistory = func(_ context.Context, _ ghrepo.Repository, h record.AttesterHistory) (bool, error) {
		if h.Session != session {
			t.Fatalf("author check used session %q, want %q", h.Session, session)
		}
		checked = slices.Concat(h.Heads, h.Inputs)
		return slices.Contains(checked, "head-a"), nil
	}
	var independent claim.Agent
	err := intake.TransactSettling(ctx, testpg.ForProject(pool), "prepare a named review", nil, func(ctx context.Context, tx pgx.Tx, _ func(context.Context, pgx.Tx) error) error {
		scope, err := engine.scopeOf(ctx, tx, issue, "c")
		if err != nil {
			return err
		}
		scope.walk.Place = stepPlace(1)
		step, ok := scope.walk.stepAt(scope.walk.Place)
		if !ok || step.AgentName() != "implementer" || !slices.Equal(scope.plan.AttestedInputs("c", 1), []string{"b"}) {
			t.Fatalf("test premise: C must review only B with A's key, got %+v", step)
		}
		if err := engine.assignIndependentAttester(ctx, tx, &scope, &taskPull{}, record.OwnerImplementationReport{}); err != nil {
			return err
		}
		step, _ = scope.walk.stepAt(scope.walk.Place)
		independent = step.IndependentAgent
		return nil
	})
	if err != nil || !slices.Equal(checked, []string{"head-b"}) || independent != "" {
		t.Fatalf("C checked %v and assigned independent agent %q, error %v; want only B's head and the original keyed agent", checked, independent, err)
	}
}
