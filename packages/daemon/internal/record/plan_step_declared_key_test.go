package record

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

// Replacing a step writes its fresh effective name and clears its effective key, while keeping
// the first declaration even across a second replacement. A keyless step stays keyless, other
// steps and generations stay untouched, and each successful replacement marks a record write.
// One-site control in plan.go:
// old: 			then agent_key else declared_key end
// new: 			then agent_key else agent_key end
// The second-replacement assertion fails with "a second replacement must keep the first declaration".
func TestSetStepAgentKeepsTheFirstDeclaration(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := migratedStore(t)
	var records Store = NewStore()
	v, tasks, steps := ownersPlan(planIssue, 1, 1, planOwner, planGivenAt)
	steps[1].AgentKey = "judge"
	steps = NameAgents(nil, nil, nil, steps)
	inTx(t, st, func(tx pgx.Tx) {
		putPlan(t, tx, v, tasks, steps)
		must(t, records.CarryPlan(ctx, tx, planIssue, 1, 2, false))
	})
	inTx(t, st, func(tx pgx.Tx) {
		writes := WithIssueWrites(ctx)
		must(t, records.SetStepAgent(writes, tx, planIssue, 1, "a", 2, "reviewer-2"))
		got := readPlan(t, tx, planIssue, 1).Steps["a"]
		if got[1].Agent != "reviewer-2" || got[1].AgentKey != "" || got[1].DeclaredKey != "judge" {
			t.Fatalf("a replacement must keep the declaration beside a fresh keyless agent: %+v", got[1])
		}
		if !RecordsWritten(writes) {
			t.Fatal("a successful step replacement must mark a record write")
		}
		must(t, records.SetStepAgent(ctx, tx, planIssue, 1, "a", 2, "reviewer-3"))
		got = readPlan(t, tx, planIssue, 1).Steps["a"]
		if got[1].Agent != "reviewer-3" || got[1].AgentKey != "" || got[1].DeclaredKey != "judge" {
			t.Fatalf("a second replacement must keep the first declaration: %+v", got[1])
		}
		sibling := steps[1]
		sibling.Generation = 2
		if !reflect.DeepEqual(got[0], steps[0]) || !reflect.DeepEqual(readPlan(t, tx, planIssue, 2).Steps["a"][1], sibling) {
			t.Fatal("a replacement must change only the named step of the named generation")
		}
		// The second generation's reviewer starts without a key or saved declaration.
		_, err := tx.Exec(ctx, `update plan_steps set agent_key = '' where issue = $1 and generation = 2 and position = 2`, planIssue)
		must(t, err)
		must(t, records.SetStepAgent(ctx, tx, planIssue, 2, "a", 2, "reviewer-4"))
		keyless := readPlan(t, tx, planIssue, 2).Steps["a"][1]
		if keyless.Agent != "reviewer-4" || keyless.AgentKey != "" || keyless.DeclaredKey != "" {
			t.Fatalf("replacing a keyless step must invent no declaration: %+v", keyless)
		}
	})
}

// A step replacement refuses an empty agent and every step the plan does not hold, naming its
// issue, generation, task and position. A refusal changes no step and marks no record write.
// One-site control in plan.go:
// old: 		return fmt.Errorf("%s: the plan holds no such step", describe)
// new: 		return nil
// The refusal assertion fails with "a refused replacement must name its step".
func TestSetStepAgentRefusesAnEmptyNameAndAMissingStep(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := migratedStore(t)
	records := NewStore()
	v, tasks, steps := ownersPlan(planIssue, 1, 1, planOwner, planGivenAt)
	inTx(t, st, func(tx pgx.Tx) { putPlan(t, tx, v, tasks, steps) })
	for _, tc := range []struct {
		name       string
		issue      string
		generation uint64
		task       string
		position   int
		agent      claim.Agent
		words      []string
	}{
		{"empty name", planIssue, 1, "a", 2, "", []string{"step 2", "task a", planIssue, "generation 1", "no name"}},
		{"missing issue", "LEGION-999", 1, "a", 2, "reviewer-2", []string{"step 2", "task a", "LEGION-999", "generation 1", "no such step"}},
		{"missing generation", planIssue, 3, "a", 2, "reviewer-2", []string{"step 2", "task a", planIssue, "generation 3", "no such step"}},
		{"missing task", planIssue, 1, "z", 2, "reviewer-2", []string{"step 2", "task z", planIssue, "generation 1", "no such step"}},
		{"missing position", planIssue, 1, "a", 3, "reviewer-2", []string{"step 3", "task a", planIssue, "generation 1", "no such step"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inTx(t, st, func(tx pgx.Tx) {
				writes := WithIssueWrites(ctx)
				err := records.SetStepAgent(writes, tx, tc.issue, tc.generation, tc.task, tc.position, tc.agent)
				for _, word := range tc.words {
					if err == nil || !strings.Contains(err.Error(), word) {
						t.Fatalf("a refused replacement must name its step: %v, missing %q", err, word)
					}
				}
				if RecordsWritten(writes) || !reflect.DeepEqual(readPlan(t, tx, planIssue, 1).Steps["a"], steps) {
					t.Fatal("a refused replacement must change no step and mark no record write")
				}
			})
		})
	}
}

