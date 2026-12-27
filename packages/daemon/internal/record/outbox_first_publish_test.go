package record

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
)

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
		inTx(t, st, func(tx pgx.Tx) { kept, err = records.KeepFirstPublish(ctx, tx, id, lease, first, nil) })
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

	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.NoteOutboxRefusal(ctx, tx, id, again.LeaseToken))
		must(t, records.RetryOutbox(ctx, tx, id, again.LeaseToken, OutboxRetry{NextAt: now, LastError: "the listener refused the publish"}))
	})
	counted := claim(now)
	if counted.FirstPublish != nil || counted.Refusals != 1 {
		t.Fatalf("the claim after a counted refusal reads the first publish %+v and %d refusals, want none and 1", counted.FirstPublish, counted.Refusals)
	}
	next := FirstPublish{Message: later.Message, Payload: later.Payload, DedupeKey: AfterRefusals(OutboxPublishKey(id, counted.CreatedAt), 1)}
	if kept, err := keep(counted.LeaseToken, next); err != nil || kept != next {
		t.Fatalf("the keep under the key after the refusal = %+v, %v; want %+v", kept, err, next)
	}

	queue("artifact-spec-2")
	inTx(t, st, func(tx pgx.Tx) { must(t, records.FinishOutbox(ctx, tx, id, counted.LeaseToken)) })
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

func TestAFreshFirstPublishKeepsWhetherItWithholdsTheKeptApproval(t *testing.T) {
	t.Parallel()
	const failMark = `create function fail_withheld_mark() returns trigger language plpgsql as $$
		begin raise exception 'the withheld mark is not written'; end $$;
		create trigger fail_withheld_mark before insert on processed_events for each row
		when (new.source = 'kept-approval-withheld') execute function fail_withheld_mark()`
	candidate := FirstPublish{Message: "a catch-up that names the approval", Payload: `{"decided":"version 9"}`, DedupeKey: "legion-outbox:1:r1"}
	earlier := FirstPublish{Message: "a catch-up that withholds the approval", Payload: `{"decided":"the ask"}`, DedupeKey: "legion-outbox:1"}
	for _, tc := range []struct {
		name     string
		marks    []string
		pinned   *FirstPublish
		stale    bool
		failMark bool
		withheld bool
		wantErr  bool
		wantPin  *FirstPublish
		wantMark bool
	}{
		{name: "a fresh pin that withholds marks it", withheld: true, wantPin: &candidate, wantMark: true},
		{name: "a fresh pin that names the approval forgets the mark of an earlier composition",
			marks: []string{KeptApprovalWithheldSource}, wantPin: &candidate},
		{name: "a fresh pin of a told catch-up keeps the mark its telling read",
			marks: []string{KeptToldSource, KeptApprovalWithheldSource}, wantPin: &candidate, wantMark: true},
		{name: "a fresh pin of a told catch-up marks nothing", marks: []string{KeptToldSource}, withheld: true, wantPin: &candidate},
		{name: "a standing pin wins and keeps its mark", marks: []string{KeptApprovalWithheldSource}, pinned: &earlier,
			wantPin: &earlier, wantMark: true},
		{name: "a standing pin of equal bytes wins and keeps its mark", pinned: &candidate, withheld: true, wantPin: &candidate},
		{name: "a stale lease pins nothing and keeps the mark", marks: []string{KeptApprovalWithheldSource}, stale: true,
			wantErr: true, wantMark: true},
		{name: "a failed mark write keeps no pin", failMark: true, withheld: true, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			st := migratedStore(t)
			records := NewStore()
			now := time.Date(2026, 12, 23, 8, 0, 0, 0, time.UTC)
			inTx(t, st, func(tx pgx.Tx) {
				must(t, records.EnqueueDesignGates(ctx, tx, DesignGatesPublish{Issue: "LEGION-303",
					Gates: []DesignGateDocument{{Step: DesignStepSpec, ArtifactID: "artifact-spec-1"}}}, now))
			})
			var id int64
			must(t, st.Pool().QueryRow(ctx, `select id from outbox where issue = $1`, "LEGION-303").Scan(&id))
			var run OutboxRow
			inTx(t, st, func(tx pgx.Tx) {
				var err error
				run, _, err = records.ClaimRow(ctx, tx, id, now, time.Minute)
				must(t, err)
			})
			key := OutboxKey(id)
			inTx(t, st, func(tx pgx.Tx) {
				for _, source := range tc.marks {
					_, err := records.MarkProcessed(ctx, tx, source, key)
					must(t, err)
				}
				if tc.pinned != nil {
					_, err := records.KeepFirstPublish(ctx, tx, id, run.LeaseToken, *tc.pinned, nil)
					must(t, err)
				}
			})
			if tc.failMark {
				_, err := st.Pool().Exec(ctx, failMark)
				must(t, err)
			}
			if tc.stale {
				inTx(t, st, func(tx pgx.Tx) {
					_, claimed, err := records.ClaimRow(ctx, tx, id, now.Add(2*time.Minute), time.Minute)
					must(t, err)
					if !claimed {
						t.Fatal("UNKNOWN: the row was not claimed again after its lease lapsed")
					}
				})
			}
			var kept FirstPublish
			err := store.Transact(pg.InClass(ctx, pg.ClassFacts), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				var err error
				kept, err = records.KeepFirstPublish(ctx, tx, id, run.LeaseToken, candidate, &Withholding{Key: key, Withheld: tc.withheld})
				return err
			})
			if (err != nil) != tc.wantErr {
				t.Fatalf("the keep answered %v, want an error: %t", err, tc.wantErr)
			}
			if err == nil && kept != *tc.wantPin {
				t.Fatalf("the keep answered %+v, want %+v", kept, *tc.wantPin)
			}
			row, err := scanOutbox(st.Pool().QueryRow(ctx, `select `+outboxColumns+` from outbox where id = $1`, id))
			must(t, err)
			if (row.FirstPublish == nil) != (tc.wantPin == nil) || row.FirstPublish != nil && *row.FirstPublish != *tc.wantPin {
				t.Fatalf("the row keeps the first publish %+v, want %+v", row.FirstPublish, tc.wantPin)
			}
			var withheld bool
			inTx(t, st, func(tx pgx.Tx) {
				var err error
				withheld, err = records.Processed(ctx, tx, KeptApprovalWithheldSource, key)
				must(t, err)
			})
			if withheld != tc.wantMark {
				t.Fatalf("the withheld mark of %s stands: %t, want %t", key, withheld, tc.wantMark)
			}
		})
	}
}

