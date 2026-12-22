package record

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// A taken-merge mark is <issue>:<generation>:<task>:<repo>#<number> under the source
// workflow-taken-merge, and reads back as the task and the merge it was written for: a task id that
// holds a ':' and a '#', a repository name that holds a '#', and the task "" of a run with no plan
// rows among them. A key with no task, no '#' or no number is refused.
//
// The faults it catches are a change of the stored bytes, which leaves every mark already written
// unread, and a split at another ':' or '#' than the last, which reads such a task or repository
// wrong.
func TestATakenMergeMarkReadsBackAsItsTaskAndMerge(t *testing.T) {
	t.Parallel()
	if TakenMergeSource != "workflow-taken-merge" {
		t.Fatalf("the source of the marks is %q, want workflow-taken-merge, the source every stored mark holds", TakenMergeSource)
	}
	const prefix = planIssue + ":3:"
	for _, tc := range []struct {
		task  string
		merge TakenMerge
		key   string
	}{
		{"a", TakenMerge{Repo: "sjawhar/legion", Number: 42}, planIssue + ":3:a:sjawhar/legion#42"},
		{"a:b#c", TakenMerge{Repo: "org/x#y", Number: 7}, planIssue + ":3:a:b#c:org/x#y#7"},
		{"", TakenMerge{Repo: "sjawhar/legion", Number: 1}, planIssue + ":3::sjawhar/legion#1"},
	} {
		key := takenMergeKey(planIssue, 3, tc.task, tc.merge)
		if key != tc.key {
			t.Errorf("the mark of task %q and %+v is %q, want %q", tc.task, tc.merge, key, tc.key)
		}
		task, merge, err := parseTakenMerge(planIssue, prefix, key)
		if err != nil || task != tc.task || merge != tc.merge {
			t.Errorf("the mark %q reads as task %q and %+v (%v), want task %q and %+v", key, task, merge, err, tc.task, tc.merge)
		}
	}
	for _, key := range []string{prefix + "a", prefix + "a:sjawhar/legion", prefix + "a:sjawhar/legion#x"} {
		if task, merge, err := parseTakenMerge(planIssue, prefix, key); err == nil {
			t.Errorf("the mark %q reads as task %q and %+v, want it refused", key, task, merge)
		}
	}
}

