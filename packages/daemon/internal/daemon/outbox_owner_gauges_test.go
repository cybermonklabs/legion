package daemon

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/ownergauge"
	"github.com/sjawhar/legion/daemon/internal/pause"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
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

func TestAFailedAgeReadLeavesBothGaugesUnchanged(t *testing.T) {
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

	r.ownerFaults = filepath.Join(t.TempDir(), "faults")
	if err := os.WriteFile(r.ownerFaults, []byte("fail-outbox-age\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		*now = now.Add(time.Minute)
		select {
		case <-lane.wake:
		default:
		}
		sweepReadsPauseOnce("the age-faulted sweep "+strconv.Itoa(i+1), func() {
			if r.sweep(t.Context()) {
				t.Fatal("the enabled age fault still allowed the sweep to complete")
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
			t.Errorf("age fault moved the last-run timestamp from %g to %g", lastRun, got)
		}
		if got := outboxSample(t, r, age); got != 60 {
			t.Errorf("age fault changed the overdue age from 60 to %g", got)
		}
	}

	if err := os.WriteFile(r.ownerFaults, []byte("block-outbox\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	blockedReads := pauseReads
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if r.sweep(ctx) {
		t.Error("the blocked sweep completed")
	}
	if pauseReads != blockedReads {
		t.Error("the blocked sweep reached the pause read")
	}
	if got := outboxSample(t, r, failures); got != 2 {
		t.Errorf("blocked sweep moved the age read failures counter from 2 to %g", got)
	}

	if err := os.Remove(r.ownerFaults); err != nil {
		t.Fatal(err)
	}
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

// The resume's clock moves five seconds at each read, so a held-row stamp taken from any read
// after the recorded pause end shows in the age.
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
	*now = ended.EndedAt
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

func TestReplacingAStartKeepsItsHoldReleaseTime(t *testing.T) {
	t.Parallel()
	r, now, id := outboxGaugeFixture(t)
	if _, err := r.pool.Exec(t.Context(), `update outbox set kind = 'supervise',
		payload = '{"op":"start","role":"implementer","phase":"implementing","task":"old"}' where id = $1`, id); err != nil {
		t.Fatal(err)
	}
	firstFailure := *now
	r.settle(t.Context(), claimGaugeRow(t, r, id, *now), errors.New("effect failed"))
	pauseAndResumeGaugeRow(t, r, now, id, time.Hour)
	releasedAt := *now
	*now = now.Add(20 * time.Second)
	assertOutboxAge(t, r, 20)
	if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.EnqueueStart(ctx, tx, record.OutboxRow{
			Issue: "LEGION-208", NextAt: *now,
			Payload: []byte(`{"op":"start","role":"implementer","phase":"implementing","task":"new"}`),
		})
	}); err != nil {
		t.Fatal(err)
	}
	var replacement int64
	var failure time.Time
	if err := r.pool.QueryRow(t.Context(), `select id, failing_since from outbox
		where issue = 'LEGION-208' and payload->>'task' = 'new'`).Scan(&replacement, &failure); err != nil {
		t.Fatal(err)
	}
	if replacement == id || !failure.Equal(firstFailure) {
		t.Fatalf("expected a rewritten row with its original first failure, got id=%d first failure=%v", replacement, failure)
	}
	assertOutboxAge(t, r, 20)
	var ageFloor time.Time
	var wakeMarkerAbsent bool
	if err := r.pool.QueryRow(t.Context(), `select hold_released_at, held_by_pause is null from outbox where id = $1`, replacement).
		Scan(&ageFloor, &wakeMarkerAbsent); err != nil {
		t.Fatal(err)
	}
	if !ageFloor.Equal(releasedAt) || !wakeMarkerAbsent {
		t.Fatalf("replacement floor = %v, want %v; wake marker absent = %t", ageFloor, releasedAt, wakeMarkerAbsent)
	}
}

func boundStartGaugeFixture(t *testing.T) (*outbox, *time.Time, int64) {
	t.Helper()
	r, now, id := slotStartGaugeFixture(t)
	if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `update outbox set next_at = $2,
			payload = '{"op":"start","role":"merger","phase":"merging","task":"merge","needsSlot":true}' where id = $1`, id, now.Add(-time.Hour)); err != nil {
			return err
		}
		return r.records.BindSlot(ctx, tx, "LEGION-208", record.SlotBinding{
			Tree: "LEGION-208", Generation: 1, Task: "merge", PullRequest: 1, ReviewEntry: 1, Head: "head", ApprovedAt: *now,
		})
	}); err != nil {
		t.Fatal(err)
	}
	return r, now, id
}

func clearBoundStartAt(t *testing.T, r *outbox) time.Time {
	t.Helper()
	var clearedAt time.Time
	if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.ClearSlotBinding(ctx, tx, "LEGION-208"); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `select now()`).Scan(&clearedAt)
	}); err != nil {
		t.Fatal(err)
	}
	return clearedAt
}

