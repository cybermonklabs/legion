package record

import (
	"context"
	"regexp"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/workerevent"
)

// The first claim of a state or worker row stores the row's nonce before anything of it is published, and every later
// claim reads the same one, so each retry goes out under one publication id. No two rows share a nonce, and a row of
// another lane has none. It catches a claim that draws a new nonce for a retry, which the stream would store twice.
func TestAStateOrWorkerRowKeepsTheNonceOfItsFirstClaim(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	now := time.Date(2027, 1, 2, 3, 0, 0, 0, time.UTC)
	worker, err := NewOutboxRow("LEGION", WorkerEvent{Project: "LEGION", Run: stateRun, At: now, Events: []workerevent.Event{{
		Kind: "end", Issue: "LEGION-1", Role: "implementer", Session: "session-1",
	}}}, now)
	must(t, err)
	inTx(t, st, func(tx pgx.Tx) {
		for _, row := range []OutboxRow{stateChangeRow(t, "LEGION", "LEGION-1", now), worker} {
			must(t, records.Enqueue(ctx, tx, row))
		}
		must(t, records.EnqueueGatedSteps(ctx, tx, GatedStepsPublish{Project: "LEGION", Steps: []DesignStep{DesignStepSpec}}, now))
	})
	claim := func(kind OutboxKind, at time.Time) OutboxRow {
		t.Helper()
		var claimed OutboxRow
		inTx(t, st, func(tx pgx.Tx) {
			var id int64
			must(t, tx.QueryRow(ctx, `select id from outbox where kind = $1`, string(kind)).Scan(&id))
			var ok bool
			var err error
			claimed, ok, err = records.ClaimRow(ctx, tx, id, at, time.Minute)
			must(t, err)
			if !ok {
				t.Fatalf("the %s row was not claimable at %s", kind, at)
			}
		})
		return claimed
	}

	nonces := map[string]OutboxKind{}
	for _, kind := range []OutboxKind{OutboxKindStateChange, OutboxKindWorkerEvent} {
		first := claim(kind, now)
		if !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(first.PublishNonce) {
			t.Fatalf("the first claim of the %s row gives the nonce %q, want 32 lowercase hexadecimal digits", kind, first.PublishNonce)
		}
		if other, taken := nonces[first.PublishNonce]; taken {
			t.Fatalf("the %s row and the %s row share the nonce %s", kind, other, first.PublishNonce)
		}
		nonces[first.PublishNonce] = kind
		inTx(t, st, func(tx pgx.Tx) {
			retried, err := records.RetryLeasedOutbox(ctx, tx, first.ID, first.LeaseToken, now, "no acknowledgement", nil)
			must(t, err)
			if !retried {
				t.Fatalf("the %s row was not put back for a retry", kind)
			}
		})
		if again := claim(kind, now); again.PublishNonce != first.PublishNonce || again.LeaseToken == first.LeaseToken {
			t.Fatalf("the retry of the %s row has the nonce %s, want %s under a lease of its own", kind, again.PublishNonce, first.PublishNonce)
		}
		if expired := claim(kind, now.Add(2*time.Minute)); expired.PublishNonce != first.PublishNonce {
			t.Fatalf("the %s row claimed after its lease ran out has the nonce %s, want %s", kind, expired.PublishNonce, first.PublishNonce)
		}
	}
	if other := claim(OutboxKindGatedStepsPublish, now); other.PublishNonce != "" {
		t.Fatalf("the gated-steps row has the nonce %q, want none", other.PublishNonce)
	}
}
