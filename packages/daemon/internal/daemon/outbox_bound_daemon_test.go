package daemon

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"

	"github.com/cybermonklabs/legion/packages/daemon/internal/fault"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg/sqlcheck"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg/testdb"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func boundOutboxPool(t *testing.T, conns int32) *store.Pool {
	t.Helper()
	testdb.RequireUnderBazel(t)
	config, err := pg.PoolConfig(testpg.Clone(t, "legion_outbox_test"))
	if err != nil {
		t.Fatalf("configure a pool on the cloned database: %v", err)
	}
	config.MaxConns = conns
	config.ConnConfig.Tracer = sqlcheck.Process
	raw, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("open a pool on the cloned database: %v", err)
	}
	t.Cleanup(raw.Close)
	pool := store.NewPool(raw)
	pool.UseProject(testpg.Project)
	return pool
}

type boundLanesDispatch struct {
	*postingDispatch
	mu      sync.Mutex
	refuse  string
	refused bool
	plans   map[string][]string
}

func (d *boundLanesDispatch) PostComment(ctx context.Context, issue, body, key string) error {
	d.mu.Lock()
	refuse := issue == d.refuse && !d.refused
	if refuse {
		d.refused = true
	}
	d.mu.Unlock()
	if refuse {
		return errors.New("temporary refusal")
	}
	return d.postingDispatch.PostComment(ctx, issue, body, key)
}

func (d *boundLanesDispatch) PutPlan(_ context.Context, issue, id string, _ report.PlanWrite) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.plans == nil {
		d.plans = map[string][]string{}
	}
	d.plans[issue] = append(d.plans[issue], id)
	return nil
}

func (d *boundLanesDispatch) plansOf(issue string) []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.plans[issue]...)
}

func (d *boundLanesDispatch) postsOf(issue string) []string {
	d.postingDispatch.mu.Lock()
	defer d.postingDispatch.mu.Unlock()
	return append([]string(nil), d.posted[issue]...)
}

type boundLanesGate struct {
	runner                   *outbox
	mu                       sync.Mutex
	serial                   map[string]chan struct{}
	started                  chan string
	bulk                     chan struct{}
	bulkOnce                 sync.Once
	active, maximum          int
	ungranted                []int64
	order                    map[string][]int64
	laneCurrent, laneMaximum atomic.Int64
}

func newBoundLanesGate() *boundLanesGate {
	return &boundLanesGate{serial: map[string]chan struct{}{}, started: make(chan string, 64), bulk: make(chan struct{}), order: map[string][]int64{}}
}

func (g *boundLanesGate) laneCount(n int) {
	g.laneCurrent.Store(int64(n))
	for {
		maximum := g.laneMaximum.Load()
		if int64(n) <= maximum || g.laneMaximum.CompareAndSwap(maximum, int64(n)) {
			return
		}
	}
}

func (g *boundLanesGate) granted(row record.OutboxRow) bool {
	g.runner.mu.Lock()
	defer g.runner.mu.Unlock()
	lane := g.runner.lanes[record.LaneKey{Issue: row.Issue, Lane: record.LaneOf(row.Kind)}]
	if lane == nil {
		return false
	}
	select {
	case <-lane.permit:
		return true
	default:
		return false
	}
}

func (g *boundLanesGate) serialHold(row record.OutboxRow) bool {
	g.mu.Lock()
	release := g.serial[row.Issue]
	g.mu.Unlock()
	if release == nil {
		return false
	}
	g.started <- row.Issue
	<-release
	return false
}

func (g *boundLanesGate) release(issue string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	select {
	case <-g.serial[issue]:
	default:
		close(g.serial[issue])
	}
}

func (g *boundLanesGate) releaseSerial() {
	g.mu.Lock()
	issues := make([]string, 0, len(g.serial))
	for issue := range g.serial {
		issues = append(issues, issue)
	}
	g.mu.Unlock()
	for _, issue := range issues {
		g.release(issue)
	}
}

func (g *boundLanesGate) bulkHold(row record.OutboxRow) bool {
	granted := g.granted(row)
	g.mu.Lock()
	key := row.Issue + "/" + string(record.LaneOf(row.Kind))
	g.order[key] = append(g.order[key], row.ID)
	if !granted {
		g.ungranted = append(g.ungranted, row.ID)
	}
	g.active++
	g.maximum = max(g.maximum, g.active)
	g.mu.Unlock()
	<-g.bulk
	g.mu.Lock()
	g.active--
	g.mu.Unlock()
	return false
}

