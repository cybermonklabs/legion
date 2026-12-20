package record

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
)

// putKeyedPlan puts version of LEGION-208's plan at generation, one task a of steps, each step
// already named as NameAgents names it.
func putKeyedPlan(t *testing.T, tx pgx.Tx, generation uint64, version int, steps ...PlanStep) {
	t.Helper()
	v := PlanVersion{Issue: planIssue, Generation: generation, Version: version, ArtifactID: planAuthor, Source: PlanSourceOwner, GivenBy: planOwner, GivenAt: planGivenAt}
	tasks := []PlanTask{{Issue: planIssue, Generation: generation, Task: "a", PlanVersion: version, BlockText: "Build the widget.", State: TaskWaiting}}
	for i := range steps {
		steps[i].Issue, steps[i].Generation, steps[i].Task, steps[i].Position = planIssue, generation, "a", i+1
	}
	putPlan(t, tx, v, tasks, steps)
}

// PutPlan keeps each name a step of a key but the owner's holds in the lasting record KeyNames
// reads, with the latest generation that gave it, and nothing removes it: a later version that
// writes over the key's rows, a carry of the plan to the next generation and the deletion of the
// plan whose rows showed it each leave it standing, so a name a key held stays that key's. A step
// with no key, the owner's step and a key's step with no name record nothing, and another issue's
// names are its own. The fault: a record that goes with the rows, so the next version gives the
// name to another agent.
func TestPutPlanKeepsEveryNameAKeyHeld(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	keyNames := func(issue string) []KeyName {
		t.Helper()
		var held []KeyName
		inTx(t, st, func(tx pgx.Tx) {
			var err error
			held, err = records.KeyNames(ctx, tx, issue)
			must(t, err)
		})
		return held
	}
	inTx(t, st, func(tx pgx.Tx) {
		putKeyedPlan(t, tx, 1, 1,
			PlanStep{Role: "implementer", Type: "implementation", AgentKey: "k", Agent: "implementer"},
			PlanStep{Role: "tester", Type: "testing", AgentKey: "k", Agent: "implementer"},
			PlanStep{Role: "reviewer", Type: "review", Agent: "reviewer"},
			PlanStep{Role: "acceptance", Type: "review", AgentKey: "owner", Agent: "acceptance"})
	})
	want := []KeyName{{Name: "implementer", AgentKey: "k", Generation: 1}}
	if got := keyNames(planIssue); !reflect.DeepEqual(got, want) {
		t.Fatalf("KeyNames after version 1 = %+v, want %+v: key k's one name, and none of a step with no key or of the owner's step", got, want)
	}

	inTx(t, st, func(tx pgx.Tx) {
		putKeyedPlan(t, tx, 1, 2, PlanStep{Role: "implementer", Type: "implementation", AgentKey: "j"}, PlanStep{Role: "reviewer", Type: "review", Agent: "reviewer"})
		must(t, records.CarryPlan(ctx, tx, planIssue, 1, 2, false))
	})
	if got := keyNames(planIssue); !reflect.DeepEqual(got, want) {
		t.Fatalf("KeyNames after version 2 wrote over key k's rows and the plan was carried = %+v, want %+v", got, want)
	}

	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.DeletePlan(ctx, tx, planIssue, 2))
		putKeyedPlan(t, tx, 2, 1, PlanStep{Role: "tester", Type: "testing", AgentKey: "k", Agent: "implementer"},
			PlanStep{Role: "implementer", Type: "implementation", AgentKey: "m", Agent: "tester"})
		must(t, records.DeletePlan(ctx, tx, planIssue, 1))
		must(t, records.DeletePlan(ctx, tx, planIssue, 2))
	})
	want = []KeyName{{Name: "implementer", AgentKey: "k", Generation: 2}, {Name: "tester", AgentKey: "m", Generation: 2}}
	if got := keyNames(planIssue); !reflect.DeepEqual(got, want) {
		t.Fatalf("KeyNames after generation 2 and the deletion of every plan = %+v, want %+v: each name at the latest generation that gave it", got, want)
	}
	if got := keyNames(unrecorded); len(got) != 0 {
		t.Fatalf("KeyNames of another issue = %+v, want none", got)
	}
}
