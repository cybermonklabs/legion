package store_test

import (
	"errors"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const ordinaryBudgetInstallation int64 = 101

func ordinaryBudgetNow(t *testing.T, st *store.Store) time.Time {
	t.Helper()
	var now time.Time
	if err := st.Pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&now); err != nil {
		t.Fatalf("read the budget database clock: %v", err)
	}
	return now
}

func ordinaryBudgetReading(t *testing.T, st *store.Store, remaining int) store.OrdinaryGradeRateReading {
	t.Helper()
	now := ordinaryBudgetNow(t, st)
	return store.OrdinaryGradeRateReading{
		InstallationID: ordinaryBudgetInstallation,
		ResetAt:        now.Add(30 * time.Minute).Truncate(time.Second),
		ObservedAt:     now,
		Remaining:      remaining,
	}
}

func seedOrdinaryBudget(t *testing.T, st *store.Store, reading store.OrdinaryGradeRateReading) {
	t.Helper()
	if err := st.SeedOrdinaryGradeBudget(t.Context(), reading); err != nil {
		t.Fatalf("seed the ordinary grade budget: %v", err)
	}
}

func reserveOrdinaryBudget(t *testing.T, st *store.Store) store.OrdinaryGradeBudgetLease {
	t.Helper()
	lease, err := st.ReserveOrdinaryGradeForward(t.Context(), ordinaryBudgetInstallation)
	if err != nil {
		t.Fatalf("reserve an ordinary grade forward: %v", err)
	}
	return lease
}

func finishOrdinaryBudget(t *testing.T, st *store.Store, lease store.OrdinaryGradeBudgetLease, reading *store.OrdinaryGradeRateReading) {
	t.Helper()
	if err := st.FinishOrdinaryGradeBudget(t.Context(), lease, reading); err != nil {
		t.Fatalf("finish an ordinary grade forward: %v", err)
	}
}

func requireOrdinaryBudgetError(t *testing.T, err error, reason string) {
	t.Helper()
	var refusal *store.OrdinaryGradeBudgetError
	if !errors.As(err, &refusal) || refusal.Reason != reason {
		t.Fatalf("ordinary grade budget error = %v, want %q", err, reason)
	}
}

func refuseOrdinaryBudget(t *testing.T, st *store.Store, reason string) {
	t.Helper()
	_, err := st.ReserveOrdinaryGradeForward(t.Context(), ordinaryBudgetInstallation)
	requireOrdinaryBudgetError(t, err, reason)
}

func TestOrdinaryGradeBudgetRequiresCurrentInstallationReading(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	refuseOrdinaryBudget(t, st, "unverified_rate")

	valid := ordinaryBudgetReading(t, st, 5001)
	stale := valid
	stale.ResetAt = stale.ObservedAt.Add(-time.Minute).Truncate(time.Second)
	stale.ObservedAt = stale.ObservedAt.Add(-2 * time.Minute)
	requireOrdinaryBudgetError(t, st.SeedOrdinaryGradeBudget(t.Context(), stale), "unverified_rate")
	future := valid
	future.ObservedAt = valid.ObservedAt.Add(time.Minute)
	requireOrdinaryBudgetError(t, st.SeedOrdinaryGradeBudget(t.Context(), future), "unverified_rate")
	other := valid
	other.InstallationID++
	seedOrdinaryBudget(t, st, other)
	refuseOrdinaryBudget(t, st, "unverified_rate")

	seedOrdinaryBudget(t, st, valid)
	premature := valid
	premature.ResetAt = valid.ResetAt.Add(time.Minute)
	requireOrdinaryBudgetError(t, st.SeedOrdinaryGradeBudget(t.Context(), premature), "unverified_rate")
	finishOrdinaryBudget(t, st, reserveOrdinaryBudget(t, st), nil)
}

