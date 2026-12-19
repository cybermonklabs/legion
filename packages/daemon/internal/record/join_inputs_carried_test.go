package record

import (
	"context"
	"maps"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// A join reads a need carried from an ended change whose work did not merge as no input once its
// steps passed (LEGION's ruling of 2026-12-19, INFRA-3570): a carried need at an empty head, and one
// at a head that never merged, each leave the join ready with no input of theirs, so the task joins
// the base. The controls: a need of the running change at the same head joins at it, as before; and a
// carried need the running change sent back to work, running again, holds the join until it passes, as
// any need does.
//
// The fault it catches is a join that reads a carried need at its passed head: never ready at an empty
// head, and joining unmerged work at a head that never merged.
func TestAJoinReadsACarriedUnmergedNeedAsNoInput(t *testing.T) {
	t.Parallel()
	x := PlanTask{Task: "x", Needs: []string{"a"}, State: TaskRunning}
	for _, tc := range []struct {
		name   string
		a      PlanTask
		inputs map[string]string
		ready  bool
	}{
		{"carried at an empty head", PlanTask{Task: "a", State: TaskDone, EndedUnmerged: true}, map[string]string{}, true},
		{"carried at a head that never merged", PlanTask{Task: "a", State: TaskDone, PassedHead: "h1", EndedUnmerged: true}, map[string]string{}, true},
		{"control: a need of the running change", PlanTask{Task: "a", State: TaskDone, PassedHead: "h1"}, map[string]string{"a": "h1"}, true},
		{"control: a carried need running again", PlanTask{Task: "a", State: TaskRunning, PassedHead: "h1", EndedUnmerged: true}, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stored := &StoredPlan{Tasks: []PlanTask{tc.a, x}}
			inputs, ready := stored.JoinInputs("x")
			if ready != tc.ready || !maps.Equal(inputs, tc.inputs) {
				t.Fatalf("the join of x over a %+v = %v (ready %t), want %v (ready %t)", tc.a, inputs, ready, tc.inputs, tc.ready)
			}
		})
	}
}

// The carried mark round-trips through the record: MarkEndedUnmerged marks a task of the plan,
// Plan reads it back, a carry that carries its run copies it, a copy that starts its plan fresh
// holds none, a task the plan does not hold is refused naming it, and an empty list writes nothing.
// The faults it catches are a mark the read drops, a carry that loses it or copies it fresh, and a
// mark of a task the plan does not hold that passes silently.
func TestTheCarriedMarkRoundTrips(t *testing.T) {
	st := migratedStore(t)
	ctx := context.Background()
	v, tasks, steps := ownersPlan(planIssue, 1, 1, planOwner, planGivenAt)
	tasks[0].Needs, tasks[0].State, tasks[0].Place = nil, TaskDone, TaskPlace{Kind: PlaceStep, Position: 2}
	inTx(t, st, func(tx pgx.Tx) {
		putPlan(t, tx, v, tasks, steps)
		if a := taskOf(t, tx, planIssue, 1, "a"); a.EndedUnmerged {
			t.Fatalf("task a as written is marked carried unmerged, want no mark")
		}
		must(t, NewStore().MarkEndedUnmerged(ctx, tx, planIssue, 1, nil))
		must(t, NewStore().MarkEndedUnmerged(ctx, tx, planIssue, 1, []string{"a"}))
	})
	inTx(t, st, func(tx pgx.Tx) {
		if err := NewStore().MarkEndedUnmerged(ctx, tx, planIssue, 1, []string{"z"}); err == nil || !strings.Contains(err.Error(), "no task z") {
			t.Fatalf("a mark of task z, which the plan does not hold = %v, want it refused naming z", err)
		}
	})
	inTx(t, st, func(tx pgx.Tx) {
		if a := taskOf(t, tx, planIssue, 1, "a"); !a.EndedUnmerged {
			t.Fatalf("task a after its mark reads no mark, want it marked")
		}
		must(t, NewStore().CarryPlan(ctx, tx, planIssue, 1, 2, true))
		must(t, NewStore().CarryPlan(ctx, tx, planIssue, 1, 3, false))
		if carried, fresh := taskOf(t, tx, planIssue, 2, "a"), taskOf(t, tx, planIssue, 3, "a"); !carried.EndedUnmerged || fresh.EndedUnmerged {
			t.Fatalf("the carry with its run reads the mark %t and the fresh copy %t, want the mark carried and the copy unmarked",
				carried.EndedUnmerged, fresh.EndedUnmerged)
		}
	})
}
