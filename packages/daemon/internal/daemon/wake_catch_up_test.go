package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const (
	testWakeRate     = 8
	testWakeBurst    = 1
	testWakeInterval = time.Minute / testWakeRate
)

var wakeOrigin = time.Date(2026, 11, 5, 9, 0, 0, 0, time.UTC)

func pacedWakes() *wakepace.Limiter {
	return wakepace.New(testWakeRate, testWakeBurst, rand.N[time.Duration])
}

func wakePaceOf(limiter *wakepace.Limiter, clock supervise.Clock) supervise.WakePace {
	pacer := supervise.NewPacer(limiter, clock)
	return supervise.WakePace{Pacer: pacer, Interval: limiter.Interval(), Rate: testWakeRate, Burst: testWakeBurst}
}

func parkedFor(clock supervise.Clock, wait time.Duration) supervise.WakePace {
	minutes := int(wait / time.Minute)
	var spread atomic.Int64
	limiter := wakepace.New(1, 1, func(time.Duration) time.Duration { return time.Duration(spread.Load()) })
	now := clock.Now()
	for range minutes {
		limiter.Reserve(now)
	}
	spread.Store(int64(wait - time.Duration(minutes)*time.Minute))
	pace := wakePaceOf(limiter, clock)
	pace.Rate, pace.Burst = 1, 1
	return pace
}

func lettingOutAtOnce(clock supervise.Clock) supervise.WakePace {
	pace := wakePaceOf(wakepace.New(0, 1, nil), clock)
	pace.Interval, pace.Rate, pace.Burst = time.Minute, 1, 1
	return pace
}

func testCatchUpPacing(t *testing.T, pool *store.Pool, limiter *wakepace.Limiter, clock *waveClock) *catchUpPacing {
	t.Helper()
	return &catchUpPacing{ctx: t.Context(), pool: pool, pacer: wakePaceOf(limiter, clock).Pacer,
		now: clock.Now, log: quietLogger()}
}

func wakeEngine(records record.Store, pacing *catchUpPacing, now func() time.Time) *workflow.Engine {
	cfg := workflow.Config{Project: "legion", Repositories: testRepositories, Clock: now}
	if pacing != nil {
		cfg.HoldCatchUp = pacing.hold
	}
	return workflow.New(records, cfg, quietLogger(), workflowtest.Core)
}

func letOutCatchUps(t *testing.T, clock *waveClock, count int) {
	t.Helper()
	for range count {
		if !clock.fireNext() {
			t.Fatal("the pacer ran out of turns with catch-ups still held")
		}
	}
}

func runningArchitect(t *testing.T, pool *store.Pool, records record.Store, sup *supervisor, key string) {
	t.Helper()
	putOutboxIssue(t, pool, records, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: key, Title: "Root " + key, Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"})
	if _, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{
		Token: mustClaimToken(t, key, claim.RoleArchitect), Project: "legion", Tree: key, Issue: key,
		Role: claim.RoleArchitect, State: supervise.StateWorking,
	}); err != nil {
		t.Fatalf("create the running architect claim of %s: %v", key, err)
	}
}

func startRow(t *testing.T, key string, now time.Time) record.OutboxRow {
	t.Helper()
	return mustOutboxRow(t, key, record.SuperviseRequest{Op: "start", Tree: key, Role: claim.RoleArchitect, Generation: 1}, now)
}

type noticeRow struct {
	id        int64
	pacedAt   time.Time
	createdAt time.Time
	nextAt    time.Time
}

func (r noticeRow) paced() bool { return !r.pacedAt.IsZero() }

