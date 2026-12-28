package daemon

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/ownergauge"
	"github.com/sjawhar/legion/daemon/internal/pause"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

func outboxGaugeFixture(t *testing.T) (*outbox, *time.Time, int64) {
	t.Helper()
	pool := isolatedOutboxPool(t)
	var now time.Time
	if err := pool.QueryRow(t.Context(), `select date_trunc('second', clock_timestamp())`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	r := &outbox{pool: pool, records: record.NewStore(), dispatchProject: "LEGION", now: func() time.Time { return now }, log: slog.New(slog.DiscardHandler),
		ownerMetrics: ownergauge.New(true, "legion", "test-daemon")}
	return r, &now, insertGaugeRow(t, r, now)
}

// insertGaugeRow adds the fixture's unfinished lifecycle row, due at due.
func insertGaugeRow(t *testing.T, r *outbox, due time.Time) int64 {
	t.Helper()
	var id int64
	if err := r.pool.QueryRow(t.Context(), `insert into outbox(kind, issue, payload, next_at, attempts, last_error)
		values('wait_due', 'LEGION-208', '{"id":"test-wait"}', $1, 0, '') returning id`, due).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func claimGaugeRow(t *testing.T, r *outbox, id int64, now time.Time) record.OutboxRow {
	t.Helper()
	var row record.OutboxRow
	if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var claimed bool
		var err error
		row, claimed, err = r.records.ClaimRow(ctx, tx, id, now, outboxLease)
		if err == nil && !claimed {
			err = errors.New("lifecycle row not claimed")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return row
}

func TestTheOverdueAgeCountsFromTheFirstFailureThroughRetriesAndAHeldAttempt(t *testing.T) {
	t.Parallel()
	r, now, id := outboxGaugeFixture(t)
	assertOutboxAge(t, r, 0)
	first := *now
	for i := range 16 {
		row := claimGaugeRow(t, r, id, *now)
		r.settle(t.Context(), row, errors.New("effect failed"))
		var since *time.Time
		if err := r.pool.QueryRow(t.Context(), `select failing_since, next_at from outbox where id=$1`, id).Scan(&since, now); err != nil {
			t.Fatal(err)
		}
		if since == nil || !since.Equal(first) {
			t.Fatalf("failure attempt %d: failing_since = %v, want %v", i+1, since, first)
		}
		next := *now
		*now = next.Add(-time.Second)
		assertOutboxAge(t, r, now.Sub(first).Seconds())
		*now = next
	}
	row := claimGaugeRow(t, r, id, *now)
	var since *time.Time
	if err := r.pool.QueryRow(t.Context(), `select failing_since from outbox where id=$1`, row.ID).Scan(&since); err != nil {
		t.Fatal(err)
	}
	if since == nil || !since.Equal(first) {
		t.Fatalf("held attempt: failing_since = %v, want %v", since, first)
	}
	*now = now.Add(time.Second)
	assertOutboxAge(t, r, now.Sub(first).Seconds())
}

func TestAWaitOrRoutineRefusalClearsTheFirstFailure(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"wait", wait.ErrWaiting},
		{"routine refusal", wait.Routine(errors.New("release holds this start"))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, now, id := outboxGaugeFixture(t)
			r.settle(t.Context(), claimGaugeRow(t, r, id, *now), errors.New("effect failed"))
			*now = now.Add(time.Minute)
			assertOutboxAge(t, r, 60)
			r.settle(t.Context(), claimGaugeRow(t, r, id, *now), tc.err)
			assertOutboxAge(t, r, 0)
		})
	}
}

