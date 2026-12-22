package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// sweepTrace counts the beginnings of the outbox's sweep reads. A subsequent read cannot
// begin until the previous sweep has finished waking every lane it found.
type boundDaemonSweepTrace struct {
	reads      atomic.Int64
	pause      atomic.Bool
	blocked    chan struct{}
	release    chan struct{}
	resumeOnce sync.Once
}

func (s *boundDaemonSweepTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "select distinct issue, kind, coalesce(lane, '') from outbox") && s.pause.Load() {
		select {
		case s.blocked <- struct{}{}:
		default:
		}
		select {
		case <-s.release:
		case <-ctx.Done():
		}
	}
	if strings.Contains(data.SQL, "select distinct issue, kind, coalesce(lane, '') from outbox") {
		s.reads.Add(1)
	}
	return ctx
}

func (*boundDaemonSweepTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (s *boundDaemonSweepTrace) resume() { s.resumeOnce.Do(func() { close(s.release) }) }

type boundDaemonGate struct {
	mu                                    sync.Mutex
	serial                                map[string]chan struct{}
	started                               chan string
	bulk                                  bool
	bulkRelease                           chan struct{}
	bulkOnce                              sync.Once
	active, maximum                       int
	laneCurrent, laneMaximum, laneSamples atomic.Int64
	order                                 map[string][]int64
}

func (g *boundDaemonGate) openBulk() { g.bulkOnce.Do(func() { close(g.bulkRelease) }) }

func (g *boundDaemonGate) laneCount(n int) {
	g.laneCurrent.Store(int64(n))
	g.laneSamples.Add(1)
	for {
		maximum := g.laneMaximum.Load()
		if int64(n) <= maximum || g.laneMaximum.CompareAndSwap(maximum, int64(n)) {
			return
		}
	}
}

func (g *boundDaemonGate) hold(row record.OutboxRow) bool {
	g.mu.Lock()
	if release := g.serial[row.Issue]; release != nil {
		g.mu.Unlock()
		g.started <- row.Issue
		<-release
		return false
	}
	if !g.bulk || (row.Kind != record.OutboxKindDispatchMessage && row.Kind != record.OutboxKindWorkspaceRemove && row.Kind != record.OutboxKindPlanRecord) {
		g.mu.Unlock()
		return false
	}
	key := row.Issue + "/" + string(record.LaneOf(row.Kind))
	g.order[key] = append(g.order[key], row.ID)
	g.active++
	if g.active > g.maximum {
		g.maximum = g.active
	}
	g.mu.Unlock()
	<-g.bulkRelease
	g.mu.Lock()
	g.active--
	g.mu.Unlock()
	return false
}

func TestTheDaemonRunsItsOutboxLanesWithinTheirBoundAndInOrder(t *testing.T) {
	t.Parallel()
	var postsMu sync.Mutex
	posts := map[string][]string{}
	plans := map[string][]string{}
	const firstPlan = "11111111-1111-4111-8111-111111111111"
	const secondPlan = "22222222-2222-4222-8222-222222222222"
	var retryIssue string
	var refused atomic.Bool
	trace := &boundDaemonSweepTrace{blocked: make(chan struct{}, 1), release: make(chan struct{})}
	defer trace.resume()
	cfg := workflowConfigOn(t, workflowNATS(t), func(t *testing.T, project string) string {
		return dispatchBoard(t, func(w http.ResponseWriter, r *http.Request) {
			if servedBootCall(t, w, r, project) {
				return
			}
			if r.Method == http.MethodGet && r.URL.Path == "/api/v1/issues" {
				_, _ = w.Write([]byte("[]"))
				return
			}
			path := strings.TrimPrefix(r.URL.Path, "/api/v1/issues/")
			issue, suffix, ok := strings.Cut(path, "/")
			if ok && r.Method == http.MethodGet && suffix == "events" {
				_, _ = w.Write([]byte("[]"))
				return
			}
			if ok && r.Method == http.MethodPut && strings.HasPrefix(suffix, "plans/") {
				postsMu.Lock()
				plans[issue] = append(plans[issue], strings.TrimPrefix(suffix, "plans/"))
				postsMu.Unlock()
				w.WriteHeader(http.StatusNoContent)
				return
			}
			if ok && r.Method == http.MethodPost && suffix == "messages" {
				if issue == retryIssue && refused.CompareAndSwap(false, true) {
					trace.pause.Store(true)
					http.Error(w, "temporary refusal", http.StatusServiceUnavailable)
					return
				}
				var body struct {
					Body string `json:"body"`
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Errorf("decode message: %v", err)
					http.Error(w, "bad message", http.StatusBadRequest)
					return
				}
				postsMu.Lock()
				posts[issue] = append(posts[issue], body.Body)
				postsMu.Unlock()
				// Dispatch's keyed layer names the key back on an answer it took (dispatch.callKeyed).
				if key := r.Header.Get(dispatch.IdempotencyKeyHeader); key != "" {
					w.Header().Set(dispatch.IdempotencyKeyHeader, key)
				}
				w.WriteHeader(http.StatusNoContent)
				return
			}
			http.NotFound(w, r)
		})
	})
	retryIssue = cfg.Project + "-90001"
	dsn, err := url.Parse(cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("parse daemon database URL: %v", err)
	}
	params := dsn.Query()
	params.Set("pool_max_conns", "2")
	dsn.RawQuery = params.Encode()
	cfg.PostgresDSN = dsn.String()
	ctx := testwait.Context(t)
	pool, err := pgxpool.New(ctx, cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open test database: %v", err)
	}
	t.Cleanup(pool.Close)
	if got := pool.Config().MaxConns; got != 2 {
		t.Fatalf("pool MaxConns = %d, want 2", got)
	}
	listener := httptest.NewServer(newNoticeListener())
	t.Cleanup(listener.Close)
	cfg.EnvoyURL = listener.URL
	rt := fake.NewRuntime()
	rt.InPod = true
	g := &boundDaemonGate{serial: map[string]chan struct{}{}, started: make(chan string, 100), bulkRelease: make(chan struct{}), order: map[string][]int64{}}
	defer g.openBulk()
	o := fakeRuntime(rt, &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	o.controllerTicks = make(chan time.Time)
	o.outboxSweep = 100 * time.Millisecond
	o.holdOutbox = g.hold
	o.outboxLaneCount = g.laneCount
	o.storeTracer = trace
	d := startDaemon(t, cfg, o)
	t.Cleanup(func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		for _, release := range g.serial {
			select {
			case <-release:
			default:
				close(release)
			}
		}
	})
	if status, body := d.request(http.MethodGet, "/legion/v1/state", nil, true); status != http.StatusOK {
		t.Fatalf("daemon state = %d %s", status, body)
	}

	enqueue := func(tx pgx.Tx, issue string, payload record.OutboxPayload, at time.Time, attempts int) int64 {
		t.Helper()
		row := mustOutboxRow(t, issue, payload, at)
		row.Attempts = attempts
		id, err := record.NewStore().EnqueueID(ctx, tx, row)
		if err != nil {
			t.Fatalf("enqueue %s: %v", issue, err)
		}
		return id
	}
	insert := func(issue string, attempts int) {
		t.Helper()
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		enqueue(tx, issue, record.MessagePost{Body: issue}, time.Now().Add(-time.Minute), attempts)
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	waitSweeps := func(before int64) {
		t.Helper()
		testwait.Eventually(t, "two outbox sweep reads", func() bool { return trace.reads.Load() >= before+2 })
	}
	// One occupied permit makes each subsequent sweep enqueue a known next lane. The
	// following sweep starts only after that lane's wake was issued.
	const queued = 20
	for i := range queued {
		issue := fmt.Sprintf("%s-%d", cfg.Project, i+1)
		g.mu.Lock()
		g.serial[issue] = make(chan struct{})
		g.mu.Unlock()
		insert(issue, 0)
		before := trace.reads.Load()
		if i == 0 {
			select {
			case got := <-g.started:
				if got != issue {
					t.Fatalf("first lane = %s, want %s", got, issue)
				}
			case <-ctx.Done():
				t.Fatal("first lane did not start")
			}
		}
		waitSweeps(before)
	}
	for i := range queued {
		issue := fmt.Sprintf("%s-%d", cfg.Project, i+1)
		g.mu.Lock()
		close(g.serial[issue])
		g.mu.Unlock()
		if i+1 < queued {
			select {
			case got := <-g.started:
				want := fmt.Sprintf("%s-%d", cfg.Project, i+2)
				if got != want {
					t.Fatalf("next lane = %s, want %s", got, want)
				}
			case <-ctx.Done():
				t.Fatal("queued lane did not start")
			}
		}
	}
	testwait.Eventually(t, "serial messages completed", func() bool {
		postsMu.Lock()
		defer postsMu.Unlock()
		for i := range queued {
			if len(posts[fmt.Sprintf("%s-%d", cfg.Project, i+1)]) != 1 {
				return false
			}
		}
		return true
	})

	// Set a high attempt count to make the real failed HTTP post back off long enough
	// for another issue's row to run with the one available permit.
	insert(retryIssue, 6)
	var retryAt time.Time
	testwait.Eventually(t, "failed message entered its backoff", func() bool {
		var attempts int
		err := pool.QueryRow(ctx, "select attempts, next_at from outbox where issue = $1 and kind = $2", retryIssue, string(record.OutboxKindDispatchMessage)).Scan(&attempts, &retryAt)
		return err == nil && attempts == 7 && time.Until(retryAt) > 0
	})
	select {
	case <-trace.blocked:
	case <-ctx.Done():
		t.Fatal("the next outbox sweep did not reach the gate")
	}
	testwait.Eventually(t, "retrying lane released its permit before the next sweep", func() bool {
		return g.laneCurrent.Load() == 0
	})
	trace.resume()
	other := cfg.Project + "-90002"
	insert(other, 0)
	testwait.Eventually(t, "another issue posted before the retry", func() bool {
		postsMu.Lock()
		defer postsMu.Unlock()
		return len(posts[other]) == 1
	})
	if !time.Now().Before(retryAt) {
		t.Fatal("the other lane did not complete before the retry became due")
	}
	if _, err := pool.Exec(ctx, "update outbox set next_at = now() where issue = $1 and kind = $2", retryIssue, string(record.OutboxKindDispatchMessage)); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "failed message completed after it became due", func() bool {
		postsMu.Lock()
		defer postsMu.Unlock()
		return len(posts[retryIssue]) == 1
	})
	if got := g.laneMaximum.Load(); got != 1 {
		t.Fatalf("the one-permit phase ran %d lanes at once, want one", got)
	}

	// FIFO wake order and retry need exactly one permit. The bulk phase checks the bound
	// and per-lane order over 1,000 issues, so use four permits for those independent lanes.
	const bulkPoolSize, bulkBound = 8, 4
	d.stop()
	params.Set("pool_max_conns", fmt.Sprint(bulkPoolSize))
	dsn.RawQuery = params.Encode()
	cfg.PostgresDSN = dsn.String()
	rebindHeldPorts(t, &cfg)
	startDaemon(t, cfg, o)

	// Seed two rows on each of three lanes per issue, deliberately inserting the later
	// row first. The per-lane expected order is independent of insertion order.
	const issues = 1000
	expected := make(map[string][]int64, issues*3)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	now := time.Now()
	for i := range issues {
		issue := fmt.Sprintf("%s-%d", cfg.Project, 100000+i)
		for _, item := range []struct {
			lane    record.OutboxLane
			payload record.OutboxPayload
		}{
			{record.LaneBoard, record.MessagePost{Body: "second"}},
			{record.LaneLifecycle, record.WorkspaceRemove{Linger: 1}},
			{record.LaneRecord, record.PlanRecord{ID: secondPlan, Generation: 1, Source: "default"}},
		} {
			second := enqueue(tx, issue, item.payload, now.Add(-time.Minute), 0)
			payload := item.payload
			if item.lane == record.LaneBoard {
				payload = record.MessagePost{Body: "first"}
			}
			if item.lane == record.LaneRecord {
				payload = record.PlanRecord{ID: firstPlan, Generation: 1, Source: "default"}
			}
			first := enqueue(tx, issue, payload, now.Add(-2*time.Minute), 0)
			expected[issue+"/"+string(item.lane)] = []int64{first, second}
		}
	}
	g.mu.Lock()
	g.bulk = true
	g.mu.Unlock()
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "four bulk lanes reached their gates", func() bool {
		g.mu.Lock()
		defer g.mu.Unlock()
		return g.active >= bulkBound
	})
	select {
	case <-time.After(2 * time.Second):
	case <-ctx.Done():
		t.Fatal("bulk gate observation ended")
	}
	g.mu.Lock()
	unbounded := g.active > bulkBound
	g.mu.Unlock()
	if unbounded {
		testwait.Eventually(t, "1,000 unbounded lanes reached their gates", func() bool {
			g.mu.Lock()
			defer g.mu.Unlock()
			return g.active >= issues
		})
	}
	g.openBulk()
	testwait.Eventually(t, "all bulk rows completed", func() bool {
		var count int
		err := pool.QueryRow(ctx, "select count(*) from outbox where issue >= $1 and issue < $2", cfg.Project+"-100000", cfg.Project+"-101000").Scan(&count)
		return err == nil && count == 0
	})
	g.mu.Lock()
	if g.laneSamples.Load() == 0 || g.laneMaximum.Load() == 0 {
		t.Errorf("the daemon observed %d permit changes and a maximum of %d running lanes", g.laneSamples.Load(), g.laneMaximum.Load())
	}
	if g.laneMaximum.Load() > bulkBound {
		t.Errorf("%d lanes held permits concurrently, bound %d", g.laneMaximum.Load(), bulkBound)
	}
	if g.maximum > bulkBound {
		t.Errorf("%d row effects reached the gate concurrently, bound %d", g.maximum, bulkBound)
	}
	for key, want := range expected {
		if got := g.order[key]; !reflect.DeepEqual(got, want) {
			t.Errorf("%s ran rows %v, want %v", key, got, want)
		}
	}
	g.mu.Unlock()
	postsMu.Lock()
	defer postsMu.Unlock()
	for i := range issues {
		issue := fmt.Sprintf("%s-%d", cfg.Project, 100000+i)
		got := posts[issue]
		if len(got) != 2 || !strings.HasPrefix(got[0], "first") || !strings.HasPrefix(got[1], "second") {
			t.Errorf("%s messages = %v, want first then second", issue, got)
		}
		if got := plans[issue]; !reflect.DeepEqual(got, []string{firstPlan, secondPlan}) {
			t.Errorf("%s plans = %v, want first then second", issue, got)
		}
	}
}
