package record

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestARowKeepsTheNewestPriorityThatDispatchShowed(t *testing.T) {
	t.Parallel()
	const key = "LEGION-1"
	st, records := migratedStore(t), NewStore()
	shows := func(level Priority, from string, seq int64) Issue {
		issue := issueFixture(key)
		issue.Priority, issue.Resolved, issue.PrioritySeq = NoPriority, Resolved{Priority: level, From: from, Known: true}, seq
		return issue
	}
	inTx(t, st, func(tx pgx.Tx) { must(t, writeIssue(context.Background(), tx, records, shows(P1, "LEGION-9", 5))) })
	for _, step := range []struct {
		name      string
		shown     Issue
		confirmed bool
		takes     bool
		want      Issue
	}{
		{name: "the same priority at a newer revision is confirmed", shown: shows(P1, "LEGION-9", 7), confirmed: true, want: shows(P1, "LEGION-9", 7)},
		{name: "the same priority at an older revision changes nothing", shown: shows(P1, "LEGION-9", 6), want: shows(P1, "LEGION-9", 7)},
		{name: "another priority at an older revision changes nothing", shown: shows(P0, "LEGION-9", 6), want: shows(P1, "LEGION-9", 7)},
		{name: "another priority at the same revision is taken: an issue above it changed", shown: shows(P2, "LEGION-9", 7), takes: true, want: shows(P2, "LEGION-9", 7)},
		{name: "the same priority from another issue is taken", shown: shows(P2, "LEGION-8", 8), takes: true, want: shows(P2, "LEGION-8", 8)},
		{name: "another priority at a newer revision is taken", shown: shows(P0, "", 9), takes: true, want: shows(P0, "", 9)},
	} {
		inTx(t, st, func(tx pgx.Tx) {
			ctx := context.Background()
			confirmed, err := records.ConfirmPriority(ctx, tx, step.shown)
			must(t, err)
			if confirmed != step.confirmed {
				t.Errorf("%s: confirmed %t, want %t", step.name, confirmed, step.confirmed)
			}
			row, err := records.Issue(ctx, tx, key)
			must(t, err)
			if takes := row.ShowPriority(step.shown.Priority, step.shown.Resolved, step.shown.PrioritySeq); takes != step.takes {
				t.Errorf("%s: the row takes it %t, want %t", step.name, takes, step.takes)
			}
			must(t, writeIssue(ctx, tx, records, *row))
			got, err := records.Issue(ctx, tx, key)
			must(t, err)
			if got.Priority != step.want.Priority || got.Resolved != step.want.Resolved || got.PrioritySeq != step.want.PrioritySeq {
				t.Errorf("%s: the row holds %s, resolved %+v at %d, want %s, resolved %+v at %d", step.name, got.Priority, got.Resolved, got.PrioritySeq,
					step.want.Priority, step.want.Resolved, step.want.PrioritySeq)
			}
		})
	}
}
