package daemon

import (
	"context"
	"fmt"
	"net/url"
	goruntime "runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestCountingLateFinalsWaitsForTheFactGateWithoutHoldingAPoolConnection(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	const counts = 4
	const poolConns = 8

	parsed, err := url.Parse(testpg.Clone(t, "legion_late_count_turn_test"))
	if err != nil {
		t.Fatalf("parse the clone's DSN: %v", err)
	}
	query := parsed.Query()
	query.Set("pool_max_conns", strconv.Itoa(poolConns))
	parsed.RawQuery = query.Encode()
	dsn := parsed.String()

	st, err := testpg.OpenStore(ctx, dsn)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)

	observer := databaseSession(t, dsn, "legion late-count test observer")
	barrierWaiters := func() int {
		var n int
		if err := observer.QueryRow(ctx, `select count(*) from pg_locks
			where locktype = 'advisory' and not granted
			  and database = (select oid from pg_database where datname = current_database())`).Scan(&n); err != nil {
			t.Fatalf("read the barrier's waiters: %v", err)
		}
		return n
	}

	lockTx, err := st.Pool().BeginTx(pg.InClass(ctx, pg.ClassFacts), pgx.TxOptions{})
	if err != nil {
		t.Fatalf("begin the barrier holder's transaction: %v", err)
	}
	defer func() { _ = lockTx.Rollback(ctx) }()
	if err := testpg.TakeExclusive(ctx, lockTx); err != nil {
		t.Fatalf("take the project barrier: %v", err)
	}

	sup := newSupervisor(ctx, st, "legion", "LEGION", t.TempDir(), quietLogger())
	s := &supervision{
		log:        quietLogger(),
		supervisor: sup,
		finalKept: func(context.Context, pgx.Tx) error {
			return nil
		},
	}

	var done sync.WaitGroup
	started := make(chan string, counts)
	for i := range counts {
		token, err := claim.NewToken("legion", fmt.Sprintf("LEGION-%d", i+1), claim.RolePlanner)
		if err != nil {
			t.Fatalf("mint a claim token: %v", err)
		}
		key := record.LaunchKey{Claim: token, Generation: 1}
		done.Add(1)
		go func() {
			defer done.Done()
			started <- goroutineHeader()
			s.countLateFinal(key)
		}()
	}
	counting := make([]string, 0, counts)
	for range counts {
		counting = append(counting, testwait.Receive(t, "a late count's goroutine to start", started))
	}

	testwait.Eventually(t, "a late count to wait on the held barrier", func() bool {
		return barrierWaiters() >= 1
	})

	queued := testwait.Until(t, fmt.Sprintf("each of the %d late counts to wait for the fact gate or on the held barrier", counts), func() (int, bool) {
		waiters := barrierWaiters()
		return waiters, waitingForTheFactGate(counting)+waiters == counts
	})
	if queued != 1 {
		t.Fatalf("with %d late counts behind a held barrier, %d pool connections were queued on the barrier at once, want exactly 1: the gate keeps only its holder on a connection and the rest wait for the gate holding none", counts, queued)
	}

	// The span is the test's subject: no second count may queue on the barrier over it.
	var waiters int
	if testwait.Holds(time.Second, 10*time.Millisecond, func() bool {
		waiters = barrierWaiters()
		return waiters > 1
	}) {
		t.Errorf("with %d late counts behind a held barrier, %d pool connections were queued on the barrier at once, want exactly 1: the gate keeps only its holder on a connection and the rest wait for the gate holding none", counts, waiters)
	}

	if err := lockTx.Rollback(ctx); err != nil {
		t.Fatalf("release the barrier: %v", err)
	}
	finished := make(chan struct{})
	go func() { done.Wait(); close(finished) }()
	testwait.Receive(t, "the late counts to finish once the barrier is free", finished)
	if w := barrierWaiters(); w != 0 {
		t.Fatalf("%d pool connections still wait on the barrier after the counts finished, want none", w)
	}
}

var factGateFrame = frameOf((*store.Pool).FactGate)

func waitingForTheFactGate(headers []string) int {
	buf := make([]byte, 1<<20)
	n := goruntime.Stack(buf, true)
	for n == len(buf) {
		buf = make([]byte, 2*len(buf))
		n = goruntime.Stack(buf, true)
	}
	waiting := 0
	for _, g := range strings.Split(string(buf[:n]), "\n\n") {
		for _, header := range headers {
			if strings.HasPrefix(g, header+"select") && strings.Contains(g, factGateFrame) {
				waiting++
			}
		}
	}
	return waiting
}