func (g *boundLanesGate) openBulk() { g.bulkOnce.Do(func() { close(g.bulk) }) }

func enqueueBoundRows(t *testing.T, pool *store.Pool, records projectRecords, rows ...record.OutboxRow) []int64 {
	t.Helper()
	ids := make([]int64, len(rows))
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		for i, row := range rows {
			id, err := records.EnqueueID(ctx, tx, row)
			if err != nil {
				return err
			}
			ids[i] = id
		}
		return nil
	}); err != nil {
		t.Fatalf("enqueue outbox rows: %v", err)
	}
	return ids
}

func sweepLanes(t *testing.T, runner *outbox, clock *heldClock) {
	t.Helper()
	every := runner.sweepInterval()
	testwait.Eventually(t, "the outbox's sweep armed", func() bool {
		live, _ := clock.armed(every)
		return live == 1
	})
	clock.advance(every)
	clock.fire(every)
	testwait.Eventually(t, "the outbox's sweep run and armed again", func() bool {
		live, _ := clock.armed(every)
		return live == 1
	})
}

func TestTheDaemonRunsItsOutboxLanesWithinTheirBoundAndInOrder(t *testing.T) {
	t.Parallel()
	t.Run("one permit", func(t *testing.T) {
		t.Parallel()
		const retry, other = "LEGION-90001", "LEGION-90002"
		pool := boundOutboxPool(t, 2)
		clock := microClock()
		client := &boundLanesDispatch{postingDispatch: &postingDispatch{}, refuse: retry}
		g := newBoundLanesGate()
		runner := &outbox{pool: pool, dispatchProject: "LEGION", records: record.NewStore(), dispatch: client, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
		runner.hold, runner.laneCount = g.serialHold, g.laneCount
		g.runner = runner
		runLanes(t, runner, clock, g.releaseSerial)
		records := projectRecords{Store: record.NewStore(), project: "LEGION", log: quietLogger()}

		const queued = 20
		issues := make([]string, queued)
		for i := range issues {
			issues[i] = fmt.Sprintf("LEGION-%d", i+1)
			g.mu.Lock()
			g.serial[issues[i]] = make(chan struct{})
			g.mu.Unlock()
			enqueueBoundRows(t, pool, records, mustOutboxRow(t, issues[i], record.MessagePost{Body: issues[i]}, clock.Now()))
			sweepLanes(t, runner, clock)
		}
		if got := testwait.Receive(t, "the first lane to reach its row", g.started); got != issues[0] {
			t.Fatalf("first lane = %s, want %s", got, issues[0])
		}
		for i, issue := range issues {
			g.release(issue)
			if i+1 < queued {
				if got := testwait.Receive(t, "the next lane in wake order to reach its row", g.started); got != issues[i+1] {
					t.Fatalf("next lane = %s, want %s", got, issues[i+1])
				}
			}
		}
		testwait.Eventually(t, "every queued message posted once", func() bool {
			for _, issue := range issues {
				if client.postsTo(issue) != 1 {
					return false
				}
			}
			return true
		})

		refused := mustOutboxRow(t, retry, record.MessagePost{Body: retry}, clock.Now())
		refused.Attempts = 6
		enqueueBoundRows(t, pool, records, refused)
		sweepLanes(t, runner, clock)
		backoff := fault.Backoff(6)
		testwait.Eventually(t, "the refused message armed its retry and gave back its permit", func() bool {
			live, _ := clock.armed(backoff)
			return live == 1 && g.laneCurrent.Load() == 0
		})
		var attempts int
		var retryAt time.Time
		if err := pool.QueryRow(context.Background(), "select attempts, next_at from outbox where issue = $1 and kind = $2", retry, string(record.OutboxKindDispatchMessage)).Scan(&attempts, &retryAt); err != nil {
			t.Fatalf("read the refused row: %v", err)
		}
		if attempts != 7 || !retryAt.After(clock.Now()) {
			t.Fatalf("the refused row has attempts %d and next_at %s at %s, want attempts 7 and next_at in the future", attempts, retryAt, clock.Now())
		}
		enqueueBoundRows(t, pool, wakingRecords(runner), mustOutboxRow(t, other, record.MessagePost{Body: other}, clock.Now()))
		testwait.Eventually(t, "another issue's message posted while the refused one waits", func() bool { return client.postsTo(other) == 1 })
		if got := client.postsTo(retry); got != 0 {
			t.Fatalf("the refused message posted %d times before its retry came due, want none", got)
		}
		clock.advance(backoff)
		if fired := clock.fire(backoff); fired != 1 {
			t.Fatalf("retry timers fired = %d, want the one the refused lane armed", fired)
		}
		testwait.Eventually(t, "the refused message posted once its retry came due", func() bool { return client.postsTo(retry) == 1 })
		if got := g.laneMaximum.Load(); got != 1 {
			t.Fatalf("lanes holding a permit at once = %d, want the one a pool of two connections gives", got)
		}
	})

	t.Run("four permits", func(t *testing.T) {
		t.Parallel()
		const bound, issues = 4, 20
		const firstPlan = "11111111-1111-4111-8111-111111111111"
		const secondPlan = "22222222-2222-4222-8222-222222222222"
		pool := boundOutboxPool(t, 8)
		clock := microClock()
		client := &boundLanesDispatch{postingDispatch: &postingDispatch{}}
		supervisor, rt := newOutboxSupervisor(t, "legion", t.TempDir())
		rt.InPod = true
		g := newBoundLanesGate()
		runner := &outbox{pool: pool, dispatchProject: "LEGION", project: "legion", records: record.NewStore(), dispatch: client, supervisor: supervisor, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
		runner.hold, runner.laneCount = g.bulkHold, g.laneCount
		g.runner = runner
		runLanes(t, runner, clock, g.openBulk)

		now := clock.Now()
		var rows []record.OutboxRow
		var keys []string
		for i := range issues {
			issue := fmt.Sprintf("LEGION-%d", 100+i)
			for _, item := range []struct {
				first, second record.OutboxPayload
				lane          string
			}{
				{record.MessagePost{Body: "first"}, record.MessagePost{Body: "second"}, "board"},
				{record.WorkspaceRemove{Linger: 1}, record.WorkspaceRemove{Linger: 1}, "lifecycle"},
				{record.PlanRecord{ID: firstPlan, Generation: 1, Source: "default"}, record.PlanRecord{ID: secondPlan, Generation: 1, Source: "default"}, "record"},
			} {
				second := mustOutboxRow(t, issue, item.second, now.Add(-time.Minute))
				rows = append(rows, second, mustOutboxRow(t, issue, item.first, now.Add(-2*time.Minute)))
				keys = append(keys, issue+"/"+item.lane)
			}
		}
		ids := enqueueBoundRows(t, pool, projectRecords{Store: record.NewStore(), project: "LEGION", log: quietLogger()}, rows...)
		sweepLanes(t, runner, clock)
		expected := make(map[string][]int64, len(keys))
		for i, key := range keys {
			expected[key] = []int64{ids[2*i+1], ids[2*i]}
		}

		testwait.Eventually(t, "the bound's lanes at their first rows and every other lane waiting for a permit", func() bool {
			g.mu.Lock()
			defer g.mu.Unlock()
			return g.active == bound && liveLanes(runner) == len(keys)
		})
		if got := g.laneMaximum.Load(); got != bound {
			t.Fatalf("lanes holding a permit at once = %d, want the %d a pool of eight connections gives", got, bound)
		}
		g.openBulk()
		testwait.Eventually(t, "every row ran", func() bool { return outboxRows(t, pool) == 0 })
		if got := g.laneMaximum.Load(); got != bound {
			t.Errorf("lanes holding a permit at once over the whole run = %d, want at most and at least the %d bound", got, bound)
		}

		g.mu.Lock()
		defer g.mu.Unlock()
		if g.maximum > bound {
			t.Errorf("%d rows ran at once, bound %d", g.maximum, bound)
		}
		if len(g.ungranted) != 0 {
			t.Errorf("rows %v ran on a lane that held no permit", g.ungranted)
		}
		for key, want := range expected {
			if got := g.order[key]; !reflect.DeepEqual(got, want) {
				t.Errorf("%s ran rows %v, want %v", key, got, want)
			}
		}
		for i := range issues {
			issue := fmt.Sprintf("LEGION-%d", 100+i)
			if got := client.postsOf(issue); len(got) != 2 || !strings.HasPrefix(got[0], "first") || !strings.HasPrefix(got[1], "second") {
				t.Errorf("%s messages = %v, want first then second", issue, got)
			}
			if got := client.plansOf(issue); !reflect.DeepEqual(got, []string{firstPlan, secondPlan}) {
				t.Errorf("%s plans = %v, want first then second", issue, got)
			}
		}
	})
}