// PutPlan stores the declaration independently of the effective key and name, and every reader
// of plan steps returns all three unchanged, including the multi-issue and all-generation reads.
// One-site control in plan.go:
// old: 			v.Issue, int64(v.Generation), step.Task, step.Position, step.Role, step.Type, step.AgentKey, string(step.Agent), step.DeclaredKey); err != nil {
// new: 			v.Issue, int64(v.Generation), step.Task, step.Position, step.Role, step.Type, step.AgentKey, string(step.Agent), "lost"); err != nil {
// The round-trip assertion fails with "every plan-step reader must retain the declaration and effective identity".
func TestDeclaredKeyRoundTripsThroughEveryPlanStepReader(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := migratedStore(t)
	records := NewStore()
	issue := issueFixture(planIssue)
	v, tasks, steps := ownersPlan(issue.Key, issue.Generation, 1, planOwner, planGivenAt)
	steps[0].Agent = "implementer"
	steps[1].Agent, steps[1].DeclaredKey = "reviewer-2", "judge"
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.PutIssue(ctx, tx, issue))
		putPlan(t, tx, v, tasks, steps)
	})
	readers := []struct {
		name string
		read func(pgx.Tx) []PlanStep
	}{
		{"Plan", func(tx pgx.Tx) []PlanStep { return readPlan(t, tx, issue.Key, issue.Generation).Steps["a"] }},
		{"PlansOf", func(tx pgx.Tx) []PlanStep {
			plans, err := records.PlansOf(ctx, tx, []string{issue.Key})
			must(t, err)
			if plans[issue.Key] == nil {
				t.Fatal("PlansOf must return the written plan")
			}
			return plans[issue.Key].Steps["a"]
		}},
		{"PlanStepsOf", func(tx pgx.Tx) []PlanStep {
			got, err := records.PlanStepsOf(ctx, tx, issue.Key)
			must(t, err)
			return got
		}},
	}
	for _, reader := range readers {
		inTx(t, st, func(tx pgx.Tx) {
			if got := reader.read(tx); !reflect.DeepEqual(got, steps) {
				t.Fatalf("every plan-step reader must retain the declaration and effective identity: %s = %+v, want %+v", reader.name, got, steps)
			}
		})
	}
}

// Both carried and fresh CarryPlan modes keep a replaced step's declaration and effective
// identity; only the task's runtime standing differs. The source generation is unchanged.
// One-site control in plan.go:
// old: 			select issue, $3, task, position, role, type, agent_key, agent, declared_key
// new: 			select issue, $3, task, position, role, type, agent_key, agent, 'lost'
// The copy assertion fails with "both carry modes must keep the replaced step".
func TestCarryPlanKeepsDeclaredKeysInBothModes(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := migratedStore(t)
	records := NewStore()
	v, tasks, steps := ownersPlan(planIssue, 1, 1, planOwner, planGivenAt)
	tasks[0].State, tasks[0].Place = TaskRunning, TaskPlace{Kind: PlaceStep, Position: 2}
	steps[1].Agent, steps[1].DeclaredKey = "reviewer-2", "judge"
	inTx(t, st, func(tx pgx.Tx) {
		putPlan(t, tx, v, tasks, steps)
		must(t, records.CarryPlan(ctx, tx, planIssue, 1, 2, true))
		must(t, records.CarryPlan(ctx, tx, planIssue, 1, 3, false))
		for _, generation := range []uint64{1, 2, 3} {
			want := slices.Clone(steps)
			for i := range want {
				want[i].Generation = generation
			}
			got := readPlan(t, tx, planIssue, generation)
			if !reflect.DeepEqual(got.Steps["a"], want) {
				t.Fatalf("both carry modes must keep the replaced step: generation %d = %+v, want %+v", generation, got.Steps["a"], want)
			}
			state, place := TaskRunning, tasks[0].Place
			if generation == 3 {
				state, place = TaskWaiting, TaskPlace{}
			}
			if got.Tasks[0].State != state || got.Tasks[0].Place != place {
				t.Fatalf("generation %d must keep its carry mode's standing: %+v", generation, got.Tasks[0])
			}
		}
	})
}

// The named view returns a replaced step's declaration while its working identity remains a
// keyless agent of that step. A step never replaced still names its effective key or no key.
// One-site control in plan.go:
// old: 		named[i] = plan.Step{Role: step.Role, Key: step.DeclaredAgentKey()}
// new: 		named[i] = plan.Step{Role: step.Role, Key: step.AgentKey}
// The named-view assertion fails with "NamedSteps must return the plan's declaration".
func TestNamedStepsUsesTheDeclarationAndPlanAgentUsesTheFreshIdentity(t *testing.T) {
	t.Parallel()
	steps := []PlanStep{
		{Task: "a", Position: 1, Role: "implementer", AgentKey: "build"},
		{Task: "a", Position: 2, Role: "reviewer", Agent: "reviewer-2", DeclaredKey: "judge"},
		{Task: "a", Position: 3, Role: "tester", Agent: "tester"},
	}
	if got, want := NamedSteps(steps), []plan.Step{{Role: "implementer", Key: "build"}, {Role: "reviewer", Key: "judge"}, {Role: "tester"}}; !slices.Equal(got, want) {
		t.Fatalf("NamedSteps must return the plan's declaration: %+v, want %+v", got, want)
	}
	if got := steps[1].PlanAgent(); got != (plan.Agent{Task: "a", Place: 2}) || steps[1].AgentName() != "reviewer-2" {
		t.Fatalf("the replaced step must work as its fresh keyless agent: %+v, name %s", got, steps[1].AgentName())
	}
	if steps[0].DeclaredAgentKey() != "build" || steps[2].DeclaredAgentKey() != "" {
		t.Fatal("an unreplaced step must use its effective key as its declaration")
	}
}
