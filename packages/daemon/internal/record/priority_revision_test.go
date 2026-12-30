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
	seeded := shows(P1, "LEGION-9", 5)
	inTx(t, st, func(tx pgx.Tx) { must(t, writeIssue(context.Background(), tx, records, seeded)) })
	for _, step := range []struct {
		name      string
		confirm   bool
		shown     Issue
		takes     bool
		confirmed bool
		want      Issue
	}{
		{name: "the same priority at a newer revision is confirmed", confirm: true, shown: shows(P1, "LEGION-9", 7), takes: true, confirmed: true, want: shows(P1, "LEGION-9", 7)},
		{name: "an older revision confirms nothing", confirm: true, shown: shows(P1, "LEGION-9", 6), want: shows(P1, "LEGION-9", 7)},
		{name: "another priority is not confirmed", confirm: true, shown: shows(P0, "LEGION-9", 9), takes: true, want: shows(P1, "LEGION-9", 7)},
		{name: "the same priority from another issue is not confirmed", confirm: true, shown: shows(P1, "LEGION-8", 9), takes: true, want: shows(P1, "LEGION-9", 7)},
		{name: "a writer with an older copy keeps the row's priority", shown: shows(P0, "LEGION-9", 6), want: shows(P1, "LEGION-9", 7)},
		{name: "a writer at the same revision records what an issue above changed", shown: shows(P2, "LEGION-9", 7), takes: true, want: shows(P2, "LEGION-9", 7)},
		{name: "a writer at a newer revision records its own", shown: shows(P0, "", 8), takes: true, want: shows(P0, "", 8)},
	} {
		inTx(t, st, func(tx pgx.Tx) {
			ctx := context.Background()
			row, err := records.Issue(ctx, tx, key)
			must(t, err)
			if takes := row.ShowPriority(step.shown.Priority, step.shown.Resolved, step.shown.PrioritySeq); takes != step.takes {
				t.Errorf("%s: the row takes what this revision shows %t, want %t", step.name, takes, step.takes)
			}
			if step.confirm {
				confirmed, err := records.ConfirmPriority(ctx, tx, step.shown)
				must(t, err)
				if confirmed != step.confirmed {
					t.Errorf("%s: confirmed %t, want %t", step.name, confirmed, step.confirmed)
				}
			} else {
				must(t, writeIssue(ctx, tx, records, step.shown))
			}
			got, err := records.Issue(ctx, tx, key)
			must(t, err)
			if got.Priority != step.want.Priority || got.Resolved != step.want.Resolved || got.PrioritySeq != step.want.PrioritySeq {
				t.Errorf("%s: the row holds %s, resolved %+v at %d, want %s, resolved %+v at %d", step.name, got.Priority, got.Resolved, got.PrioritySeq,
					step.want.Priority, step.want.Resolved, step.want.PrioritySeq)
			}
		})
	}
}