func TestABootCountsStoredLateFinals(t *testing.T) {
	t.Parallel()
	r := newPauseDaemonRig(t, nil)
	issue := r.issue(1)
	agent := r.token(issue, claim.RolePlanner)
	count := record.LateCount{
		Project: r.cfg.Project,
		Issue:   issue,
		Record: record.StepRecord{ID: "0ff864dd-db8d-5414-a33b-b9edaf2d05bd", Task: "default", Step: 1,
			Kind: "step", Role: "planner", Agent: string(agent), Generation: 1},
		Spans:  []record.CountSpan{{Start: &shimwire.Totals{}}},
		Awaits: []record.AwaitedEnd{{Span: 0, Generation: 1}},
	}
	key := record.LaunchKey{Claim: agent, Generation: 1}
	final := record.LaunchRead{Totals: shimwire.Totals{SetModel: "model", Counts: []shimwire.ModelCount{{Model: "model", Calls: 2}}}}
	if err := store.Transact(r.ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		if err := records.KeepLateCount(ctx, tx, count); err != nil {
			return err
		}
		return records.KeepFinal(ctx, tx, key, final, "")
	}); err != nil {
		t.Fatalf("keep the interrupted count and final: %v", err)
	}
	r.boot()
	var pending int
	if err := r.pool.QueryRow(r.ctx, `select count(*) from step_late_counts where id = $1`, count.Record.ID).Scan(&pending); err != nil {
		t.Fatalf("read the pending count after boot: %v", err)
	}
	if pending != 0 || !strings.Contains(r.logs.String(), workflow.LateCountLine) {
		t.Fatalf("after boot %d counts remain; want none and a counted-final log; log: %s", pending, r.logs.String())
	}
}

func TestALateFinalCountsAnEndThatCommitsAfterTheFinal(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dsn := testpg.Clone(t, "legion_late_count_order_test")
	st, err := testpg.OpenStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Steps: config.DesignGateRootIssues.Steps(), Repositories: testRepositories}, quietLogger(), workflowtest.Core)
	sup := newSupervisor(ctx, st, "legion", "LEGION", t.TempDir(), quietLogger())
	s := &supervision{log: quietLogger(), supervisor: sup, finalKept: engine.CountLateFinal}
	agent, err := claim.NewToken("legion", "LEGION-208", claim.RolePlanner)
	if err != nil {
		t.Fatal(err)
	}
	count := record.LateCount{
		Project: "LEGION", Issue: "LEGION-208",
		Record: record.StepRecord{ID: "0ff864dd-db8d-5414-a33b-b9edaf2d05bd", Task: "default", Step: 1,
			Kind: "step", Role: "planner", Agent: string(agent), Generation: 1},
		Spans: []record.CountSpan{{Start: &shimwire.Totals{}}}, Awaits: []record.AwaitedEnd{{Span: 0, Generation: 2}},
	}
	key := record.LaunchKey{Claim: agent, Generation: 2}
	final := record.LaunchRead{Totals: shimwire.Totals{SetModel: "model", Counts: []shimwire.ModelCount{{Model: "model", Calls: 2}}}}
	fact, err := st.Pool().BeginTx(pg.InClass(ctx, pg.ClassFacts), pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer fact.Rollback(ctx)
	if err := testpg.TakeExclusive(ctx, fact); err != nil {
		t.Fatal(err)
	}
	var factPID int32
	if err := fact.QueryRow(ctx, "select pg_backend_pid()").Scan(&factPID); err != nil {
		t.Fatal(err)
	}
	if err := records.KeepLateCount(ctx, fact, count); err != nil {
		t.Fatal(err)
	}
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return records.KeepFinal(ctx, tx, key, final, "")
	}); err != nil {
		t.Fatal(err)
	}
	observer := databaseSession(t, dsn, "late-count ordering observer")
	done := make(chan struct{})
	go func() {
		s.countLateFinal(key)
		close(done)
	}()
	if !testwait.Holds(5*time.Second, 10*time.Millisecond, func() bool {
		var waiting bool
		err := observer.QueryRow(ctx, `select exists (select 1 from pg_stat_activity where $1 = any(pg_blocking_pids(pid)))`, factPID).Scan(&waiting)
		return err == nil && waiting
	}) {
		t.Fatal("the production late count did not wait on the barrier the ending transaction holds")
	}
	if err := fact.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the late count to finish", done)
	var calls int
	if err := st.Pool().QueryRow(ctx, `select (payload->'answers'->0->>'calls')::int from outbox where kind = $1 and issue = $2`,
		string(record.OutboxKindStepRecord), count.Issue).Scan(&calls); err != nil {
		t.Fatalf("read the late record: %v", err)
	}
	if calls != 2 {
		t.Fatalf("the late record counted %d calls, want 2", calls)
	}
}