// The record keeps one witness for each task and generation (KeepTakenMerge): the first mark of a
// task is written, the same mark again writes nothing and answers no error, and another merge of the
// same task on the same generation is refused, writing nothing; the same task keeps a witness of its
// own on another generation. TakenMergeOf reads one task's witness and not the witness of a task
// whose id extends its own past a ':', and TakenMerges reads every task's of a generation. Two
// marks of one task, and a mark with no number, are a record no write makes, and fail each read and
// the write.
//
// The faults it catches are a write that puts a second witness beside a task's first, a repeat
// that is refused, a read of one task that takes a longer task's mark as its own, and a read that
// passes over two witnesses of one task.
func TestTheRecordKeepsOneTakenMergeWitnessForEachTaskAndGeneration(t *testing.T) {
	st := migratedStore(t)
	ctx := context.Background()
	records := NewStore()
	first, other, longer := TakenMerge{Repo: "sjawhar/legion", Number: 42}, TakenMerge{Repo: "sjawhar/legion", Number: 43}, TakenMerge{Repo: "org/x#y", Number: 7}
	inTx(t, st, func(tx pgx.Tx) {
		must(t, KeepTakenMerge(ctx, records, tx, planIssue, 3, "a", first))
		must(t, KeepTakenMerge(ctx, records, tx, planIssue, 3, "a:b#c", longer))
		must(t, KeepTakenMerge(ctx, records, tx, planIssue, 3, "a", first))
		if err := KeepTakenMerge(ctx, records, tx, planIssue, 3, "a", other); err == nil || !strings.Contains(err.Error(), "already") {
			t.Fatalf("a second witness #43 of task a on generation 3 = %v, want it refused: a keeps #42", err)
		}
		must(t, KeepTakenMerge(ctx, records, tx, planIssue, 4, "a", other))
		marks, err := ProcessedUnder(ctx, tx, TakenMergeSource, planIssue+":3:")
		must(t, err)
		slices.Sort(marks)
		if want := []string{planIssue + ":3:a:b#c:org/x#y#7", planIssue + ":3:a:sjawhar/legion#42"}; !slices.Equal(marks, want) {
			t.Fatalf("the marks of generation 3 are %q, want each task's first witness once %q", marks, want)
		}
		taken, err := TakenMerges(ctx, tx, planIssue, 3)
		must(t, err)
		if want := map[string]TakenMerge{"a": first, "a:b#c": longer}; !maps.Equal(taken, want) {
			t.Fatalf("the witnesses of generation 3 read %+v, want %+v", taken, want)
		}
		for _, tc := range []struct {
			generation uint64
			task       string
			merge      TakenMerge
			held       bool
		}{
			{3, "a", first, true},
			{3, "a:b#c", longer, true},
			{3, "a:b", TakenMerge{}, false},
			{3, "b", TakenMerge{}, false},
			{4, "a", other, true},
		} {
			merge, held, err := TakenMergeOf(ctx, tx, planIssue, tc.generation, tc.task)
			if err != nil || held != tc.held || merge != tc.merge {
				t.Errorf("the witness of task %q on generation %d reads %+v, held %t (%v), want %+v, held %t",
					tc.task, tc.generation, merge, held, err, tc.merge, tc.held)
			}
		}
	})
	inTx(t, st, func(tx pgx.Tx) {
		for _, id := range []string{planIssue + ":5:a:sjawhar/legion#42", planIssue + ":5:a:sjawhar/legion#43", planIssue + ":6:a:sjawhar/legion"} {
			_, err := records.MarkProcessed(ctx, tx, TakenMergeSource, id)
			must(t, err)
		}
		if _, err := TakenMerges(ctx, tx, planIssue, 5); err == nil || !strings.Contains(err.Error(), "took both") {
			t.Errorf("the read of generation 5, where a holds #42 and #43, = %v, want it refused", err)
		}
		if _, _, err := TakenMergeOf(ctx, tx, planIssue, 5, "a"); err == nil || !strings.Contains(err.Error(), "took both") {
			t.Errorf("the read of task a on generation 5, which holds #42 and #43, = %v, want it refused", err)
		}
		if err := KeepTakenMerge(ctx, records, tx, planIssue, 5, "a", first); err == nil {
			t.Errorf("a write of task a on generation 5, which holds #42 and #43, answered no error, want it refused")
		}
		if _, err := TakenMerges(ctx, tx, planIssue, 6); err == nil || !strings.Contains(err.Error(), "want task, repository and number") {
			t.Errorf("the read of generation 6, whose mark names no number, = %v, want it refused", err)
		}
	})
}

