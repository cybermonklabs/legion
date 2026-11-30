package requests

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

// lateAutomaticGrants counts the automatic grants of a withheld name written on a session after
// the revoke that withheld it there: both write their audit row while holding the session's row in
// conflicting modes, so audit ids order them.
func lateAutomaticGrants(t *testing.T, m *Machine) int {
	t.Helper()
	var late int
	if err := m.Store.Pool.QueryRow(context.Background(), `select count(*) from audit w
		join audit c on c.enrollment_id=w.enrollment_id and c.kind='request.created' and c.detail->>'state'='granted' and c.id > w.id
		join request_secrets rs on rs.request_id=c.request_id and rs.decision='automatic'
		where w.kind='grant.revoked' and w.detail ? 'withheld' and w.detail->'withheld' ? rs.name`).Scan(&late); err != nil {
		t.Fatalf("read late automatic grants: %v", err)
	}
	return late
}

// TestCreateAndRevokeByApproverUnderLoadNeverDeadlockOrFail races Create, RevokeByApprover,
// RevokeGrant, Values and ApplyDecision on a few sessions. No call may fail with a deadlock (40P01)
// or an error outside the refusals each one answers, including REQUEST_PENDING when another
// in-flight request already holds one of the secret names. No automatic grant of a withheld name
// may be written after the withhold that covers it committed.
//
// The load is 18 workers of 8 rounds each on 6 sessions. Against a reverse lock order
// (dispatch://INFRA-6804/artifact/mutant-lock-order-patch, version 1: revokeJudged takes the grant
// for update before lockSessionEnrollments) the test failed 31 of 40 runs at 8 rounds (95% Wilson
// interval 62-88%), against 30 of 40 at 60 rounds, the load the test ran before (60-86%); the code
// without the reversal passed 20 of 20 at 8 rounds. 8 rounds is the smallest load at which it, and
// every larger load measured, fails no less often than at 60: 4 rounds failed 29 of 40, 2 rounds
// 23, 1 round 7; fewer sessions caught it no more often (2 sessions: 26 to 32 of 40). Measured in
// a build Job on 4 CPUs with CI's Postgres image, flags and superuser URL, one process a run, no
// -race, amd64 where CI's leg runs arm64 (dispatch://INFRA-6804/artifact/plan-md, "The race tests
// against the reverted code").
func TestCreateAndRevokeByApproverUnderLoadNeverDeadlockOrFail(t *testing.T) {
	t.Parallel()
	m, enr0, key0, operator := newFixture(t)
	withSharedToken(t, m)
	ctx := context.Background()
	ids := []string{enr0}
	keys := map[string]*ecdsa.PrivateKey{enr0: key0}
	for i := range 5 {
		id, k := newEnrollment(t, m.Store, "session", fmt.Sprintf("box-load-%d-%s", i, t.Name()), new(fixtureOperator), nil)
		ids = append(ids, id)
		keys[id] = k
	}
	nameSets := [][]string{{"AUTO_TOKEN"}, {sharedToken}, {"AUTO_TOKEN", sharedToken}, {"AUTO_TOKEN", "SHARED_KEY"}, {sharedToken, "SHARED_KEY"}}
	var mu sync.Mutex
	var failures []string
	var ops, deadlocks int
	check := func(op string, err error) {
		mu.Lock()
		defer mu.Unlock()
		ops++
		var pgErr *pgconn.PgError
		switch {
		case err == nil:
		case errors.As(err, &pgErr) && pgErr.Code == "40P01":
			deadlocks++
			failures = append(failures, fmt.Sprintf("%s: DEADLOCK %v", op, err))
		case errors.Is(err, ErrGrantNotLive), errors.Is(err, ErrMixedApprovers), errors.Is(err, ErrRequestPending),
			errors.Is(err, ErrTerminal), errors.Is(err, ErrExpired), errors.Is(err, record.ErrNotApprover), errors.Is(err, pgx.ErrNoRows):
		default:
			failures = append(failures, fmt.Sprintf("%s: %v", op, err))
		}
	}
	var wg sync.WaitGroup
	const workers, rounds = 18, 8
	for w := range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for r := range rounds {
				enr := ids[(w+r)%len(ids)]
				names := nameSets[(w*7+r)%len(nameSets)]
				req, err := m.Create(ctx, enr, signRequest(t, m, keys[enr], fmt.Sprintf("w%d r%d", w, r), names...), "")
				check("Create", err)
				if err != nil {
					continue
				}
				switch (w + r) % 5 {
				case 0:
					if req.GrantID != nil {
						check("RevokeByApprover", m.RevokeByApprover(ctx, *req.GrantID, operator, record.HumanActor(operator)))
					}
				case 1:
					if req.GrantID != nil {
						_, err := m.Values(ctx, *req.GrantID, enr, ReleaseCall{})
						check("Values", err)
					}
				case 2:
					if req.RecordID != nil && req.State == "pending" {
						_, err := m.ApplyDecision(ctx, *req.RecordID, true, operator)
						check("ApplyDecision", err)
					}
				case 3:
					if req.GrantID != nil {
						check("RevokeGrant", m.RevokeGrant(ctx, *req.GrantID, enr))
					}
				case 4:
					listed, err := m.GrantsForApprover(ctx, operator)
					check("GrantsForApprover", err)
					for _, g := range listed {
						check("RevokeByApprover(listed)", m.RevokeByApprover(ctx, g.GrantID, operator, record.HumanActor(operator)))
					}
				}
			}
		}()
	}
	wg.Wait()
	for _, f := range failures {
		t.Error(f)
	}
	late := lateAutomaticGrants(t, m)
	if late > 0 {
		t.Errorf("%d automatic grants of a withheld name were written after the withhold committed", late)
	}
	t.Logf("load: %d ops (%d workers x %d rounds on %d sessions): %d deadlocks, %d failures, %d late automatic grants",
		ops, workers, rounds, len(ids), deadlocks, len(failures), late)
}

