package requests

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Four keys of one request, each handed to its own person, whose four pages are approved together.
// Each decision still waiting made its external reads while an earlier key's grant was committing,
// so every grant that lands is new to each of them. Every decision is its key's own person
// approving under unchanged policy: the request is granted once, and no decision is refused. Four
// people rather than two, so no decision waits on another's person lock (store.LockPerson) and
// each one's only wait is the request's row.
func TestFourPersonGrantsLandingTogetherAllApply(t *testing.T) {
	t.Parallel()
	const third, fourth = "THIRD_PERSON_KEY", "FOURTH_PERSON_KEY"
	const thirdPerson, fourthPerson = "third@example.com", "fourth@example.com"
	m, enr, key := newScopedFixture(t)
	retag(t, m,
		policytest.Judged(policytest.Secret(third, thirdPerson, policy.TierJudge, "third-v1"), 900, "grant ordinary work"),
		policytest.Judged(policytest.Secret(fourth, fourthPerson, policy.TierJudge, "fourth-v1"), 900, "grant ordinary work"))
	owners := map[string]string{"DEEL_API_KEY": fixtureOperator, secondJudgeKey: otherPerson, third: thirdPerson, fourth: fourthPerson}
	names := []string{"DEEL_API_KEY", secondJudgeKey, third, fourth}
	r := scopedPending(t, m, enr, key, names...)
	if _, err := m.HandOverJudgeKeys(t.Context(), *r.RecordID, nil, "no verdict", false); err != nil {
		t.Fatal(err)
	}
	type page struct {
		scopes  []PersonKeyScope
		session store.BrowserSessionRef
	}
	pages := make([]page, len(names))
	for i, name := range names {
		session, err := m.signInToThePage(t.Context(), owners[name])
		if err != nil {
			t.Fatal(err)
		}
		pages[i] = page{scopes: personScopes(t, m, r, name), session: session}
	}
	// Four decision transactions, the barrier and this test's own reads at once: more connections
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
		if _, err := barrier.Exec(t.Context(), `select pg_advisory_lock(7994012)`); err != nil {
			t.Fatal(err)
		}
	}
	unlock := func() {
		t.Helper()
		if _, err := barrier.Exec(t.Context(), `select pg_advisory_unlock(7994012)`); err != nil {
			t.Fatal(err)
		}
	}
	lock()
	held := true
	defer func() {
		// Release the barrier before the DDL waits for any decision transaction.
		if held {
			_, _ = barrier.Exec(context.Background(), `select pg_advisory_unlock(7994012)`)
		}
		_, _ = pool.Exec(context.Background(), `drop trigger if exists four_person_commit_barrier on request_secrets; drop function if exists four_person_commit_barrier()`)
	}()
	// A key's grant waits at its COMMIT until the test lets it land, holding the request's row.
	if _, err := pool.Exec(t.Context(), `create function four_person_commit_barrier() returns trigger language plpgsql as $$ begin perform pg_advisory_xact_lock(7994012); return new; end $$;
    create constraint trigger four_person_commit_barrier after update on request_secrets deferrable initially deferred for each row when (new.key_result='granted' and old.key_result='pending') execute function four_person_commit_barrier()`); err != nil {
		t.Fatal(err)
	}

	start := make(chan struct{})
	done := make(chan error, len(pages))
	for _, p := range pages {
		go func() {
			<-start
			_, err := m.ApplyPersonKeyDecision(t.Context(), *r.RecordID, p.scopes, true, p.session)
			done <- err
		}()
	}
	close(start)
	barrierPID := barrier.Conn().PgConn().PID()
	// Each round: one grant waits at its commit behind the barrier, and every decision still
	// running has made its reads and waits behind that grant for the request's row. The barrier is
	// taken again once that grant has landed, so the next round's grant waits at its commit too.
	for waiting := len(pages); waiting >= 2; waiting-- {
		testwait.Until(t, "one grant at its commit and every other decision waiting behind it", func() (int, bool) {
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
	for range pages {
		if err := testwait.Receive(t, "a key's decision", done); err != nil {
			t.Errorf("a valid person decision was not applied: %v", err)
		}
	}
	s := keyState(t, m, r)
	for _, k := range s.Keys {
		if k.Result != "granted" || k.Controller != "person" || k.Actor != record.HumanActor(owners[k.Name]) {
			t.Errorf("key %s: result %q, controller %q, actor %q; want granted by %s", k.Name, k.Result, k.Controller, k.Actor, owners[k.Name])
		}
	}
	if g, e, a := terminalCounts(t, m, r); s.State != "granted" || g != 1 || e != 1 || a != 1 {
		t.Fatalf("request %s with grants/events/audits %d/%d/%d; want granted once", s.State, g, e, a)
	}
}