func TestOrdinaryGradeBudgetLastCallAtRemainingFence(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	seedOrdinaryBudget(t, st, ordinaryBudgetReading(t, st, 5001))
	finishOrdinaryBudget(t, st, reserveOrdinaryBudget(t, st), nil)
	refuseOrdinaryBudget(t, st, "reserve_floor")
}

func TestOrdinaryGradeBudgetLastCallAtWriterCeiling(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	seedOrdinaryBudget(t, st, ordinaryBudgetReading(t, st, 13001))
	updated, err := st.Pool.Exec(t.Context(), `update ordinary_grade_budgets set forwards = 1999 where installation_id = $1`, ordinaryBudgetInstallation)
	if err != nil || updated.RowsAffected() != 1 {
		t.Fatalf("seed the ledger for 1,999 completed forwards: %v, %v", updated, err)
	}
	finishOrdinaryBudget(t, st, reserveOrdinaryBudget(t, st), nil)
	refuseOrdinaryBudget(t, st, "writer_ceiling")
}

func reserveOrdinaryRosterBudget(t *testing.T, st *store.Store) store.OrdinaryGradeBudgetLease {
	t.Helper()
	lease, err := st.ReserveOrdinaryGradeRosterBudget(t.Context(), ordinaryBudgetInstallation)
	if err != nil {
		t.Fatalf("reserve an ordinary grade roster read: %v", err)
	}
	return lease
}

// A roster read spends the installation allowance under the reserve floor, and not the writer's
// forward ceiling: with every forward of the window spent, the roster still reads its tips.
func TestOrdinaryGradeBudgetRosterReadsSkipTheWriterCeiling(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	seedOrdinaryBudget(t, st, ordinaryBudgetReading(t, st, 5002))
	updated, err := st.Pool.Exec(t.Context(), `update ordinary_grade_budgets set forwards = 2000 where installation_id = $1`, ordinaryBudgetInstallation)
	if err != nil || updated.RowsAffected() != 1 {
		t.Fatalf("seed the ledger for 2,000 completed forwards: %v, %v", updated, err)
	}
	refuseOrdinaryBudget(t, st, "writer_ceiling")
	finishOrdinaryBudget(t, st, reserveOrdinaryRosterBudget(t, st), nil)
	remaining, writerRemaining, err := st.ReadOrdinaryGradeBudget(t.Context(), ordinaryBudgetInstallation)
	if err != nil || remaining != 5001 || writerRemaining != 0 {
		t.Fatalf("after one roster read remaining, writer remaining = %d, %d, %v; want 5001, 0", remaining, writerRemaining, err)
	}
	finishOrdinaryBudget(t, st, reserveOrdinaryRosterBudget(t, st), nil)
	_, err = st.ReserveOrdinaryGradeRosterBudget(t.Context(), ordinaryBudgetInstallation)
	requireOrdinaryBudgetError(t, err, "reserve_floor")
	var forwards, rosterReads int
	if err := st.Pool.QueryRow(t.Context(), `select forwards, roster_reads from ordinary_grade_budgets where installation_id = $1`,
		ordinaryBudgetInstallation).Scan(&forwards, &rosterReads); err != nil || forwards != 2000 || rosterReads != 2 {
		t.Fatalf("ledger forwards, roster reads = %d, %d, %v; want 2000, 2", forwards, rosterReads, err)
	}
}

