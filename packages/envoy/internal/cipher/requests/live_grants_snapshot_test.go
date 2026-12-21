package requests

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestTheListingJudgesExpiryAfterItsSnapshot(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	m, enrollment, key, _ := newFixture(t)
	old, err := m.Create(ctx, fixturePrincipal(t, m, enrollment), signRequestFor(t, m, key, 3600, "AUTO_TOKEN"), "")
	if err != nil || old.GrantID == nil {
		t.Fatalf("initial grant = %+v, %v", old, err)
	}

	tx, err := m.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	var transactionAt time.Time
	if err := tx.QueryRow(ctx, `select now()`).Scan(&transactionAt); err != nil {
		t.Fatalf("read the listing transaction's start: %v", err)
	}

	var oldEnd time.Time
	if err := m.Store.Pool.QueryRow(ctx, `update grants set expires_at=clock_timestamp() where id=$1 returning expires_at`, *old.GrantID).Scan(&oldEnd); err != nil {
		t.Fatalf("end the old grant on the database clock: %v", err)
	}
	if !transactionAt.Before(oldEnd) {
		t.Fatalf("listing transaction started at %s, want before the old grant's end %s", transactionAt, oldEnd)
	}
	successor, err := m.Create(ctx, fixturePrincipal(t, m, enrollment), signRequestFor(t, m, key, 3600, "AUTO_TOKEN"), "")
	if err != nil || successor.GrantID == nil || *successor.GrantID == *old.GrantID {
		t.Fatalf("grant after the old one ended = %+v, %v, want a successor", successor, err)
	}

	var successorAt, beforeListing time.Time
	var oldUnrevoked bool
	if err := m.Store.Pool.QueryRow(ctx, `select g.created_at, clock_timestamp(), old.revoked_at is null
		from grants g join grants old on old.id=$2 where g.id=$1`, *successor.GrantID, *old.GrantID).
		Scan(&successorAt, &beforeListing, &oldUnrevoked); err != nil {
		t.Fatalf("read the committed successor and unchanged old grant: %v", err)
	}
	if !successorAt.After(oldEnd) || !beforeListing.After(successorAt) || !oldUnrevoked {
		t.Fatalf("old end=%s, successor created=%s, before listing=%s, old unrevoked=%t; want an unrevoked old grant and a successor committed after its end before listing",
			oldEnd, successorAt, beforeListing, oldUnrevoked)
	}

	rows, err := tx.Query(ctx, liveGrantsQuery, enrollment)
	if err != nil {
		t.Fatalf("list grants in the earlier transaction: %v", err)
	}
	grants, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Grant])
	if err != nil {
		t.Fatalf("read the listing: %v", err)
	}
	if len(grants) != 1 || grants[0].ID != *successor.GrantID || grants[0].RequestID != successor.ID {
		t.Fatalf("listing = %+v, want only successor grant %s, not expired grant %s", grants, *successor.GrantID, *old.GrantID)
	}
}