func noticeRows(t *testing.T, pool *store.Pool) []noticeRow {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select id, (payload->>'paced_at')::timestamptz, created_at, next_at
		from outbox where kind = $1 order by id`, string(record.OutboxKindNotice))
	if err != nil {
		t.Fatalf("read the notice rows: %v", err)
	}
	defer rows.Close()
	var held []noticeRow
	for rows.Next() {
		var row noticeRow
		var pacedAt *time.Time
		if err := rows.Scan(&row.id, &pacedAt, &row.createdAt, &row.nextAt); err != nil {
			t.Fatalf("scan a notice row: %v", err)
		}
		if pacedAt != nil {
			row.pacedAt = pacedAt.UTC()
		}
		row.createdAt, row.nextAt = row.createdAt.UTC(), row.nextAt.UTC()
		held = append(held, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the notice rows: %v", err)
	}
	return held
}

func pacedCatchUp(t *testing.T, pool *store.Pool, records record.Store, root string, launch uint64, now, at time.Time) int64 {
	t.Helper()
	ctx := context.Background()
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		stored, err := records.Issue(ctx, tx, root)
		if err != nil || stored == nil {
			return fmt.Errorf("read %s: %w", root, err)
		}
		return workflow.QueueCatchUp(ctx, tx, records, config.DesignGateRootIssues.Steps(), *stored, launch, "", now)
	}); err != nil {
		t.Fatalf("queue the paced catch-up of %s: %v", root, err)
	}
	turns := 0
	if !record.CatchUpIsHeld(at) && at.After(now) {
		turns = 1
	}
	var id int64
	if err := pool.QueryRow(ctx, `update outbox set created_at = $2, next_at = $3,
		payload = payload || jsonb_build_object('paced_at', $4::text, 'paced_from', $5::text)
			|| jsonb_strip_nulls(jsonb_build_object('paced_turns', nullif($6::int, 0)))
		where id = (select max(id) from outbox where kind = $1) returning id`, string(record.OutboxKindNotice), now, at,
		at.UTC().Format(time.RFC3339Nano), now.UTC().Format(time.RFC3339Nano), turns).Scan(&id); err != nil {
		t.Fatalf("stamp the paced catch-up of %s: %v", root, err)
	}
	return id
}

func stampCreated(t *testing.T, pool *store.Pool, id int64, at time.Time) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), "update outbox set created_at = $2 where id = $1", id, at); err != nil {
		t.Fatalf("stamp row %d as written at %s: %v", id, at, err)
	}
}

func TestFortyStartsOfRunningArchitectsWriteCatchUpsOnTheLimitersSchedule(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	clock := &waveClock{now: wakeOrigin}
	now := clock.Now
	engine := wakeEngine(records, testCatchUpPacing(t, pool, pacedWakes(), clock), now)
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup,
		trees: outboxTreeStore(t, pool), tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		handlers: []intake.Handler{engine, admit.New(records, engine, 2, "legion", quietLogger())}, now: now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: now}

	const starts = 40
	for i := 1; i <= starts; i++ {
		key := fmt.Sprintf("LEGION-%d", i)
		runningArchitect(t, pool, records, sup, key)
		if err := runner.execute(ctx, startRow(t, key, wakeOrigin)); err != nil {
			t.Fatalf("start the running architect of %s: %v", key, err)
		}
	}
	letOutCatchUps(t, clock, starts-1)

	rows := noticeRows(t, pool)
	if len(rows) != starts {
		t.Fatalf("notice rows after %d starts = %d, want one catch-up each", starts, len(rows))
	}
	for _, row := range rows {
		if drift := row.pacedAt.Sub(row.nextAt); !row.paced() || drift > time.Microsecond || drift < -time.Microsecond {
			t.Fatalf("catch-up row %d reserved %s and is due at %s, want the row's moment to be the one the pacing gave it: a ready pulls a row the pacing reserved no moment for forward and the wave goes out at once",
				row.id, row.pacedAt, row.nextAt)
		}
	}
	if !rows[0].nextAt.Equal(wakeOrigin) {
		t.Fatalf("the first catch-up is due at %s, want %s: the burst lets the first wake straight out", rows[0].nextAt, wakeOrigin)
	}
	for i := 1; i < len(rows); i++ {
		gap := rows[i].nextAt.Sub(rows[i-1].nextAt)
		if gap < testWakeInterval || gap >= 2*testWakeInterval {
			t.Fatalf("catch-ups %d and %d are %s apart, want at least %s and less than %s: one interval plus the jitter",
				rows[i-1].id, rows[i].id, gap, testWakeInterval, 2*testWakeInterval)
		}
	}
	for i, row := range rows {
		inMinute := 0
		for _, other := range rows[i:] {
			if other.nextAt.Sub(row.nextAt) < time.Minute {
				inMinute++
			}
		}
		if inMinute > testWakeRate+testWakeBurst {
			t.Fatalf("the minute from %s holds %d catch-ups, want at most %d: the rate plus the burst",
				row.nextAt, inMinute, testWakeRate+testWakeBurst)
		}
	}
}

func TestAReadyLeavesAPacedCatchUpAtItsOwnMoment(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architect := architectClaim(t, sup, "LEGION-1", supervise.StateWorking)
	now := wakeOrigin
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records,
		supervisor: sup, project: "legion", now: func() time.Time { return now }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now }}

	due := now.Add(5 * testWakeInterval)
	paced := pacedCatchUp(t, pool, records, "LEGION-1", 1, now, due)
	held := mustOutboxRow(t, "LEGION-2", record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "max_fix_attempts"}, now.Add(time.Minute))
	enqueueOutbox(t, pool, records, held)

	if err := runner.releaseWaiting(ctx, architect); err != nil {
		t.Fatalf("release the notices waiting for %s: %v", architect, err)
	}

	for _, row := range noticeRows(t, pool) {
		switch {
		case row.id == paced && !row.nextAt.Equal(due):
			t.Fatalf("the paced catch-up is due at %s after the ready, want %s: a ready that pulls it forward lets the wave out at once",
				row.nextAt, due)
		case row.id != paced && !row.nextAt.Equal(now):
			t.Fatalf("the notice waiting on its backoff is due at %s after the ready, want %s: its architect is back", row.nextAt, now)
		}
	}
}

func TestALaterNoticeIsPublishedAfterThePacedCatchUpAndNeverBeforeIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaim(t, sup, "LEGION-1", supervise.StateWorking)
	now := wakeOrigin
	publisher := &holderPublisher{}
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher,
		supervisor: sup, project: "legion", now: func() time.Time { return now }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now }}

	due := now.Add(4 * testWakeInterval)
	pacedCatchUp(t, pool, records, "LEGION-1", 1, now, due)
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", record.Notice{Kind: "phase-finished", Role: claim.RoleArchitect,
		Phase: phase.Planning, Summary: "the planner finished"}, now))

	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("drain the outbox while the catch-up waits: %v", err)
	}
	if _, delivered := publisher.snapshot(); len(delivered) != 0 {
		t.Fatalf("published %+v while the catch-up waits, want nothing: the architect is woken once, by its catch-up", delivered)
	}

	now = due
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("drain the outbox at the catch-up's moment: %v", err)
	}
	_, delivered := publisher.snapshot()
	kinds := make([]string, len(delivered))
	for i, published := range delivered {
		kinds[i] = string(published.payload.(record.Notice).Kind)
	}
	if fmt.Sprint(kinds) != "[catch-up phase-finished]" {
		t.Fatalf("published %v, want the catch-up then the notice behind it", kinds)
	}
	if rows := outboxRows(t, pool); rows != 0 {
		t.Fatalf("%d outbox rows left, want none: both went", rows)
	}
}

func TestTheRowFencedBehindAPacedCatchUpRunsOnceAtItsMoment(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaim(t, sup, "LEGION-1", supervise.StateWorking)
	now := wakeOrigin
	var logged bytes.Buffer
	runner := &outbox{log: slog.New(slog.NewJSONHandler(&logged, &slog.HandlerOptions{Level: slog.LevelDebug})),
		pool: pool, dispatchProject: "LEGION", records: records, notices: &holderPublisher{},
		supervisor: sup, project: "legion", now: func() time.Time { return now }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now }}

	due := now.Add(40 * time.Minute)
	paced := pacedCatchUp(t, pool, records, "LEGION-1", 1, now, due)
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect,
		Reason: "max_fix_attempts"}, now))

	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("drain the outbox while the catch-up waits: %v", err)
	}
	var fenced noticeRow
	for _, row := range noticeRows(t, pool) {
		if row.id != paced {
			fenced = row
		}
	}
	if !fenced.nextAt.Equal(due) {
		t.Fatalf("the fenced row is due at %s, want the catch-up's own moment %s rather than its backoff at %s",
			fenced.nextAt, due, now.Add(fault.Backoff(0)))
	}

	attempts := func() int {
		var attempts int
		if err := pool.QueryRow(ctx, "select attempts from outbox where id = $1", fenced.id).Scan(&attempts); err != nil {
			t.Fatalf("read the fenced row's attempts: %v", err)
		}
		return attempts
	}
	now = now.Add(30 * time.Minute)
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("drain the outbox half way through the hold: %v", err)
	}
	if got := attempts(); got != 1 {
		t.Fatalf("the fenced row has %d attempts half way through the hold, want the one it waited on", got)
	}
	for line := range strings.Lines(logged.String()) {
		var entry struct{ Level, Msg string }
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("decode log line %q: %v", line, err)
		}
		if entry.Level == slog.LevelWarn.String() || entry.Level == slog.LevelError.String() {
			t.Fatalf("the fence logged %s %q, want nothing above info: a wake waiting its turn is not something an operator should look at",
				entry.Level, entry.Msg)
		}
	}
}

func TestAStartQueuedBeforeACatchUpBringsItsRunningArchitectNoSecondOne(t *testing.T) {
	t.Parallel()
	const start, ready, readyBefore = "start", "ready", "ready of the launch before"
	for _, tc := range []struct {
		name  string
		order []string
		want  int
	}{
		{name: "a start queued before its architect's ready", order: []string{start, ready}, want: 1},
		{name: "a start queued after the catch-up of its architect's ready", order: []string{ready, start}, want: 2},
		{name: "two starts queued before the first one's catch-up", order: []string{ready, start, start}, want: 2},
		{name: "a start queued before the ready of a launch that ended before its catch-up went", order: []string{start, readyBefore}, want: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			noticeTree(t, pool, records, false)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			architect, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: mustClaimToken(t, "LEGION-1", claim.RoleArchitect),
				Project: "legion", Tree: "LEGION-1", Issue: "LEGION-1", Role: claim.RoleArchitect, Generation: 2, State: supervise.StateReady})
			if err != nil {
				t.Fatalf("create the ready architect claim: %v", err)
			}
			now := wakeOrigin
			clock := func() time.Time { return now }
			engine := wakeEngine(records, nil, clock)
			handlers := []intake.Handler{engine, admit.New(records, engine, 2, "legion", quietLogger())}
			runtime := &workflowRuntime{pool: pool, records: records, handlers: handlers, log: quietLogger()}
			publisher := &holderPublisher{}
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup,
				trees: outboxTreeStore(t, pool), tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
				handlers: handlers, now: clock, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: clock}
			drain := func() {
				t.Helper()
				for range 2 {
					if err := runner.RunOnce(ctx); err != nil {
						t.Fatalf("drain the outbox: %v", err)
					}
				}
			}

			for i, step := range tc.order {
				if step == start {
					enqueueOutbox(t, pool, records, startRow(t, "LEGION-1", wakeOrigin.Add(time.Duration(i+1)*time.Minute)))
					continue
				}
				held := architect.Claim()
				if step == readyBefore {
					held.Generation--
				}
				if err := runtime.applyTerminal(ctx, held, supervise.StateReady); err != nil {
					t.Fatalf("apply the architect's ready: %v", err)
				}
				drain()
			}
			for range tc.order {
				now = now.Add(time.Minute)
				drain()
			}

			if rows := outboxRows(t, pool); rows != 0 {
				t.Fatalf("%d outbox rows left, want none: each start ran and each catch-up went", rows)
			}
			_, delivered := publisher.snapshot()
			var told []string
			for _, published := range delivered {
				if notice := published.payload.(record.Notice); notice.Kind == "catch-up" {
					told = append(told, fmt.Sprintf("launch %d: %s", notice.CatchUp.Launch, notice.Reason))
				}
			}
			if len(told) != tc.want {
				t.Fatalf("the architect was told %d catch-ups, want %d: %q", len(told), tc.want, told)
			}
		})
	}
}

func TestAnOrdinaryCatchUpAndAHandOversAreNotDelayed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	now := wakeOrigin
	clock := &waveClock{now: now}
	limiter := pacedWakes()
	limiter.Reserve(now)
	engine := wakeEngine(records, testCatchUpPacing(t, pool, limiter, clock), clock.Now)

	if _, err := intake.ApplyFact(ctx, pool, "test", "ready:LEGION-1:1",
		intake.ClaimReady{Issue: "LEGION-1", Role: claim.RoleArchitect, Launch: 1}, engine); err != nil {
		t.Fatalf("apply the launch's ready: %v", err)
	}
	assertDueAtOnce(t, pool, now, "the catch-up of a launch's ready")

	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return engine.CatchUpTheTreesOwed(ctx, tx, []string{"LEGION-1"}, now)
	}); err != nil {
		t.Fatalf("write the hand-over's catch-up: %v", err)
	}
	assertDueAtOnce(t, pool, now, "the catch-up of a hand-over")
}

func assertDueAtOnce(t *testing.T, pool *store.Pool, now time.Time, what string) {
	t.Helper()
	rows := noticeRows(t, pool)
	if len(rows) == 0 {
		t.Fatalf("%s wrote no notice row", what)
	}
	for _, row := range rows {
		if row.paced() || !row.nextAt.Equal(now) {
			t.Fatalf("%s is row %d, reserved for %s and due at %s; want no reservation and due at %s", what, row.id, row.pacedAt, row.nextAt, now)
		}
	}
}

func TestTheOutboxWritesTheWakeLineWhenItRunsAPacedNoticeRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.WakePace = wakePaceOf(pacedWakes(), sup.deps.Clock)
	architectClaim(t, sup, "LEGION-1", supervise.StateWorking)
	now := wakeOrigin
	var logged bytes.Buffer
	runner := &outbox{log: slog.New(slog.NewJSONHandler(&logged, nil)), pool: pool, dispatchProject: "LEGION", records: records,
		notices: &holderPublisher{}, supervisor: sup, project: "legion",
		now: func() time.Time { return now }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now }}

	clock := &waveClock{now: now}
	pacing := testCatchUpPacing(t, pool, wakepace.New(testWakeRate, testWakeBurst, nil), clock)
	pacing.pacer.Join(wakepace.Second)
	pacing.pacer.Join(wakepace.Second)
	pacing.pacer.Join(wakepace.Second)
	id := pacedCatchUp(t, pool, records, "LEGION-1", 1, now, record.CatchUpHeldAt)
	pacing.hold(id, "LEGION-1")
	letOutCatchUps(t, clock, 3)
	held := 3 * testWakeInterval
	now = clock.Now()
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the paced catch-up at its moment: %v", err)
	}

	lines := wakeLines(t, logged.String())
	if len(lines) != 1 {
		t.Fatalf("wake lines = %d, want the one the catch-up wrote: %s", len(lines), logged.String())
	}
	want := map[string]any{
		"level": "INFO", "msg": "supervise: wake ran", "claim": string(mustClaimToken(t, "LEGION-1", claim.RoleArchitect)),
		"kind": "catch-up", "waited": true, "waitedFor": float64(held), "paced": true,
		"queue": "other", "turnsWaited": float64(3), "letOutAt": now.UTC().Format(time.RFC3339Nano),
		"dueAtJoin": wakeOrigin.Add(held).Format(time.RFC3339Nano), "passedBy": float64(0), "leftAhead": float64(0),
		"laterThanDue": float64(0), "rate": float64(testWakeRate), "burst": float64(testWakeBurst),
	}
	got := lines[0]
	delete(got, "time")
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("the wake line is %v, want %v", got, want)
	}
}

func TestABurstReleasedCatchUpWritesAWakeLineThatWaitedNothing(t *testing.T) {
	t.Parallel()
	for _, gap := range []time.Duration{250 * time.Millisecond, 2 * testWakeInterval} {
		t.Run(gap.String(), func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			noticeTree(t, pool, records, false)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			sup.deps.WakePace = wakePaceOf(pacedWakes(), sup.deps.Clock)
			architectClaim(t, sup, "LEGION-1", supervise.StateWorking)
			clock := &waveClock{now: wakeOrigin}
			var logged bytes.Buffer
			runner := &outbox{log: slog.New(slog.NewJSONHandler(&logged, nil)), pool: pool, dispatchProject: "LEGION", records: records,
				notices: &holderPublisher{}, supervisor: sup, project: "legion", now: clock.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: clock.Now}

			pacing := testCatchUpPacing(t, pool, pacedWakes(), clock)
			id := pacedCatchUp(t, pool, records, "LEGION-1", 1, clock.Now(), record.CatchUpHeldAt)
			stampCreated(t, pool, id, clock.Now().Add(-gap))
			clock.advanceTo(clock.Now().Add(gap))
			pacing.hold(id, "LEGION-1")
			if rows := noticeRows(t, pool); len(rows) != 1 || !rows[0].nextAt.Equal(clock.Now()) || !rows[0].pacedAt.Equal(clock.Now()) {
				t.Fatalf("the catch-up rows after the join = %+v, want the one due at its let-out, %s, and naming that let-out as its PacedAt", rows, clock.Now())
			}
			if err := runner.RunOnce(ctx); err != nil {
				t.Fatalf("run the catch-up the burst let out: %v", err)
			}

			lines := wakeLines(t, logged.String())
			if len(lines) != 1 {
				t.Fatalf("wake lines = %d, want the one the catch-up wrote: %s", len(lines), logged.String())
			}
			want := map[string]any{
				"level": "INFO", "msg": "supervise: wake ran", "claim": string(mustClaimToken(t, "LEGION-1", claim.RoleArchitect)),
				"kind": "catch-up", "waited": false, "paced": true,
				"queue": "other", "turnsWaited": float64(0), "letOutAt": clock.Now().UTC().Format(time.RFC3339Nano),
				"rate": float64(testWakeRate), "burst": float64(testWakeBurst),
			}
			got := lines[0]
			delete(got, "time")
			if fmt.Sprint(got) != fmt.Sprint(want) {
				t.Fatalf("the wake line is %v, want %v: this wake waited nothing, came at its turn, and says so", got, want)
			}
		})
	}
}

func TestACatchUpLetOutBeforeItsJoinReturnsNamesTheDueTimeItsJoinWasGiven(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.WakePace = wakePaceOf(pacedWakes(), sup.deps.Clock)
	architectClaim(t, sup, "LEGION-1", supervise.StateWorking)
	clock := &waveClock{now: wakeOrigin}
	var logged bytes.Buffer
	runner := &outbox{log: slog.New(slog.NewJSONHandler(&logged, nil)), pool: pool, dispatchProject: "LEGION", records: records,
		notices: &holderPublisher{}, supervisor: sup, project: "legion", now: clock.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: clock.Now}

	limiter := wakepace.New(testWakeRate, testWakeBurst, nil)
	limiter.Reserve(clock.Now())
	pacer := wakepace.NewPacer(limiter, clock.Now, func(at time.Time, f func()) {
		clock.advanceTo(at)
		f()
	})
	pacing := &catchUpPacing{ctx: t.Context(), pool: pool, pacer: pacer, now: clock.Now, log: quietLogger()}
	id := pacedCatchUp(t, pool, records, "LEGION-1", 1, clock.Now(), record.CatchUpHeldAt)
	pacing.hold(id, "LEGION-1")

	turn := wakeOrigin.Add(testWakeInterval)
	var turns int
	var due *time.Time
	if err := pool.QueryRow(ctx, `select coalesce((payload->>'paced_turns')::int, 0), (payload->>'paced_due')::timestamptz
		from outbox where id = $1`, id).Scan(&turns, &due); err != nil {
		t.Fatalf("read the catch-up row: %v", err)
	}
	if turns != 1 || due == nil || !due.Equal(turn) {
		t.Fatalf("the catch-up let out inside its Join carries %d turns and paced_due %v, want 1 turn and the due time its join was given, %s", turns, due, turn)
	}
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the catch-up: %v", err)
	}
	lines := wakeLines(t, logged.String())
	if len(lines) != 1 {
		t.Fatalf("wake lines = %d, want the one the catch-up wrote: %s", len(lines), logged.String())
	}
	if got := lines[0]["dueAtJoin"]; got != turn.Format(time.RFC3339Nano) {
		t.Fatalf("the catch-up's wake line names dueAtJoin %v, want %s: %v", got, turn.Format(time.RFC3339Nano), lines[0])
	}
	if got := lines[0]["laterThanDue"]; got != float64(0) {
		t.Fatalf("the catch-up's wake line names laterThanDue %v, want 0: it ran at its turn: %v", got, lines[0])
	}
}

func TestACopyOfAPacedCatchUpWritesItsOneWakeLine(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.WakePace = wakePaceOf(pacedWakes(), sup.deps.Clock)
	architectClaimOn(t, sup, "LEGION-1", supervise.StateWorking, "ses_live")
	now := wakeOrigin
	var logged bytes.Buffer
	publisher := &outboxPublisher{}
	runner := &outbox{log: slog.New(slog.NewJSONHandler(&logged, nil)), pool: pool, dispatchProject: "LEGION", records: records,
		notices: publisher, supervisor: sup, project: "legion", now: func() time.Time { return now }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now }}

	held := 3 * testWakeInterval
	id := pacedCatchUp(t, pool, records, "LEGION-1", 1, now, now.Add(held))
	now = now.Add(held)
	_, paced := leaseCatchUp(t, pool, records, "LEGION-1", now)
	copied := earlierCopy{issue: "LEGION-1", sent: paced, key: rowKey(t, pool, id), of: id, due: now}.inPlaceOfItsNotice(t, pool, records)
	if rows := noticeRows(t, pool); len(rows) != 1 || rows[0].id != copied || !rows[0].pacedAt.Equal(wakeOrigin.Add(held)) {
		t.Fatalf("UNKNOWN: the rows are %+v, want the copy %d alone, reserved for %s", rows, copied, wakeOrigin.Add(held))
	}
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the copy: %v", err)
	}

	lines := wakeLines(t, logged.String())
	if len(lines) != 1 {
		t.Fatalf("wake lines = %d, want the one the copy wrote: %s", len(lines), logged.String())
	}
	if waitedFor := lines[0]["waitedFor"]; waitedFor != float64(held) {
		t.Fatalf("the wake line waited for %v, want %v, the wait the reservation gave the row this copies", waitedFor, float64(held))
	}
	published := publisher.publishes()
	if len(published) != 1 || !published[0].payload.(record.Notice).PacedAt.IsZero() {
		t.Fatalf("the copy published %+v, want a notice carrying no reserved moment: the architect is told what the catch-up says, not what the pacing did", published)
	}
	if rows := outboxRows(t, pool); rows != 0 {
		t.Fatalf("%d outbox rows left, want none: the copy published", rows)
	}
}

func TestARetriedPacedCatchUpWritesOneWakeLineWithTheWaitItsReservationGave(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.WakePace = wakePaceOf(pacedWakes(), sup.deps.Clock)
	architectClaim(t, sup, "LEGION-1", supervise.StateWorking)
	now := wakeOrigin
	var logged bytes.Buffer
	publisher := &holderPublisher{}
	publisher.setAbsent(architectTopic(t, "LEGION-1"))
	runner := &outbox{log: slog.New(slog.NewJSONHandler(&logged, nil)), pool: pool, dispatchProject: "LEGION", records: records,
		notices: publisher, supervisor: sup, project: "legion", now: func() time.Time { return now }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now }}

	held := 3 * testWakeInterval
	reserved := now.Add(held)
	id := pacedCatchUp(t, pool, records, "LEGION-1", 1, now, reserved)
	now = reserved
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the paced catch-up at its moment: %v", err)
	}
	if lines := wakeLines(t, logged.String()); len(lines) != 0 {
		t.Fatalf("the failed attempt wrote %d wake lines, want none: nothing woke the architect: %s", len(lines), logged.String())
	}
	retried := noticeRows(t, pool)[0]
	if retried.id != id || !retried.pacedAt.Equal(reserved) || !retried.nextAt.After(reserved) {
		t.Fatalf("after the failed attempt row %d reserved %s and is due at %s, want row %d reserved %s and due on its backoff",
			retried.id, retried.pacedAt, retried.nextAt, id, reserved)
	}

	publisher.setAbsent()
	now = retried.nextAt
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the paced catch-up again on its backoff: %v", err)
	}
	lines := wakeLines(t, logged.String())
	if len(lines) != 1 {
		t.Fatalf("wake lines over the two attempts = %d, want the one the row's publish wrote: %s", len(lines), logged.String())
	}
	if waitedFor := lines[0]["waitedFor"]; waitedFor != float64(held) {
		t.Fatalf("the wake line waited for %v, want %v, the wait the reservation gave rather than the backoff's",
			waitedFor, float64(held))
	}
	if rows := outboxRows(t, pool); rows != 0 {
		t.Fatalf("%d outbox rows left, want none: the catch-up published", rows)
	}
}

func TestAReadyReleasesAPacedCatchUpWhoseMomentHasPassed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architect := architectClaim(t, sup, "LEGION-1", supervise.StateWorking)
	now := wakeOrigin
	publisher := &holderPublisher{}
	publisher.setAbsent(architectTopic(t, "LEGION-1"))
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records,
		notices: publisher, supervisor: sup, project: "legion", now: func() time.Time { return now }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now }}

	reserved := now.Add(3 * testWakeInterval)
	id := pacedCatchUp(t, pool, records, "LEGION-1", 1, now, reserved)
	for _, at := range []time.Time{reserved, reserved.Add(time.Second)} {
		now = at
		if err := runner.RunOnce(ctx); err != nil {
			t.Fatalf("run the paced catch-up at %s: %v", at, err)
		}
	}
	backedOff := noticeRows(t, pool)[0]
	if want := reserved.Add(3 * time.Second); !backedOff.nextAt.Equal(want) {
		t.Fatalf("after its failed attempts row %d is due at %s, want its backoff at %s", backedOff.id, backedOff.nextAt, want)
	}

	now = reserved.Add(2 * time.Second)
	if err := runner.releaseWaiting(ctx, architect); err != nil {
		t.Fatalf("release the notices waiting for %s: %v", architect, err)
	}
	released := noticeRows(t, pool)[0]
	if released.id != id || !released.nextAt.Equal(now) {
		t.Fatalf("after the ready row %d is due at %s, want row %d due at %s: its turn came and the attempt that failed is what it waits on",
			released.id, released.nextAt, id, now)
	}
	if !released.pacedAt.Equal(reserved) {
		t.Fatalf("the released row reserved %s, want %s left as the pacing wrote it", released.pacedAt, reserved)
	}
}

func TestHeldCatchUpsRejoinInIDOrderAndADeletedRowGivesUpItsPlace(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	clock := &waveClock{now: wakeOrigin}
	pacing := testCatchUpPacing(t, pool, wakepace.New(testWakeRate, testWakeBurst, nil), clock)
	records := projectRecords{Store: record.NewStore(), project: "LEGION", catchUps: pacing}
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	pacing.pacer.Join(wakepace.Second)
	keys := []string{"LEGION-3", "LEGION-2", "LEGION-1"}
	var ids []int64
	for _, key := range keys {
		runningArchitect(t, pool, records, sup, key)
		ids = append(ids, pacedCatchUp(t, pool, records, key, 1, wakeOrigin, record.CatchUpHeldAt))
	}
	if err := pacing.restore(t.Context(), records, "LEGION"); err != nil {
		t.Fatal(err)
	}
	waiting, err := store.ReadOnly(t.Context(), pool, "read the catch-ups the pacing holds", func(ctx context.Context, tx pgx.Tx) ([]api.WakeWaiting, error) {
		notices, err := records.WaitingNotices(ctx, tx, "LEGION", clock.Now())
		if err != nil {
			return nil, err
		}
		return pacedCatchUps(notices, "legion", clock.Now(), pacing)
	})
	if err != nil || len(waiting) != len(keys) {
		t.Fatalf("the state names %+v, %v; want the three held catch-ups", waiting, err)
	}
	for i, wake := range waiting {
		if turn := wakeOrigin.Add(time.Duration(i+1) * testWakeInterval); wake.Issue != keys[i] || !wake.DueAt.Equal(turn) {
			t.Fatalf("the state names catch-up %d as %+v; want %s's, due at turn %d, %s", i, wake, keys[i], i+1, turn)
		}
	}
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := records.DropCatchUps(ctx, tx, keys[1])
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if at := pacing.estimate(ids[2]); !at.Equal(wakeOrigin.Add(2 * testWakeInterval)) {
		t.Fatalf("after the middle row was dropped the last row estimates %s; want turn 2", at)
	}
	letOutCatchUps(t, clock, 2)
	rows := noticeRows(t, pool)
	if len(rows) != 2 || rows[0].id != ids[0] || rows[1].id != ids[2] ||
		!rows[0].nextAt.Equal(wakeOrigin.Add(testWakeInterval)) || !rows[1].nextAt.Equal(wakeOrigin.Add(2*testWakeInterval)) {
		t.Fatalf("restored catch-ups after two turns = %+v; want the first at turn 1, the last at turn 2", rows)
	}
}
