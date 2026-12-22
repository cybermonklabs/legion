package record_test

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	. "github.com/sjawhar/legion/daemon/internal/record"
)

// Each task's taken merge owes its own merger's completion (SetMergerOwed): a's debt and c's are
// kept on their own rows, the clear of a's leaves the issue's mark owed while c's stands, the clear
// of c's ends it, and a task the plan does not hold answers its own entry alone. Its control is one
// debt for the whole issue, whose clear by a's completion drops c's too.
func TestEachTasksMergerDebtIsKeptOnItsOwnRow(t *testing.T) {
	st := migratedStore(t)
	records := NewStore()
	entries := func(tx pgx.Tx) map[string]int64 {
		t.Helper()
		stored, err := records.Plan(t.Context(), tx, planIssue, 1)
		must(t, err)
		got := map[string]int64{}
		for _, task := range stored.Tasks {
			got[task.Task] = task.MergerOwedEntry
		}
		return got
	}
	owes := func(tx pgx.Tx, task string, entry int64, want bool) {
		t.Helper()
		owed, err := records.SetMergerOwed(t.Context(), tx, planIssue, 1, task, entry)
		must(t, err)
		if owed != want {
			t.Fatalf("after task %s's debt was set to entry %d, the issue owes a merger's completion: %t, want %t", task, entry, owed, want)
		}
	}
	inTx(t, st, func(tx pgx.Tx) {
		heldPlanTasks(t, tx)
		owes(tx, "a", 1, true)
		owes(tx, "c", 2, true)
		if got := entries(tx); got["a"] != 1 || got["b"] != 0 || got["c"] != 2 {
			t.Fatalf("the debts read back = %v, want a at 1 and c at 2", got)
		}
		owes(tx, "a", 0, true)
		if got := entries(tx); got["a"] != 0 || got["c"] != 2 {
			t.Fatalf("the debts after a's completion = %v, want a's cleared and c's still at 2", got)
		}
		owes(tx, "c", 0, false)
		owes(tx, "default", 3, true)
		if _, err := records.SetMergerOwed(t.Context(), tx, planIssue, 1, "a", -1); err == nil {
			t.Fatal("a debt at entry -1 was written; want it refused")
		}
	})
}

// A merger's start that waits for its agent keeps the owner's sign-off mark it was owed
// (WaitedStart.AfterSignOff), read back with the task's row, and the end of the task's wait clears it
// with the rest of the kept start. Its control is a start kept with no mark, which reads none.
func TestAWaitedStartKeepsTheMergersSignOffMark(t *testing.T) {
	st := migratedStore(t)
	records := NewStore()
	since := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	mark := func(tx pgx.Tx) bool {
		t.Helper()
		stored, err := records.Plan(t.Context(), tx, planIssue, 1)
		must(t, err)
		task, _ := stored.TaskOf("a")
		return task.AfterSignOff
	}
	inTx(t, st, func(tx pgx.Tx) {
		heldPlanTasks(t, tx)
		must(t, records.SetStepWait(t.Context(), tx, planIssue, 1, "a", StepWaitAgent, &since))
		must(t, records.KeepWaitedStart(t.Context(), tx, planIssue, 1, "a", WaitedStart{StepWaitFrom: "merging", AgentWaitEffect: 7, AfterSignOff: true}))
		if !mark(tx) {
			t.Fatal("the merger's start kept for after its wait reads no sign-off mark, want the mark it was owed")
		}
		must(t, records.KeepWaitedStart(t.Context(), tx, planIssue, 1, "a", WaitedStart{StepWaitFrom: "merging", AgentWaitEffect: 8}))
		if mark(tx) {
			t.Fatal("a start kept with no sign-off mark reads one")
		}
		must(t, records.KeepWaitedStart(t.Context(), tx, planIssue, 1, "a", WaitedStart{StepWaitFrom: "merging", AgentWaitEffect: 9, AfterSignOff: true}))
		must(t, records.MoveTask(t.Context(), tx, taskOf(t, tx, planIssue, 1, "a").ID, TaskPlace{Kind: PlaceStep, Position: 1}, TaskRunning))
		if mark(tx) {
			t.Fatal("the task's move kept the sign-off mark of the start it kept, want it cleared with that start")
		}
	})
}

func TestAWaitedStartKeepsTheUnprovedSignOffReason(t *testing.T) {
	st := migratedStore(t)
	records := NewStore()
	ctx := t.Context()
	since := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	const reason = "a merger start of this generation is recorded"
	inTx(t, st, func(tx pgx.Tx) {
		heldPlanTasks(t, tx)
		must(t, records.SetStepWait(ctx, tx, planIssue, 1, "a", StepWaitAgent, &since))
		must(t, records.KeepWaitedStart(ctx, tx, planIssue, 1, "a", WaitedStart{
			StepWaitFrom: "merging", AgentWaitEffect: 7, SignOffUnproved: reason,
		}))
	})
	inTx(t, st, func(tx pgx.Tx) {
		task := taskOf(t, tx, planIssue, 1, "a")
		if task.SignOffUnproved != reason || task.AfterSignOff {
			t.Fatalf("reloaded credit = %q, proved %t; want %q without priority", task.SignOffUnproved, task.AfterSignOff, reason)
		}
		must(t, records.MoveTask(ctx, tx, task.ID, TaskPlace{Kind: PlaceStep, Position: 1}, TaskRunning))
		if got := taskOf(t, tx, planIssue, 1, "a").SignOffUnproved; got != "" {
			t.Fatalf("reason after the move = %q; want none", got)
		}
	})
}
