package requests

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Four judge keys whose model calls answer together, as the runner's side-by-side calls do.
// Each key still waiting made its external reads while an earlier key's grant was committing,
// so every grant that lands is new to each of them. Every grant is the model's ordinary grant
// under unchanged policy: the request is granted once, and no key is left unapplied or handed
// to a person. A valid grant is no model failure, invalid output, failed read or ended hold.
func TestFourJudgeGrantsLandingTogetherAllApply(t *testing.T) {
	t.Parallel()
	const third, fourth = "THIRD_JUDGED_KEY", "FOURTH_JUDGED_KEY"
	m, enr, key := newScopedFixture(t)
	retag(t, m,
		policytest.Judged(policytest.Secret(third, fixtureOperator, policy.TierJudge, "third-v1"), 900, "grant ordinary work"),
		policytest.Judged(policytest.Secret(fourth, otherPerson, policy.TierJudge, "fourth-v1"), 900, "grant ordinary work"))
	names := []string{"DEEL_API_KEY", secondJudgeKey, third, fourth}
	r := scopedPending(t, m, enr, key, names...)
	claims := make([]JudgeKeyClaim, len(names))
	for i, name := range names {
		claims[i] = keyClaim(t, m, r, name)
	}
	// Four result transactions, the barrier and this test's own reads at once: more connections
	// than pgxpool's default gives a two-CPU runner.
	config := m.Store.Pool.Config()
	config.MaxConns = 16
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	original := m.Store.Pool
	m.Store.Pool = pool
	t.Cleanup(func() { m.Store.Pool = original })

	barrier, err := pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer barrier.Release()
	lock := func() {
		t.Helper()
		if _, err := barrier.Exec(t.Context(), `select pg_advisory_lock(7994011)`); err != nil {
			t.Fatal(err)
		}
	}
	unlock := func() {
		t.Helper()
		if _, err := barrier.Exec(t.Context(), `select pg_advisory_unlock(7994011)`); err != nil {
			t.Fatal(err)
		}
	}
	lock()
	held := true
	defer func() {
		// Release the barrier before the DDL waits for any result transaction.
		if held {
			_, _ = barrier.Exec(context.Background(), `select pg_advisory_unlock(7994011)`)
		}
		_, _ = pool.Exec(context.Background(), `drop trigger if exists four_key_commit_barrier on request_secrets; drop function if exists four_key_commit_barrier()`)
	}()
	// A key grant waits at its COMMIT until the test lets it land, holding the request's row.
	if _, err := pool.Exec(t.Context(), `create function four_key_commit_barrier() returns trigger language plpgsql as $$ begin perform pg_advisory_xact_lock(7994011); return new; end $$;
    create constraint trigger four_key_commit_barrier after update on request_secrets deferrable initially deferred for each row when (new.key_result='granted' and old.key_result='pending') execute function four_key_commit_barrier()`); err != nil {
		t.Fatal(err)
	}

	start := make(chan struct{})
	done := make(chan error, len(claims))
	for _, claim := range claims {
		go func() {
			<-start
			_, err := m.ApplyJudgeKeyResult(t.Context(), claim, JudgeKeyResult{Model: judgeModel, Purpose: "ordinary", Verdict: "grant", Reason: "the guidance admits this work"})
			done <- err
		}()
	}
	close(start)
	barrierPID := barrier.Conn().PgConn().PID()
	// Each round: one grant waits at its commit behind the barrier, and every key still running
	// has made its reads and waits behind that grant for the request's row. The barrier is taken
	// again before it is let go of, so the next round's grant waits at its commit too.
	for waiting := len(claims); waiting >= 2; waiting-- {
		testwait.Until(t, "one grant at its commit and every other key waiting behind it", func() (int, bool) {
			n := len(storetest.LockWaitersBehind(t, pool, barrierPID))
			return n, n == waiting
		})
		unlock()
		held = false
		if waiting > 2 {
			lock()
			held = true
		}
	}
	for range claims {
		if err := testwait.Receive(t, "a key's grant", done); err != nil {
			t.Errorf("a valid judge grant was not applied: %v", err)
		}
	}
	s := keyState(t, m, r)
	for _, k := range s.Keys {
		if k.Result != "granted" || k.Controller != "judge" {
			t.Errorf("key %s: result %q, controller %q, error %q; want granted by the judge", k.Name, k.Result, k.Controller, k.Error)
		}
	}
	if g, e, a := terminalCounts(t, m, r); s.State != "granted" || g != 1 || e != 1 || a != 1 {
		t.Fatalf("request %s with grants/events/audits %d/%d/%d; want granted once", s.State, g, e, a)
	}
}