// A carry that carries its run keeps each task's witness that its work is on main
// (TakenMergeSource) in the generation it is carried to, byte for byte under the new generation, a
// task whose id holds a ':' and a '#' and a repository whose name holds a '#' among them; a copy
// that starts the plan fresh keeps none. A task that keeps the same witness in the new generation
// already keeps it once, and a task that keeps another witness there fails the carry, which writes
// no second: the record keeps a task's first witness on a generation and never a second.
//
// The fault it catches is a carry that copies the marks past that rule, writing a second witness
// beside the task's first, a record the workflow core's load refuses.
func TestACarryKeepsEachTasksFirstTakenMerge(t *testing.T) {
	st := migratedStore(t)
	ctx := context.Background()
	v, tasks, steps := ownersPlan(planIssue, 1, 1, planOwner, planGivenAt)
	marks := func(tx pgx.Tx, generation string) []string {
		t.Helper()
		ids, err := ProcessedUnder(ctx, tx, TakenMergeSource, planIssue+":"+generation+":")
		must(t, err)
		slices.Sort(ids)
		return ids
	}
	mark := func(tx pgx.Tx, id string) {
		t.Helper()
		_, err := NewStore().MarkProcessed(ctx, tx, TakenMergeSource, id)
		must(t, err)
	}
	inTx(t, st, func(tx pgx.Tx) {
		putPlan(t, tx, v, tasks, steps)
		mark(tx, planIssue+":1:a:sjawhar/legion#42")
		mark(tx, planIssue+":1:a:b#c:org/x#y#7")
		mark(tx, planIssue+":3:a:sjawhar/legion#42")
		mark(tx, planIssue+":4:a:sjawhar/legion#43")
	})
	inTx(t, st, func(tx pgx.Tx) {
		must(t, NewStore().CarryPlan(ctx, tx, planIssue, 1, 2, true))
		if got, want := marks(tx, "2"), []string{planIssue + ":2:a:b#c:org/x#y#7", planIssue + ":2:a:sjawhar/legion#42"}; !slices.Equal(got, want) {
			t.Fatalf("the carry with its run marks %q on generation 2, want each task's witness %q", got, want)
		}
		must(t, NewStore().CarryPlan(ctx, tx, planIssue, 1, 5, false))
		if got := marks(tx, "5"); len(got) != 0 {
			t.Fatalf("the fresh copy marks %q on generation 5, want none", got)
		}
		must(t, NewStore().CarryPlan(ctx, tx, planIssue, 1, 3, true))
		if got, want := marks(tx, "3"), []string{planIssue + ":3:a:b#c:org/x#y#7", planIssue + ":3:a:sjawhar/legion#42"}; !slices.Equal(got, want) {
			t.Fatalf("the carry onto a generation where a keeps the same witness marks %q there, want each witness once %q", got, want)
		}
	})
	inTx(t, st, func(tx pgx.Tx) {
		err := NewStore().CarryPlan(ctx, tx, planIssue, 1, 4, true)
		if err == nil {
			t.Errorf("the carry onto a generation where a keeps the witness #43 answered no error, want it refused")
		}
		if got := marks(tx, "4"); slices.Contains(got, planIssue+":4:a:sjawhar/legion#42") {
			t.Errorf("the carry onto a generation where a keeps the witness #43 marks %q there, want no second witness of a", got)
		}
	})
}

// A run with no plan rows keeps its one task's witness that its work is on main (task "") through a
// carry that carries its run, as admit's re-admission of an orphan carries it: the mark is the
// generation's and needs no plan row, and work on main never goes back. The carry writes no plan
// for it, and a copy that starts fresh keeps no witness.
//
// The fault it catches is a carry that returns before the marks where the run has no plan rows,
// so the carried run loses its witness.
func TestACarryKeepsTheWitnessOfARunWithNoPlanRows(t *testing.T) {
	st := migratedStore(t)
	ctx := context.Background()
	const issue = "LEGION-OLD"
	inTx(t, st, func(tx pgx.Tx) {
		_, err := NewStore().MarkProcessed(ctx, tx, TakenMergeSource, issue+":1::sjawhar/legion#42")
		must(t, err)
	})
	inTx(t, st, func(tx pgx.Tx) {
		must(t, NewStore().CarryPlan(ctx, tx, issue, 1, 2, true))
		must(t, NewStore().CarryPlan(ctx, tx, issue, 1, 3, false))
		carried, err := ProcessedUnder(ctx, tx, TakenMergeSource, issue+":2:")
		must(t, err)
		if want := []string{issue + ":2::sjawhar/legion#42"}; !slices.Equal(carried, want) {
			t.Errorf("the carry with its run of a run with no plan rows marks %q on generation 2, want its witness %q", carried, want)
		}
		fresh, err := ProcessedUnder(ctx, tx, TakenMergeSource, issue+":3:")
		must(t, err)
		if len(fresh) != 0 {
			t.Errorf("the fresh copy of a run with no plan rows marks %q on generation 3, want none", fresh)
		}
		if got := readPlan(t, tx, issue, 2); got != nil {
			t.Errorf("the carry of a run with no plan rows wrote the plan %#v, want none", got)
		}
	})
}
