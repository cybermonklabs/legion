package requests

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTheHandoffCheckHoldsNoGrantsRowWhileItWaitsForAnother: the proxy's handoff check
// (AirlockHandoffLive) waits for the writers of two grants of one enrollment, the grant a
// connection presented and the grant its request is handled for. An enrollment end or a
// hand-over writes every grant of the enrollment in its own order, so a check that held one
// grant's row while it waited for the other's could close a cycle with such a writer, and
// Postgres would end one of the two as a deadlock. A writer holds the second grant's row, in id
// order, while the check waits for it; once the check has waited past deadlock_timeout, so its
// own deadlock check is spent, the writer takes the first grant's row, and must get it at once.
// Then the writer commits, and the check, which checks the recipient only once its waits are
// over, answers both grants live.
func TestTheHandoffCheckHoldsNoGrantsRowWhileItWaitsForAnother(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	m, enr, key, _ := newFixture(t)
	retag(t, m, policytest.Secret("SECOND_TOKEN", fixtureOperator, policy.TierAgent, "second-v1"))
	_, one := grantOf(t, m, enr, key, "deploy the worker", "AUTO_TOKEN")
	_, two := grantOf(t, m, enr, key, "read the second token", "SECOND_TOKEN")
	first, second := min(one, two), max(one, two)
	writer, err := m.Store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = writer.Rollback(context.Background()) })
	if _, err := writer.Exec(ctx, `select 1 from grants where id=$1 for update`, second); err != nil {
		t.Fatalf("hold the second grant's row as an enrollment end does: %v", err)
	}
	var committed atomic.Bool
	verify := func(context.Context) error {
		if !committed.Load() {
			return errors.New("the recipient was checked before the second grant's writer let go")
		}
		return nil
	}
	fenced := make(chan error, 1)
	go func() { fenced <- m.AirlockHandoffLive(ctx, map[string]string{first: enr, second: enr}, verify) }()
	pid := writer.Conn().PgConn().PID()
	var early error
	waiter := testwait.Until(t, "the handoff check to wait behind the second grant's writer, or answer", func() (int32, bool) {
		select {
		case early = <-fenced:
			return 0, true
		default:
		}
		waiting := storetest.LockWaitersBehind(t, m.Store.Pool, pid)
		if len(waiting) == 0 {
			return 0, false
		}
		return waiting[0], true
	})
	if waiter == 0 {
		t.Fatalf("the handoff check answered %v while the second grant's writer held its row; want it to wait for that writer", early)
	}
	if spent := testwait.Until(t, "the handoff check to wait past deadlock_timeout, or answer", func() (bool, bool) {
		select {
		case early = <-fenced:
			return false, true
		default:
		}
		var past bool
		if err := m.Store.Pool.QueryRow(ctx, `select coalesce(bool_or(clock_timestamp() - waitstart > 2 * current_setting('deadlock_timeout')::interval), false)
			from pg_locks where pid=$1 and not granted`, waiter).Scan(&past); err != nil {
			t.Fatalf("read how long the handoff check has waited: %v", err)
		}
		return true, past
	}); !spent {
		t.Fatalf("the handoff check answered %v before the second grant's writer let go; want it to wait for that writer", early)
	}
	if _, err := writer.Exec(ctx, `set local lock_timeout = '2s'`); err != nil {
		t.Fatalf("bound the writer's wait for the first grant's row: %v", err)
	}
	if _, err := writer.Exec(ctx, `select 1 from grants where id=$1 for update`, first); err != nil {
		t.Fatalf("the second grant's writer could not take the first grant's row while the handoff check waited for the second (%v); want the check to hold no row of a grant it has checked", err)
	}
	committed.Store(true)
	if err := writer.Commit(ctx); err != nil {
		t.Fatalf("commit the writer of both grants: %v", err)
	}
	if err := testwait.Receive(t, "the handoff check to answer", fenced); err != nil {
		t.Fatalf("AirlockHandoffLive = %v once the writer committed; want both grants live", err)
	}
}

// TestTheHandoffCheckReadsEveryGrantAgainAfterItsWaits: the handoff check waits for a writer that
// holds the row of the grant that sorts second and changes nothing, after it waited for the first
// grant's writers and found that grant live. While it waits, RevokeGrant revokes the first grant
// and commits; then the writer rolls back. The check must answer ErrGrantNotLive: what it read of
// the first grant before the wait says nothing of that grant once the wait is over.
func TestTheHandoffCheckReadsEveryGrantAgainAfterItsWaits(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	m, enr, key, _ := newFixture(t)
	retag(t, m, policytest.Secret("SECOND_TOKEN", fixtureOperator, policy.TierAgent, "second-v1"))
	_, one := grantOf(t, m, enr, key, "deploy the worker", "AUTO_TOKEN")
	_, two := grantOf(t, m, enr, key, "read the second token", "SECOND_TOKEN")
	first, second := min(one, two), max(one, two)
	writer, err := m.Store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = writer.Rollback(context.Background()) })
	if _, err := writer.Exec(ctx, `select 1 from grants where id=$1 for update`, second); err != nil {
		t.Fatalf("hold the second grant's row: %v", err)
	}
	fenced := make(chan error, 1)
	go func() {
		fenced <- m.AirlockHandoffLive(ctx, map[string]string{first: enr, second: enr}, func(context.Context) error { return nil })
	}()
	pid := writer.Conn().PgConn().PID()
	var early error
	if waiting := testwait.Until(t, "the handoff check to wait behind the second grant's writer, or answer", func() (bool, bool) {
		select {
		case early = <-fenced:
			return false, true
		default:
		}
		return true, len(storetest.LockWaitersBehind(t, m.Store.Pool, pid)) > 0
	}); !waiting {
		t.Fatalf("the handoff check answered %v while the second grant's writer held its row; want it to wait for that writer", early)
	}
	if err := m.RevokeGrant(ctx, first, enr, nil); err != nil {
		t.Fatalf("revoke the first grant while the check waits: %v", err)
	}
	if err := writer.Rollback(ctx); err != nil {
		t.Fatalf("roll the second grant's writer back: %v", err)
	}
	if err := testwait.Receive(t, "the handoff check to answer", fenced); !errors.Is(err, ErrGrantNotLive) {
		t.Fatalf("AirlockHandoffLive = %v once the first grant was revoked during the wait for the second; want ErrGrantNotLive", err)
	}
}
