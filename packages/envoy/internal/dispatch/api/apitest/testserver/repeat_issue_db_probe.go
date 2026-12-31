//go:build testhooks

package testserver

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const repeatIssueDBTest = "TestARepeatAnswersAsAFreshWriteOnceItsProjectIsHidden"

func repeatIssueDBCase(t testing.TB) bool {
	return t.Name() == repeatIssueDBTest || strings.HasPrefix(t.Name(), repeatIssueDBTest+"/")
}

func repeatIssueDBStore(t testing.TB, database *store.Store) *store.Store {
	t.Helper()
	return storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer, repeatIssueDBTracer{})
	})
}

type repeatIssueDBTraceKey struct{}
type repeatIssueDBSpanKey struct{}

type repeatIssueDBTrace struct {
	mu     sync.Mutex
	spans  []repeatIssueDBSpan
	inputs map[repeatIssueDBInput]int
}

type repeatIssueDBSpan struct {
	PID        uint32
	Start, End int64
	Kind       string
	SQL        string
	Statements int
	Details    []repeatIssueDBStatement `json:",omitempty"`
}

type repeatIssueDBInput struct {
	sql, typedArgs string
}

type repeatIssueDBStatement struct {
	Fingerprint string
	Prefix      string
	Input       int
	Args        int
}

func (trace *repeatIssueDBTrace) statement(sql string, args []any) repeatIssueDBStatement {
	detail := repeatIssueDBStatement{
		Fingerprint: fmt.Sprintf("%x", sha256.Sum256([]byte(sql))), Prefix: repeatIssueSQLPrefix(sql), Args: len(args),
	}
	if len(args) == 0 {
		args = nil
	}
	types := make([]string, len(args))
	for i, arg := range args {
		if arg == nil {
			types[i] = "<nil>"
			continue
		}
		kind := reflect.TypeOf(arg)
		for element := kind; ; {
			if element.PkgPath() != "" {
				// Named types can supply their own database or JSON encoders.
				return detail
			}
			switch element.Kind() {
			case reflect.Array, reflect.Pointer, reflect.Slice:
				element = element.Elem()
				continue
			case reflect.Bool, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
				reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Float32, reflect.Float64, reflect.String:
			default:
				// Do not claim equality of typed values whose encoders we did not check.
				return detail
			}
			break
		}
		types[i] = kind.PkgPath() + ":" + kind.String()
	}
	encoded, err := json.Marshal(struct {
		Types []string
		Args  []any
	}{types, args})
	if err != nil {
		return detail
	}
	key := repeatIssueDBInput{sql, string(encoded)}
	trace.mu.Lock()
	defer trace.mu.Unlock()
	if trace.inputs == nil {
		trace.inputs = make(map[repeatIssueDBInput]int)
	}
	detail.Input = trace.inputs[key]
	if detail.Input == 0 {
		detail.Input = len(trace.inputs) + 1
		trace.inputs[key] = detail.Input
	}
	return detail
}

type repeatIssueDBTracer struct{}

func (repeatIssueDBTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	kind := "query"
	if strings.EqualFold(strings.TrimSpace(data.SQL), "commit") {
		kind = "commit"
	}
	if trace, active := ctx.Value(repeatIssueDBTraceKey{}).(*repeatIssueDBTrace); active {
		return startRepeatIssueDBSpan(ctx, conn, kind, data.SQL, 1, []repeatIssueDBStatement{trace.statement(data.SQL, data.Args)})
	}
	return ctx
}

func (repeatIssueDBTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	finishRepeatIssueDBSpan(ctx)
}

func (repeatIssueDBTracer) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	if data.Batch == nil || len(data.Batch.QueuedQueries) == 0 {
		return ctx
	}
	trace, active := ctx.Value(repeatIssueDBTraceKey{}).(*repeatIssueDBTrace)
	if !active {
		return ctx
	}
	details := make([]repeatIssueDBStatement, 0, len(data.Batch.QueuedQueries))
	for _, query := range data.Batch.QueuedQueries {
		details = append(details, trace.statement(query.SQL, query.Arguments))
	}
	return startRepeatIssueDBSpan(ctx, conn, "batch", data.Batch.QueuedQueries[0].SQL, len(details), details)
}

func (repeatIssueDBTracer) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (repeatIssueDBTracer) TraceBatchEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchEndData) {
	finishRepeatIssueDBSpan(ctx)
}

func (repeatIssueDBTracer) TraceCopyFromStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceCopyFromStartData) context.Context {
	return startRepeatIssueDBSpan(ctx, conn, "copy", data.TableName.Sanitize(), 1, nil)
}

func (repeatIssueDBTracer) TraceCopyFromEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceCopyFromEndData) {
	finishRepeatIssueDBSpan(ctx)
}

func repeatIssueSQLPrefix(sql string) string {
	sql = strings.Join(strings.Fields(sql), " ")
	if len(sql) > 180 {
		sql = sql[:180]
	}
	return sql
}

