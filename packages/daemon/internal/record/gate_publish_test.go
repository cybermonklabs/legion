package record

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/store"
)

func gatePublication(t *testing.T, st *store.Store, issue string) (OutboxRow, DesignGatesPublish, int) {
	t.Helper()
	ctx := context.Background()
	var rows int
	if err := st.Pool().QueryRow(ctx, "select count(*) from outbox where kind = $1 and issue = $2",
		string(OutboxKindDesignGatesPublish), issue).Scan(&rows); err != nil {
		t.Fatalf("count the design-gates publications of %s: %v", issue, err)
	}
	if rows == 0 {
		return OutboxRow{}, DesignGatesPublish{}, 0
	}
	row, err := scanOutbox(st.Pool().QueryRow(ctx, "select "+outboxColumns+" from outbox where kind = $1 and issue = $2 order by id",
		string(OutboxKindDesignGatesPublish), issue))
	if err != nil {
		t.Fatalf("read the design-gates publication of %s: %v", issue, err)
	}
	payload, err := DecodeOutboxPayload(row)
	if err != nil {
		t.Fatalf("decode the design-gates publication of %s: %v", issue, err)
	}
	publish, ok := payload.(DesignGatesPublish)
	if !ok {
		t.Fatalf("the payload of the design-gates publication of %s is %T, want a %T", issue, payload, DesignGatesPublish{})
	}
	return row, publish, rows
}

