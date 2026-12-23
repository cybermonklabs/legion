package record

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// A row keeps the first publish its first attempt keeps, byte for byte, until the row is gone or
// is freed as queued again (below): a later keep under the same lease is answered that first
// publish and changes nothing, the next claim of the row after a retry reads it back, and a lease
// that does not hold the row keeps nothing and is ErrOutboxLeaseLost, as a row that is gone is. A
// row an enqueue queued again while a run held it is freed with no first publish, as the fresh row
// that enqueue stands for has none.
// The summary and the payload hold what a JSON column could rewrite if it kept them as a document
// of its own: an escape json.Marshal writes, a character it writes raw, and a raw `<`.
func TestARowKeepsItsFirstPublishUntilItIsGone(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	now := time.Date(2026, 12, 13, 8, 0, 0, 0, time.UTC)
	const issue = "LEGION-301"
	queue := func(artifact string) {
		t.Helper()
		inTx(t, st, func(tx pgx.Tx) {
			must(t, records.EnqueueDesignGates(ctx, tx, DesignGatesPublish{Issue: issue,
				Gates: []DesignGateDocument{{Step: DesignStepSpec, ArtifactID: artifact}}}, now))
		})
	}
	var id int64
	claim := func(at time.Time) OutboxRow {
		t.Helper()
		var claimed OutboxRow
		inTx(t, st, func(tx pgx.Tx) {
			var ok bool
			var err error
			claimed, ok, err = records.ClaimRow(ctx, tx, id, at, time.Minute)
			must(t, err)
			if !ok {
				t.Fatalf("outbox row %d was not claimable at %s", id, at)
			}
		})
		return claimed
	}
	keep := func(lease string, first FirstPublish) (FirstPublish, error) {
		t.Helper()
		var kept FirstPublish
		var err error
		inTx(t, st, func(tx pgx.Tx) { kept, err = records.KeepFirstPublish(ctx, tx, id, lease, first) })
		return kept, err
	}
	read := func() OutboxRow {
		t.Helper()
		row, err := scanOutbox(st.Pool().QueryRow(ctx, `select `+outboxColumns+` from outbox where id = $1`, id))
		must(t, err)
		return row
	}

	queue("artifact-spec-1")
	must(t, st.Pool().QueryRow(ctx, `select id from outbox where issue = $1`, issue).Scan(&id))
	first := FirstPublish{Message: "design gates of LEGION-301 <spec> é", Payload: `{"reason":"a \u003cb\u003e, é and \u2028"}`,
		DedupeKey: OutboxKey(id)}
	later := FirstPublish{Message: "design gates of LEGION-301, read again", Payload: `{"reason":"another text"}`, DedupeKey: OutboxKey(id)}

	run := claim(now)
	if run.FirstPublish != nil {
		t.Fatalf("a row no publish was attempted for keeps %+v, want none", *run.FirstPublish)
	}
	if kept, err := keep(run.LeaseToken, first); err != nil || kept != first {
		t.Fatalf("the first keep = %+v, %v; want %+v", kept, err, first)
	}
	if kept, err := keep(run.LeaseToken, later); err != nil || kept != first {
		t.Fatalf("a second keep under the same lease = %+v, %v; want the first publish %+v kept as it was", kept, err, first)
	}
	if _, err := keep("another-lease", later); !errors.Is(err, ErrOutboxLeaseLost) {
		t.Fatalf("a keep under a lease that does not hold the row = %v, want ErrOutboxLeaseLost", err)
	}

	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.RetryOutbox(ctx, tx, id, run.LeaseToken, OutboxRetry{NextAt: now, LastError: "the listener answered 503"}))
	})
	again := claim(now)
	if again.FirstPublish == nil || *again.FirstPublish != first {
		t.Fatalf("the claim after the retry reads the first publish %+v, want %+v byte for byte", again.FirstPublish, first)
	}

	queue("artifact-spec-2")
	inTx(t, st, func(tx pgx.Tx) { must(t, records.FinishOutbox(ctx, tx, id, again.LeaseToken)) })
	if freed := read(); freed.LeaseToken != "" || freed.FirstPublish != nil {
		t.Fatalf("the row queued again during its run, after the run's finish, is leased %q and keeps %+v, want it free with no first publish",
			freed.LeaseToken, freed.FirstPublish)
	}

	last := claim(now)
	inTx(t, st, func(tx pgx.Tx) { must(t, records.FinishLeasedOutbox(ctx, tx, id, last.LeaseToken)) })
	if _, err := keep(last.LeaseToken, first); !errors.Is(err, ErrOutboxLeaseLost) {
		t.Fatalf("a keep for a row that is gone = %v, want ErrOutboxLeaseLost", err)
	}
}
