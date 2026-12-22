package daemon

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// A plan of two tasks that need nothing of each other is taken through the daemon's register_plan
// route: version 1 of a and b is in force at generation 1, each of them merges by itself
// (record.StoredPlan.MergingTasks answers a and b), the issue is not held for its plan's unrecorded
// needs (its version carries no mark, record.StoredPlan.NeedsUnrecorded), and both tasks wait for
// their start.
//
// The fault it catches is a plan refused for the number of its tasks that no task needs or that
// merge (its controls: plan.Supported with the release before's manySinks or manyMerges check, under
// either of which register_plan answers 409 PLAN_REFUSED), and a taken plan held as one stored
// before needs were recorded (its control: the hold reading the plan's shape, under which the issue
// stands held).
func TestAPlanWithSeveralMergesIsTaken(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	steps := "implementer reviewer acceptance:owner"
	artifact := r.document("plan.md", r.planText(tasksPlan{order: []string{"a", "b"}, steps: map[string]string{"a": steps, "b": steps}}))
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register_plan of two tasks that need nothing of each other = %d %s, want 200", status, body)
	}
	if version := planVersionInForce(t, r); version != 1 {
		t.Fatalf("the plan in force is version %d, want 1", version)
	}
	var merging []string
	var unrecorded bool
	var phase string
	if err := pgx.BeginTxFunc(context.Background(), r.st.Pool(), pgx.TxOptions{}, func(tx pgx.Tx) error {
		issue, err := record.NewStore().Issue(context.Background(), tx, r.key)
		if err != nil {
			return err
		}
		phase = string(issue.Phase)
		stored, err := record.NewStore().Plan(context.Background(), tx, r.key, issue.Generation)
		if err != nil {
			return err
		}
		merging, unrecorded = stored.MergingTasks(), stored.NeedsUnrecorded()
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(merging, []string{"a", "b"}) {
		t.Fatalf("the tasks that merge by themselves = %q, want a and b", merging)
	}
	if unrecorded || phase == "held" {
		t.Fatalf("the taken plan reads as stored before needs were recorded (%t) and the issue stands %s; want neither", unrecorded, phase)
	}
	states := r.taskStates()
	for _, task := range []string{"a", "b"} {
		if _, ok := states[task]; !ok {
			t.Fatalf("the taken plan holds tasks %v, want a and b", states)
		}
	}
}
