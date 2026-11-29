package record

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
)

// issues.branch_started_generation is the newest generation of an issue whose start of the
// working copy at the issue's branch has run (Issue.BranchStartedGeneration), and
// MarkBranchStarted, the supervisor's own statement, is its one writer: it raises the mark and
// never lowers it, and PutIssue names the column in neither its insert nor its update, as it does
// claim_left. Every site that records the issue writes a copy it read before its own fact, and
// the start runs on the claim's own lane, so a copy read before the mark would write the mark away,
// and the next start of the generation would start the working copy at the branch again. A key
// with no record writes nothing and is no error.
func TestMarkBranchStartedRaisesTheMarkAndPutIssueKeepsIt(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	key := "LEGION-213"
	read := func() *Issue {
		t.Helper()
		var got *Issue
		inTx(t, st, func(tx pgx.Tx) {
			var err error
			got, err = records.Issue(ctx, tx, key)
			must(t, err)
		})
		if got == nil {
			t.Fatalf("issue %s has no record", key)
		}
		return got
	}
	mark := func(generation uint64) {
		t.Helper()
		inTx(t, st, func(tx pgx.Tx) {
			must(t, records.MarkBranchStarted(ctx, tx, key, generation))
		})
	}

	first := issueFixture(key)
	first.Generation = 3
	first.BranchStartedGeneration = 2
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.PutIssue(ctx, tx, first))
	})
	stale := read()
	if stale.BranchStartedGeneration != 0 {
		t.Fatalf("the record PutIssue first wrote carries the branch start of generation %d, want 0: its insert names no branch_started_generation",
			stale.BranchStartedGeneration)
	}

	mark(2)
	if got := read().BranchStartedGeneration; got != 2 {
		t.Fatalf("after MarkBranchStarted of generation 2 the record carries %d, want 2", got)
	}
	mark(3)
	if got := read().BranchStartedGeneration; got != 3 {
		t.Fatalf("after MarkBranchStarted of generation 3 the record carries %d, want the mark raised to 3", got)
	}
	mark(2)
	if got := read().BranchStartedGeneration; got != 3 {
		t.Fatalf("after a late MarkBranchStarted of generation 2 the record carries %d, want 3: the mark is never lowered", got)
	}

	stale.Title = "Persist every workflow fact, renamed"
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.PutIssue(ctx, tx, *stale))
	})
	got := read()
	if got.Title != stale.Title {
		t.Fatalf("PutIssue of the copy read before the mark wrote title %q, want %q", got.Title, stale.Title)
	}
	if got.BranchStartedGeneration != 3 {
		t.Fatalf("PutIssue of a copy read before MarkBranchStarted left the branch start of generation %d, want the mark's 3", got.BranchStartedGeneration)
	}

	carrying := *got
	carrying.BranchStartedGeneration = 1
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.PutIssue(ctx, tx, carrying))
	})
	if got := read().BranchStartedGeneration; got != 3 {
		t.Fatalf("PutIssue of a copy carrying the branch start of generation 1 left %d, want the mark's 3", got)
	}

	inTx(t, st, func(tx pgx.Tx) {
		if err := records.MarkBranchStarted(ctx, tx, "LEGION-999", 3); err != nil {
			t.Fatalf("MarkBranchStarted of an issue with no record = %v, want no error", err)
		}
		unrecorded, err := records.Issue(ctx, tx, "LEGION-999")
		must(t, err)
		if unrecorded != nil {
			t.Fatalf("MarkBranchStarted of an issue with no record wrote %+v, want no record", unrecorded)
		}
	})
}
