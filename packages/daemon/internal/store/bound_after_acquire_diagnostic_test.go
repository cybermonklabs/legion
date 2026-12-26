package store

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgxpool"
)

type claimWriteDiagnostic struct {
	parent   string
	database string
	started  time.Time
	active   atomic.Pointer[claimWriteDiagnosticCall]
	next     atomic.Uint64
	dropped  atomic.Uint64
	entries  [512]claimWriteDiagnosticEntry
}

type claimWriteDiagnosticCall struct {
	test      string
	operation string
	ctx       context.Context
	start     *claimWriteDiagnosticEntry
	outcome   string
	pid       atomic.Uint32
}

type claimWriteDiagnosticEntry struct {
	ready atomic.Bool
	at    time.Time
	ctx   context.Context
	conn  *pgx.Conn
	call  *claimWriteDiagnosticCall
	row   claimWriteDiagnosticRow
}

type claimWriteDiagnosticRow struct {
	Sequence          uint64 `json:"sequence"`
	Observed          uint64 `json:"observed"`
	AtNS              int64  `json:"at_ns"`
	Test              string `json:"test"`
	Call              string `json:"call"`
	Operation         string `json:"operation"`
	Boundary          string `json:"boundary"`
	BackendPID        uint32 `json:"backend_pid"`
	ContextState      string `json:"context_state"`
	HasDeadline       bool   `json:"has_deadline"`
	DeadlineNS        int64  `json:"deadline_ns,omitempty"`
	RemainingNS       int64  `json:"remaining_ns,omitempty"`
	StartObserved     uint64 `json:"start_observed,omitempty"`
	ElapsedNS         int64  `json:"elapsed_ns,omitempty"`
	BatchCumulativeNS int64  `json:"batch_cumulative_ns,omitempty"`
	ErrorType         string `json:"error_type,omitempty"`
	SQLState          string `json:"sqlstate,omitempty"`
	ErrorDeadline     bool   `json:"error_deadline,omitempty"`
	ErrorCanceled     bool   `json:"error_canceled,omitempty"`
	WriteBegun        bool   `json:"write_begun,omitempty"`
	Outcome           string `json:"outcome,omitempty"`
}

func newClaimWriteDiagnostic(t *testing.T) *claimWriteDiagnostic {
	d := &claimWriteDiagnostic{parent: t.Name(), started: time.Now()}
	d.observe(nil, nil, nil, "parent", "parent_start", nil, nil)
	t.Cleanup(func() {
		d.outcome(t, "parent", "parent_end")
		rows := make([]claimWriteDiagnosticRow, 0, min(d.next.Load(), uint64(len(d.entries))))
		for i := range min(d.next.Load(), uint64(len(d.entries))) {
			entry := &d.entries[i]
			if entry.ready.Load() {
				rows = append(rows, entry.row)
			}
		}
		slices.SortFunc(rows, func(a, b claimWriteDiagnosticRow) int {
			if order := cmp.Compare(a.AtNS, b.AtNS); order != 0 {
				return order
			}
			return cmp.Compare(a.Observed, b.Observed)
		})
		for i := range rows {
			rows[i].Sequence = uint64(i + 1)
		}
		ledger := struct {
			Schema        int                       `json:"schema"`
			Parent        string                    `json:"parent"`
			Database      string                    `json:"database"`
			ProcessPID    int                       `json:"process_pid"`
			DroppedEvents uint64                    `json:"dropped_events"`
			Events        []claimWriteDiagnosticRow `json:"events"`
		}{1, d.parent, d.database, os.Getpid(), d.dropped.Load(), rows}
		body, err := json.Marshal(ledger)
		if err != nil {
			t.Logf("claim-write diagnostic encode error_type=%T", err)
			return
		}
		t.Logf("claim-write diagnostic ledger: %s", body)
		if outputs := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR"); outputs != "" {
			name := fmt.Sprintf("claim-write-diagnostic-%d.json", os.Getpid())
			if err := os.WriteFile(filepath.Join(outputs, name), body, 0o644); err != nil {
				t.Logf("claim-write diagnostic output error_type=%T", err)
			} else {
				t.Logf("claim-write diagnostic output: %s", name)
			}
		}
	})
	return d
}