func TestADeferredRowIsNotOverdueBeforeItsNewDueTime(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		failure string
		limit   time.Duration
	}{
		{"with no failure", "", time.Hour},
		{"after a failure", "seeded", time.Hour},
		{"after a failed run, behind a rate limit past the overdue bound", "run", 45 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, now, id := outboxGaugeFixture(t)
			first := *now
			if _, err := r.pool.Exec(t.Context(), `update outbox set kind = $2 where id = $1`, id, string(record.OutboxKindTaskAttestationRead)); err != nil {
				t.Fatal(err)
			}
			var failing *time.Time
			switch tc.failure {
			case "seeded":
				failing = &first
				if _, err := r.pool.Exec(t.Context(), `update outbox set failing_since = $2 where id = $1`, id, first); err != nil {
					t.Fatal(err)
				}
			case "run":
				failing = &first
				r.settle(t.Context(), claimGaugeRow(t, r, id, *now), errors.New("effect failed"))
			}
			var due time.Time
			if err := r.pool.QueryRow(t.Context(), `select next_at from outbox where id = $1`, id).Scan(&due); err != nil {
				t.Fatal(err)
			}
			*now = now.Add(time.Minute)
			if due.After(*now) {
				*now = due
			}
			until := now.Add(tc.limit)
			r.limits = map[githubrest.Budget]rateLimit{githubrest.BudgetCore: {row: id + 1, err: errors.New("API rate limit exceeded"), until: until}}
			if err := r.runRow(t.Context(), record.OutboxRow{ID: id, Kind: record.OutboxKindTaskAttestationRead}); err != nil {
				t.Fatal(err)
			}
			var since, deferred *time.Time
			var nextAt time.Time
			if err := r.pool.QueryRow(t.Context(), `select failing_since, deferred_until, next_at from outbox where id = $1`, id).
				Scan(&since, &deferred, &nextAt); err != nil {
				t.Fatal(err)
			}
			if !nextAt.Equal(until) || deferred == nil || !deferred.Equal(until) {
				t.Fatalf("the deferred row is due at %v and deferred until %v, want both %v, the end of the rate limit", nextAt, deferred, until)
			}
			if (since == nil) != (failing == nil) || since != nil && !since.Equal(first) {
				t.Fatalf("the deferral left failing_since = %v, want %v", since, failing)
			}
			for _, at := range []time.Time{now.Add(time.Minute), until.Add(-time.Second)} {
				*now = at
				assertOutboxAge(t, r, 0)
			}
			const late = 30 * time.Second
			*now = until.Add(late)
			want := late.Seconds()
			if failing != nil {
				want = now.Sub(first).Seconds()
			}
			assertOutboxAge(t, r, want)
			claimGaugeRow(t, r, id, *now)
			if err := r.pool.QueryRow(t.Context(), `select deferred_until from outbox where id = $1`, id).Scan(&deferred); err != nil {
				t.Fatal(err)
			}
			if deferred != nil {
				t.Fatalf("the claim left deferred_until = %v, want it cleared", deferred)
			}
		})
	}
}

func TestARetryRefusesADeferralThatRecordsAFailure(t *testing.T) {
	t.Parallel()
	r, now, id := outboxGaugeFixture(t)
	row := claimGaugeRow(t, r, id, *now)
	failed := *now
	err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.RetryOutbox(ctx, tx, row.ID, row.LeaseToken, record.OutboxRetry{
			NextAt: now.Add(time.Minute), LastError: "effect failed", FailedAt: &failed, Deferred: true,
		})
	})
	if err == nil {
		t.Fatal("a deferral naming a failure was accepted, want it refused")
	}
	var since *time.Time
	var lease string
	if err := r.pool.QueryRow(t.Context(), `select failing_since, lease_token from outbox where id = $1`, id).Scan(&since, &lease); err != nil {
		t.Fatal(err)
	}
	if since != nil || lease != row.LeaseToken {
		t.Fatalf("the refused retry left failing_since = %v and lease %q, want no failure and lease %q kept", since, lease, row.LeaseToken)
	}
}

func assertOutboxAge(t *testing.T, r *outbox, want float64) {
	t.Helper()
	if !r.sweep(t.Context()) {
		t.Fatal("sweep did not finish")
	}
	if got := outboxSample(t, r, "owner_outbox_oldest_overdue_seconds"); got != want {
		t.Fatalf("oldest overdue = %g seconds, want %g", got, want)
	}
	if got, want := outboxSample(t, r, "owner_loop_last_run_timestamp_seconds"), float64(r.now().Unix()); got != want {
		t.Fatalf("the sweep published %g as its last run, want %g, the moment it finished", got, want)
	}
}

func outboxSample(t *testing.T, r *outbox, name string) float64 {
	t.Helper()
	response := httptest.NewRecorder()
	r.ownerMetrics.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	for line := range strings.Lines(response.Body.String()) {
		if strings.HasPrefix(line, name+"{") {
			_, value, _ := strings.Cut(strings.TrimSpace(line), " ")
			got, err := strconv.ParseFloat(value, 64)
			if err != nil {
				t.Fatal(err)
			}
			return got
		}
	}
	t.Fatalf("no %s sample: %s", name, response.Body.String())
	return 0
}

