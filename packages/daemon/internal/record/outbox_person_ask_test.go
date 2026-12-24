package record

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestAPersonAskEpisodeIsNotQueuedAgainAfterDelivery(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	records := NewStore()
	ctx := context.Background()
	now := time.Now().UTC()
	const issue = "LEGION-17"
	ask := PersonAsk{Question: "Is this a defect?", Episode: "closed-check-failed:1"}
	queue := func(issue string, ask PersonAsk) {
		inTx(t, st, func(tx pgx.Tx) {
			must(t, EnqueuePersonAsk(ctx, records, tx, issue, ask, now))
		})
	}
	rows := func(tx pgx.Tx, issue string) []OutboxRow {
		t.Helper()
		got, err := records.DueRows(ctx, tx, "LEGION", issue, []OutboxKind{OutboxKindPersonAsk}, now)
		must(t, err)
		return got
	}
	queue(issue, ask)
	queue(issue, ask)
	inTx(t, st, func(tx pgx.Tx) {
		got := rows(tx, issue)
		if len(got) != 1 {
			t.Fatalf("queued %d rows for one episode, want 1", len(got))
		}
		row, ok, err := records.ClaimRow(ctx, tx, got[0].ID, now, time.Minute)
		must(t, err)
		if !ok {
			t.Fatal("could not claim the queued ask")
		}
		must(t, records.FinishOutbox(ctx, tx, row.ID, row.LeaseToken))
	})
	queue(issue, ask)
	queue("LEGION-18", ask)
	inTx(t, st, func(tx pgx.Tx) {
		if got := len(rows(tx, issue)); got != 0 {
			t.Fatalf("queued %d rows for the already delivered episode, want none", got)
		}
		if got := len(rows(tx, "LEGION-18")); got != 1 {
			t.Fatalf("queued %d rows on another issue with the same episode, want 1", got)
		}
	})
}
