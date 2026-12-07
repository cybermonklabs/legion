package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// claimRuleKey is the issue of TestEveryReaderOfAStepsClaimAnswersOneToken.
const claimRuleKey = "LEGION-208"

// claimRuleSteps is the steps of tasks a, b and c of claimRuleKey: a step with no key named for its
// role (a's implementer), a numbered second agent of that role (b's implementer-2), the key owner's
// acceptance (b's), an agent of a key named for no role (c's impl-x) and a step the plan's write
// gave no name (c's tester).
func claimRuleSteps() map[string][]record.PlanStep {
	return map[string][]record.PlanStep{
		"a": {{Task: "a", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"}},
		"b": {
			{Task: "b", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer-2"},
			{Task: "b", Position: 2, Role: "acceptance", Type: "review", AgentKey: "owner"},
		},
		"c": {
			{Task: "c", Position: 1, Role: "implementer", Type: "implementation", AgentKey: "x", Agent: "impl-x"},
			{Task: "c", Position: 2, Role: "tester", Type: "testing"},
		},
	}
}

// claimRuleRow is the row of the read of an issue's running steps (pods.RunningColumn) of the task
// of step at place, which the plan step step works, where claims go by task as byTask says.
func claimRuleRow(place record.TaskPlace, step record.PlanStep, byTask bool) pods.RunningRow {
	return pods.RunningRow{Task: step.Task, Kind: place.Kind, Position: place.Position, Role: step.Role, Key: step.AgentKey,
		Agent: string(step.Agent), At: step.Position, ByTask: byTask}
}

// claimRuleReads is the claim each reader of the claim a step runs on answers for the step of w's
// task at place, whose plan step is step, on issue of plan stored with phases rows rows: the
// workflow's claim before entry (stepRunsOn, record.PlaceClaim), its worker read with the task's
// own row (ScopeWorker, record.StepWorkerAt), the worker of the running step
// (record.StepWorkerOfRunning), and the claim named by agentOf (record.PlaceAgents).
// The owner's step uses the issue's own architect (record.OwnerClaim).
func claimRuleReads(t *testing.T, issue record.Issue, stored *record.StoredPlan, w Walk, place record.TaskPlace, step record.PlanStep,
	rows []record.PhaseRow) map[string]claim.Token {
	t.Helper()
	issue.ClaimsByTask = w.ClaimsByTask
	running := record.RunningOf(issue, true, []pods.RunningRow{claimRuleRow(place, step, w.ClaimsByTask)})
	if len(running) != 1 {
		t.Fatalf("the running steps of the row of task %s at %+v = %+v, want one", w.Task, place, running)
	}
	role := running[0].Role
	reads := map[string]claim.Token{}
	var err error
	if reads["stepRunsOn"], err = stepRunsOn(issue, w, place, role); err != nil {
		t.Fatalf("stepRunsOn: %v", err)
	}
	s, err := scopeOfStepOn(issue, stored, running[0])
	if err != nil {
		t.Fatalf("scopeOfStepOn: %v", err)
	}
	if reads["ScopeWorker"], err = ScopeWorker(s, role, rows); err != nil {
		t.Fatalf("ScopeWorker: %v", err)
	}
	if reads["record.StepWorkerOfRunning"], err = record.StepWorkerOfRunning(issue.Project, issue.Key, running[0], rows); err != nil {
		t.Fatalf("record.StepWorkerOfRunning: %v", err)
	}
	if agent := agentOf(w, place); agent != "" {
		reads["agentOf"], err = claim.AgentToken(issue.Project, issue.Key, agent)
	} else {
		reads["agentOf"], _, err = record.OwnerClaim(issue, nil, "")
	}
	if err != nil {
		t.Fatalf("the claim of the place's agent: %v", err)
	}
	return reads
}

// Where claims go by task (a plan of several tasks), every reader of the claim a step runs on
// answers one token for each step (claimRuleReads): the claim before entry (stepRunsOn); the
// worker the start names (ScopeWorker); the worker of a running step outside the workflow
// (record.StepWorkerOfRunning); and the claim named by agentOf (record.PlaceAgents).
// On LEGION-208's plan of tasks a, b and c (claimRuleSteps), c needing
// both and so holding the retro, the implementer's phases row names b's implementer-2, whose entry
// came last: a's implementer runs on the implementer's own claim, b's implementer-2 and c's impl-x
// on their names' claims, c's retro on impl-x's, the step of its last implementation, b's
// acceptance on the issue's own architect's and c's tester, which the plan's write gave no name, on
// the tester's own. Where claims do not go by task, task c alone, no answer is the claim of the
// step's agent: c's impl-x step runs on the implementer's own claim (stepRunsOn). Both worker
// readers ignore b's unrelated row and use c's missing-row claim. A matching c row remains
// authoritative for the worker readers.
//
// The fault it catches is a multi-task key using its role's own claim rather than its stored
// name's claim. Control: remove `byTask ||` from PlanStep.RunsAsAgent's stored-name condition;
// stepRunsOn then answers the implementer's own claim for c's impl-x step and c's retro.
// For one task, let RoleRowAt or StepWorkerOfRunning read PhaseRowOf instead of StepRowOf:
// the unrelated b row then supplies implementer-2 instead of c's own missing-row claim.
func TestEveryReaderOfAStepsClaimAnswersOneToken(t *testing.T) {
	t.Parallel()
	issue := record.Issue{Key: claimRuleKey, Project: "legion", Phase: phase.Implementing, Generation: 1}
	rows := []record.PhaseRow{{Issue: issue.Key, Role: claim.RoleImplementer, Claim: agentClaim(t, issue.Key, "implementer-2"), StepTask: "b", StepPlace: 1, Entry: 3}}
	steps := claimRuleSteps()
	stored := &record.StoredPlan{
		Tasks: []record.PlanTask{{Task: "a"}, {Task: "b"}, {Task: "c", Needs: []string{"a", "b"}}},
		Steps: steps,
	}
	walks := walksOf(issue.Key, stored)
	retro := record.TaskPlace{Kind: record.PlaceRetro}
	for _, tc := range []struct {
		name  string
		walk  Walk
		place record.TaskPlace
		step  record.PlanStep
		want  claim.Token
	}{
		{"a step with no key named for its role", walks[0], stepPlace(1), steps["a"][0], agentClaim(t, issue.Key, "implementer")},
		{"a numbered second agent of the role", walks[1], stepPlace(1), steps["b"][0], agentClaim(t, issue.Key, "implementer-2")},
		{"the key owner's acceptance", walks[1], stepPlace(2), steps["b"][1], agentClaim(t, issue.Key, claim.Agent(claim.RoleArchitect))},
		{"an agent of a key named for no role", walks[2], stepPlace(1), steps["c"][0], agentClaim(t, issue.Key, "impl-x")},
		{"the retro of that agent's implementation", walks[2], retro, steps["c"][0], agentClaim(t, issue.Key, "impl-x")},
		{"a step the plan's write gave no name", walks[2], stepPlace(2), steps["c"][1], agentClaim(t, issue.Key, claim.Agent(claim.RoleTester))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !tc.walk.ClaimsByTask {
				t.Fatalf("the walk of task %s does not go by task", tc.walk.Task)
			}
			for reader, got := range claimRuleReads(t, issue, stored, tc.walk, tc.place, tc.step, rows) {
				if got != tc.want {
					t.Errorf("%s = %s, want %s, the one claim the step runs on", reader, got, tc.want)
				}
			}
		})
	}

	t.Run("a plan of one task", func(t *testing.T) {
		one := &record.StoredPlan{Tasks: []record.PlanTask{{Task: "c"}}, Steps: map[string][]record.PlanStep{"c": steps["c"]}}
		walks := walksOf(issue.Key, one)
		if walks[0].ClaimsByTask {
			t.Fatal("the walk of a plan of one task goes by task")
		}
		reads := claimRuleReads(t, issue, one, walks[0], stepPlace(1), steps["c"][0], rows)
		for reader, want := range map[string]claim.Token{
			"stepRunsOn":                 agentClaim(t, issue.Key, "implementer"),
			"ScopeWorker":                agentClaim(t, issue.Key, "implementer"),
			"record.StepWorkerOfRunning": agentClaim(t, issue.Key, "implementer"),
			"agentOf":                    agentClaim(t, issue.Key, "implementer"),
		} {
			if reads[reader] != want {
				t.Errorf("%s of c's impl-x step on a plan of one task = %s, want %s: an unrelated task's row cannot supply this planned step's worker",
					reader, reads[reader], want)
			}
		}
	})

	t.Run("a plan of one task reads its own row", func(t *testing.T) {
		one := &record.StoredPlan{Tasks: []record.PlanTask{{Task: "c"}}, Steps: map[string][]record.PlanStep{"c": steps["c"]}}
		walk := walksOf(issue.Key, one)[0]
		own := record.PhaseRow{Issue: issue.Key, Role: claim.RoleImplementer,
			Claim: agentClaim(t, issue.Key, "own-worker"), StepTask: "c", StepPlace: 1, Entry: 1}
		ownRows := append([]record.PhaseRow{own}, rows...)
		reads := claimRuleReads(t, issue, one, walk, stepPlace(1), steps["c"][0], ownRows)
		for reader, want := range map[string]claim.Token{
			"stepRunsOn":                 agentClaim(t, issue.Key, "implementer"),
			"ScopeWorker":                own.Claim,
			"record.StepWorkerOfRunning": own.Claim,
			"agentOf":                    agentClaim(t, issue.Key, "implementer"),
		} {
			if got := reads[reader]; got != want {
				t.Errorf("%s of c's impl-x step with its own row = %s, want %s", reader, got, want)
			}
		}
	})
}
