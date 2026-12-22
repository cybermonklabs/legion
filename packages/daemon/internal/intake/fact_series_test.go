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
	"github.com/sjawhar/legion/daemon/internal/metrics"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestApplyFactRecordsApplyLatency(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	js, stream := metricJetStream(t)
	pool := store.NewPool(migratedPool(t))
	reg := metrics.New("TEST", metrics.BuildInfo{}, metrics.Sets{})
	ctx = metrics.With(ctx, reg)
	spec := consumerSpec(&lockedBuffer{})
	spec.AckWait = 10 * time.Second
	consumers, err := OpenConsumers(ctx, js, pool, spec)
	if err != nil {
		t.Fatal(err)
	}
	holder, err := pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, "select pg_advisory_xact_lock(hashtext('legion.apply_fact'))"); err != nil {
		t.Fatal(err)
	}
	running, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- consumers.Run(running) }()
	defer func() {
		stop()
		if err := <-done; err != nil {
			t.Errorf("consumers: %v", err)
		}
	}()
	subject := "notifications.dispatch.issue.CAPTURE-3.issue.updated"
	payload := capturedIssueUpdatedEnvelope(t)
	event := publish(t, js, subject, payload)
	for {
		var waiting bool
		if err := pool.QueryRow(ctx, `select exists(select 1 from pg_locks where locktype='advisory' and not granted and database=(select oid from pg_database where datname=current_database()) and objid=(hashtext('legion.apply_fact')::bigint & 4294967295)::oid)`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(10 * time.Millisecond):
		}
	}
	timer := time.NewTimer(400 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	consumer := dispatchConsumerName(spec.Project)
	waitAckFloor(t, stream, consumer, event.Sequence)
	duplicate := publish(t, js, subject, payload)
	waitAckFloor(t, stream, consumer, duplicate.Sequence)
	w := httptest.NewRecorder()
	reg.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	body := w.Body.String()
	for _, expected := range []string{`legion_facts_applied_total{project="TEST"} 1`, `legion_fact_apply_seconds_count{project="TEST"} 1`} {
		if !strings.Contains(body, "\n"+expected+"\n") {
			t.Errorf("missing %q", expected)
		}
	}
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
	pool := store.NewPool(migratedPool(t))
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
	pool := store.NewPool(migratedPool(t))
	reg := metrics.New("TEST", metrics.BuildInfo{}, metrics.Sets{})
	pool.SetLockObserver(reg.LockObserver())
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
		t.Fatal("the reader ran after a fact turn was taken")
	}
	turnCtx, stop := context.WithTimeout(ctx, 500*time.Millisecond)
	defer stop()
	release, err := pool.FactTurn(turnCtx)
	if err != nil {
		t.Fatalf("reader held the fact turn: %v", err)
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
	pool := store.NewPool(migratedPool(t))
	reg := metrics.New("TEST", metrics.BuildInfo{}, metrics.Sets{})
	ctx = withDelivered(metrics.With(ctx, reg), time.Now())
	entered, proceed := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(proceed) })
	defer release()
	handler := handlerFunc(func(ctx context.Context, _ pgx.Tx, _ Fact) (Result, error) {
		pg.OnCommit(ctx, func() {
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