// openedPullClock witnesses the transaction's clock independently of the overdue stamp.
type openedPullClock struct {
	*workflow.Engine
	at time.Time
}

func (h *openedPullClock) Apply(ctx context.Context, tx pgx.Tx, fact intake.Fact) (intake.Result, error) {
	if err := tx.QueryRow(ctx, `select now()`).Scan(&h.at); err != nil {
		return intake.Result{}, err
	}
	return h.Engine.Apply(ctx, tx, fact)
}

func recordBoundStartTask(t *testing.T, r *outbox) {
	t.Helper()
	if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		const issue = "LEGION-208"
		version := record.PlanVersion{Issue: issue, Generation: 1, Version: 1, Source: record.PlanSourceOwner,
			ArtifactID: "plan-artifact", GivenAt: r.now()}
		tasks := []record.PlanTask{
			{Issue: issue, Generation: 1, PlanVersion: 1, Task: "prepare", BlockText: "Prepare the change.", State: record.TaskDone},
			{Issue: issue, Generation: 1, PlanVersion: 1, Task: "merge", BlockText: "Merge the change.", Needs: []string{"prepare"},
				Merges: true, State: record.TaskWaiting},
		}
		if err := r.records.PutPlan(ctx, tx, version, tasks, nil); err != nil {
			return err
		}
		for _, task := range tasks {
			if _, err := r.records.AssignTaskBranch(ctx, tx, storedTaskID(t, tx, r.records, issue, 1, task.Task)); err != nil {
				return err
			}
		}
		return r.records.MoveTask(ctx, tx, storedTaskID(t, tx, r.records, issue, 1, "merge"),
			record.TaskPlace{Kind: record.PlaceMerge}, record.TaskRunning)
	}); err != nil {
		t.Fatal(err)
	}
}

func openReplacementPullAt(t *testing.T, r *outbox) time.Time {
	t.Helper()
	var branch string
	if err := r.pool.QueryRow(t.Context(), `select t.branch from issues i join plan_tasks t
		on t.issue = i.key and t.generation = i.generation and t.task = i.slot_binding_task
		where i.key = 'LEGION-208'`).Scan(&branch); err != nil {
		t.Fatalf("read the bound task's recorded branch: %v", err)
	}
	if branch == "" || branch == "legion/LEGION-208" {
		t.Fatalf("the bound task's recorded branch = %q, want its own branch", branch)
	}
	engine := workflow.New(r.records, workflow.Config{Project: r.dispatchProject, Repositories: testRepositories, Clock: r.now},
		quietLogger(), workflowtest.Core)
	clock := &openedPullClock{Engine: engine}
	applyFact(t, r.pool, "github", "replacement-opened", intake.PullRequestOpened{
		Repo: "acme/widgets", Number: 2, Branch: branch, Base: "main", HeadSHA: "replacement", UpdatedAt: r.now(),
	}, clock)
	if clock.at.IsZero() {
		t.Fatal("pull request fact did not reach the workflow")
	}
	return clock.at
}

func assertBindingState(t *testing.T, r *outbox, held bool) {
	t.Helper()
	var bound, owed, slotted bool
	if err := r.pool.QueryRow(t.Context(), `select slot_binding_pr is not null, coalesce(slot_binding_owed, false),
		exists(select from slots where issue = key) from issues where key = 'LEGION-208'`).
		Scan(&bound, &owed, &slotted); err != nil {
		t.Fatal(err)
	}
	if bound != held || owed || slotted {
		t.Fatalf("binding present = %t, owed = %t, slotted = %t; want binding present = %t without a grant or debt", bound, owed, slotted, held)
	}
}