func TestOrdinaryGradeBudgetSharesLastCallBetweenPools(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	ctx := testwait.Context(t)
	peer, err := store.Open(ctx, st.Pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open a separate pool on the budget database: %v", err)
	}
	t.Cleanup(peer.Close)
	seedOrdinaryBudget(t, st, ordinaryBudgetReading(t, st, 5001))

	holder, err := st.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, `select from ordinary_grade_budgets where installation_id = $1 for update`, ordinaryBudgetInstallation); err != nil {
		t.Fatal(err)
	}
	type result struct {
		lease store.OrdinaryGradeBudgetLease
		err   error
	}
	results := make(chan result, 2)
	for _, pool := range []*store.Store{st, peer} {
		go func(pool *store.Store) {
			lease, err := pool.ReserveOrdinaryGradeForward(ctx, ordinaryBudgetInstallation)
			results <- result{lease, err}
		}(pool)
	}
	storetest.AwaitLockWaiters(t, peer.Pool, holder, 2)
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	var successes int
	for range 2 {
		select {
		case got := <-results:
			if got.err != nil {
				requireOrdinaryBudgetError(t, got.err, "reserve_floor")
				continue
			}
			successes++
			finishOrdinaryBudget(t, peer, got.lease, nil)
		case <-ctx.Done():
			t.Fatalf("wait for the two independent reserves: %v", ctx.Err())
		}
	}
	if successes != 1 {
		t.Fatalf("%d pools acquired the last forward, want 1", successes)
	}
}

func TestOrdinaryGradeBudgetFourSlotsSurviveExpiryAndDuplicateFinish(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	reading := ordinaryBudgetReading(t, st, 6000)
	seedOrdinaryBudget(t, st, reading)
	leases := make([]store.OrdinaryGradeBudgetLease, 4)
	for i := range leases {
		leases[i] = reserveOrdinaryBudget(t, st)
		if deadline := leases[i].Deadline; time.Until(deadline) <= 0 || time.Until(deadline) > 30*time.Second || !deadline.Before(reading.ResetAt) {
			t.Fatalf("lease deadline %v must allow at most 30 seconds and precede reset %v", deadline, reading.ResetAt)
		}
	}
	refuseOrdinaryBudget(t, st, "in_flight")
	other := reading
	other.InstallationID++
	seedOrdinaryBudget(t, st, other)
	lease, err := st.ReserveOrdinaryGradeForward(t.Context(), other.InstallationID)
	if err != nil {
		t.Fatalf("reserve with four in flight for a different installation: %v", err)
	}
	finishOrdinaryBudget(t, st, lease, nil)

	updated, err := st.Pool.Exec(t.Context(), `update ordinary_grade_budget_leases set forward_deadline = clock_timestamp() - interval '1 second' where installation_id = $1`, ordinaryBudgetInstallation)
	if err != nil || updated.RowsAffected() != 4 {
		t.Fatalf("put all four outstanding deadlines just in the past: %v, %v", updated, err)
	}
	refuseOrdinaryBudget(t, st, "in_flight")
	finishOrdinaryBudget(t, st, leases[0], nil)
	replacement := reserveOrdinaryBudget(t, st)
	old := reading
	old.Remaining = 0
	finishOrdinaryBudget(t, st, leases[0], &old)
	refuseOrdinaryBudget(t, st, "in_flight")
	finishOrdinaryBudget(t, st, replacement, nil)
	finishOrdinaryBudget(t, st, reserveOrdinaryBudget(t, st), nil)
}

