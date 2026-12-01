package record

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// The count of an issue's returns (Issue.Returns, Fence.Returns) is a fact of the issue's own
// record: RaiseReturns raises it, and a write of a copy read before the raise keeps it (PutIssue).
// Every outbox row takes the count its issue stands at when the row is inserted, whoever inserts
// it (the trigger outbox_returns of migration 20261122154645_issue_facts), a row the release
// before inserts naming no count among them, and the outbox reads it back with the row's payload
// (DecodeOutboxPayload). So a stop queued before a return is late after it (LateAt) though the
// return moved no phase entry, and one queued after it is not; and a row a fact queued before the
// return that fact makes takes the count the fact leaves the issue at, as it takes the entry
// (RefenceFactRows).
func TestEveryRowCarriesTheCountOfReturnsItsIssueStoodAt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	const key = "LEGION-208"
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	stop := SuperviseRequest{Op: "suspend", Tree: key, Role: claim.RoleImplementer, Reason: key + " is backlog"}
	var stale Issue
	inTx(t, st, func(tx pgx.Tx) {
		putRoot(t, ctx, records, tx, key)
		read, err := records.Issue(ctx, tx, key)
		must(t, err)
		stale = *read
	})
	queue := func(fact context.Context, payload OutboxPayload) int64 {
		t.Helper()
		var id int64
		inTx(t, st, func(tx pgx.Tx) {
			must(t, EnqueueFenced(fact, tx, records, key, payload, now))
			must(t, tx.QueryRow(ctx, `select max(id) from outbox where issue = $1`, key).Scan(&id))
		})
		return id
	}
	row := func(id int64) (OutboxRow, OutboxPayload) {
		t.Helper()
		read, err := scanOutbox(st.Pool().QueryRow(ctx, `select `+outboxColumns+` from outbox where id = $1`, id))
		must(t, err)
		payload, err := DecodeOutboxPayload(read)
		must(t, err)
		return read, payload
	}
	fence := func() Fence {
		t.Helper()
		var at Fence
		inTx(t, st, func(tx pgx.Tx) {
			var err error
			at, err = ReadFence(ctx, tx, records, key, false)
			must(t, err)
		})
		return at
	}

	before := queue(ctx, stop)
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.RaiseReturns(ctx, tx, key))
		must(t, records.PutIssue(ctx, tx, stale))
	})
	after := queue(ctx, stop)
	var releaseBefore int64
	inTx(t, st, func(tx pgx.Tx) {
		queued, err := NewFencedRow(ctx, tx, records, key, stop, now)
		must(t, err)
		must(t, tx.QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error) values ($1, $2, $3::jsonb, 0, $4, '')
			returning id`, string(queued.Kind), queued.Issue, string(queued.Payload), queued.NextAt).Scan(&releaseBefore))
	})

	at := fence()
	if at.Returns != 1 || at.Entry != 1 || at.Generation != 1 {
		t.Fatalf("%s stands at %+v after one return and a write of a copy read before it, want one return at entry 1 of run 1: PutIssue keeps the count", key, at)
	}
	for _, tc := range []struct {
		name    string
		id      int64
		returns int64
		late    bool
	}{
		{"the stop queued before the return", before, 0, true},
		{"the stop queued after it", after, 1, false},
		{"a stop a release before inserted naming no count", releaseBefore, 1, false},
	} {
		read, payload := row(tc.id)
		queued, _ := FenceOf(payload)
		if read.Returns != tc.returns || queued.Returns != tc.returns {
			t.Errorf("%s carries %d returns on its row and %d in its payload, want %d: each row takes the count its issue stands at when it is inserted", tc.name, read.Returns, queued.Returns, tc.returns)
		}
		if late := LateAt(at, payload); late != tc.late {
			t.Errorf("%s is late at %+v = %t, want %t: an effect queued before a return does nothing after it, whatever its phase entry", tc.name, at, late, tc.late)
		}
	}

	fact := WithFencedRows(ctx)
	inFact := queue(fact, stop)
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.RaiseReturns(fact, tx, key))
		must(t, records.RefenceFactRows(fact, tx))
	})
	at = fence()
	if read, payload := row(inFact); read.Returns != 2 || LateAt(at, payload) {
		t.Errorf("a row a fact queued before the return it then made carries %d returns and is late at %+v = %t, want 2 and not late: it is the fact's, and takes the count the fact leaves its issue at",
			read.Returns, at, LateAt(at, payload))
	}
	if _, payload := row(after); !LateAt(at, payload) {
		t.Errorf("the stop queued at one return is not late at %+v, want late: a second return refuses it too", at)
	}
}