func TestAFailedAgeReadWakesTheLanesAndLeavesBothGaugesUnchanged(t *testing.T) {
	t.Parallel()
	r, now, id := outboxGaugeFixture(t)
	const stamp = "owner_loop_last_run_timestamp_seconds"
	const age = "owner_outbox_oldest_overdue_seconds"
	const failures = "legion_outbox_overdue_age_read_failures_total"
	pauses := gaugePauseService(t, r, time.Now)
	pauseReads := 0
	r.refreshPause = func(ctx context.Context) error {
		pauseReads++
		return pauses.Refresh(ctx)
	}
	sweepReadsPauseOnce := func(what string, sweep func()) {
		t.Helper()
		before := pauseReads
		sweep()
		if reads := pauseReads - before; reads != 1 {
			t.Errorf("%s read the pause %d times, want once", what, reads)
		}
	}
	key := record.LaneKey{Issue: "LEGION-208", Lane: record.LaneLifecycle}
	lane := &outboxLane{key: key, wake: make(chan struct{}, 1)}
	r.running = true
	r.lanes = map[record.LaneKey]*outboxLane{key: lane}
	*now = now.Add(time.Minute)
	assertOutboxAge(t, r, 60)
	lastRun := outboxSample(t, r, stamp)
	if got := outboxSample(t, r, failures); got != 0 {
		t.Fatalf("initial age read failures = %g, want 0", got)
	}

	renameAgeColumn := func(from, to string) {
		t.Helper()
		if _, err := r.pool.Exec(t.Context(), `alter table outbox rename column `+from+` to `+to); err != nil {
			t.Fatal(err)
		}
	}
	renameAgeColumn("failing_since", "unavailable_since")
	for i := range 2 {
		*now = now.Add(time.Minute)
		select {
		case <-lane.wake:
		default:
		}
		sweepReadsPauseOnce("the age-faulted sweep "+strconv.Itoa(i+1), func() {
			if r.sweep(t.Context()) {
				t.Fatal("the failed age read still let the sweep report success")
			}
		})
		select {
		case <-lane.wake:
		default:
			t.Errorf("the age-faulted sweep %d did not wake lane %v; want the lane read to answer before the age read fails", i+1, key)
		}
		if got := outboxSample(t, r, failures); got != float64(i+1) {
			t.Errorf("age read failures after sweep %d = %g", i+1, got)
		}
		if got := outboxSample(t, r, stamp); got != lastRun {
			t.Errorf("the failed age read moved the last-run timestamp from %g to %g", lastRun, got)
		}
		if got := outboxSample(t, r, age); got != 60 {
			t.Errorf("the failed age read changed the overdue age from 60 to %g", got)
		}
	}

	renameAgeColumn("unavailable_since", "failing_since")
	sweepReadsPauseOnce("the recovered sweep", func() { assertOutboxAge(t, r, 180) })
	if got := outboxSample(t, r, stamp); got != lastRun+120 {
		t.Errorf("recovered sweep last run = %g, want %g", got, lastRun+120)
	}
	if got := outboxSample(t, r, failures); got != 2 {
		t.Errorf("recovered sweep moved the age read failures counter from 2 to %g", got)
	}
	var unfinished bool
	if err := r.pool.QueryRow(t.Context(), `select exists(select from outbox where id = $1)`, id).Scan(&unfinished); err != nil {
		t.Fatal(err)
	}
	if !unfinished {
		t.Errorf("row %d finished before the recovered sweep; want the same row still unfinished", id)
	}
}

type commitFailingRecords struct{ record.Store }

func (s commitFailingRecords) OldestOverdueLifecycle(ctx context.Context, tx pgx.Tx, project string, now time.Time) (float64, error) {
	age, err := s.Store.OldestOverdueLifecycle(ctx, tx, project, now)
	if err == nil {
		_, _ = tx.Exec(ctx, `select 1/0`)
	}
	return age, err
}