// A lease whose broker died during its request is never settled. Well past its deadline it
// counts as spent, without refund, and no longer as running: three days after one forward, a new
// rate window opens and the next forward is reserved, whether that forward was settled or its
// broker died before it settled. A late settlement of the dead broker's lease changes nothing,
// even with a current reading of the new window that is far below its allowance.
func TestOrdinaryGradeBudgetLeaseOfADeadBrokerCountsAsSpent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		settled bool
	}{
		{"the forward was settled", true},
		{"the broker died before it settled", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := storetest.Open(t)
			seedOrdinaryBudget(t, st, ordinaryBudgetReading(t, st, 9000))
			lease := reserveOrdinaryBudget(t, st)
			if tc.settled {
				finishOrdinaryBudget(t, st, lease, nil)
			}
			moved, err := st.Pool.Exec(t.Context(), `update ordinary_grade_budgets set reset_at = date_trunc('second', reset_at - interval '3 days'),
				observed_at = observed_at - interval '3 days', last_finished_at = last_finished_at - interval '3 days'`)
			if err != nil || moved.RowsAffected() != 1 {
				t.Fatalf("move the rate window three days back: %v, %v", moved, err)
			}
			moved, err = st.Pool.Exec(t.Context(), `update ordinary_grade_budget_leases set forward_deadline = forward_deadline - interval '3 days'`)
			if want := map[bool]int64{true: 0, false: 1}[tc.settled]; err != nil || moved.RowsAffected() != want {
				t.Fatalf("move the outstanding lease three days back: %v, %v; want %d lease", moved, err, want)
			}
			now := ordinaryBudgetNow(t, st)
			next := store.OrdinaryGradeRateReading{InstallationID: ordinaryBudgetInstallation, Remaining: 15000, ObservedAt: now, ResetAt: now.Add(30 * time.Minute).Truncate(time.Second)}
			if err := st.SeedOrdinaryGradeBudget(t.Context(), next); err != nil {
				t.Fatalf("seed of a new rate window three days later = %v, want nil", err)
			}
			forward, err := st.ReserveOrdinaryGradeForward(t.Context(), ordinaryBudgetInstallation)
			if err != nil {
				t.Fatalf("reserve in the new rate window = %v, want nil", err)
			}
			if life := time.Until(forward.Deadline); life <= 0 || life > 30*time.Second {
				t.Fatalf("new lease deadline %v is %v away, want at most 30 seconds", forward.Deadline, life)
			}
			if !tc.settled {
				late := next
				late.Remaining = 100
				finishOrdinaryBudget(t, st, lease, &late)
			}
			remaining, writerRemaining, err := st.ReadOrdinaryGradeBudget(t.Context(), ordinaryBudgetInstallation)
			if err != nil || remaining != 14999 || writerRemaining != 1999 {
				t.Fatalf("new window remaining, writer remaining = %d, %d, %v; want 14999, 1999, nil", remaining, writerRemaining, err)
			}
			var leases int
			if err := st.Pool.QueryRow(t.Context(), `select count(*) from ordinary_grade_budget_leases`).Scan(&leases); err != nil || leases != 1 {
				t.Fatalf("outstanding leases = %d, %v; want the new forward's 1", leases, err)
			}
			finishOrdinaryBudget(t, st, forward, nil)
			if err := st.Pool.QueryRow(t.Context(), `select count(*) from ordinary_grade_budget_leases`).Scan(&leases); err != nil || leases != 0 {
				t.Fatalf("outstanding leases after the new forward settled = %d, %v; want 0", leases, err)
			}
		})
	}
}

// A reserve settles the leases of a broker that died, as a seed does. Inside a rate window that is
// still open, four leases more than 30 seconds past their deadline no longer hold the four
// in-flight slots, so the next reserve succeeds and runs alone. The dead leases stay spent,
// without refund, and count as finished at the end of their 30-second lapse.
func TestOrdinaryGradeBudgetReserveSettlesLeasesOfADeadBroker(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	seedOrdinaryBudget(t, st, ordinaryBudgetReading(t, st, 6000))
	for range 4 {
		reserveOrdinaryBudget(t, st)
	}
	refuseOrdinaryBudget(t, st, "in_flight")
	var moved int
	var deadline time.Time
	if err := st.Pool.QueryRow(t.Context(), `with moved as (
		update ordinary_grade_budget_leases set forward_deadline = statement_timestamp() - interval '1 minute'
		where installation_id = $1 returning forward_deadline)
		select count(*), max(forward_deadline) from moved`, ordinaryBudgetInstallation).Scan(&moved, &deadline); err != nil || moved != 4 {
		t.Fatalf("put the four outstanding deadlines a minute in the past: %d leases, %v; want 4", moved, err)
	}
	lease := reserveOrdinaryBudget(t, st)
	remaining, writerRemaining, err := st.ReadOrdinaryGradeBudget(t.Context(), ordinaryBudgetInstallation)
	if err != nil || remaining != 5995 || writerRemaining != 1995 {
		t.Fatalf("remaining, writer remaining after four dead leases and one more = %d, %d, %v; want 5995, 1995, nil", remaining, writerRemaining, err)
	}
	var forwards int
	var finished *time.Time
	if err := st.Pool.QueryRow(t.Context(), `select forwards, last_finished_at from ordinary_grade_budgets where installation_id = $1`,
		ordinaryBudgetInstallation).Scan(&forwards, &finished); err != nil || forwards != 5 || finished == nil ||
		!finished.Equal(deadline.Add(30*time.Second)) {
		t.Fatalf("ledger forwards, last finished = %d, %v, %v; want 5 and the dead deadline %v plus 30 seconds", forwards, finished, err, deadline)
	}
	var leases, forwardNumber, earlierActive int
	if err := st.Pool.QueryRow(t.Context(), `select count(*), coalesce(min(forward_number), 0), coalesce(min(earlier_active), -1)
		from ordinary_grade_budget_leases where installation_id = $1`, ordinaryBudgetInstallation).Scan(&leases, &forwardNumber, &earlierActive); err != nil ||
		leases != 1 || forwardNumber != 5 || earlierActive != 0 {
		t.Fatalf("outstanding leases = %d, forward number %d, earlier active %d, %v; want 1 lease, the fifth, with none running before it",
			leases, forwardNumber, earlierActive, err)
	}
	finishOrdinaryBudget(t, st, lease, nil)
}

