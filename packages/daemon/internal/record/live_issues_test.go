package record_test

import (
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	. "github.com/sjawhar/legion/daemon/internal/record"
)

func TestLiveIssuesReadsTheRecordsOfTheProjectThatAreNotFinished(t *testing.T) {
	t.Parallel()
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

		live, err := records.LiveIssues(t.Context(), tx, "LEGION")
		if err != nil {
			t.Fatalf("read the live issues: %v", err)
		}
		if got, want := keysOf(live), []string{"LEGION-1", "LEGION-3", "LEGION-4", "LEGION-6"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("live issues = %v, want %v: unfinished, set back to todo or holding a slot, by key", got, want)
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

func TestDispatchIssuesOfReadsTheKeysItIsAsked(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	records := NewStore()
	inTx(t, st, func(tx pgx.Tx) {
		for _, reading := range []DispatchReading{
			{Key: "LEGION-10", Project: "LEGION", Seq: 3, Status: Carry("todo"), Parent: Carry(""), Unmet: Carry([]string{"LEGION-12", "LEGION-11", "OTHER-11"})},
			{Key: "LEGION-11", Project: "LEGION", Seq: 4, Status: Carry("done"), Parent: Carry(""), Unmet: Carry[[]string](nil)},
			{Key: "LEGION-12", Project: "LEGION", Seq: 5, Status: Carry("todo"), Parent: Carry("")},
			{Key: "LEGION-13", Project: "LEGION", Seq: 6, Status: Carry("todo"), Parent: Carry(""), Unmet: Carry([]string{})},
			{Key: "OTHER-11", Project: "OTHER", Seq: 8, Status: Carry("done"), Parent: Carry(""), Unmet: Carry([]string{})},
		} {
			must(t, records.PutDispatchIssue(t.Context(), tx, reading))
		}
		must(t, records.PutDispatchClaim(t.Context(), tx, "LEGION-10", "session:s-1", 9))
		must(t, records.PutRankOrder(t.Context(), tx, "LEGION", 1, []string{"LEGION-12", "LEGION-10"}))

		rows, err := records.DispatchIssuesOf(t.Context(), tx, []string{"LEGION-10"})
		if err != nil {
			t.Fatalf("read the mirror of LEGION-10: %v", err)
		}
		want := []DispatchIssueRow{{Key: "LEGION-10", Project: "LEGION", Status: "todo", Unmet: []string{"LEGION-12", "LEGION-11", "OTHER-11"}, UnmetKnown: true,
			Seq: 3, ClaimedBy: "session:s-1", ClaimSeq: 9, Labels: []string{}, Place: 1, Placed: true}}
		if !reflect.DeepEqual(rows, want) {
			t.Fatalf("the mirror of LEGION-10 = %#v, want %#v: its row alone, which names the blockers Dispatch reports unmet, and none of theirs", rows, want)
		}
		rows, err = records.DispatchIssuesOf(t.Context(), tx, []string{"OTHER-11", "LEGION-12", "LEGION-99"})
		if err != nil {
			t.Fatalf("read the mirror of three keys: %v", err)
		}
		want = []DispatchIssueRow{
			{Key: "LEGION-12", Project: "LEGION", Status: "todo", Seq: 5, Labels: []string{}, Place: 0, Placed: true},
			{Key: "OTHER-11", Project: "OTHER", Status: "done", Unmet: []string{}, UnmetKnown: true, Seq: 8, Labels: []string{}},
		}
		if !reflect.DeepEqual(rows, want) {
			t.Fatalf("the mirror of OTHER-11, LEGION-12 and LEGION-99 = %#v, want %#v: the mirrored keys, whatever project they are in, by key", rows, want)
		}
		if none, err := records.DispatchIssuesOf(t.Context(), tx, nil); err != nil || len(none) != 0 {
			t.Fatalf("the mirror of no key = %#v, %v; want none", none, err)
		}
	})
}
