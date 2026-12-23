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
	"github.com/sjawhar/legion/daemon/internal/ownergauge"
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
	var id int64
	if err := pool.QueryRow(t.Context(), `insert into outbox(kind, issue, payload, next_at, attempts, last_error)
		values('wait_due', 'LEGION-208', '{"id":"test-wait"}', $1, 0, '') returning id`, now).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return &outbox{pool: pool, records: record.NewStore(), dispatchProject: "LEGION", now: func() time.Time { return now }, log: slog.New(slog.DiscardHandler),
		ownerMetrics: ownergauge.New(true, "legion", "test-daemon")}, &now, id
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
		// The fake clock is now at the next due time. The row is still backing off
		// one second before that time, even though its first failure is overdue.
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

func assertOutboxAge(t *testing.T, r *outbox, want float64) {
	t.Helper()
	if !r.sweep(t.Context()) {
		t.Fatal("sweep did not finish")
	}
	if got := outboxSample(t, r, "owner_outbox_oldest_overdue_seconds"); got != want {
		t.Fatalf("oldest overdue = %g seconds, want %g", got, want)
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

func TestTheOutboxGaugeAdvancesOnlyAfterASweepWhoseReadsAnswered(t *testing.T) {
	t.Parallel()
	r, now, _ := outboxGaugeFixture(t)
	const stamp = "owner_loop_last_run_timestamp_seconds"
	assertOutboxAge(t, r, 0)
	first := outboxSample(t, r, stamp)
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
	if r.sweep(t.Context()) || outboxSample(t, r, stamp) != first+60 {
		t.Fatal("failed lane read advanced the gauge")
	}
}

func TestTheOutboxWakesUnfinishedLanesWhenTheAgeReadFails(t *testing.T) {
	t.Parallel()
	r, now, _ := outboxGaugeFixture(t)
	const stamp = "owner_loop_last_run_timestamp_seconds"
	const age = "owner_outbox_oldest_overdue_seconds"
	*now = now.Add(time.Minute)
	assertOutboxAge(t, r, 60)
	lastRun := outboxSample(t, r, stamp)

	key := record.LaneKey{Issue: "LEGION-208", Lane: record.LaneLifecycle}
	lane := &outboxLane{key: key, wake: make(chan struct{}, 1)}
	r.running = true
	r.lanes = map[record.LaneKey]*outboxLane{key: lane}

	if _, err := r.pool.Exec(t.Context(), `alter table outbox rename column failing_since to unavailable_since`); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(time.Minute)
	if r.sweep(t.Context()) {
		t.Fatal("sweep reported success after the overdue age read failed")
	}
	select {
	case <-lane.wake:
	default:
		t.Fatal("the overdue age read failed and the sweep did not wake the unfinished lifecycle lane")
	}
	if got := outboxSample(t, r, stamp); got != lastRun {
		t.Errorf("failed age read moved last run from %g to %g", lastRun, got)
	}
	if got := outboxSample(t, r, age); got != 60 {
		t.Errorf("failed age read published %g seconds, want the last age of 60", got)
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
	var pause int64
	if err := r.pool.QueryRow(t.Context(), `insert into project_pauses (project, began_at, by_kind, reason)
		values ('LEGION', $1, 'operator', 'test') returning id`, *now).Scan(&pause); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(duration)
	assertOutboxAge(t, r, 0)
	if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		held, err := record.NewStore().MarkPauseHeldRows(ctx, tx, r.dispatchProject, pause, *now)
		if err != nil {
			return err
		}
		if len(held) != 1 || held[0].ID != id {
			t.Fatalf("the resume marked %v, want only row %d", held, id)
		}
		_, err = tx.Exec(ctx, `update project_pauses set ended_at = $2, ended_by_kind = 'operator', ended_by_session = '' where id = $1`, pause, *now)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAReplacedStartKeepsItsFirstFailure(t *testing.T) {
	t.Parallel()
	r, now, id := outboxGaugeFixture(t)
	if _, err := r.pool.Exec(t.Context(), `update outbox set kind = 'supervise',
		payload = '{"op":"start","role":"implementer","phase":"implementing","task":"old"}' where id = $1`, id); err != nil {
		t.Fatal(err)
	}
	leased := claimGaugeRow(t, r, id, *now)
	failedAt := *now
	if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.RetryOutbox(ctx, tx, id, leased.LeaseToken, record.OutboxRetry{
			NextAt: failedAt.Add(time.Minute), LastError: "effect failed", FailedAt: &failedAt,
		})
	}); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(5 * time.Second)
	assertOutboxAge(t, r, 5)
	if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.EnqueueStart(ctx, tx, record.OutboxRow{
			Issue: leased.Issue, NextAt: *now,
			Payload: []byte(`{"op":"start","role":"implementer","phase":"implementing","task":"new"}`),
		})
	}); err != nil {
		t.Fatal(err)
	}
	var replacement int64
	var task string
	var firstFailure *time.Time
	if err := r.pool.QueryRow(t.Context(), `select id, payload->>'task', failing_since from outbox where issue = $1`, leased.Issue).
		Scan(&replacement, &task, &firstFailure); err != nil {
		t.Fatal(err)
	}
	if replacement == id || task != "new" {
		t.Fatalf("row %d task %q did not replace row %d", replacement, task, id)
	}
	if firstFailure == nil || !firstFailure.Equal(failedAt) {
		t.Errorf("rewritten start first failure = %v, want %v", firstFailure, failedAt)
	}
	assertOutboxAge(t, r, 5)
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