func TestOrdinaryGradeBudgetFailedForwardReleasesSlotWithoutRefund(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	seedOrdinaryBudget(t, st, ordinaryBudgetReading(t, st, 5005))
	leases := make([]store.OrdinaryGradeBudgetLease, 4)
	for i := range leases {
		leases[i] = reserveOrdinaryBudget(t, st)
	}
	refuseOrdinaryBudget(t, st, "in_flight")
	finishOrdinaryBudget(t, st, leases[0], nil)
	finishOrdinaryBudget(t, st, reserveOrdinaryBudget(t, st), nil)
	refuseOrdinaryBudget(t, st, "reserve_floor")
}

func TestOrdinaryGradeBudgetOlderResponseCannotReviveAllowance(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	reading := ordinaryBudgetReading(t, st, 6000)
	seedOrdinaryBudget(t, st, reading)
	older := reserveOrdinaryBudget(t, st)
	high := reading
	high.ObservedAt = ordinaryBudgetNow(t, st)
	high.Remaining = 5900
	newer := reserveOrdinaryBudget(t, st)
	low := reading
	low.ObservedAt = ordinaryBudgetNow(t, st)
	low.Remaining = 5002
	finishOrdinaryBudget(t, st, newer, &low)
	finishOrdinaryBudget(t, st, older, &high)
	seedOrdinaryBudget(t, st, high)
	finishOrdinaryBudget(t, st, reserveOrdinaryBudget(t, st), nil)
	refuseOrdinaryBudget(t, st, "reserve_floor")
}

func TestOrdinaryGradeBudgetResponseAccountsForLaterReservations(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	reading := ordinaryBudgetReading(t, st, 6000)
	seedOrdinaryBudget(t, st, reading)
	older := reserveOrdinaryBudget(t, st)
	reading.ObservedAt = ordinaryBudgetNow(t, st)
	later := reserveOrdinaryBudget(t, st)
	finishOrdinaryBudget(t, st, later, nil)
	reading.Remaining = 5001
	finishOrdinaryBudget(t, st, older, &reading)
	refuseOrdinaryBudget(t, st, "reserve_floor")
}

// A forward's rate reading may predate a later roster read, so it is discounted by that read
// as by a later forward.
func TestOrdinaryGradeBudgetResponseAccountsForLaterRosterReads(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	reading := ordinaryBudgetReading(t, st, 6000)
	seedOrdinaryBudget(t, st, reading)
	older := reserveOrdinaryBudget(t, st)
	reading.ObservedAt = ordinaryBudgetNow(t, st)
	later := reserveOrdinaryRosterBudget(t, st)
	finishOrdinaryBudget(t, st, later, nil)
	reading.Remaining = 5001
	finishOrdinaryBudget(t, st, older, &reading)
	refuseOrdinaryBudget(t, st, "reserve_floor")
}