// TestReverseLockOrderAgainstRevokeByApproverDeadlocks is the load test's negative control: a
// transaction taking a grant's row and then its session's, the reverse of RevokeByApprover's
// order, surfaces 40P01 against RevokeByApprover, so the load test would report a lock-order
// inversion had one been introduced.
func TestReverseLockOrderAgainstRevokeByApproverDeadlocks(t *testing.T) {
	t.Parallel()
	m, enr, key, operator := newFixture(t)
	ctx := context.Background()
	auto, err := m.Create(ctx, enr, signRequest(t, m, key, "need it", "AUTO_TOKEN"), "")
	if err != nil || auto.GrantID == nil {
		t.Fatalf("Create = %+v, %v", auto, err)
	}
	// Postgres looks for a deadlock only once a lock wait has lasted deadlock_timeout, 1 s by
	// default, so tx lowers it to 10 ms where its role may: the setting is local to tx, and the
	// server's own interval stays what its settings make it (INFRA-3149 R4). CI's role (postgres, a
	// superuser) may set it and the pods' legion_test role may not; a refused statement would end
	// tx, so the test asks first, and otherwise keeps the server's deadlock_timeout.
	var maySetDeadlockTimeout bool
	if err := m.Store.Pool.QueryRow(ctx, `select has_parameter_privilege('deadlock_timeout', 'SET')`).Scan(&maySetDeadlockTimeout); err != nil {
		t.Fatal(err)
	}
	tx, err := m.Store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if maySetDeadlockTimeout {
		if _, err := tx.Exec(ctx, `select set_config('deadlock_timeout', '10ms', true)`); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tx.Exec(ctx, `select 1 from grants where id=$1 for update`, *auto.GrantID); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- m.RevokeByApprover(ctx, *auto.GrantID, operator, record.HumanActor(operator)) }()
	storetest.AwaitLockWaiters(t, m.Store.Pool, tx, 1)
	_, txErr := tx.Exec(ctx, `select 1 from enrollments where id=$1 for no key update`, enr)
	if txErr != nil {
		_ = tx.Rollback(ctx)
	} else {
		_ = tx.Commit(ctx)
	}
	revokeErr := <-done
	var pgErr *pgconn.PgError
	if !(errors.As(txErr, &pgErr) && pgErr.Code == "40P01") && !(errors.As(revokeErr, &pgErr) && pgErr.Code == "40P01") {
		t.Fatalf("reverse lock order: tx=%v revoke=%v; want one 40P01", txErr, revokeErr)
	}
}

