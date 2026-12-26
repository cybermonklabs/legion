package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type replayBoundaryKey string

const (
	replayBoundaryPhase replayBoundaryKey = "phase"
	replayBoundaryQuery replayBoundaryKey = "query"
	replayBoundaryBatch replayBoundaryKey = "batch"
	replayBoundaryAcquire replayBoundaryKey = "acquire"
	replayBoundaryConnect replayBoundaryKey = "connect"
	replayBoundaryPrepare replayBoundaryKey = "prepare"
)

type replayBoundarySpan struct {
	ID int64
	SQL string
}

type replayBoundaryDiagnostic struct {
	file            *os.File
	started         time.Time
	next            atomic.Int64
	mu              sync.Mutex
	sequence        int
	previousPersist time.Duration
	ioErr           error
	owners          map[*pgx.Conn]string
	begins          map[string]int
	handouts        map[string]int
}

func newReplayBoundaryDiagnostic(t *testing.T) *replayBoundaryDiagnostic {
	t.Helper()
	dir := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	if dir == "" {
		dir = os.Getenv("LEGION_GO_JOB_ARTIFACTS")
	}
	if dir == "" {
		t.Fatal("the replay diagnostic needs TEST_UNDECLARED_OUTPUTS_DIR or LEGION_GO_JOB_ARTIFACTS for retained evidence")
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, fmt.Sprintf("boot-replay-boundary-%d.jsonl", os.Getpid()))
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		t.Fatal(err)
	}
	d := &replayBoundaryDiagnostic{
		file: file, started: time.Now(), owners: map[*pgx.Conn]string{},
		begins: map[string]int{}, handouts: map[string]int{},
	}
	d.record(context.Background(), nil, "trace.start", "", nil, map[string]any{
		"test": t.Name(), "pid": os.Getpid(), "path": path,
		"max_records": 4096, "work_budget_ns": int64(500 * time.Millisecond),
		"holder_ns": int64(1500 * time.Millisecond), "acquire_budget_ns": int64(replayAcquire),
	})
	t.Logf("incremental replay boundary evidence: %s", path)
	t.Cleanup(func() {
		d.record(context.Background(), nil, "trace.end", "", nil, map[string]any{"test_failed": t.Failed()})
		d.mu.Lock()
		err := errors.Join(d.ioErr, d.file.Sync(), d.file.Close())
		d.mu.Unlock()
		if err != nil {
			t.Errorf("persist replay boundary evidence: %v", err)
		}
	})
	return d
}

func (d *replayBoundaryDiagnostic) context(ctx context.Context, phase string) context.Context {
	return context.WithValue(ctx, replayBoundaryPhase, phase)
}

func replayBoundaryError(err error) map[string]any {
	var begun pg.BegunWriteError
	var server *pgconn.PgError
	hasBegun := errors.As(err, &begun)
	value := map[string]any{
		"type": fmt.Sprintf("%T", err), "text": "", "is_acquire_bound": errors.Is(err, pg.ErrAcquireBound),
		"is_deadline": errors.Is(err, context.DeadlineExceeded), "is_canceled": errors.Is(err, context.Canceled),
		"has_begun_write_error": hasBegun, "write_begun": hasBegun && begun.WriteBegun(),
	}
	if err != nil {
		text := err.Error()
		value["text"] = text[:min(len(text), 4096)]
		value["text_truncated"] = len(text) > 4096
	}
	if errors.As(err, &server) {
		value["sqlstate"] = server.Code
		value["severity"] = server.Severity
	}
	return value
}

