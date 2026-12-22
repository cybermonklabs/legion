package record_test

import (
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	. "github.com/sjawhar/legion/daemon/internal/record"
)

// Admission must find a reopened tree even when its root is parked and holds no slot.
func TestLiveIssuesReadsTheRecordsOfTheProjectThatAreNotFinished(t *testing.T) {
	st := migratedStore(t)
	records := NewStore()
	issue := func(key, project string, at phase.Phase, status string) Issue {
		recorded := issueFixture(key)
		recorded.Project, recorded.Phase, recorded.Status, recorded.Parent = project, at, status, nil
		return recorded
	}
	inTx(t, st, func(tx pgx.Tx) {
		for _, recorded := range []Issue{
			issue("LEGION-1", "LEGION", phase.Implementing, "in_progress"),
			issue("LEGION-2", "LEGION", phase.Done, "done"),
			issue("LEGION-3", "LEGION", phase.Done, "todo"),
			issue("LEGION-4", "LEGION", phase.Done, "done"),
			issue("LEGION-5", "LEGION", phase.Done, "backlog"),
			issue("LEGION-6", "LEGION", phase.Admitted, "todo"),
			issue("OTHER-1", "OTHER", phase.Implementing, "in_progress"),
		} {
			seedAt(t, tx, recorded, recorded.Phase)
		}
		must(t, records.PutSlot(t.Context(), tx, Slot{Issue: "LEGION-4", Index: 0, AdmittedAt: time.Date(2026, 10, 28, 0, 0, 0, 0, time.UTC)}))
		must(t, records.MarkTreeReopened(t.Context(), tx, "LEGION-4", 7))
		must(t, records.MarkTreeReopened(t.Context(), tx, "LEGION-5", 8))

		live, err := records.LiveIssues(t.Context(), tx, "LEGION")
		if err != nil {
			t.Fatalf("read the live issues: %v", err)
		}
		if got, want := keysOf(live), []string{"LEGION-1", "LEGION-3", "LEGION-4", "LEGION-5", "LEGION-6"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("live issues = %v, want %v: unfinished, set back to todo, holding a slot or reopened, by key", got, want)
		}
		if got := live[3].TreeReopenedEpoch; got != 8 {
			t.Fatalf("LEGION-5's reopened epoch = %d, want 8", got)
		}
		must(t, records.MarkTreeReopened(t.Context(), tx, "LEGION-5", 0))
		live, err = records.LiveIssues(t.Context(), tx, "LEGION")
		must(t, err)
		if got, want := keysOf(live), []string{"LEGION-1", "LEGION-3", "LEGION-4", "LEGION-6"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("live issues after clearing the reopened epoch = %v, want %v", got, want)
		}

		named, err := records.IssuesOf(t.Context(), tx, "LEGION", []string{"LEGION-5", "OTHER-1", "LEGION-2", "LEGION-9"})
		if err != nil {
			t.Fatalf("read issues by key: %v", err)
		}
		if got, want := keysOf(named), []string{"LEGION-2", "LEGION-5"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("issues by key = %v, want %v: the project's recorded keys, by key", got, want)
		}
		if none, err := records.IssuesOf(t.Context(), tx, "LEGION", nil); err != nil || len(none) != 0 {
			t.Fatalf("issues of no key = %v, %v; want none", none, err)
		}
	})
}

// A judgement of an issue's blockers reads that issue's mirrored row and the rows of what it waits
// on, never the whole project's mirror, which keeps a row of every issue the project ever had. A
// blocker's own blockers are not read. A blocker of another project is, and under the project its
// own key names: an issue may wait on an issue outside the project, and a blocker whose row the
// judgement cannot read would count as unfinished for ever.
func TestDispatchIssuesOfReadsTheKeysAndWhatTheyWaitOn(t *testing.T) {
	st := migratedStore(t)
	records := NewStore()
	inTx(t, st, func(tx pgx.Tx) {
		for _, reading := range []DispatchReading{
			{Key: "LEGION-10", Project: "LEGION", Seq: 3, Status: Carry("todo"), Parent: Carry(""), Blockers: Carry([]string{"LEGION-12", "LEGION-11", "OTHER-11"})},
			{Key: "LEGION-11", Project: "LEGION", Seq: 4, Status: Carry("done"), Parent: Carry(""), Blockers: Carry[[]string](nil)},
			{Key: "LEGION-12", Project: "LEGION", Seq: 5, Status: Carry("todo"), Parent: Carry(""), Blockers: Carry([]string{"LEGION-13"})},
			{Key: "LEGION-13", Project: "LEGION", Seq: 6, Status: Carry("todo"), Parent: Carry(""), Blockers: Carry[[]string](nil)},
			{Key: "LEGION-14", Project: "LEGION", Seq: 7, Status: Carry("todo"), Parent: Carry(""), Blockers: Carry[[]string](nil)},
			{Key: "OTHER-11", Project: "OTHER", Seq: 8, Status: Carry("done"), Parent: Carry(""), Blockers: Carry[[]string](nil)},
		} {
			must(t, records.PutDispatchIssue(t.Context(), tx, reading))
		}
		must(t, records.PutDispatchClaim(t.Context(), tx, "LEGION-10", "session:s-1", 9))

		rows, err := records.DispatchIssuesOf(t.Context(), tx, []string{"LEGION-10"})
		if err != nil {
			t.Fatalf("read the mirror of LEGION-10: %v", err)
		}
		want := []DispatchIssueRow{
			{Key: "LEGION-10", Project: "LEGION", Status: "todo", Blockers: []string{"LEGION-12", "LEGION-11", "OTHER-11"}, Seq: 3, ClaimedBy: "session:s-1", ClaimSeq: 9, Labels: []string{}},
			{Key: "LEGION-11", Project: "LEGION", Status: "done", Blockers: []string{}, Seq: 4, Labels: []string{}},
			{Key: "LEGION-12", Project: "LEGION", Status: "todo", Blockers: []string{"LEGION-13"}, Seq: 5, Labels: []string{}},
			{Key: "OTHER-11", Project: "OTHER", Status: "done", Blockers: []string{}, Seq: 8, Labels: []string{}},
		}
		if !reflect.DeepEqual(rows, want) {
			t.Fatalf("the mirror of LEGION-10 = %#v, want %#v: its row and its blockers', whatever project they are in, by key", rows, want)
		}
		if none, err := records.DispatchIssuesOf(t.Context(), tx, nil); err != nil || len(none) != 0 {
			t.Fatalf("the mirror of no key = %#v, %v; want none", none, err)
		}
	})
}