// The count of a refused or taken attempt is fenced on the run's lease, as every write of a run is:
// a run whose lease lapsed, after another run claimed the row, counts nothing and leaves the first
// publish the row keeps, since its count would move the next attempt's key and drop the bytes
// another run is sending. Under the lease that holds the row the count rises once and drops them.
func TestACountUnderALeaseThatNoLongerHoldsTheRowCountsNothing(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	now := time.Date(2026, 12, 13, 8, 0, 0, 0, time.UTC)
	const issue = "LEGION-302"
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.EnqueueDesignGates(ctx, tx, DesignGatesPublish{Issue: issue,
			Gates: []DesignGateDocument{{Step: DesignStepSpec, ArtifactID: "artifact-spec-1"}}}, now))
	})
	var id int64
	must(t, st.Pool().QueryRow(ctx, `select id from outbox where issue = $1`, issue).Scan(&id))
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
	read := func() OutboxRow {
		t.Helper()
		row, err := scanOutbox(st.Pool().QueryRow(ctx, `select `+outboxColumns+` from outbox where id = $1`, id))
		must(t, err)
		return row
	}
	stale := claim(now)
	first := FirstPublish{Message: "design gates of LEGION-302", Payload: `{"reason":"spec"}`, DedupeKey: OutboxPublishKey(id, stale.CreatedAt)}
	inTx(t, st, func(tx pgx.Tx) {
		_, err := records.KeepFirstPublish(ctx, tx, id, stale.LeaseToken, first, nil)
		must(t, err)
	})
	holding := claim(now.Add(2 * time.Minute))
	if holding.LeaseToken == stale.LeaseToken {
		t.Fatalf("UNKNOWN: the claim after the lease lapsed kept the lease %q", holding.LeaseToken)
	}
	inTx(t, st, func(tx pgx.Tx) { must(t, records.NoteOutboxRefusal(ctx, tx, id, stale.LeaseToken)) })
	if row := read(); row.Refusals != 0 || row.FirstPublish == nil || *row.FirstPublish != first {
		t.Fatalf("after a count under the lapsed lease the row counts %d refusals and keeps %+v; want 0 and %+v", row.Refusals, row.FirstPublish, first)
	}
	inTx(t, st, func(tx pgx.Tx) { must(t, records.NoteOutboxRefusal(ctx, tx, id, holding.LeaseToken)) })
	if row := read(); row.Refusals != 1 || row.FirstPublish != nil {
		t.Fatalf("after a count under the holding lease the row counts %d refusals and keeps %+v; want 1 and none", row.Refusals, row.FirstPublish)
	}
}