func TestGatePublicationKeepsOnePendingRowPerIssue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	const issue = "LEGION-208"
	now := time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC)
	spec := []DesignGateDocument{{Step: DesignStepSpec, ArtifactID: "artifact-spec"}}
	both := []DesignGateDocument{
		{Step: DesignStepCriteria, ArtifactID: "artifact-criteria"},
		{Step: DesignStepSpec, ArtifactID: "artifact-spec"},
	}
	enqueue := func(gates []DesignGateDocument, at time.Time) {
		t.Helper()
		inTx(t, st, func(tx pgx.Tx) {
			must(t, records.EnqueueDesignGates(ctx, tx, DesignGatesPublish{Issue: issue, Gates: gates}, at))
		})
	}

	enqueue(spec, now)
	queued, carried, rows := gatePublication(t, st, issue)
	if rows != 1 || !reflect.DeepEqual(carried.Gates, spec) || carried.Issue != issue {
		t.Fatalf("the first publication of %s = %d rows carrying %+v, want the one row carrying %+v", issue, rows, carried, spec)
	}
	id := queued.ID

	claim := func(at time.Time, lease time.Duration) OutboxRow {
		t.Helper()
		var claimed OutboxRow
		inTx(t, st, func(tx pgx.Tx) {
			row, ok, err := records.ClaimRow(ctx, tx, id, at, lease)
			must(t, err)
			if !ok {
				t.Fatalf("the design-gates publication of %s was not claimable at %s", issue, at)
			}
			claimed = row
		})
		return claimed
	}
	attempt := claim(now, time.Minute)
	retried := now.Add(5 * time.Minute)
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.RetryOutbox(ctx, tx, id, attempt.LeaseToken, OutboxRetry{NextAt: retried, LastError: "Dispatch is down"}))
	})

	enqueue(both, now.Add(time.Minute))
	waiting, carried, rows := gatePublication(t, st, issue)
	if rows != 1 || waiting.ID != id {
		t.Fatalf("the publication of %s after a second gate change = %d rows (id %d), want the one row %d replaced in place", issue, rows, waiting.ID, id)
	}
	if !reflect.DeepEqual(carried.Gates, both) {
		t.Fatalf("the waiting row of %s carries %+v, want the newer set %+v: the older set must not reach Dispatch after it", issue, carried.Gates, both)
	}
	if waiting.Attempts != 1 || !waiting.NextAt.Equal(retried) {
		t.Fatalf("the replaced row of %s = %d attempts due at %s, want the 1 attempt and the %s of the row that was already waiting",
			issue, waiting.Attempts, waiting.NextAt, retried)
	}

	leased := claim(retried, time.Minute)
	enqueue(spec, retried)
	marked, carried, rows := gatePublication(t, st, issue)
	if rows != 1 || marked.ID != id || !reflect.DeepEqual(carried.Gates, spec) {
		t.Fatalf("the leased row of %s after a gate change = %d rows (id %d) carrying %+v, want the one row %d carrying %+v",
			issue, rows, marked.ID, carried.Gates, id, spec)
	}
	inTx(t, st, func(tx pgx.Tx) {
		running, err := records.OutboxLeased(ctx, tx, id, leased.LeaseToken)
		must(t, err)
		if !running {
			t.Fatalf("queueing %s again under a running attempt took that attempt's lease off the row", issue)
		}
		ended, err := records.OutboxLeased(ctx, tx, id, attempt.LeaseToken)
		must(t, err)
		if ended {
			t.Fatalf("the publication of %s answers to the lease of an attempt that already retried", issue)
		}
	})
	var stale error
	inTx(t, st, func(tx pgx.Tx) {
		stale = records.FinishLeasedOutbox(ctx, tx, id, attempt.LeaseToken)
	})
	if !errors.Is(stale, ErrOutboxLeaseLost) {
		t.Fatalf("finishing %s's publication under the retried attempt's lease = %v, want %v: only the running attempt may release the row queued again under it",
			issue, stale, ErrOutboxLeaseLost)
	}
	if held, _, rows := gatePublication(t, st, issue); rows != 1 || held.ID != id || held.LeaseToken == "" {
		t.Fatalf("the stale finish left %s = %d rows (id %d) leased %q, want the one row %d still held by the running attempt",
			issue, rows, held.ID, held.LeaseToken, id)
	}
	var freed error
	inTx(t, st, func(tx pgx.Tx) {
		freed = records.FinishLeasedOutbox(ctx, tx, id, leased.LeaseToken)
	})
	must(t, freed)
	survived, carried, rows := gatePublication(t, st, issue)
	if rows != 1 || survived.ID != id || !reflect.DeepEqual(carried.Gates, spec) {
		t.Fatalf("the publication of %s after the running attempt ended = %d rows (id %d) carrying %+v, want the one row %d still carrying %+v",
			issue, rows, survived.ID, carried.Gates, id, spec)
	}
	if survived.LeaseToken != "" || survived.Attempts != 0 || !survived.NextAt.Equal(retried) {
		t.Fatalf("the running attempt's finish left %s's row leased %q with %d attempts due at %s, want it unleased with no attempt, due at the %s it held",
			issue, survived.LeaseToken, survived.Attempts, survived.NextAt, retried)
	}

	running := claim(retried.Add(time.Hour), time.Minute)
	enqueue(spec, retried.Add(time.Hour))
	unchanged, carried, rows := gatePublication(t, st, issue)
	if rows != 1 || unchanged.LeaseToken != running.LeaseToken || unchanged.Attempts != running.Attempts ||
		!unchanged.NextAt.Equal(running.NextAt) || !reflect.DeepEqual(carried.Gates, spec) {
		t.Fatalf("publishing the set %s's row already carries left %d rows leased %q with %d attempts due at %s carrying %+v, want the running attempt's row untouched: leased %q, %d attempts, due %s",
			issue, rows, unchanged.LeaseToken, unchanged.Attempts, unchanged.NextAt, carried.Gates, running.LeaseToken, running.Attempts, running.NextAt)
	}
	var finished error
	inTx(t, st, func(tx pgx.Tx) {
		finished = records.FinishLeasedOutbox(ctx, tx, id, running.LeaseToken)
	})
	must(t, finished)
	if _, _, rows := gatePublication(t, st, issue); rows != 0 {
		t.Fatalf("the outbox holds %d publications of %s after the attempt that sent its set finished, want none", rows, issue)
	}
}