// mergingBoundStartFixture puts the bound start's issue where the real pull-request-opened event
// reaches its binding: in merging, on a repository, with the bound task's own branch recorded.
func mergingBoundStartFixture(t *testing.T) (*outbox, *time.Time, int64) {
	t.Helper()
	r, now, id := boundStartGaugeFixture(t)
	if _, err := r.pool.Exec(t.Context(), `update issues set phase = 'merging', repo = 'acme/widgets',
		github_repo = 'acme/widgets', default_branch = 'main' where key = 'LEGION-208'`); err != nil {
		t.Fatal(err)
	}
	recordBoundStartTask(t, r)
	return r, now, id
}

func TestAClearedSlotBindingStartsAnUnmaskedRowsOverdueClock(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		failed bool
	}{{"healthy", false}, {"prior failure", true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, now, id := mergingBoundStartFixture(t)
			assertBindingState(t, r, true)
			var failure *time.Time
			if tc.failed {
				first := now.Add(-time.Hour)
				failure = &first
				if _, err := r.pool.Exec(t.Context(), `update outbox set failing_since = $2 where id = $1`, id, first); err != nil {
					t.Fatal(err)
				}
			}
			assertOutboxAge(t, r, 0)
			assertUnmaskedStartAges(t, r, now, id, openReplacementPullAt(t, r), failure)
		})
	}
}

// reenteringChildGaugeFixture makes the slot-bound start's issue a child of a live root, so a
// re-entry advances its generation.
func reenteringChildGaugeFixture(t *testing.T) (*outbox, *time.Time, int64) {
	t.Helper()
	r, now, id := boundStartGaugeFixture(t)
	outboxTreeStore(t, r.pool, "LEGION-207")
	for _, stmt := range []string{
		`insert into issues (key, tree, project, title, phase, generation, status, dispatch_status, rank, last_dispatch_seq,
			repo, github_repo, default_branch)
			values ('LEGION-207', 'LEGION-207', 'LEGION', 'root', 'implementing', 1, 'in_progress', 'in_progress', 'A', 1,
			'acme/widgets', 'acme/widgets', 'main')`,
		`update issues set tree = 'LEGION-207', parent = 'LEGION-207', phase = 'merging', dispatch_status = 'in_progress',
			repo = 'acme/widgets', github_repo = 'acme/widgets', default_branch = 'main', slot_binding_tree = 'LEGION-207'
			where key = 'LEGION-208'`,
	} {
		if _, err := r.pool.Exec(t.Context(), stmt); err != nil {
			t.Fatal(err)
		}
	}
	return r, now, id
}

func TestAGenerationChangeStartsAnUnmaskedRowsOverdueClock(t *testing.T) {
	t.Parallel()
	r, now, id := reenteringChildGaugeFixture(t)
	assertBindingState(t, r, true)
	assertOutboxAge(t, r, 0)
	assertUnmaskedStartAges(t, r, now, id, reenterTheChildAt(t, r, now), nil)
}

func reenterTheChildAt(t *testing.T, r *outbox, now *time.Time) time.Time {
	t.Helper()
	engine := workflow.New(r.records, workflow.Config{Project: r.dispatchProject, Repositories: testRepositories, Clock: r.now},
		quietLogger(), workflowtest.Core)
	var clearedAt time.Time
	if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `select now()`).Scan(&clearedAt); err != nil {
			return err
		}
		*now = clearedAt
		child, err := r.records.Issue(ctx, tx, "LEGION-208")
		if err != nil {
			return err
		}
		if child == nil {
			return errors.New("LEGION-208 is not recorded")
		}
		fact := workflow.RecordedFact(*child)
		fact.Status = "todo"
		return engine.ReenterChild(ctx, tx, *child, fact)
	}); err != nil {
		t.Fatal(err)
	}
	var generation uint64
	if err := r.pool.QueryRow(t.Context(), `select generation from issues where key = 'LEGION-208'`).Scan(&generation); err != nil {
		t.Fatal(err)
	}
	if generation != 2 {
		t.Fatalf("LEGION-208's generation after its re-entry = %d, want 2", generation)
	}
	return clearedAt
}

