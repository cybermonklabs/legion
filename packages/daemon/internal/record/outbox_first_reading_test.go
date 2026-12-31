package record

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestARowKeepsTheReadingOfItsFirstAttemptUntilItIsGone(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	now := time.Date(2026, 12, 31, 3, 0, 0, 0, time.UTC)
	const issue = "LEGION-302"
	queue := func(artifact string) {
		t.Helper()
		inTx(t, st, func(tx pgx.Tx) {
			must(t, records.EnqueueDesignGates(ctx, tx, DesignGatesPublish{Issue: issue,
				Gates: []DesignGateDocument{{Step: DesignStepSpec, ArtifactID: artifact}}}, now))
		})
	}
	var id int64
	claim := func() OutboxRow {
		t.Helper()
		var claimed OutboxRow
		inTx(t, st, func(tx pgx.Tx) {
			var ok bool
			var err error
			claimed, ok, err = records.ClaimRow(ctx, tx, id, now, time.Minute)
			must(t, err)
			if !ok {
				t.Fatalf("outbox row %d was not claimable at %s", id, now)
			}
		})
		return claimed
	}
	keep := func(lease string, reading int64) (int64, error) {
		t.Helper()
		var kept int64
		var err error
		inTx(t, st, func(tx pgx.Tx) { kept, err = records.KeepFirstReading(ctx, tx, id, lease, reading) })
		return kept, err
	}
	stored := func() *int64 {
		t.Helper()
		var reading *int64
		must(t, st.Pool().QueryRow(ctx, `select first_reading from outbox where id = $1`, id).Scan(&reading))
		return reading
	}

	queue("artifact-spec-1")
	must(t, st.Pool().QueryRow(ctx, `select id from outbox where issue = $1`, issue).Scan(&id))
	run := claim()
	if reading := stored(); reading != nil {
		t.Fatalf("a row no attempt has read keeps the reading %d, want none", *reading)
	}
	if kept, err := keep(run.LeaseToken, 5); err != nil || kept != 5 {
		t.Fatalf("the first keep = %d, %v; want 5", kept, err)
	}
	if kept, err := keep(run.LeaseToken, 7); err != nil || kept != 5 {
		t.Fatalf("a second keep under the same lease = %d, %v; want the first reading 5 kept as it was", kept, err)
	}
	if kept, err := keep(run.LeaseToken, 3); err != nil || kept != 3 {
		t.Fatalf("a keep of an earlier reading = %d, %v; want 3: an earlier attempt's record, such as one the release before wrote, read the issue before the kept reading", kept, err)
	}
	if reading := stored(); reading == nil {
		t.Fatal("after the keep of an earlier reading the row keeps no reading, want 3")
	} else if *reading != 3 {
		t.Fatalf("after the keep of an earlier reading the row keeps %d, want 3", *reading)
	}
	if _, err := keep("another-lease", 7); !errors.Is(err, ErrOutboxLeaseLost) {
		t.Fatalf("a keep under a lease that does not hold the row = %v, want ErrOutboxLeaseLost", err)
	}

	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.RetryOutbox(ctx, tx, id, run.LeaseToken, now, "Dispatch's reply was lost", nil))
	})
	again := claim()
	if kept, err := keep(again.LeaseToken, 9); err != nil || kept != 3 {
		t.Fatalf("the keep of the retry = %d, %v; want the earliest reading 3", kept, err)
	}

	queue("artifact-spec-2")
	inTx(t, st, func(tx pgx.Tx) { must(t, records.FinishOutbox(ctx, tx, id, again.LeaseToken)) })
	if reading := stored(); reading != nil {
		t.Fatalf("the row queued again during its run keeps the reading %d after the run's finish, want none: the fresh row has had no attempt", *reading)
	}
	fresh := claim()
	if kept, err := keep(fresh.LeaseToken, 11); err != nil || kept != 11 {
		t.Fatalf("the first keep of the row queued again = %d, %v; want 11", kept, err)
	}

	inTx(t, st, func(tx pgx.Tx) { must(t, records.FinishLeasedOutbox(ctx, tx, id, fresh.LeaseToken)) })
	if _, err := keep(fresh.LeaseToken, 13); !errors.Is(err, ErrOutboxLeaseLost) {
		t.Fatalf("a keep for a row that is gone = %v, want ErrOutboxLeaseLost", err)
	}
}