func (d *replayBoundaryDiagnostic) record(ctx context.Context, conn *pgx.Conn, event, sql string, err error, extra map[string]any) {
	now := time.Now()
	phase, _ := ctx.Value(replayBoundaryPhase).(string)
	row := map[string]any{
		"event": event, "observed_at": now.UTC().Format(time.RFC3339Nano),
		"elapsed_ns": now.Sub(d.started).Nanoseconds(), "phase": phase,
		"context_type": fmt.Sprintf("%T", ctx), "context_error": replayBoundaryError(ctx.Err()),
		"error": replayBoundaryError(err), "class": pg.ClassOf(ctx),
	}
	if deadline, ok := ctx.Deadline(); ok {
		row["context_deadline"] = deadline.UTC().Format(time.RFC3339Nano)
		row["deadline_remaining_ns"] = deadline.Sub(now).Nanoseconds()
	}
	if sql != "" {
		row["sql"] = sql[:min(len(sql), 2048)]
	}
	for _, key := range []replayBoundaryKey{replayBoundaryQuery, replayBoundaryBatch, replayBoundaryAcquire, replayBoundaryConnect, replayBoundaryPrepare} {
		if span, ok := ctx.Value(key).(replayBoundarySpan); ok {
			row[string(key)+"_id"] = span.ID
		}
	}
	if conn != nil {
		row["connection"] = fmt.Sprintf("%p", conn)
		row["backend_pid"] = conn.PgConn().PID()
		row["closed"] = conn.IsClosed()
		row["busy"] = conn.PgConn().IsBusy()
		row["tx_status"] = string([]byte{conn.PgConn().TxStatus()})
	}
	for key, value := range extra {
		row[key] = value
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.ioErr != nil {
		return
	}
	if conn != nil {
		row["last_acquire_phase"] = d.owners[conn]
	}
	d.sequence++
	if d.sequence > 4096 {
		d.ioErr = errors.New("the replay boundary diagnostic exceeded its 4096-record bound")
		fmt.Fprintln(os.Stderr, d.ioErr)
		return
	}
	row["sequence"] = d.sequence
	row["previous_persist_ns"] = d.previousPersist.Nanoseconds()
	persisting := time.Now()
	row["persistence_started_at"] = persisting.UTC().Format(time.RFC3339Nano)
	row["observer_before_persist_ns"] = persisting.Sub(now).Nanoseconds()
	if phase == "queued-replay" || phase == "slow-read-only-control" {
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(sql)), "begin") || event == "batch.start" {
			if deadline, ok := ctx.Deadline(); ok {
				row["handout_from_work_deadline"] = deadline.Add(-500 * time.Millisecond).UTC().Format(time.RFC3339Nano)
				row["handout_from_work_deadline_is_derived"] = true
			}
		}
	}
	data, encodeErr := json.Marshal(row)
	if encodeErr == nil {
		_, encodeErr = d.file.Write(append(data, '\n'))
		if encodeErr == nil {
			_, encodeErr = fmt.Fprintf(os.Stderr, "REPLAY_BOUNDARY %s\n", data)
		}
	}
	if encodeErr == nil {
		encodeErr = d.file.Sync()
	}
	d.previousPersist = time.Since(persisting)
	if encodeErr != nil {
		d.ioErr = encodeErr
		fmt.Fprintf(os.Stderr, "persist replay boundary evidence: %v\n", encodeErr)
	}
}

func (d *replayBoundaryDiagnostic) configure(config *pgxpool.Config) {
	if prior := config.ConnConfig.Tracer; prior != nil {
		config.ConnConfig.Tracer = multitracer.New(prior, d)
	} else {
		config.ConnConfig.Tracer = d
	}
	beforeConnect := config.BeforeConnect
	config.BeforeConnect = func(ctx context.Context, config *pgx.ConnConfig) error {
		d.record(ctx, nil, "before_connect.start", "", nil, map[string]any{"connect_timeout_ns": int64(config.ConnectTimeout)})
		var err error
		if beforeConnect != nil {
			err = beforeConnect(ctx, config)
		}
		d.record(ctx, nil, "before_connect.end", "", err, map[string]any{"connect_timeout_ns": int64(config.ConnectTimeout)})
		return err
	}
	afterConnect := config.AfterConnect
	config.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		d.record(ctx, conn, "after_connect.start", "", nil, nil)
		var err error
		if afterConnect != nil {
			err = afterConnect(ctx, conn)
		}
		d.record(ctx, conn, "after_connect.end", "", err, nil)
		return err
	}
	beforeClose := config.BeforeClose
	config.BeforeClose = func(conn *pgx.Conn) {
		d.record(context.Background(), conn, "connection.before_close", "", nil, nil)
		if beforeClose != nil {
			beforeClose(conn)
		}
	}
}

func (d *replayBoundaryDiagnostic) span(ctx context.Context, key replayBoundaryKey, sql string) context.Context {
	return context.WithValue(ctx, key, replayBoundarySpan{ID: d.next.Add(1), SQL: sql})
}

func (d *replayBoundaryDiagnostic) noteBegin(ctx context.Context, sql string) {
	if !strings.HasPrefix(strings.ToLower(strings.TrimSpace(sql)), "begin") {
		return
	}
	phase, _ := ctx.Value(replayBoundaryPhase).(string)
	d.mu.Lock()
	d.begins[phase]++
	d.mu.Unlock()
}

func (d *replayBoundaryDiagnostic) counts(phase string) (begins, handouts int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.begins[phase], d.handouts[phase]
}

func (d *replayBoundaryDiagnostic) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	ctx = d.span(ctx, replayBoundaryQuery, data.SQL)
	d.noteBegin(ctx, data.SQL)
	d.record(ctx, conn, "query.start", data.SQL, nil, nil)
	return ctx
}

func (d *replayBoundaryDiagnostic) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	span, _ := ctx.Value(replayBoundaryQuery).(replayBoundarySpan)
	d.record(ctx, conn, "query.end.results_closed", span.SQL, data.Err, map[string]any{"command_tag": data.CommandTag.String()})
}

