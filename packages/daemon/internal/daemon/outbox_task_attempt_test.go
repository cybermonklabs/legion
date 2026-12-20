package daemon

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The executor acts for the current attempt of a task's join and for nothing else: the row of join
// attempt 1 of task d, run after the owner stopped d, and again after a later version started d
// again, which queued attempt 2, writes no ref, makes no merge, applies no fact, and finishes
// without a retry. The control is a row of the current attempt, which acts.
//
// The fault it catches is a row that joins for a task that no longer waits for that join, which
// writes the join branch's ref and applies an end the task's own attempt never had (its control:
// the executor without its check of the task, under which the fake GitHub records the ref write of
// d's join branch and the row applies a fact).
func TestAnObsoleteJoinRowActsOnNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		after func(ctx context.Context, rig *taskBranchRig, tx pgx.Tx) error
	}{
		{"the owner stopped d", func(ctx context.Context, rig *taskBranchRig, tx pgx.Tx) error {
			return rig.records.StopTask(ctx, tx, storedTaskID(t, tx, rig.records, taskBranchIssue.Key, taskBranchIssue.Generation, "d"), "task d of LEGION-208 was stopped by its owner", record.StopOwner)
		}},
		{"a later version started d again", laterVersionDropsC},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newTaskBranchRig(t, twoNeeds...)
			handler := &outboxFactHandler{}
			rig.runner.handlers = []intake.Handler{handler}
			rig.github.Commit(t, rig.branch(t, "a"), map[string]string{"a.txt": "a\n"}, "a")
			rig.github.Commit(t, rig.branch(t, "c"), map[string]string{"c.txt": "c\n"}, "c")
			stale, err := rig.rowOf(taskBranchIssue.Generation, "d")
			if err != nil {
				t.Fatal(err)
			}
			asAFact(t, rig, "end d's join attempt 1", func(ctx context.Context, tx pgx.Tx) error { return tc.after(ctx, rig, tx) })
			before := rig.refs(t)

			if err := rig.runner.execute(context.Background(), stale); err != nil {
				t.Fatalf("the row of attempt 1 after %s answered %v, want it finished without a retry", tc.name, err)
			}

			if after := rig.refs(t); after != before {
				t.Errorf("the refs after the row of attempt 1 ran after %s:\n%s\nwant them as they were:\n%s", tc.name, after, before)
			}
			if facts := handler.facts(); len(facts) != 0 {
				t.Fatalf("the row of attempt 1 applied %#v after %s, want no fact", facts, tc.name)
			}
		})
	}
	t.Run("control: the row of the current attempt acts", func(t *testing.T) {
		t.Parallel()
		rig := newTaskBranchRig(t, twoNeeds...)
		handler := &outboxFactHandler{}
		rig.runner.handlers = []intake.Handler{handler}
		rig.github.Commit(t, rig.branch(t, "a"), map[string]string{"a.txt": "a\n"}, "a")
		rig.github.Commit(t, rig.branch(t, "c"), map[string]string{"c.txt": "c\n"}, "c")

		rig.run(t, "d")

		if facts := handler.facts(); len(facts) != 1 {
			t.Fatalf("the row of the current attempt applied %#v, want one fact", facts)
		}
	})
}

// The end of a join carries the attempt of its row: the TaskJoined the row of attempt 1 applies
// names attempt 1, and the row a start again queues, of attempt 2, applies one that names 2.
func TestTheEndOfAJoinCarriesItsAttempt(t *testing.T) {
	t.Parallel()
	rig := newTaskBranchRig(t, twoNeeds...)
	handler := &outboxFactHandler{}
	rig.runner.handlers = []intake.Handler{handler}
	rig.github.Commit(t, rig.branch(t, "a"), map[string]string{"a.txt": "a\n"}, "a")
	rig.github.Commit(t, rig.branch(t, "c"), map[string]string{"c.txt": "c\n"}, "c")

	rig.run(t, "d")
	rig.joinsAgain(t, "d")
	rig.run(t, "d")

	var attempts []int
	for _, fact := range handler.facts() {
		attempts = append(attempts, fact.(intake.TaskJoined).Attempt)
	}
	if len(attempts) != 2 || attempts[0] != 1 || attempts[1] != 2 {
		t.Fatalf("the attempts the ends of d's two joins name = %v, want [1 2]", attempts)
	}

}