func startRepeatIssueDBSpan(ctx context.Context, conn *pgx.Conn, kind, sql string, statements int, details []repeatIssueDBStatement) context.Context {
	if _, active := ctx.Value(repeatIssueDBTraceKey{}).(*repeatIssueDBTrace); !active {
		return ctx
	}
	return context.WithValue(ctx, repeatIssueDBSpanKey{}, repeatIssueDBSpan{
		PID: conn.PgConn().PID(), Start: time.Now().UnixNano(), Kind: kind, SQL: repeatIssueSQLPrefix(sql),
		Statements: statements, Details: details,
	})
}

func finishRepeatIssueDBSpan(ctx context.Context) {
	span, active := ctx.Value(repeatIssueDBSpanKey{}).(repeatIssueDBSpan)
	if !active {
		return
	}
	span.End = time.Now().UnixNano()
	trace := ctx.Value(repeatIssueDBTraceKey{}).(*repeatIssueDBTrace)
	trace.mu.Lock()
	defer trace.mu.Unlock()
	trace.spans = append(trace.spans, span)
}

type repeatIssueDBSample struct {
	At        int64
	PID       uint32
	WaitType  string
	WaitEvent string
	SQL       string
}

type repeatIssueDBSamples struct {
	Ticks int
	Rows  []repeatIssueDBSample
	Err   error
}

func sampleRepeatIssueDB(ctx context.Context, observer *pgx.Conn) ([]repeatIssueDBSample, error) {
	rows, err := observer.Query(ctx, `select (extract(epoch from statement_timestamp()) * 1000000000)::bigint,
		pid, coalesce(wait_event_type, ''), coalesce(wait_event, ''), left(query, 180)
		from pg_stat_activity where datname = current_database() and state = 'active' and pid <> pg_backend_pid()`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []repeatIssueDBSample
	for rows.Next() {
		var sample repeatIssueDBSample
		if err := rows.Scan(&sample.At, &sample.PID, &sample.WaitType, &sample.WaitEvent, &sample.SQL); err != nil {
			return nil, err
		}
		result = append(result, sample)
	}
	return result, rows.Err()
}

func repeatIssueDBProbe(t testing.TB, handler http.Handler, database *store.Store) http.Handler {
	t.Helper()
	cfg := database.Pool.Config().ConnConfig.Copy()
	cfg.Tracer = nil
	observer, err := pgx.ConnectConfig(t.Context(), cfg)
	if err != nil {
		t.Fatalf("open the repeat issue observer: %v", err)
	}
	var observerMu sync.Mutex
	t.Cleanup(func() {
		observerMu.Lock()
		defer observerMu.Unlock()
		_ = observer.Close(context.Background())
	})
	var plan, fsync, synchronousCommit string
	if err := observer.QueryRow(t.Context(), `select current_setting('plan_cache_mode'), current_setting('fsync'), current_setting('synchronous_commit')`).Scan(&plan, &fsync, &synchronousCommit); err != nil {
		t.Fatalf("read stock PostgreSQL settings: %v", err)
	}
	t.Logf("REPEAT_ISSUE_DB_SETTINGS plan=%s fsync=%s synchronous_commit=%s", plan, fsync, synchronousCommit)
	if t.Name() == repeatIssueDBTest {
		checkRepeatIssueDBProbe(t, database, observer)
		checkRepeatIssueDBInputs(t, database)
	}

	// Only the sampler uses the observer. Actual requests keep their normal pool.
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/issues" {
			handler.ServeHTTP(w, r)
			return
		}
		trace := &repeatIssueDBTrace{}
		stop := make(chan struct{})
		sampled := make(chan repeatIssueDBSamples, 1)
		began := time.Now()
		go func() {
			var collected repeatIssueDBSamples
			defer func() { sampled <- collected }()
			ticker := time.NewTicker(4 * time.Millisecond)
			defer ticker.Stop()
			for {
				observerMu.Lock()
				rows, err := sampleRepeatIssueDB(t.Context(), observer)
				observerMu.Unlock()
				if err != nil {
					collected.Err = err
					return
				}
				collected.Ticks++
				collected.Rows = append(collected.Rows, rows...)
				select {
				case <-stop:
					return
				case <-ticker.C:
				}
			}
		}()
		var ended time.Time
		var samples repeatIssueDBSamples
		func() {
			defer func() {
				close(stop)
				samples = testwait.Receive(t, "repeat issue database samples", sampled)
			}()
			handler.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), repeatIssueDBTraceKey{}, trace)))
			ended = time.Now()
		}()
		if samples.Err != nil {
			t.Errorf("repeat issue sampling failed: %v", samples.Err)
		}
		trace.mu.Lock()
		spans := slices.Clone(trace.spans)
		trace.mu.Unlock()
		if len(spans) == 0 || samples.Ticks == 0 {
			t.Errorf("repeat issue probe saw %d SQL spans and %d sample ticks", len(spans), samples.Ticks)
		}
		details := make([][]repeatIssueDBStatement, len(spans))
		for i := range spans {
			details[i] = spans[i].Details
			spans[i].Details = nil
		}
		entry, err := json.Marshal(struct {
			Start, End int64
			Ticks      int
			Spans      []repeatIssueDBSpan
			Samples    []repeatIssueDBSample
		}{began.UnixNano(), ended.UnixNano(), samples.Ticks, spans, samples.Rows})
		if err != nil {
			t.Errorf("encode repeat issue database samples: %v", err)
			return
		}
		t.Logf("REPEAT_ISSUE_DB %s", entry)
		binds, err := json.Marshal(struct {
			Start   int64
			Details [][]repeatIssueDBStatement
		}{began.UnixNano(), details})
		if err != nil {
			t.Errorf("encode repeat issue bind groups: %v", err)
			return
		}
		t.Logf("REPEAT_ISSUE_BINDS %s", binds)
	})
}