func TestASweepWhoseCommitFailsWakesNoLane(t *testing.T) {
	t.Parallel()
	r, now, _ := outboxGaugeFixture(t)
	key := record.LaneKey{Issue: "LEGION-208", Lane: record.LaneLifecycle}
	lane := &outboxLane{key: key, wake: make(chan struct{}, 1)}
	r.running = true
	r.lanes = map[record.LaneKey]*outboxLane{key: lane}
	*now = now.Add(time.Minute)
	assertOutboxAge(t, r, 60)
	select {
	case <-lane.wake:
	default:
		t.Fatalf("the committed sweep did not wake lane %v", key)
	}
	r.records = commitFailingRecords{r.records}
	*now = now.Add(time.Minute)
	if r.sweep(t.Context()) {
		t.Fatal("a sweep whose commit failed reported success")
	}
	select {
	case <-lane.wake:
		t.Errorf("the sweep whose commit failed woke lane %v", key)
	default:
	}
	if got := outboxSample(t, r, "owner_outbox_oldest_overdue_seconds"); got != 60 {
		t.Errorf("the sweep whose commit failed changed the overdue age from 60 to %g", got)
	}
}

func TestAStoppedSweepLeavesTheAgeReadFailureCounterUnchanged(t *testing.T) {
	t.Parallel()
	r, now, _ := outboxGaugeFixture(t)
	const stamp = "owner_loop_last_run_timestamp_seconds"
	const age = "owner_outbox_oldest_overdue_seconds"
	const failures = "legion_outbox_overdue_age_read_failures_total"
	*now = now.Add(time.Minute)
	assertOutboxAge(t, r, 60)
	lastRun := outboxSample(t, r, stamp)

	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	stoppedAt := now.Add(time.Minute)
	clockReads := 0
	r.now = func() time.Time {
		clockReads++
		stop()
		return stoppedAt
	}
	if r.sweep(ctx) {
		t.Fatal("the stopped sweep reported success")
	}
	if clockReads != 1 {
		t.Fatalf("the stopped sweep read the clock %d times, want once, for the age read after the lane read answered", clockReads)
	}
	if got := outboxSample(t, r, failures); got != 0 {
		t.Errorf("the stopped sweep moved the age read failures counter from 0 to %g", got)
	}
	if got := outboxSample(t, r, stamp); got != lastRun {
		t.Errorf("the stopped sweep moved the last-run timestamp from %g to %g", lastRun, got)
	}
	if got := outboxSample(t, r, age); got != 60 {
		t.Errorf("the stopped sweep changed the overdue age from 60 to %g", got)
	}
}

func gaugePauseService(t *testing.T, r *outbox, clock func() time.Time) *pause.Service {
	t.Helper()
	service, err := pause.New(pause.Options{Store: outboxTreeStore(t, r.pool), Records: record.NewStore(), Project: r.dispatchProject,
		Log: slog.New(slog.DiscardHandler), Now: clock})
	if err != nil {
		t.Fatal(err)
	}
	return service
}

func TestTheOutboxGaugeAdvancesOnlyAfterASweepWhoseReadsAnswered(t *testing.T) {
	t.Parallel()
	r, now, id := outboxGaugeFixture(t)
	const stamp = "owner_loop_last_run_timestamp_seconds"
	if _, err := r.pool.Exec(t.Context(), `delete from outbox where id = $1`, id); err != nil {
		t.Fatal(err)
	}
	var lanes []record.LaneKey
	if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) (err error) {
		lanes, err = r.records.UnfinishedLanes(ctx, tx, r.dispatchProject)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(lanes) != 0 {
		t.Fatalf("the outbox still holds unfinished lanes %v; want none, so the first sweep is idle", lanes)
	}
	assertOutboxAge(t, r, 0)
	first := outboxSample(t, r, stamp)
	insertGaugeRow(t, r, *now)
	*now = now.Add(time.Minute)
	r.refreshPause = func(context.Context) error { return errors.New("pause unavailable") }
	if r.sweep(t.Context()) {
		t.Fatal("sweep reported success after the pause read failed")
	}
	if got := outboxSample(t, r, stamp); got != first {
		t.Fatalf("failed pause read moved the last-run timestamp from %g to %g", first, got)
	}
	if got := outboxSample(t, r, "owner_outbox_oldest_overdue_seconds"); got != 0 {
		t.Fatalf("failed pause read published age %g, want prior age zero", got)
	}
	r.refreshPause = func(context.Context) error { return nil }
	assertOutboxAge(t, r, 60)
	if got := outboxSample(t, r, stamp); got != first+60 {
		t.Fatalf("healthy sweep last run = %g, want %g", got, first+60)
	}
	if _, err := r.pool.Exec(t.Context(), `alter table outbox rename to outbox_unavailable`); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(time.Minute)
	if r.sweep(t.Context()) {
		t.Fatal("sweep reported success after the lane read failed")
	}
	if got := outboxSample(t, r, stamp); got != first+60 {
		t.Fatalf("failed lane read moved the last-run timestamp from %g to %g", first+60, got)
	}
	if got := outboxSample(t, r, "owner_outbox_oldest_overdue_seconds"); got != 60 {
		t.Fatalf("failed lane read changed the overdue age from 60 to %g", got)
	}
}

