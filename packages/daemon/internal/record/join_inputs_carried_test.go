package record

import (
	"context"
	"maps"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// A join reads a need carried from an ended change whose work did not merge as no input once its
// steps passed: a carried need at an empty head, and one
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

// A join reads a need with no work (StoredPlan.NoWork: a, the owner's acceptance alone, needing no
// task) as no input once its steps passed, so x joins the base; before a passed, the join waits for
// it as for any need. The fault it catches is a join that waits for ever for the head of a need
// that has none. Its control: the same need with an implementation step, passed at h1, joins at h1.
func TestAJoinReadsANeedWithNoWorkAsNoInput(t *testing.T) {
	t.Parallel()
	x := PlanTask{Task: "x", Needs: []string{"a"}, State: TaskRunning}
	accept := []PlanStep{{Task: "a", Position: 1, Role: "acceptance", AgentKey: "owner", Type: "review"}}
	implement := []PlanStep{{Task: "a", Position: 1, Role: "implementer", Type: "implementation"}}
	for _, tc := range []struct {
		name   string
		a      PlanTask
		steps  []PlanStep
		inputs map[string]string
		ready  bool
	}{
		{"done, with no work", PlanTask{Task: "a", State: TaskDone}, accept, map[string]string{}, true},
		{"running, with no work", PlanTask{Task: "a", State: TaskRunning}, accept, nil, false},
		{"control: done, at a head of its implementation", PlanTask{Task: "a", State: TaskDone, PassedHead: "h1"}, implement, map[string]string{"a": "h1"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stored := &StoredPlan{Tasks: []PlanTask{tc.a, x}, Steps: map[string][]PlanStep{"a": tc.steps}}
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

// A carried task that runs again is its change's own work. a, done and marked carried unmerged, is
// moved to running (MoveTask), passes at a new head h2 (SetPassedHead) and is moved past its last
// step: its mark is gone, so x, which needs a, joins it at h2, and t, which names a in attests, attests it.
//
// The fault it catches is a mark that outlives the task's return to work, under which the new work
// at h2 is left out of the join and the attestation.
func TestACarriedTaskReworkedAtANewHeadIsAnInput(t *testing.T) {
	st := migratedStore(t)
	ctx := context.Background()
	v, tasks, steps := ownersPlan(planIssue, 1, 1, planOwner, planGivenAt)
	tasks[0].Needs, tasks[0].State, tasks[0].Place = nil, TaskDone, TaskPlace{Kind: PlaceStep, Position: 2}
	var reworked PlanTask
	inTx(t, st, func(tx pgx.Tx) {
		putPlan(t, tx, v, tasks, steps)
		must(t, NewStore().MarkEndedUnmerged(ctx, tx, planIssue, 1, []string{"a"}))
		id := taskOf(t, tx, planIssue, 1, "a").ID
		must(t, NewStore().MoveTask(ctx, tx, id, TaskPlace{Kind: PlaceStep, Position: 1}, TaskRunning))
		must(t, NewStore().SetPassedHead(ctx, tx, planIssue, 1, "a", "h2"))
		must(t, NewStore().MoveTask(ctx, tx, id, TaskPlace{Kind: PlaceStep, Position: 2}, TaskPassed))
		reworked = taskOf(t, tx, planIssue, 1, "a")
	})
	if reworked.EndedUnmerged || reworked.PassedHead != "h2" || reworked.State != TaskPassed {
		t.Fatalf("a after its return to work and its pass at h2 = %s at head %q, marked %t; want passed at h2 with no mark",
			reworked.State, reworked.PassedHead, reworked.EndedUnmerged)
	}
	// The shared fixture's a says it merges by itself, and x, which does not attest it, would wait for
	// that merge (PassedFor); here a merges nothing by itself, so x joins it at its pass.
	reworked.Merges = false
	stored := &StoredPlan{TaskAttestations: true,
		Tasks: []PlanTask{reworked, {Task: "x", Needs: []string{"a"}, State: TaskRunning}, {Task: "t", Needs: []string{"a"}, Attests: []string{"a"}, State: TaskRunning}},
		Steps: map[string][]PlanStep{
			"a": stepsOf(steps, "a"),
			"x": {{Task: "x", Position: 1, Role: "implementer", Type: "implementation"}},
			"t": {{Task: "t", Position: 1, Role: "reviewer", Type: "review"}},
		}}
	if inputs, ready := stored.JoinInputs("x"); !ready || !maps.Equal(inputs, map[string]string{"a": "h2"}) {
		t.Errorf("the join of x over the reworked a = %v (ready %t), want a at h2", inputs, ready)
	}
	if got := stored.AttestedInputs("t", 1); len(got) != 1 || got[0] != "a" {
		t.Errorf("the reviewer's attested inputs over the reworked a = %v, want [a]", got)
	}
}

// stepsOf is the steps of task among steps.
func stepsOf(steps []PlanStep, task string) []PlanStep {
	var of []PlanStep
	for _, step := range steps {
		if step.Task == task {
			of = append(of, step)
		}
	}
	return of
}

// The name of the task an issue's verifying stands over round-trips through the record:
// MarkVerifyingOver names a, Plan reads it back, a name of a task the plan does not hold is refused
// naming it and leaves the name as it stood, and a carry that carries its run copies no name.
// The faults it catches are a name the read drops, a name of an unknown task that passes silently,
// and a carry that copies an earlier generation's name into the next.
func TestTheVerifyingOverNameRoundTrips(t *testing.T) {
	st := migratedStore(t)
	ctx := context.Background()
	v, tasks, steps := ownersPlan(planIssue, 1, 1, planOwner, planGivenAt)
	tasks[0].Needs, tasks[0].State, tasks[0].Place = nil, TaskDone, TaskPlace{Kind: PlaceMerge}
	inTx(t, st, func(tx pgx.Tx) {
		putPlan(t, tx, v, tasks, steps)
		if a := taskOf(t, tx, planIssue, 1, "a"); a.VerifyingOver {
			t.Fatalf("task a as written is named as the task the verifying stands over, want no name")
		}
		must(t, NewStore().MarkVerifyingOver(ctx, tx, planIssue, 1, "a"))
	})
	inTx(t, st, func(tx pgx.Tx) {
		if err := NewStore().MarkVerifyingOver(ctx, tx, planIssue, 1, "z"); err == nil || !strings.Contains(err.Error(), "no task z") {
			t.Fatalf("a name of task z, which the plan does not hold = %v, want it refused naming z", err)
		}
	})
	inTx(t, st, func(tx pgx.Tx) {
		if a := taskOf(t, tx, planIssue, 1, "a"); !a.VerifyingOver {
			t.Fatalf("task a after its name and a refused name of z reads no name, want it named")
		}
		must(t, NewStore().CarryPlan(ctx, tx, planIssue, 1, 2, true))
		if carried := taskOf(t, tx, planIssue, 2, "a"); carried.VerifyingOver {
			t.Fatalf("the carry with its run copied the name to generation 2, want none")
		}
	})
}
