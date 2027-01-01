package api

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store"
)

// TestOrdinaryGradeRosterOpensTheNextHourPastADeadBrokersLease reads the roster through its HTTP
// route (GET /v1/linux/ordinary/installs, the package's mux over storetest PostgreSQL) after a
// broker died during a roster read, so its lease of the durable budget
// (ordinary_grade_budget_leases) is never settled. The rate window that lease was taken in has
// ended, and a reservation in its last 5 seconds closed it. The next roster finds the stored
// allowance unverified, reads GitHub's rate once and opens the next window. With the dead lease an
// hour past its deadline, the window opens, the roster's tip reads and tickets go through, and a
// second roster also tickets its rows and reads no rate.
//
// The control leaves the dead lease 10 seconds past its deadline, inside the 30 seconds it still
// counts as running: the window stays closed, the store refuses the next window in_flight, and no
// row gets a ticket. So the main case can fail for the reason it checks. The 45 and 20 second
// cases pin the 30 second lapse itself.
func TestOrdinaryGradeRosterOpensTheNextHourPastADeadBrokersLease(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// deadlineAgo is how many seconds before the database clock the dead lease's deadline is.
		// The ended window's reset is 6 seconds after that deadline: a lease ends at least 5
		// seconds before the reset of its window.
		deadlineAgo int
		opens       bool
	}{
		{name: "lease an hour past its deadline", deadlineAgo: 3600, opens: true},
		{name: "control lease 10 seconds past its deadline", deadlineAgo: 10, opens: false},
		// The two cases below pin the 30-second lapse that operate.md promises ("30 seconds past
		// that deadline the lease counts as spent"), with 15 and 10 seconds of margin for the
		// time the test itself takes: a lapse of more than 45 seconds fails the first, and a
		// lapse of less than 20 seconds fails the second.
		{name: "lease 45 seconds past its deadline", deadlineAgo: 45, opens: true},
		{name: "control lease 20 seconds past its deadline", deadlineAgo: 20, opens: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var rateReads atomic.Int32
			f := newRosterFixture(t, func(sources *OrdinaryGradeSources) {
				sources.ReadRate = func(_ context.Context, installationID, _ int64) (store.OrdinaryGradeRateReading, error) {
					rateReads.Add(1)
					now := time.Now().UTC().Add(-time.Second)
					return store.OrdinaryGradeRateReading{InstallationID: installationID, Remaining: 9000, ObservedAt: now,
						ResetAt: now.Add(30 * time.Minute).Truncate(time.Second)}, nil
				}
			})
			f.admitAcross(t, time.Now().UTC().Truncate(time.Second).Add(-2*time.Hour), 2)
			f.seedBudget(t, 6000)
			// The dead broker's roster read: a lease that nobody settles.
			if _, err := f.st.ReserveOrdinaryGradeRosterBudget(t.Context(), 123); err != nil {
				t.Fatalf("reserve the dead broker's roster read: %v", err)
			}
			moved, err := f.st.Pool.Exec(t.Context(), `update ordinary_grade_budget_leases
				set forward_deadline = clock_timestamp() - $1::int * interval '1 second' where installation_id = 123`, tc.deadlineAgo)
			if err != nil || moved.RowsAffected() != 1 {
				t.Fatalf("put the dead lease's deadline %d seconds back: %v, %v", tc.deadlineAgo, moved, err)
			}
			moved, err = f.st.Pool.Exec(t.Context(), `update ordinary_grade_budgets
				set reset_at = date_trunc('second', clock_timestamp()) - ($1::int - 6) * interval '1 second',
					observed_at = date_trunc('second', clock_timestamp()) - ($1::int + 600) * interval '1 second',
					closed = true
				where installation_id = 123`, tc.deadlineAgo)
			if err != nil || moved.RowsAffected() != 1 {
				t.Fatalf("end and close the dead lease's rate window: %v, %v", moved, err)
			}

			roster, _ := f.roster(t)
			ticketed := 0
			for _, row := range roster.Rows {
				if row.ReadID != "" {
					ticketed++
				}
			}
			var leases int
			if err := f.st.Pool.QueryRow(t.Context(), `select count(*) from ordinary_grade_budget_leases where installation_id = 123`).Scan(&leases); err != nil {
				t.Fatal(err)
			}
			if got := rateReads.Load(); got != 1 {
				t.Errorf("rate reads = %d; want 1: the ended window needs one new reading", got)
			}
			if !tc.opens {
				if len(roster.Rows) != 2 || ticketed != 0 || leases != 1 {
					t.Errorf("control: roster of %d rows, %d with a ticket, %d leases; want 2 rows, none with a ticket, and the dead lease still running",
						len(roster.Rows), ticketed, leases)
				}
				now := time.Now().UTC().Add(-time.Second)
				seedErr := f.st.SeedOrdinaryGradeBudget(t.Context(), store.OrdinaryGradeRateReading{InstallationID: 123, Remaining: 9000,
					ObservedAt: now, ResetAt: now.Add(30 * time.Minute).Truncate(time.Second)})
				var refusal *store.OrdinaryGradeBudgetError
				if !errors.As(seedErr, &refusal) || refusal.Reason != "in_flight" {
					t.Errorf("control: seed of the next window = %v; want in_flight, since the dead lease still counts as running", seedErr)
				}
				return
			}
			if len(roster.Rows) != 2 || ticketed != 2 || roster.PendingEvidenceUnavailable || roster.Remaining != 8998 ||
				roster.WriterRemaining != 2000 || leases != 0 {
				t.Fatalf("roster in the next hour past the dead lease: %d rows, %d with a ticket, flag %t, remaining %d, writer remaining %d, %d leases; want 2 rows, both with a ticket, no flag, 8998, 2000 and no lease",
					len(roster.Rows), ticketed, roster.PendingEvidenceUnavailable, roster.Remaining, roster.WriterRemaining, leases)
			}
			if forwards, reads := f.ledger(t); forwards != 0 || reads != 2 {
				t.Errorf("ledger of the next window: forwards %d, roster reads %d; want 0 and 2, the dead lease counted in the ended window", forwards, reads)
			}
			// 1b again: the window is open, so the next roster reads no rate and tickets its rows.
			again, _ := f.roster(t)
			ticketed = 0
			for _, row := range again.Rows {
				if row.ReadID != "" {
					ticketed++
				}
			}
			if len(again.Rows) != 2 || ticketed != 2 || again.Remaining != 8996 || rateReads.Load() != 1 {
				t.Errorf("second roster of the next hour: %d rows, %d with a ticket, remaining %d, rate reads %d; want 2 rows, both with a ticket, 8996 and still 1 rate read",
					len(again.Rows), ticketed, again.Remaining, rateReads.Load())
			}
		})
	}
}
