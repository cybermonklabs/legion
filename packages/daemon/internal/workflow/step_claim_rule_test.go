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
// workflow's claim of a scope's step (stepToken, record.StepToken), its worker read with the
// issue's rows (taskStepWorker: taskWorker, record.PlanAgentClaim, else the role's row), the
// record's worker of the running step (record.StepWorkerClaim: record.StepAgentClaim, else the
// role's row) and the claim the name of the place's agent ends in (agentOf, record.PlaceAgent; the
// issue's own architect, record.OwnerClaim, for the key owner's step, which names no agent).
func claimRuleReads(t *testing.T, issue record.Issue, stored *record.StoredPlan, w Walk, place record.TaskPlace, step record.PlanStep,
	rows []record.PhaseRow) map[string]claim.Token {
	t.Helper()
	running := record.RunningOf(issue, true, []pods.RunningRow{claimRuleRow(place, step, w.ClaimsByTask)})
	if len(running) != 1 {
		t.Fatalf("the running steps of the row of task %s at %+v = %+v, want one", w.Task, place, running)
	}
	role := running[0].Role
	reads := map[string]claim.Token{}
	var err error
	if reads["stepToken"], err = stepToken(issue, w, place, role); err != nil {
		t.Fatalf("stepToken: %v", err)
	}
	if reads["taskStepWorker"], err = taskStepWorker(issue, stored, w.Task, role,
		stepWorkers{issue: issue.Key, project: issue.Project, rows: rows}); err != nil {
		t.Fatalf("taskStepWorker: %v", err)
	}
	if reads["record.StepWorkerClaim"], _, err = record.StepWorkerClaim(issue.Project, issue.Key, running[0], rows); err != nil {
		t.Fatalf("record.StepWorkerClaim: %v", err)
	}
	if agent := agentOf(w, place); agent != "" {
		reads["agentOf"], err = claim.AgentToken(issue.Project, issue.Key, agent)
	} else {
		reads["agentOf"], err = record.OwnerClaim(issue)
	}
	if err != nil {
		t.Fatalf("the claim of the place's agent: %v", err)
	}
	return reads
}

// Where claims go by task (a plan of several tasks), every reader of the claim a step runs on
// answers one token for each step (claimRuleReads): the claim of a scope's step, which admission's
// promotion looks up (PromotedWorkerClaim) and the retro's agent falls back to (retroAgent); the
// worker the entry records and the start names (taskWorker); the worker of a running step outside
// the workflow (record.StepWorkerClaim); and the claim the name the place's records are kept under
// ends in (record.PlaceAgent). On LEGION-208's plan of tasks a, b and c (claimRuleSteps), c needing
// both and so holding the retro, the implementer's phases row names b's implementer-2, whose entry
// came last: a's implementer runs on the implementer's own claim, b's implementer-2 and c's impl-x
// on their names' claims, c's retro on impl-x's, the step of its last implementation, b's
// acceptance on the issue's own architect's and c's tester, which the plan's write gave no name, on
// the tester's own. Where claims do not go by task, task c alone, no answer is the claim of the
// step's agent: c's impl-x step runs on the implementer's own claim (stepToken), its worker is the
// claim the implementer's row names (taskStepWorker, record.StepWorkerClaim), and the place keeps
// its role's name.
//
// The fault it catches is record.StepToken giving an agent whose name is not its step's role its
// role's own claim where claims go by task, while taskWorker gives it its name's (its control:
// record.StepToken's `if token, ok, err := placeClaim(project, issue, step, byTask); err != nil ||
// ok { return token, err }` read as `if byTask && step.RunsInAgentClaim() { return
// claim.AgentToken(project, issue, step.AgentName()) }`, under which stepToken answers the
// implementer's own claim for c's impl-x step and for c's retro).
func TestEveryReaderOfAStepsClaimAnswersOneToken(t *testing.T) {
	t.Parallel()
	issue := record.Issue{Key: claimRuleKey, Project: "legion", Phase: phase.Implementing, Generation: 1}
	rows := []record.PhaseRow{{Issue: issue.Key, Role: claim.RoleImplementer, Claim: agentClaim(t, issue.Key, "implementer-2"), StepTask: "b", StepPlace: 1, Entry: 3}}
	steps := claimRuleSteps()
	stored := &record.StoredPlan{
		Tasks: []record.PlanTask{{Task: "a"}, {Task: "b"}, {Task: "c", Needs: []string{"a", "b"}}},
		Steps: steps,
	}
	walks, err := walksOf(issue.Key, stored)
	if err != nil {
		t.Fatal(err)
	}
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
		walks, err := walksOf(issue.Key, one)
		if err != nil {
			t.Fatal(err)
		}
		if walks[0].ClaimsByTask {
			t.Fatal("the walk of a plan of one task goes by task")
		}
		reads := claimRuleReads(t, issue, one, walks[0], stepPlace(1), steps["c"][0], rows)
		for reader, want := range map[string]claim.Token{
			"stepToken":              agentClaim(t, issue.Key, "implementer"),
			"taskStepWorker":         agentClaim(t, issue.Key, "implementer-2"),
			"record.StepWorkerClaim": agentClaim(t, issue.Key, "implementer-2"),
			"agentOf":                agentClaim(t, issue.Key, "implementer"),
		} {
			if reads[reader] != want {
				t.Errorf("%s of c's impl-x step on a plan of one task = %s, want %s: where claims do not go by task, the step runs on its role's claim and its worker is the claim its role's row names",
					reader, reads[reader], want)
			}
		}
	})
}