func (d *claimWriteDiagnostic) configure(config *pgxpool.Config) {
	d.database = config.ConnConfig.Database
	if config.ConnConfig.Tracer == nil {
		config.ConnConfig.Tracer = d
	} else {
		config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer, d)
	}
}

func (d *claimWriteDiagnostic) leaf(t *testing.T) {
	d.observe(nil, nil, &claimWriteDiagnosticCall{test: t.Name(), operation: "leaf"}, "leaf", "leaf_start", nil, nil)
	t.Cleanup(func() { d.outcome(t, "leaf", "leaf_end") })
}

func (d *claimWriteDiagnostic) outcome(t *testing.T, operation, boundary string) {
	outcome := "passed"
	if t.Failed() {
		outcome = "failed"
	} else if t.Skipped() {
		outcome = "skipped"
	}
	call := &claimWriteDiagnosticCall{test: t.Name(), operation: operation, outcome: outcome}
	d.observe(nil, nil, call, operation, boundary, nil, nil)
}

func (d *claimWriteDiagnostic) beginCall(t *testing.T, ctx context.Context, operation string) *claimWriteDiagnosticCall {
	call := &claimWriteDiagnosticCall{test: t.Name(), operation: operation, ctx: ctx}
	d.active.Store(call)
	call.start = d.observe(ctx, nil, call, operation, "call_start", nil, nil)
	return call
}

func (d *claimWriteDiagnostic) endCall(call *claimWriteDiagnosticCall, err error) {
	d.observe(call.ctx, nil, call, call.operation, "call_end", err, call.start)
	d.active.CompareAndSwap(call, nil)
}

func (d *claimWriteDiagnostic) observe(ctx context.Context, conn *pgx.Conn, call *claimWriteDiagnosticCall, operation, boundary string, err error, start *claimWriteDiagnosticEntry) *claimWriteDiagnosticEntry {
	at := time.Now()
	index := d.next.Add(1) - 1
	if index >= uint64(len(d.entries)) {
		d.dropped.Add(1)
		return nil
	}
	entry := &d.entries[index]
	entry.at, entry.ctx, entry.conn, entry.call = at, ctx, conn, call
	row := claimWriteDiagnosticRow{Observed: index + 1, AtNS: at.Sub(d.started).Nanoseconds(), Test: d.parent,
		Operation: operation, Boundary: boundary, ContextState: "unavailable"}
	if call != nil {
		row.Test, row.Call, row.BackendPID = call.test, call.operation, call.pid.Load()
		row.Outcome = call.outcome
	}
	if conn != nil {
		row.BackendPID = conn.PgConn().PID()
	}
	if ctx != nil {
		row.ContextState = "active"
		switch ctx.Err() {
		case context.DeadlineExceeded:
			row.ContextState = "deadline_exceeded"
		case context.Canceled:
			row.ContextState = "canceled"
		case nil:
		default:
			row.ContextState = "other_error"
		}
		if deadline, ok := ctx.Deadline(); ok {
			row.HasDeadline = true
			row.DeadlineNS, row.RemainingNS = deadline.Sub(d.started).Nanoseconds(), deadline.Sub(at).Nanoseconds()
		}
	}
	if start != nil {
		row.StartObserved = start.row.Observed
		if start.row.Boundary == "batch_start" {
			row.BatchCumulativeNS = at.Sub(start.at).Nanoseconds()
		} else {
			row.ElapsedNS = at.Sub(start.at).Nanoseconds()
		}
	}
	if err != nil {
		row.ErrorType = reflect.TypeOf(err).String()
		var state interface{ SQLState() string }
		if errors.As(err, &state) {
			row.SQLState = state.SQLState()
		}
		row.ErrorDeadline, row.ErrorCanceled = errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled)
		var begun interface{ WriteBegun() bool }
		row.WriteBegun = errors.As(err, &begun) && begun.WriteBegun()
	}
	entry.row = row
	entry.ready.Store(true)
	return entry
}