func assertUnmaskedStartAges(t *testing.T, r *outbox, now *time.Time, id int64, clearedAt time.Time, failure *time.Time) {
	t.Helper()
	for _, elapsed := range []time.Duration{0, 20 * time.Second} {
		*now = clearedAt.Add(elapsed)
		assertBindingState(t, r, false)
		var waitsForSlot, unleased bool
		var recorded *time.Time
		if err := r.pool.QueryRow(t.Context(), `select payload ? 'needsSlot',
			lease_until is null and lease_token = '', failing_since from outbox where id = $1`, id).
			Scan(&waitsForSlot, &unleased, &recorded); err != nil {
			t.Fatal(err)
		}
		if waitsForSlot || !unleased || (recorded == nil) != (failure == nil) || failure != nil && !failure.Equal(*recorded) {
			t.Fatalf("start after clear: needsSlot=%t unleased=%t failure=%v, want runnable and pending with failure %v", waitsForSlot, unleased, recorded, failure)
		}
		assertOutboxAge(t, r, elapsed.Seconds())
	}
}

func TestAStartUnmaskedWhileLeasedKeepsItsAgeAfterExpiry(t *testing.T) {
	t.Parallel()
	r, now, id := boundStartGaugeFixture(t)
	grant := *now
	if _, err := r.pool.Exec(t.Context(), `insert into slots (issue, index, admitted_at) values ('LEGION-208', 0, $1)`, grant); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(10 * time.Second)
	row := claimGaugeRow(t, r, id, *now)
	if row.LeaseUntil == nil || !row.LeaseUntil.After(*now) {
		t.Fatal("expected a live start lease")
	}
	assertOutboxAge(t, r, 10)
	if _, err := r.pool.Exec(t.Context(), `update slots set admitted_at = $1 where issue = 'LEGION-208'`, grant.Add(5*time.Second)); err != nil {
		t.Fatal(err)
	}
	assertOutboxAge(t, r, 10)
	clearBoundStartAt(t, r)
	var unmarked, sameLease bool
	if err := r.pool.QueryRow(t.Context(), `select not (payload ? 'needsSlot'),
		lease_token = $2 and lease_until = $3 and next_at = $4 from outbox where id = $1`,
		id, row.LeaseToken, row.LeaseUntil, row.NextAt).Scan(&unmarked, &sameLease); err != nil {
		t.Fatal(err)
	}
	if !unmarked || !sameLease {
		t.Fatalf("expected only slot unmasking: unmarked=%t lease and due unchanged=%t", unmarked, sameLease)
	}
	assertOutboxAge(t, r, 10)
	*now = *row.LeaseUntil
	assertOutboxAge(t, r, now.Sub(grant).Seconds())
}

func TestAGrantedStartUnmaskedWithoutALiveLeaseCountsFromItsGrant(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		leased bool
	}{{"no lease", false}, {"expired lease", true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, now, id := boundStartGaugeFixture(t)
			if _, err := r.pool.Exec(t.Context(), `insert into slots (issue, index, admitted_at) values ('LEGION-208', 0, $1)`, *now); err != nil {
				t.Fatal(err)
			}
			if tc.leased {
				claimGaugeRow(t, r, id, *now)
			}
			var clearedAt time.Time
			if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, `update slots set admitted_at = now() - interval '30 seconds' where issue = 'LEGION-208'`); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `update outbox set lease_until = now() - interval '1 second',
					lease_slot_admitted_at = now() - interval '30 seconds' where id = $1 and lease_until is not null`, id); err != nil {
					return err
				}
				if err := r.records.ClearSlotBinding(ctx, tx, "LEGION-208"); err != nil {
					return err
				}
				return tx.QueryRow(ctx, `select now()`).Scan(&clearedAt)
			}); err != nil {
				t.Fatal(err)
			}
			var unmarked, leased, leaseLive bool
			if err := r.pool.QueryRow(t.Context(), `select not (payload ? 'needsSlot'), lease_until is not null, coalesce(lease_until > $2, false)
				from outbox where id = $1`, id, clearedAt).Scan(&unmarked, &leased, &leaseLive); err != nil {
				t.Fatal(err)
			}
			if !unmarked || leased != tc.leased || leaseLive {
				t.Fatalf("start after clear: unmarked=%t leased=%t lease live=%t, want unmarked, leased=%t, no live lease", unmarked, leased, leaseLive, tc.leased)
			}
			for _, elapsed := range []time.Duration{0, 20 * time.Second} {
				*now = clearedAt.Add(elapsed)
				assertOutboxAge(t, r, 30+elapsed.Seconds())
			}
		})
	}
}