func TestOrdinaryGradeBudgetRolloverRequiresNewEvidenceAfterSettlement(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	seedOrdinaryBudget(t, st, ordinaryBudgetReading(t, st, 5001))
	lease := reserveOrdinaryBudget(t, st)
	var priorReset time.Time
	if err := st.Pool.QueryRow(t.Context(), `
		update ordinary_grade_budgets
		set reset_at = date_trunc('second', clock_timestamp()) - interval '1 minute',
			observed_at = date_trunc('second', clock_timestamp()) - interval '2 minutes'
		where installation_id = $1 returning reset_at`, ordinaryBudgetInstallation).Scan(&priorReset); err != nil {
		t.Fatalf("put the old reset in the past: %v", err)
	}
	refuseOrdinaryBudget(t, st, "unverified_rate")
	fresh := ordinaryBudgetReading(t, st, 5001)
	requireOrdinaryBudgetError(t, st.SeedOrdinaryGradeBudget(t.Context(), fresh), "in_flight")
	finishOrdinaryBudget(t, st, lease, &fresh)
	refuseOrdinaryBudget(t, st, "unverified_rate")
	requireOrdinaryBudgetError(t, st.SeedOrdinaryGradeBudget(t.Context(), fresh), "unverified_rate")

	fresh.ObservedAt = ordinaryBudgetNow(t, st)
	stale := fresh
	stale.ObservedAt = priorReset.Add(-time.Second)
	requireOrdinaryBudgetError(t, st.SeedOrdinaryGradeBudget(t.Context(), stale), "unverified_rate")
	seedOrdinaryBudget(t, st, fresh)
	finishOrdinaryBudget(t, st, reserveOrdinaryBudget(t, st), nil)
	refuseOrdinaryBudget(t, st, "reserve_floor")
}

func TestOrdinaryGradeBudgetExpiredWindowStaysClosed(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	reading := ordinaryBudgetReading(t, st, 6000)
	seedOrdinaryBudget(t, st, reading)
	lease := reserveOrdinaryBudget(t, st)
	if _, err := st.Pool.Exec(t.Context(), `
		update ordinary_grade_budgets
		set reset_at = clock_timestamp() - interval '1 minute', observed_at = clock_timestamp() - interval '2 minutes'
		where installation_id = $1`, ordinaryBudgetInstallation); err != nil {
		t.Fatalf("put the rate window in the past: %v", err)
	}
	refuseOrdinaryBudget(t, st, "unverified_rate")
	if _, err := st.Pool.Exec(t.Context(), `
		update ordinary_grade_budgets set reset_at = $2, observed_at = $3 where installation_id = $1`,
		ordinaryBudgetInstallation, reading.ResetAt, reading.ObservedAt); err != nil {
		t.Fatalf("make the expired epoch appear current again: %v", err)
	}
	requireOrdinaryBudgetError(t, st.SeedOrdinaryGradeBudget(t.Context(), reading), "unverified_rate")
	refuseOrdinaryBudget(t, st, "unverified_rate")
	finishOrdinaryBudget(t, st, lease, nil)
}

func TestOrdinaryGradeBudgetIgnoresCrossedResponse(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	reading := ordinaryBudgetReading(t, st, 5002)
	seedOrdinaryBudget(t, st, reading)
	lease := reserveOrdinaryBudget(t, st)
	reading.InstallationID++
	reading.ObservedAt = ordinaryBudgetNow(t, st)
	reading.Remaining = 0
	finishOrdinaryBudget(t, st, lease, &reading)
	finishOrdinaryBudget(t, st, reserveOrdinaryBudget(t, st), nil)
	refuseOrdinaryBudget(t, st, "reserve_floor")
}
