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
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// countLateFinal's transaction takes the lock every fact holds (intake.SerializeFacts) until it
// commits. It takes the pool's fact turn before it begins that transaction, so a count that waits
// for the lock holds no pool connection while it waits (store.Pool.FactTurn): at most one count,
// the one the turn let begin, holds a connection and waits on the lock. Here a long fact, a
// transaction of the store's own pool, holds the fact lock, and several counts of launches that
// ended at once run against it. While the lock is held, exactly one of them holds a connection
// waiting on it; the rest wait for the turn, holding none, so the number of pool connections
// queued on the fact lock stays one.
//
// The mutation that makes it fail: drop the FactTurn call from countLateFinal (begin the
// transaction straight away, as before the fix). Then every count begins its transaction, takes a
// connection and waits on the held lock, so this many connections queue on the lock at once and
// the number read below is the number of counts, not one — which is the pool exhaustion this
// guards against: a burst of ended launches holds every connection behind one long fact.
func TestCountingLateFinalsWaitsForTheFactTurnWithoutHoldingAPoolConnection(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// A pool large enough that, without the turn, every count can take a connection and wait on the
	// lock — so the mutation's peak is the count, not the pool size — while the turn keeps it to one.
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

	st, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)

	// observer reads the database's lock waits from a session of its own, so it answers even when
	// every connection of the count pool is held. A count waiting on the fact lock is a backend with
	// an ungranted advisory lock; the long fact's lock is granted, so it is not counted.
	observer := databaseSession(t, dsn, "legion late-count test observer")
	factLockWaiters := func() int {
		var n int
		if err := observer.QueryRow(ctx, `select count(*) from pg_locks
			where locktype = 'advisory' and not granted
			  and database = (select oid from pg_database where datname = current_database())`).Scan(&n); err != nil {
			t.Fatalf("read the fact-lock waiters: %v", err)
		}
		return n
	}

	// A long fact holds the fact lock, so every count queues behind it. It is a transaction of the
	// store's own pool, counted in facts as every fact's is (the fact lock refuses any other); the
	// pool keeps poolConns-1 connections for the counts, more than counts.
	lockTx, err := st.Pool().BeginTx(pg.InClass(ctx, pg.ClassFacts), pgx.TxOptions{})
	if err != nil {
		t.Fatalf("begin the fact lock holder's transaction: %v", err)
	}
	defer func() { _ = lockTx.Rollback(ctx) }()
	if err := intake.SerializeFacts(ctx, lockTx); err != nil {
		t.Fatalf("take the fact lock: %v", err)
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

	// The mechanism is engaged once a count reaches the held lock.
	testwait.Eventually(t, "a late count to wait on the held fact lock", func() bool {
		return factLockWaiters() >= 1
	})

	// While the lock is held, a count either waits for the turn inside FactTurn or holds a
	// connection queued on the lock, and none moves on until the lock is freed: once the two
	// together are every count, the queue on the lock is read. The turn keeps exactly one count
	// there; without the turn every count takes a connection and joins it.
	queued := testwait.Until(t, fmt.Sprintf("each of the %d late counts to wait for the fact turn or on the held fact lock", counts), func() (int, bool) {
		waiters := factLockWaiters()
		return waiters, waitingForTheFactTurn(counting)+waiters == counts
	})
	if queued != 1 {
		t.Fatalf("with %d late counts behind a held fact lock, %d pool connections were queued on the lock at once, want exactly 1: the turn keeps only its holder on a connection and the rest wait for the turn holding none", counts, queued)
	}

	// Freed, the counts take the lock in turn and finish; none is left holding a connection.
	if err := lockTx.Rollback(ctx); err != nil {
		t.Fatalf("release the fact lock: %v", err)
	}
	finished := make(chan struct{})
	go func() { done.Wait(); close(finished) }()
	testwait.Receive(t, "the late counts to finish once the fact lock is free", finished)
	if w := factLockWaiters(); w != 0 {
		t.Fatalf("%d pool connections still wait on the fact lock after the counts finished, want none", w)
	}
}

// factTurnFrame is the frame a goroutine dump writes for a call of store.Pool.FactTurn.
var factTurnFrame = frameOf((*store.Pool).FactTurn)

// waitingForTheFactTurn is how many of the goroutines whose dumps start with one of headers
// (goroutineHeader) are blocked in the select of store.Pool.FactTurn, waiting for the pool's fact
// turn. The dump is of every goroutine of the test binary, so the headers keep the package's other
// running tests out of the count.
func waitingForTheFactTurn(headers []string) int {
	buf := make([]byte, 1<<20)
	n := goruntime.Stack(buf, true)
	for n == len(buf) {
		buf = make([]byte, 2*len(buf))
		n = goruntime.Stack(buf, true)
	}
	waiting := 0
	for _, g := range strings.Split(string(buf[:n]), "\n\n") {
		for _, header := range headers {
			if strings.HasPrefix(g, header+"select") && strings.Contains(g, factTurnFrame) {
				waiting++
			}
		}
	}
	return waiting
}

// A daemon started after a final committed but its count did not must recover that count at boot.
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

// A final may commit before the step end that awaits it commits its count. The production count
// waits for the fact lock so it sees that count after the end commits.
func TestALateFinalCountsAnEndThatCommitsAfterTheFinal(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dsn := testpg.Clone(t, "legion_late_count_order_test")
	st, err := store.Open(ctx, dsn)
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
	if err := intake.SerializeFacts(ctx, fact); err != nil {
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
		// The production count's backend queues on the advisory fact lock the ending transaction
		// holds, so pg_blocking_pids names factPID for it (never a database-wide waiter count).
		var waiting bool
		err := observer.QueryRow(ctx, `select exists (select 1 from pg_stat_activity where $1 = any(pg_blocking_pids(pid)))`, factPID).Scan(&waiting)
		return err == nil && waiting
	}) {
		t.Fatal("the production late count did not wait on the fact lock the ending transaction holds")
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
