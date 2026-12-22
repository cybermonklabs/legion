package intake

import (
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/metrics"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type factCommitProbe func(*pgx.Conn)

func (probe factCommitProbe) TraceQueryStart(ctx context.Context, conn *pgx.Conn, query pgx.TraceQueryStartData) context.Context {
	if strings.EqualFold(query.SQL, "commit") {
		probe(conn)
	}
	return ctx
}

func (factCommitProbe) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestApplyFactRecordsApplyLatency(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	js, stream := metricJetStream(t)
	raw := migratedPool(t)
	config := raw.Config()
	reg := metrics.New("TEST", metrics.BuildInfo{}, metrics.Sets{})
	scrape := func() string {
		w := httptest.NewRecorder()
		reg.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
		return w.Body.String()
	}
	checkCounts := func(when, body, count string) {
		for _, series := range []string{`legion_facts_applied_total{project="TEST"}`, `legion_fact_apply_seconds_count{project="TEST"}`} {
			expected := series + " " + count
			if !strings.Contains(body, "\n"+expected+"\n") {
				t.Errorf("%s: missing %q", when, expected)
			}
		}
	}

	// Scrape synchronously before pgx sends this fact's COMMIT, not the holder's
	// COMMIT or a commit on another consumer connection.
	var factConn atomic.Pointer[pgx.Conn]
	beforeCommit := make(chan string, 1)
	config.ConnConfig.Tracer = factCommitProbe(func(conn *pgx.Conn) {
		if factConn.CompareAndSwap(conn, nil) {
			beforeCommit <- scrape()
		}
	})
	traced, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatalf("open the pool that traces the fact's COMMIT: %v", err)
	}
	t.Cleanup(traced.Close)
	pool := store.NewPool(traced)
	ctx = metrics.With(ctx, reg)
	spec := consumerSpec(&lockedBuffer{})
	pool.UseProject(spec.Project)

	// A labelled update of an existing root stays under that tree's key, not the exclusive
	// project barrier or an unrecorded issue's key. The stored sequence is older than the event.
	const root = "CAPTURE-3"
	if _, err := raw.Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ($1, $1, $2, 'latency fixture', 'implementing', 1, 'in_progress', 'A', 1)`, root, spec.Project); err != nil {
		t.Fatalf("record the root: %v", err)
	}
	feed := newDispatchFeed()
	spec.ReadDispatchEvent = feed.read
	payload := feed.published(t, `{"id":15,"issue_key":"CAPTURE-3","seq":2,"notify":true,"type":"issue.updated",
		"actor":{"kind":"user","id":"someone"},
		"payload":{"key":"CAPTURE-3","status":"in_progress","title":"latency fixture","parent":null,"rank":"A","labels":["legion"],"resolved_repo":"sjawhar/legion"}}`)
	spec.AckWait = 10 * time.Second
	consumers, err := OpenConsumers(ctx, js, pool, spec)
	if err != nil {
		t.Fatal(err)
	}
	holder, err := raw.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	// The SQL runner takes (1208003, hashtext('tree/' || root)) via legion_take_trees.
	if _, err := holder.Exec(ctx, `select pg_advisory_xact_lock(1208003, hashtext('tree/' || $1::text))`, root); err != nil {
		t.Fatal(err)
	}
	holderPID := int32(holder.Conn().PgConn().PID())
	running, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	entered := make(chan struct{})
	var enteredOnce sync.Once
	go func() {
		done <- consumers.Run(running, handlerFunc(func(_ context.Context, tx pgx.Tx, _ Fact) (Result, error) {
			enteredOnce.Do(func() {
				factConn.Store(tx.Conn())
				close(entered)
			})
			return Result{}, nil
		}))
	}()
	defer func() {
		stop()
		if err := <-done; err != nil {
			t.Errorf("consumers: %v", err)
		}
	}()
	subject := "notifications.dispatch.issue." + root + ".issue.updated"
	event := publish(t, js, subject, payload)
	for {
		var waiting bool
		if err := raw.QueryRow(ctx, `select exists (
			select 1 from pg_locks
			where locktype = 'advisory' and not granted
			  and database = (select oid from pg_database where datname = current_database())
			  and classid = 1208003::oid and objsubid = 2
			  and objid = (hashtext('tree/' || $1::text)::bigint & 4294967295)::oid
			  and $2::int = any(pg_blocking_pids(pid))
		)`, root, holderPID).Scan(&waiting); err != nil {
			t.Fatalf("read the tree-key waiter for %s: %v", root, err)
		}
		if waiting {
			break
		}
		select {
		case <-entered:
			t.Fatalf("the fact reached its handler while the holder still held %s's tree key", root)
		case <-ctx.Done():
			t.Fatalf("the fact never waited on %s's tree key: %v", root, ctx.Err())
		case <-time.After(10 * time.Millisecond):
		}
	}
	timer := time.NewTimer(400 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-entered:
		t.Fatalf("the fact reached its handler before %s's tree key was released", root)
	case <-timer.C:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	consumer := dispatchConsumerName(spec.Project)
	waitAckFloor(t, stream, consumer, event.Sequence)
	select {
	case <-entered:
	default:
		t.Fatal("the delivery was acknowledged without running the fact's handler")
	}
	select {
	case body := <-beforeCommit:
		checkCounts("before the fact's COMMIT", body, "0")
	default:
		t.Fatal("the fact was acknowledged without observing its COMMIT")
	}
	duplicate := publish(t, js, subject, payload)
	waitAckFloor(t, stream, consumer, duplicate.Sequence)
	body := scrape()
	checkCounts("after the fact and its duplicate were acknowledged", body, "1")
	for line := range strings.SplitSeq(body, "\n") {
		if strings.HasPrefix(line, `legion_fact_apply_seconds_sum{project="TEST"} `) {
			var sum float64
			if _, err := fmt.Sscanf(line, `legion_fact_apply_seconds_sum{project="TEST"} %f`, &sum); err != nil || sum < .4 {
				t.Fatalf("apply time %s", line)
			}
			return
		}
	}
	t.Fatal("missing apply duration")
}

func TestApplyFactWithoutDeliveryDoesNotRecord(t *testing.T) {
	pool := testpg.ForProject(migratedPool(t))
	reg := metrics.New("TEST", metrics.BuildInfo{}, metrics.Sets{})
	ctx := metrics.With(context.Background(), reg)
	for _, source := range []string{"daemon", "outbox", "supervision", "api", "boot", "periodic"} {
		if _, err := ApplyFact(ctx, pool, source, "direct-no-delivery", DispatchIssue{Key: "LEGION-208"}); err != nil {
			t.Fatal(err)
		}
	}
	response := httptest.NewRecorder()
	reg.Handler().ServeHTTP(response, httptest.NewRequest("GET", "/metrics", nil))
	for _, sample := range []string{
		`legion_facts_applied_total{project="TEST"} 0`,
		`legion_fact_apply_seconds_count{project="TEST"} 0`,
	} {
		if !strings.Contains(response.Body.String(), "\n"+sample+"\n") {
			t.Errorf("direct fact unexpectedly counted: missing %q", sample)
		}
	}
}

type blockingFactReader struct {
	entered chan struct{}
	proceed chan struct{}
}

func (r *blockingFactReader) ReadFact(ctx context.Context, _ store.TxPool, _ Fact) context.Context {
	close(r.entered)
	select {
	case <-r.proceed:
	case <-ctx.Done():
	}
	return ctx
}

func (*blockingFactReader) Apply(context.Context, pgx.Tx, Fact) (Result, error) {
	return Result{}, nil
}

func TestApplyFactReaderLeavesPoolIdle(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	dsn := testpg.Clone(t, "legion_intake_test")
	reg := metrics.New("TEST", metrics.BuildInfo{}, metrics.Sets{})
	st, err := store.Open(ctx, dsn, pg.WithLockObserver(reg.LockObserver()))
	if err != nil {
		t.Fatalf("open the cloned database: %v", err)
	}
	defer st.Close()
	pool := st.Pool()
	pool.UseProject(testpg.Project)
	ctx = metrics.With(ctx, reg)
	reader := &blockingFactReader{entered: make(chan struct{}), proceed: make(chan struct{})}
	proceed := sync.OnceFunc(func() { close(reader.proceed) })
	defer proceed()
	done := make(chan error, 1)
	go func() {
		_, err := ApplyFact(ctx, pool, "dispatch", "read-before-tx", DispatchIssue{Key: "LEGION-208"}, reader)
		done <- err
	}()
	select {
	case <-reader.entered:
	case err := <-done:
		t.Fatalf("apply returned before reading: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	var open int
	if err := pool.QueryRow(ctx, "select count(*) from pg_stat_activity where datname=current_database() and state='idle in transaction'").Scan(&open); err != nil {
		t.Fatal(err)
	}
	if open != 0 {
		t.Fatalf("reader held %d idle transactions", open)
	}
	scrape := httptest.NewRecorder()
	reg.Handler().ServeHTTP(scrape, httptest.NewRequest("GET", "/metrics", nil))
	if !strings.Contains(scrape.Body.String(), "\n"+`legion_lock_takes_total{lock="fact_turn",project="TEST"} 0`+"\n") {
		t.Fatal("the reader ran after the fact gate was taken")
	}
	gateCtx, stop := context.WithTimeout(ctx, 500*time.Millisecond)
	defer stop()
	release, err := pool.FactGate(gateCtx, true)
	if err != nil {
		t.Fatalf("reader held the fact gate: %v", err)
	}
	release()
	proceed()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestALostCommitReplyRecordsOneApply(t *testing.T) {
	rig := newFactFaultRig(t)
	reg := metrics.New("TEST", metrics.BuildInfo{}, metrics.Sets{})
	ctx := withDelivered(metrics.With(context.Background(), reg), time.Now())
	var ran atomic.Int32
	fired := rig.fault.Cut(factCommitMatch, testdb.CutAfterCommitRefusing)
	done := rig.apply(ctx, "metric-unknown-commit", &ran)
	testdb.Met(t, fired)
	got := waitApplied(t, done)
	if !errors.Is(got.err, pg.ErrCommitOutcomeUnknown) {
		t.Fatalf("uncertain commit = %v, want outcome unknown", got.err)
	}
	count := func(value string) bool {
		response := httptest.NewRecorder()
		reg.Handler().ServeHTTP(response, httptest.NewRequest("GET", "/metrics", nil))
		body := response.Body.String()
		return strings.Contains(body, "\n"+`legion_facts_applied_total{project="TEST"} `+value+"\n") &&
			strings.Contains(body, "\n"+`legion_fact_apply_seconds_count{project="TEST"} `+value+"\n")
	}
	if !count("0") {
		t.Fatal("unknown commit counted before the store resolved it")
	}
	rig.fault.Refuse(false)
	testwait.Eventually(t, "the committed fact's metric", func() bool { return count("1") })
	retry, err := ApplyFact(ctx, rig.counted, "dispatch", "metric-unknown-commit", DispatchIssue{Key: "LEGION-208"}, hooked(&ran))
	if err != nil || !retry.Duplicate {
		t.Fatalf("retry = %+v, %v, want duplicate", retry, err)
	}
	if !count("1") {
		t.Fatal("the duplicate changed the applied-fact count")
	}
}

func TestFactMetricDoesNotWaitForLaterCommitHooks(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	pool := testpg.ForProject(migratedPool(t))
	reg := metrics.New("TEST", metrics.BuildInfo{}, metrics.Sets{})
	ctx = withDelivered(metrics.With(ctx, reg), time.Now())
	entered, proceed := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(proceed) })
	defer release()
	handler := handlerFunc(func(ctx context.Context, _ pgx.Tx, _ Fact) (Result, error) {
		OnCommitBeforeNextFact(ctx, func() {
			close(entered)
			<-proceed
		})
		return Result{}, nil
	})
	done := make(chan error, 1)
	go func() {
		_, err := ApplyFact(ctx, pool, "dispatch", "metric-hook-order", DispatchIssue{Key: "LEGION-208"}, handler)
		done <- err
	}()
	select {
	case <-entered:
	case err := <-done:
		t.Fatalf("apply returned before the later hook: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	response := httptest.NewRecorder()
	reg.Handler().ServeHTTP(response, httptest.NewRequest("GET", "/metrics", nil))
	for _, sample := range []string{
		`legion_facts_applied_total{project="TEST"} 1`,
		`legion_fact_apply_seconds_count{project="TEST"} 1`,
	} {
		if !strings.Contains(response.Body.String(), "\n"+sample+"\n") {
			t.Errorf("commit metric waits for a later hook: missing %q", sample)
		}
	}
	release()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestDeliveredFactDoesNotCountAJoinedFact(t *testing.T) {
	pool := testpg.ForProject(migratedPool(t))
	reg := metrics.New("TEST", metrics.BuildInfo{}, metrics.Sets{})
	ctx := withDelivered(metrics.With(testwait.Context(t), reg), time.Now())
	handler := handlerFunc(func(ctx context.Context, _ pgx.Tx, _ Fact) (Result, error) {
		return ApplyFact(ctx, pool, "daemon", "metric-joined", DispatchConsumerPosition{AckFloorStream: 1})
	})
	if _, err := ApplyFact(ctx, pool, "dispatch", "metric-delivered", DispatchConsumerPosition{AckFloorStream: 2}, handler); err != nil {
		t.Fatal(err)
	}
	applied, err := Applied(ctx, pool, "daemon", []string{"metric-joined"})
	if err != nil || !applied["metric-joined"] {
		t.Fatalf("joined fact did not commit: %v, %v", applied, err)
	}
	response := httptest.NewRecorder()
	reg.Handler().ServeHTTP(response, httptest.NewRequest("GET", "/metrics", nil))
	for _, sample := range []string{
		`legion_facts_applied_total{project="TEST"} 1`,
		`legion_fact_apply_seconds_count{project="TEST"} 1`,
	} {
		if !strings.Contains(response.Body.String(), "\n"+sample+"\n") {
			t.Errorf("one delivery included an internal fact: missing %q", sample)
		}
	}
}