// TestRequestsRacingTheWithholdOnFreshSessions races, on each of a few fresh sessions, the revoke
// of an automatic AUTO_TOKEN grant against several requests for {AUTO_TOKEN, SHARED_TOKEN}, a set no
// live grant matches, so each request evaluates while the withhold lands. None may fail, none may
// write an automatic AUTO_TOKEN grant after the withhold, and none written before it may be left
// live: the withhold ends it.
//
// The load is 4 sessions of 6 racers each. Against the reverted withhold
// (dispatch://INFRA-6804/artifact/mutant-withhold-patch, version 1: lockLiveEnrollment reads the
// enrollment without `for share`) the test failed 100 of 100 runs at 4 sessions, and 40 of 40 at
// every size measured from 2 to 120; the code without the reversal passed 20 of 20 at 4. The first
// session of a run never failed it (40 of 40 passed at 1 session), so 4 sessions give three that
// race; the 95% lower bound of the failure rate at 4 sessions is 97.0% (100 of 100, one-sided
// Clopper-Pearson), against 92.8% at 120 sessions, the load the test ran before (40 of 40).
// Measured in a build Job on 4 CPUs with CI's Postgres image, flags and superuser URL, one process
// a run, no -race, amd64 where CI's leg runs arm64 (dispatch://INFRA-6804/artifact/plan-md, "The
// race tests against the reverted code").
func TestRequestsRacingTheWithholdOnFreshSessions(t *testing.T) {
	t.Parallel()
	m, _, _, operator := newFixture(t)
	withSharedToken(t, m)
	ctx := context.Background()
	const sessions, racers = 4, 6
	var mu sync.Mutex
	outcomes := map[string]int{}
	var failures []string
	for s := range sessions {
		enr, key := newEnrollment(t, m.Store, "session", fmt.Sprintf("box-race-%d-%s", s, t.Name()), new(fixtureOperator), nil)
		auto, err := m.Create(ctx, enr, signRequest(t, m, key, "seed", "AUTO_TOKEN"), "")
		if err != nil || auto.GrantID == nil {
			t.Fatalf("seed Create = %+v, %v", auto, err)
		}
		signed := make([]string, racers)
		for i := range racers {
			signed[i] = signRequest(t, m, key, fmt.Sprintf("race %d", i), "AUTO_TOKEN", sharedToken)
		}
		start := make(chan struct{})
		var wg sync.WaitGroup
		for i := range racers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				req, err := m.Create(ctx, enr, signed[i], "")
				mu.Lock()
				defer mu.Unlock()
				if err != nil {
					failures = append(failures, fmt.Sprintf("session %d racer %d: %v", s, i, err))
					return
				}
				outcomes[req.State]++
			}()
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if err := m.RevokeByApprover(ctx, *auto.GrantID, operator, record.HumanActor(operator)); err != nil {
				mu.Lock()
				failures = append(failures, fmt.Sprintf("session %d revoke: %v", s, err))
				mu.Unlock()
			}
		}()
		close(start)
		wg.Wait()
	}
	for _, f := range failures {
		t.Error(f)
	}
	if late := lateAutomaticGrants(t, m); late > 0 {
		t.Errorf("%d automatic grants of a withheld name were written after the withhold committed", late)
	}
	var survivors int
	if err := m.Store.Pool.QueryRow(ctx, `select count(*) from grants g
		join request_secrets rs on rs.request_id=g.request_id and rs.name='AUTO_TOKEN' and rs.decision='automatic'
		join withheld_secrets w on w.enrollment_id=g.enrollment_id and w.name='AUTO_TOKEN'
		where g.revoked_at is null and `+grantUnexpired("g")).Scan(&survivors); err != nil {
		t.Fatal(err)
	}
	if survivors > 0 {
		t.Errorf("%d live automatic AUTO_TOKEN grants on sessions AUTO_TOKEN is withheld from; want none", survivors)
	}
	t.Logf("race: %d sessions x %d racers: outcomes %v", sessions, racers, outcomes)
}