func TestAPauseHeldRowIsNotOverdue(t *testing.T) {
	t.Parallel()
	r, now, _ := outboxGaugeFixture(t)
	*now = now.Add(time.Minute)
	assertOutboxAge(t, r, 60)
	if _, err := r.pool.Exec(t.Context(), `insert into project_pauses (project, began_at, by_kind, reason) values ('LEGION', $1, 'operator', 'test')`, *now); err != nil {
		t.Fatal(err)
	}
	assertOutboxAge(t, r, 0)
}

func TestAPauseReleaseStartsAHealthyRowsOverdueClock(t *testing.T) {
	t.Parallel()
	r, now, id := outboxGaugeFixture(t)
	pauseAndResumeGaugeRow(t, r, now, id, 59*time.Minute+40*time.Second)
	*now = now.Add(20 * time.Second)
	assertOutboxAge(t, r, 20)
}

func TestAPauseReleaseStartsAFailingRowsOverdueClock(t *testing.T) {
	t.Parallel()
	r, now, id := outboxGaugeFixture(t)
	failedAt := *now
	r.settle(t.Context(), claimGaugeRow(t, r, id, *now), errors.New("effect failed"))
	pauseAndResumeGaugeRow(t, r, now, id, time.Hour)
	*now = now.Add(20 * time.Second)
	claimGaugeRow(t, r, id, *now)
	assertOutboxAge(t, r, 20)
	var firstFailure time.Time
	if err := r.pool.QueryRow(t.Context(), `select failing_since from outbox where id = $1`, id).Scan(&firstFailure); err != nil {
		t.Fatal(err)
	}
	if !firstFailure.Equal(failedAt) {
		t.Fatalf("pause changed the recorded first failure from %v to %v", failedAt, firstFailure)
	}
}

func pauseAndResumeGaugeRow(t *testing.T, r *outbox, now *time.Time, id int64, duration time.Duration) {
	t.Helper()
	if _, err := r.pool.Exec(t.Context(), `insert into project_pauses (project, began_at, by_kind, reason)
		values ('LEGION', $1, 'operator', 'test')`, *now); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(duration)
	assertOutboxAge(t, r, 0)
	reading := *now
	pauses := gaugePauseService(t, r, func() time.Time {
		at := reading
		reading = reading.Add(5 * time.Second)
		return at
	})
	ended, held, err := pauses.Resume(t.Context(), store.PauseActor{Kind: store.PauseByOperator})
	if err != nil {
		t.Fatal(err)
	}
	if len(held) != 1 || held[0].ID != id {
		t.Fatalf("the resume marked %v, want only row %d", held, id)
	}
	var released time.Time
	if err := r.pool.QueryRow(t.Context(), `select hold_released_at from outbox where id = $1`, id).Scan(&released); err != nil {
		t.Fatal(err)
	}
	if !released.Equal(ended.EndedAt) {
		t.Fatalf("the resume stamped row %d with %s, want the recorded end %s: the row's own floor, not its pause's", id, released, ended.EndedAt)
	}
	*now = ended.EndedAt
}

