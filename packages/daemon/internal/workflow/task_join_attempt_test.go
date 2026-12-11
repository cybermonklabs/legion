package workflow

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// Each join attempt has an identity. Task d needs a and c, and its first start queues join attempt
// 1. The owner stops d, and a later version starts d again with the same needs, which queues attempt
// 2 on the same branch. The end of attempt 1 arrives late: d's step still waits for its join and
// its entry is not raised. The end of attempt 2 then starts it. a and c are done and no step
// attests them, so no register_plan delivers a later version of this plan but one that changes the
// text of running tasks alone (plan.Refusals): version 2 is written and started as the workflow does
// for a version it takes (seedGivenVersion).
//
// The fault it catches is the end of a join that a stop and a start again replaced, which ends the
// wait of the join that came after it, since the branch, the needs and the wait are the same (its
// control: taskJoined without its comparison of the attempt, under which the end of attempt 1
// starts d's step and the assertion that it still waits fails).
func TestALateEndOfAnEarlierJoinDoesNotEndTheNextJoinsWait(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer:a"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"implementer:c"}, agents: []claim.Agent{"impl-c"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "d", steps: []string{"implementer:d"}, agents: []claim.Agent{"impl-d"}, needs: []string{"a", "c"}, state: record.TaskWaiting})
	seedTaskBranch(t, pool, root.Key, "a", "legion/"+root.Key)
	seedTaskBranch(t, pool, root.Key, "c", "legion/"+root.Key+".c")
	apply := applyFactsRaw(t, pool, engine)
	joinedAt := func(attempt int) intake.TaskJoined {
		return intake.TaskJoined{Issue: root.Key, Generation: root.Generation, Task: "d", Branch: "legion/" + root.Key + ".d", Needs: []string{"a", "c"}, Attempt: attempt}
	}
	onStored(t, pool, engine, root.Key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
		stored, err := engine.store.Plan(ctx, tx, issue.Key, issue.Generation)
		if err != nil {
			return err
		}
		return engine.startReady(ctx, tx, issue, stored, "", "")
	})
	if got := tasksOf(t, pool, engine, root.Key)["d"].JoinAttempt; got != 1 {
		t.Fatalf("d's first start queued join attempt %d, want 1", got)
	}

	joinFactSpent(t, "the owner's stop of d", apply("stop-d", ownersStop(t, issueOf(t, pool, engine, root.Key), "d")))
	seedGivenVersion(t, pool, engine, laterVersion(t, root.Key, root.Generation, 2,
		roleBlock("a", "implementer", ""), roleBlock("c", "implementer", ""), roleBlock("d", "implementer", " Again.", "a", "c")))

	if got := tasksOf(t, pool, engine, root.Key)["d"].JoinAttempt; got != 2 {
		t.Fatalf("d's start again queued join attempt %d, want 2", got)
	}
	if rows := joinRowsOf(t, pool, root.Key); !slices.Equal(rows, []string{"d at 1", "d at 1"}) {
		t.Fatalf("the task_branch rows of %s = %v, want d's attempt 1 and attempt 2, both at generation 1", root.Key, rows)
	}

	joinFactSpent(t, "the late end of d's attempt 1", apply("task-joined:1", joinedAt(1)))

	assertWaits(t, tasksOf(t, pool, engine, root.Key), "d", stepPlace(1), record.StepWaitJoin)
	if starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer); len(starts) != 0 {
		t.Fatalf("the implementer's starts of %s after the end of attempt 1 = %+v, want none: d's step waits for attempt 2", root.Key, starts)
	}
	assertNothingStarted(t, pool, root.Key, "d", stepPlace(1))

	joinFactSpent(t, "the end of d's attempt 2", apply("task-joined:2", joinedAt(2)))

	assertWaits(t, tasksOf(t, pool, engine, root.Key), "d", stepPlace(1), record.StepWaitNone)
	if starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer); len(starts) != 1 {
		t.Fatalf("the implementer's starts of %s after the end of attempt 2 = %+v, want d's one", root.Key, starts)
	}
}
