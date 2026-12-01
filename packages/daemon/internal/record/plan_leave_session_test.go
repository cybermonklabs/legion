package record

import (
	"context"
	"fmt"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
)

// A step keeps the session its agent leaves (PlanStep.LeaveSession) across each write of the
// record: a version's write reads back with it, and a carry to a new generation copies it, with or
// without where the task stands, so the generation carried to keeps the session to leave. Nothing
// reads it into a start yet. The control is the other step of the task, which leaves none and
// reads "" in every generation.
func TestAStepKeepsTheSessionItsAgentLeavesAcrossAWriteAndACarry(t *testing.T) {
	st := migratedStore(t)
	ctx := context.Background()
	v, tasks, steps := ownersPlan(planIssue, 1, 1, planOwner, planGivenAt)
	steps[0].LeaveSession = "ses-key-k"
	leavesOf := func(tx pgx.Tx, generation uint64) []string {
		t.Helper()
		var leaves []string
		for _, step := range readPlan(t, tx, planIssue, generation).Steps["a"] {
			leaves = append(leaves, fmt.Sprintf("%d=%s", step.Position, step.LeaveSession))
		}
		return leaves
	}
	inTx(t, st, func(tx pgx.Tx) {
		putPlan(t, tx, v, tasks, steps)
		must(t, NewStore().CarryPlan(ctx, tx, planIssue, 1, 2, true))
		must(t, NewStore().CarryPlan(ctx, tx, planIssue, 1, 3, false))
	})
	want := []string{"1=ses-key-k", "2="}
	inTx(t, st, func(tx pgx.Tx) {
		for generation, how := range map[uint64]string{1: "the version's write", 2: "a carry of its run", 3: "a copy from its start"} {
			if got := leavesOf(tx, generation); !reflect.DeepEqual(got, want) {
				t.Fatalf("the sessions the steps leave after %s, at generation %d (place=session) = %v, want %v", how, generation, got, want)
			}
		}
	})
}