func (d *claimWriteDiagnostic) last(boundary string, ctx context.Context, conn *pgx.Conn) *claimWriteDiagnosticEntry {
	for i := min(d.next.Load(), uint64(len(d.entries))); i > 0; i-- {
		entry := &d.entries[i-1]
		if entry.ready.Load() && entry.row.Boundary == boundary && (ctx == nil || entry.ctx == ctx) && (conn == nil || entry.conn == conn) {
			return entry
		}
	}
	return nil
}

func (d *claimWriteDiagnostic) lease(conn *pgx.Conn) *claimWriteDiagnosticCall {
	if conn != nil {
		if acquired := d.last("acquire_end", nil, conn); acquired != nil {
			return acquired.call
		}
	}
	return nil
}

func claimWriteDiagnosticOperation(sql string) string {
	switch {
	case strings.HasPrefix(sql, "with launched as (insert into claim_launches ("):
		return "claim_upsert"
	case strings.HasPrefix(sql, "begin"):
		return "begin"
	case sql == "select pg_current_xact_id()::text":
		return "transaction_id"
	case sql == "select pg_sleep($1)":
		return "sleep"
	case sql == "select state from claims where token = $1":
		return "state_read"
	case sql == "commit":
		return "commit"
	case sql == "rollback":
		return "rollback"
	default:
		return "other_query"
	}
}

func (d *claimWriteDiagnostic) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	d.observe(ctx, nil, d.active.Load(), "acquire", "acquire_start", nil, nil)
	return ctx
}

func (d *claimWriteDiagnostic) TraceAcquireEnd(ctx context.Context, _ *pgxpool.Pool, data pgxpool.TraceAcquireEndData) {
	start := d.last("acquire_start", ctx, nil)
	var call *claimWriteDiagnosticCall
	if start != nil {
		call = start.call
	}
	if call != nil && data.Conn != nil {
		call.pid.Store(data.Conn.PgConn().PID())
	}
	d.observe(ctx, data.Conn, call, "acquire", "acquire_end", data.Err, start)
}

func (d *claimWriteDiagnostic) TraceRelease(_ *pgxpool.Pool, data pgxpool.TraceReleaseData) {
	d.observe(nil, data.Conn, d.lease(data.Conn), "release", "release_start", nil, nil)
}

func (d *claimWriteDiagnostic) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	d.observe(ctx, conn, d.lease(conn), claimWriteDiagnosticOperation(data.SQL), "query_start", nil, nil)
	return ctx
}

func (d *claimWriteDiagnostic) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	start := d.last("query_start", ctx, conn)
	operation, call := "other_query", d.lease(conn)
	if start != nil {
		operation, call = start.row.Operation, start.call
	}
	d.observe(ctx, conn, call, operation, "query_end", data.Err, start)
}

func (d *claimWriteDiagnostic) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	operation := "other_batch"
	if len(data.Batch.QueuedQueries) != 0 && claimWriteDiagnosticOperation(data.Batch.QueuedQueries[0].SQL) == "begin" {
		operation = "opening_batch"
	}
	d.observe(ctx, conn, d.lease(conn), operation, "batch_start", nil, nil)
	return ctx
}

func (d *claimWriteDiagnostic) TraceBatchQuery(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	start := d.last("batch_start", ctx, conn)
	call := d.lease(conn)
	if start != nil {
		call = start.call
	}
	d.observe(ctx, conn, call, claimWriteDiagnosticOperation(data.SQL), "batch_result", data.Err, start)
}

func (d *claimWriteDiagnostic) TraceBatchEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchEndData) {
	start := d.last("batch_start", ctx, conn)
	operation, call := "other_batch", d.lease(conn)
	if start != nil {
		operation, call = start.row.Operation, start.call
	}
	d.observe(ctx, conn, call, operation, "batch_end", data.Err, start)
}