func (d *replayBoundaryDiagnostic) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	ctx = d.span(ctx, replayBoundaryBatch, "")
	var statements []string
	for _, query := range data.Batch.QueuedQueries {
		statements = append(statements, query.SQL)
		d.noteBegin(ctx, query.SQL)
	}
	d.record(ctx, conn, "batch.start", "", nil, map[string]any{"statements": statements})
	return ctx
}

func (d *replayBoundaryDiagnostic) TraceBatchQuery(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	d.record(ctx, conn, "batch.query.results_closed", data.SQL, data.Err, map[string]any{
		"command_tag": data.CommandTag.String(), "read_started_at": data.ReadStartTime.UTC().Format(time.RFC3339Nano),
	})
}

func (d *replayBoundaryDiagnostic) TraceBatchEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchEndData) {
	d.record(ctx, conn, "batch.end", "", data.Err, nil)
}

func (d *replayBoundaryDiagnostic) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	ctx = d.span(ctx, replayBoundaryAcquire, "")
	d.record(ctx, nil, "pool.acquire.start", "", nil, nil)
	return ctx
}

func (d *replayBoundaryDiagnostic) TraceAcquireEnd(ctx context.Context, _ *pgxpool.Pool, data pgxpool.TraceAcquireEndData) {
	if data.Conn != nil && data.Err == nil {
		phase, _ := ctx.Value(replayBoundaryPhase).(string)
		d.mu.Lock()
		d.owners[data.Conn] = phase
		d.handouts[phase]++
		d.mu.Unlock()
	}
	d.record(ctx, data.Conn, "pool.acquire.end", "", data.Err, nil)
}

func (d *replayBoundaryDiagnostic) TraceRelease(_ *pgxpool.Pool, data pgxpool.TraceReleaseData) {
	d.record(context.Background(), data.Conn, "pool.release.start", "", nil, nil)
}

func (d *replayBoundaryDiagnostic) TraceConnectStart(ctx context.Context, data pgx.TraceConnectStartData) context.Context {
	ctx = d.span(ctx, replayBoundaryConnect, "")
	d.record(ctx, nil, "connect.start", "", nil, map[string]any{"connect_timeout_ns": int64(data.ConnConfig.ConnectTimeout)})
	return ctx
}

func (d *replayBoundaryDiagnostic) TraceConnectEnd(ctx context.Context, data pgx.TraceConnectEndData) {
	d.record(ctx, data.Conn, "connect.end", "", data.Err, nil)
}

func (d *replayBoundaryDiagnostic) TracePrepareStart(ctx context.Context, conn *pgx.Conn, data pgx.TracePrepareStartData) context.Context {
	ctx = d.span(ctx, replayBoundaryPrepare, data.SQL)
	d.record(ctx, conn, "prepare.start", data.SQL, nil, nil)
	return ctx
}

func (d *replayBoundaryDiagnostic) TracePrepareEnd(ctx context.Context, conn *pgx.Conn, data pgx.TracePrepareEndData) {
	span, _ := ctx.Value(replayBoundaryPrepare).(replayBoundarySpan)
	d.record(ctx, conn, "prepare.end", span.SQL, data.Err, map[string]any{"already_prepared": data.AlreadyPrepared})
}

func (d *replayBoundaryDiagnostic) hold(t *testing.T, ctx context.Context, pool *store.Pool, held time.Duration) (time.Time, func() error) {
	t.Helper()
	type opening struct {
		at time.Time
		err error
	}
	holding, ended := make(chan opening, 1), make(chan error, 1)
	var once sync.Once
	var holderErr error
	finish := func() error {
		once.Do(func() { holderErr = testwait.Receive(t, "the transaction that held the connection to end", ended) })
		return holderErr
	}
	t.Cleanup(func() {
		if err := finish(); err != nil {
			t.Errorf("the transaction that held the connection: %v", err)
		}
	})
	go func() {
		d.record(ctx, nil, "holder.transact.start", "", nil, nil)
		began := false
		err := store.Transact(pg.Worker(ctx, pg.ClassSupervise), pool, func(ctx context.Context, tx pgx.Tx) error {
			began = true
			d.record(ctx, tx.Conn(), "holder.begin.complete", "", nil, nil)
			holding <- opening{at: time.Now()}
			d.record(ctx, tx.Conn(), "holder.sleep.start", "select pg_sleep($1)", nil, map[string]any{"sleep_ns": int64(held)})
			_, err := tx.Exec(ctx, "select pg_sleep($1)", held.Seconds())
			d.record(ctx, tx.Conn(), "holder.sleep.end", "select pg_sleep($1)", err, nil)
			return err
		})
		d.record(ctx, nil, "holder.transact.end.after_release", "", err, nil)
		if !began {
			holding <- opening{err: err}
		}
		ended <- err
	}()
	got := testwait.Receive(t, "the transaction to hold the pool's connection", holding)
	if got.err != nil {
		t.Fatalf("begin the transaction to hold the connection: %v", got.err)
	}
	return got.at, finish
}
