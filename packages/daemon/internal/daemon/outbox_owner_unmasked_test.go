package daemon

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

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

func clearBoundStart(t *testing.T, r *outbox) {
	t.Helper()
	if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.ClearSlotBinding(ctx, tx, "LEGION-208")
	}); err != nil {
		t.Fatal(err)
	}
}

// assertUnmaskedAge checks the time the clear recorded on the start for the gauge to age it from,
// on a clock independent of that stamp. after is a PostgreSQL clock read taken before the clear;
// a fresh clock_timestamp() read after it closes the window. The stamp must lie inside the window,
// and the gauge read 20 s after the window closes must give an age the window allows. A clear that
// took the grant of a lease it should have read as expired stamps a time before after; a clear
// that stamps a later floor than its own clock stamps a time after the window and ages too little.
func assertUnmaskedAge(t *testing.T, r *outbox, now *time.Time, id int64, after time.Time) {
	t.Helper()
	var floor, before time.Time
	if err := r.pool.QueryRow(t.Context(), `select hold_released_at, clock_timestamp() from outbox where id = $1`, id).
		Scan(&floor, &before); err != nil {
		t.Fatal(err)
	}
	if floor.Before(after) || floor.After(before) {
		t.Fatalf("the unmasked start ages from %s, want the moment its binding cleared, between %s and %s", floor, after, before)
	}
	for _, elapsed := range []time.Duration{0, 20 * time.Second} {
		*now = floor.Add(elapsed)
		assertOutboxAge(t, r, elapsed.Seconds())
	}
	*now = before.Add(20 * time.Second)
	if !r.sweep(t.Context()) {
		t.Fatal("sweep did not finish")
	}
	least, most := 20.0, now.Sub(after).Seconds()
	if got := outboxSample(t, r, "owner_outbox_oldest_overdue_seconds"); got < least || got > most {
		t.Fatalf("20 s after the clear's clock window closed, oldest overdue = %g seconds, want between %g and %g", got, least, most)
	}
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
	assertUnmaskedAge(t, r, now, id, clearedAt)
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
	clearBoundStart(t, r)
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
			assertUnmaskedAge(t, r, now, id, clearedAt)
		})
	}
}

// A lease that is live when the clear's transaction starts and expired by the time the clear runs
// must not hand the gauge the grant that lease ran under: no slot is left, so the row ages from
// the clear. The transaction waits once, because only a clock that moves inside it tells the
// transaction's start time apart from the moment the clear reads.
func TestALeaseThatExpiresDuringTheClearTransactionDoesNotSetTheOverdueAge(t *testing.T) {
	t.Parallel()
	r, now, id := boundStartGaugeFixture(t)
	var began, cleared time.Time
	if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `select now()`).Scan(&began); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update outbox set lease_token = 'crossing',
			lease_until = clock_timestamp() + interval '200 milliseconds',
			lease_slot_admitted_at = now() - interval '30 minutes' where id = $1`, id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `select pg_sleep(0.5)`); err != nil {
			return err
		}
		if err := r.records.ClearSlotBinding(ctx, tx, "LEGION-208"); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `select clock_timestamp()`).Scan(&cleared)
	}); err != nil {
		t.Fatal(err)
	}
	var liveAtStart, expiredAtClear, slotless bool
	if err := r.pool.QueryRow(t.Context(), `select outbox.lease_until > $2, outbox.lease_until < $3,
		not exists (select 1 from slots where slots.issue = outbox.issue) from outbox where id = $1`, id, began, cleared).
		Scan(&liveAtStart, &expiredAtClear, &slotless); err != nil {
		t.Fatal(err)
	}
	if !liveAtStart || !expiredAtClear || !slotless {
		t.Fatalf("the crossing lease: live at the transaction's start = %t, expired at the clear = %t, no current slot = %t; want all three",
			liveAtStart, expiredAtClear, slotless)
	}
	assertUnmaskedAge(t, r, now, id, began)
}