func checkRepeatIssueDBProbe(t testing.TB, database *store.Store, observer *pgx.Conn) {
	t.Helper()
	ctx := t.Context()
	held, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin repeat issue probe control holder: %v", err)
	}
	defer held.Rollback(ctx)
	const key int64 = 9347124206
	if _, err := held.Exec(ctx, `select pg_advisory_xact_lock($1)`, key); err != nil {
		t.Fatalf("hold repeat issue probe control lock: %v", err)
	}
	trace := &repeatIssueDBTrace{}
	done := make(chan error, 1)
	go func() {
		ctx := context.WithValue(ctx, repeatIssueDBTraceKey{}, trace)
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			done <- err
			return
		}
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock($1) /* repeat issue probe control */`, key); err != nil {
			done <- err
			return
		}
		done <- tx.Commit(ctx)
	}()
	blocked := testwait.Until(t, "the repeat issue probe to see its database lock control", func() (repeatIssueDBSample, bool) {
		rows, err := sampleRepeatIssueDB(ctx, observer)
		if err != nil {
			t.Fatalf("sample the repeat issue probe control: %v", err)
		}
		for _, row := range rows {
			if row.WaitType == "Lock" && strings.Contains(row.SQL, "repeat issue probe control") {
				return row, true
			}
		}
		return repeatIssueDBSample{}, false
	})
	if err := held.Rollback(ctx); err != nil {
		t.Fatalf("release repeat issue probe control lock: %v", err)
	}
	if err := testwait.Receive(t, "the repeat issue probe control to commit", done); err != nil {
		t.Fatalf("commit the repeat issue probe control: %v", err)
	}
	trace.mu.Lock()
	defer trace.mu.Unlock()
	lock := slices.ContainsFunc(trace.spans, func(span repeatIssueDBSpan) bool {
		return span.PID == blocked.PID && span.Start <= blocked.At && blocked.At <= span.End && strings.Contains(span.SQL, "repeat issue probe control")
	})
	commit := slices.ContainsFunc(trace.spans, func(span repeatIssueDBSpan) bool {
		return span.PID == blocked.PID && span.Kind == "commit" && span.End > span.Start
	})
	if !lock || !commit {
		t.Fatalf("repeat issue database probe missed control: lock=%t commit=%t wait=%s:%s", lock, commit, blocked.WaitType, blocked.WaitEvent)
	}
	t.Logf("REPEAT_ISSUE_DB_CONTROL matched %s:%s to the blocked backend and measured its commit", blocked.WaitType, blocked.WaitEvent)
}

func checkRepeatIssueDBInputs(t testing.TB, database *store.Store) {
	t.Helper()
	trace := &repeatIssueDBTrace{}
	ctx := context.WithValue(t.Context(), repeatIssueDBTraceKey{}, trace)
	const statement = `select $1::bigint /* repeat issue bind control */`
	probes := []int64{11, 17, 11}
	batch := &pgx.Batch{}
	for _, value := range probes {
		if _, err := database.Pool.Exec(ctx, statement, value); err != nil {
			t.Fatalf("run the single-statement bind control: %v", err)
		}
		batch.Queue(statement, value)
	}
	result := database.Pool.SendBatch(ctx, batch)
	for _, value := range probes {
		var read int64
		if err := result.QueryRow().Scan(&read); err != nil || read != value {
			_ = result.Close()
			t.Fatalf("run the batch bind control for %d: got %d, %v", value, read, err)
		}
	}
	if err := result.Close(); err != nil {
		t.Fatalf("close the batch bind control: %v", err)
	}
	var groups []int
	for _, span := range trace.spans {
		for _, detail := range span.Details {
			if strings.Contains(detail.Prefix, "repeat issue bind control") {
				groups = append(groups, detail.Input)
			}
		}
	}
	if len(groups) != 6 || groups[0] == 0 || groups[1] == 0 || groups[0] == groups[1] ||
		!slices.Equal(groups, []int{groups[0], groups[1], groups[0], groups[0], groups[1], groups[0]}) {
		t.Fatalf("input equality control missed equal or different binds across query and batch: %v", groups)
	}
	t.Log("REPEAT_ISSUE_BIND_CONTROL matched equal binds and separated different binds in both query and batch")
}
