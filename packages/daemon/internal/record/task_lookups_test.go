package record

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// The row a role's next entry on a task builds on is that task's own: where task a's implementer
// raised the role's highest entry, the row now on task b is b's step's row, never a's, so b's step
// takes neither the record a's agent named last nor a's counts of rounds.
func TestTheRowNowOfARoleOnATaskIsThatTasksOwnRow(t *testing.T) {
	t.Parallel()
	tx := runFixtureTx(t)
	const issue = "INFRA-12"
	a := start(t, tx, issue, StepPlace{Task: "a", Kind: PlaceStep, Place: 1}, "legion-legion-infra-12-implementer", planGivenAt)
	b := start(t, tx, issue, StepPlace{Task: "b", Kind: PlaceStep, Place: 1}, "legion-legion-infra-12-implementer-2", planGivenAt)
	a.Role, b.Role = claim.RoleImplementer, claim.RoleImplementer
	a.Entry.Entry, b.Entry.Entry = 2, 1
	runs := []Run{a, b}
	rows := []PhaseRow{
		{Issue: issue, Role: claim.RoleImplementer, StepTask: "a", StepPlace: 1, HandoffCommit: "head-a", Rounds: 3},
		{Issue: issue, Role: claim.RoleImplementer, StepTask: "b", StepPlace: 1, HandoffCommit: "head-b"},
	}
	if now := rowNow(rows, runs, issue, claim.RoleImplementer); now.StepTask != "a" {
		t.Fatalf("premise: the implementer's row now over every task = %+v, want a's, the task of its highest entry", now)
	}
	if got := TaskRowNow(rows, runs, issue, "b", claim.RoleImplementer); got.StepTask != "b" || got.HandoffCommit != "head-b" || got.Rounds != 0 {
		t.Fatalf("the implementer's row now on task b = %+v, want b's own row", got)
	}
	if got := TaskRowNow(rows, runs, issue, "a", claim.RoleImplementer); got.StepTask != "a" || got.HandoffCommit != "head-a" {
		t.Fatalf("the implementer's row now on task a = %+v, want a's own row", got)
	}
}

// The open step a request names is read on the task it names: b's run, which started before a's,
// stands for b however late a's start came, and with no task named the issue's latest open run
// stands, as before several tasks ran. A run of another generation is never read.
func TestTheOpenStepOfATaskIsThatTasksRun(t *testing.T) {
	t.Parallel()
	tx := runFixtureTx(t)
	const issue = "INFRA-12"
	b := start(t, tx, issue, StepPlace{Task: "b", Kind: PlaceStep, Place: 2}, "legion-legion-infra-12-architect", planGivenAt)
	a := start(t, tx, issue, StepPlace{Task: "a", Kind: PlaceStep, Place: 1}, "legion-legion-infra-12-implementer", planGivenAt.Add(time.Minute))
	store := NewStore()
	for _, tc := range []struct {
		task       string
		generation uint64
		want       StepEntry
	}{
		{"b", 1, StepEntry{Place: b.Ref.Place(), Starts: b.Ref.Starts()}},
		{"a", 1, StepEntry{Place: a.Ref.Place(), Starts: a.Ref.Starts()}},
		{"", 1, StepEntry{Place: a.Ref.Place(), Starts: a.Ref.Starts()}},
		{"b", 2, StepEntry{}},
	} {
		got, err := store.OpenStep(t.Context(), tx, issue, tc.generation, tc.task)
		if err != nil || got != tc.want {
			t.Errorf("OpenStep(%s, generation %d, task %q) = %+v, %v; want %+v", issue, tc.generation, tc.task, got, err, tc.want)
		}
	}
}