// leaseFromBeforeTheGrantRecord leases the start as a daemon older than the grant column did:
// live, with no recorded grant, so no record names the moment admission let it run.
func leaseFromBeforeTheGrantRecord(t *testing.T, r *outbox, id int64, now time.Time) {
	t.Helper()
	if _, err := r.pool.Exec(t.Context(), `update outbox set lease_token = 'pre-migration', lease_until = $2,
		lease_slot_admitted_at = null where id = $1`, id, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
}

func TestClearingTheBindingOfAStartLeasedBeforeTheGrantRecordStartsItsClock(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		clear func(*testing.T) (*outbox, *time.Time, int64, time.Time)
	}{
		{name: "the pull request opened", clear: func(t *testing.T) (*outbox, *time.Time, int64, time.Time) {
			r, now, id := mergingBoundStartFixture(t)
			leaseFromBeforeTheGrantRecord(t, r, id, *now)
			assertBindingState(t, r, true)
			assertOutboxAge(t, r, 0)
			return r, now, id, openReplacementPullAt(t, r)
		}},
		{name: "the generation changed", clear: func(t *testing.T) (*outbox, *time.Time, int64, time.Time) {
			r, now, id := reenteringChildGaugeFixture(t)
			leaseFromBeforeTheGrantRecord(t, r, id, *now)
			assertBindingState(t, r, true)
			assertOutboxAge(t, r, 0)
			return r, now, id, reenterTheChildAt(t, r, now)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, now, id, clearedAt := tc.clear(t)
			assertBindingState(t, r, false)
			var unmarked, leaseLive, grantRecorded bool
			if err := r.pool.QueryRow(t.Context(), `select not (payload ? 'needsSlot'), lease_until > $2,
				lease_slot_admitted_at is not null from outbox where id = $1`, id, clearedAt).
				Scan(&unmarked, &leaseLive, &grantRecorded); err != nil {
				t.Fatal(err)
			}
			if !unmarked || !leaseLive || grantRecorded {
				t.Fatalf("start after clear: unmarked=%t lease live=%t grant recorded=%t, want it unmarked and still leased with no grant",
					unmarked, leaseLive, grantRecorded)
			}
			for _, elapsed := range []time.Duration{0, 20 * time.Second} {
				*now = clearedAt.Add(elapsed)
				assertOutboxAge(t, r, elapsed.Seconds())
			}
		})
	}
}

func TestTheHoldReleaseTimeDoesNotChangePickOrder(t *testing.T) {
	t.Parallel()
	r, now, first := boundStartGaugeFixture(t)
	var second int64
	if err := r.pool.QueryRow(t.Context(), `insert into outbox(kind, issue, payload, next_at, attempts, last_error)
		values('wait_due', 'LEGION-209', '{"id":"second"}', $1, 0, '') returning id`, now.Add(-time.Minute)).Scan(&second); err != nil {
		t.Fatal(err)
	}
	*now = clearBoundStartAt(t, r)
	later, earlier := *now, now.Add(-time.Minute)
	for _, stamps := range []struct {
		name          string
		first, second *time.Time
	}{
		{"neither stamped", nil, nil},
		{"the first stamped after the second", &later, &earlier},
		{"the first stamped before the second", &earlier, &later},
		{"only the first stamped", &later, nil},
		{"only the second stamped", nil, &later},
	} {
		if _, err := r.pool.Exec(t.Context(), `update outbox set hold_released_at = case id when $1 then $3::timestamptz else $4::timestamptz end
			where id in ($1, $2)`, first, second, stamps.first, stamps.second); err != nil {
			t.Fatal(err)
		}
		var rows []record.OutboxRow
		if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			rows, err = r.records.DueRows(ctx, tx, r.dispatchProject, "", nil, *now)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if len(rows) != 2 || rows[0].ID != first || rows[1].ID != second {
			t.Errorf("%s: due rows = %v; want row %d, due first, before row %d", stamps.name, rows, first, second)
		}
	}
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