func slotStartGaugeFixture(t *testing.T) (*outbox, *time.Time, int64) {
	t.Helper()
	r, now, id := outboxGaugeFixture(t)
	if _, err := r.pool.Exec(t.Context(), `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ('LEGION-208', 'LEGION-208', 'LEGION', 'queued', 'admitted', 1, 'in_progress', 'A', 1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pool.Exec(t.Context(), `update outbox set kind = 'supervise',
		payload = '{"op":"start","needsSlot":true}' where id = $1`, id); err != nil {
		t.Fatal(err)
	}
	return r, now, id
}

func TestAStartWaitingForItsSlotIsNotOverdue(t *testing.T) {
	t.Parallel()
	r, now, id := slotStartGaugeFixture(t)
	exec := func(stmt string, args ...any) {
		t.Helper()
		if _, err := r.pool.Exec(t.Context(), stmt, args...); err != nil {
			t.Fatal(err)
		}
	}
	*now = now.Add(time.Hour)

	t.Run("paused start", func(t *testing.T) {
		exec(`insert into project_pauses (project, began_at, by_kind, reason) values ('LEGION', $1, 'operator', 'test')`, *now)
		assertOutboxAge(t, r, 0)
		exec(`delete from project_pauses where project = 'LEGION'`)
	})
	t.Run("start held for a slot", func(t *testing.T) {
		assertOutboxAge(t, r, 0)
	})
	t.Run("start granted a slot", func(t *testing.T) {
		exec(`insert into slots (issue, index, admitted_at) values ('LEGION-208', 0, $1)`, now.Add(-10*time.Second))
		assertOutboxAge(t, r, 10)
	})
	t.Run("failed start waiting for its slot", func(t *testing.T) {
		r.settle(t.Context(), claimGaugeRow(t, r, id, *now), errors.New("effect failed"))
		exec(`delete from slots where issue = 'LEGION-208'`)
		*now = now.Add(time.Minute)
		assertOutboxAge(t, r, 0)
	})
	t.Run("failed start granted a slot", func(t *testing.T) {
		exec(`insert into slots (issue, index, admitted_at) values ('LEGION-208', 0, $1)`, now.Add(-10*time.Second))
		assertOutboxAge(t, r, 10)
	})
	t.Run("leased start whose slot was released", func(t *testing.T) {
		r, now, id := slotStartGaugeFixture(t)
		due := *now
		*now = now.Add(time.Hour)
		if _, err := r.pool.Exec(t.Context(), `insert into slots (issue, index, admitted_at)
			values ('LEGION-208', 0, $1)`, *now); err != nil {
			t.Fatal(err)
		}
		*now = now.Add(10 * time.Second)
		row := claimGaugeRow(t, r, id, *now)
		if row.LeaseUntil == nil || !row.LeaseUntil.After(*now) {
			t.Fatal("start must have a live lease when admission releases its slot")
		}
		assertOutboxAge(t, r, 10)
		if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
			return r.records.ReleaseSlotForWait(ctx, tx, row.Issue, *now)
		}); err != nil {
			t.Fatal(err)
		}
		var slotGone, sameLeaseAndDue bool
		if err := r.pool.QueryRow(t.Context(), `select not exists(select from slots where issue = $1),
			exists(select from outbox where id = $2 and lease_token = $3 and lease_until = $4 and next_at = $5)`,
			row.Issue, id, row.LeaseToken, row.LeaseUntil, due).Scan(&slotGone, &sameLeaseAndDue); err != nil {
			t.Fatal(err)
		}
		if !slotGone || !sameLeaseAndDue {
			t.Fatalf("expected a released slot and an unchanged lease and due time: slot gone=%t, lease and due unchanged=%t", slotGone, sameLeaseAndDue)
		}
		assertOutboxAge(t, r, 10)
		*now = *row.LeaseUntil
		assertOutboxAge(t, r, 0)
	})
	t.Run("leased start from before the grant record, its slot gone", func(t *testing.T) {
		r, now, id := slotStartGaugeFixture(t)
		if _, err := r.pool.Exec(t.Context(), `update outbox set next_at = $2, lease_token = 'pre-migration', lease_until = $3,
			lease_slot_admitted_at = null where id = $1`, id, now.Add(-time.Hour), now.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
		assertOutboxAge(t, r, 0)
	})
}

func TestAHealthySlowRowStaysUnderTheBound(t *testing.T) {
	t.Parallel()
	r, now, id := outboxGaugeFixture(t)
	row := claimGaugeRow(t, r, id, *now)
	*now = now.Add(240 * time.Second)
	if _, err := r.pool.Exec(t.Context(), `update outbox set lease_until = $1 where id = $2`, now.Add(outboxLease), id); err != nil {
		t.Fatal(err)
	}
	assertOutboxAge(t, r, 240)
	r.settle(t.Context(), row, nil)
	assertOutboxAge(t, r, 0)
}
