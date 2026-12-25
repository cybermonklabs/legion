package record

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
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
		must(t, records.RetryOutbox(ctx, tx, id, run.LeaseToken, now, "the listener answered 503", nil))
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

func TestRecordedRoleNoticeAcceptanceStaysUnderItsLeaseUntilSettlement(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, records := migratedStore(t), NewStore()
	now := time.Now().UTC()
	var row OutboxRow
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		queued, err := NewOutboxRow("LEGION-301", Notice{Kind: RefreshHeldNotice, Role: "implementer", Reason: "Background work runs.", HeldSince: &now}, now)
		must(t, err)
		id, err := records.EnqueueID(ctx, tx, queued)
		must(t, err)
		var ok bool
		row, ok, err = records.ClaimRow(ctx, tx, id, now, time.Minute)
		must(t, err)
		if !ok {
			t.Fatal("the queued notice was not claimed")
		}
		_, err = records.KeepFirstPublish(ctx, tx, id, row.LeaseToken, FirstPublish{Message: "held refresh", Payload: `{}`, DedupeKey: OutboxKey(id)})
		must(t, err)
		return nil
	}); err != nil {
		t.Fatalf("queue and lease the notice: %v", err)
	}
	decision, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
	must(t, err)
	defer func() { _ = decision.Rollback(ctx) }()
	taken, err := RoleNoticeAccepted(ctx, decision, row)
	must(t, err)
	if taken {
		t.Fatal("an unsent notice was recorded accepted")
	}
	accepting := make(chan int32, 1)
	accepted := make(chan error, 1)
	go func() {
		tx, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
		if err != nil {
			accepted <- err
			return
		}
		defer func() { _ = tx.Rollback(ctx) }()
		accepting <- int32(tx.Conn().PgConn().PID())
		fresh, err := AcceptRoleNotice(ctx, tx, row)
		if err == nil && !fresh {
			err = errors.New("the first acceptance was not recorded")
		}
		if err == nil {
			err = tx.Commit(ctx)
		}
		accepted <- err
	}()
	acceptancePID := testwait.Receive(t, "the acceptance backend", accepting)
	testwait.Eventually(t, "the receipt to wait for the fallback decision's row lock", func() bool {
		var waits bool
		err := st.Pool().QueryRow(ctx, `select exists(select 1 from pg_stat_activity
			where datname = current_database() and pid = $2 and $1 = any(pg_blocking_pids(pid)))`,
			int32(decision.Conn().PgConn().PID()), acceptancePID).Scan(&waits)
		return err == nil && waits
	})
	must(t, decision.Commit(ctx))
	must(t, testwait.Receive(t, "the recorded acceptance after the decision commits", accepted))
	inTx(t, st, func(tx pgx.Tx) {
		taken, err := RoleNoticeAccepted(ctx, tx, row)
		must(t, err)
		if !taken {
			t.Fatal("the next decision ignored the committed receipt")
		}
		stale := row
		stale.LeaseToken = "another-lease"
		if _, err := RoleNoticeAccepted(ctx, tx, stale); !errors.Is(err, ErrOutboxLeaseLost) {
			t.Fatalf("read under another lease = %v, want ErrOutboxLeaseLost", err)
		}
		must(t, records.FinishLeasedOutbox(ctx, tx, row.ID, row.LeaseToken))
		if _, err := RoleNoticeAccepted(ctx, tx, row); !errors.Is(err, ErrOutboxLeaseLost) {
			t.Fatalf("read after settlement = %v, want ErrOutboxLeaseLost", err)
		}
	})
}
