//go:build testhooks

package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAKeyedWriteBatchRunsTheCommitMark(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		after      func(context.Context, pgx.Tx) error
		roundTrips int
		writes     []int32
	}{
		{name: "commit follows the batch", roundTrips: 2, writes: []int32{1}},
		{name: "Exec", roundTrips: 4, writes: []int32{1}, after: func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, "select 1")
			return err
		}},
		{name: "Query", roundTrips: 4, writes: []int32{1}, after: func(ctx context.Context, tx pgx.Tx) error {
			rows, err := tx.Query(ctx, "select 1")
			if err != nil {
				return err
			}
			rows.Close()
			return rows.Err()
		}},
		{name: "QueryRow", roundTrips: 4, writes: []int32{1}, after: func(ctx context.Context, tx pgx.Tx) error {
			return tx.QueryRow(ctx, "select 1").Scan(new(int))
		}},
		{name: "SendBatch", roundTrips: 4, writes: []int32{1}, after: func(ctx context.Context, tx pgx.Tx) error {
			var batch pgx.Batch
			batch.Queue("select 1")
			return tx.SendBatch(ctx, &batch).Close()
		}},
		{name: "CopyFrom", roundTrips: 3, writes: []int32{1, 2}, after: func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.CopyFrom(ctx, pgx.Identifier{"keyed_rig_writes"}, []string{"run"}, pgx.CopyFromRows([][]any{{2}}))
			return err
		}},
		{name: "RunWrite", roundTrips: 4, writes: []int32{1, 2}, after: func(ctx context.Context, tx pgx.Tx) error {
			return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
				b.Queue("", "insert into keyed_rig_writes values (2)")
				return nil
			})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			trace := &expertPressRequestTrace{}
			rig := newKeyedBatchRig(t, func(ctx context.Context, tx pgx.Tx, run int32) error {
				ctx = context.WithValue(ctx, expertPressTraceKey{}, trace)
				if err := runKeyedProbeBatch(ctx, tx, run); err != nil {
					return err
				}
				if tc.after != nil {
					if err := tc.after(ctx, tx); err != nil {
						return err
					}
				}
				return tx.Commit(ctx)
			})
			handler := accesslog.Handler(keyedRigPattern, rig.handler, nil)
			response := keyedRequest(t, handler, http.MethodPost, "/test/a/writes", nil, "alice", "batch")
			if response.Code != http.StatusCreated || !committedAt(t, rig.database, "batch") {
				t.Fatalf("keyed batch: status=%d body=%s, want 201 and a committed mark", response.Code, response.Body.String())
			}
			roundTrips := trace.roundTrips()
			var marks []expertPressSpanKind
			for _, event := range trace.events {
				if strings.HasPrefix(strings.TrimSpace(event.sql), "with wrote as (") {
					marks = append(marks, event.kind)
				}
			}
			want := []expertPressSpanKind{"db_batch_statement_cumulative"}
			if tc.after != nil {
				want = append(want, expertPressQuery)
			}
			if !slices.Equal(marks, want) {
				t.Errorf("mark statements = %v, want %v", marks, want)
			}
			if roundTrips != tc.roundTrips {
				t.Errorf("traced round trips after BEGIN = %d, want %d", roundTrips, tc.roundTrips)
			}
			if writes := rig.writes(t); !slices.Equal(writes, tc.writes) {
				t.Errorf("stored writes = %v, want %v", writes, tc.writes)
			}
		})
	}
}

func TestAKeyedWriteBatchRefusesATakeoverBeforeCommit(t *testing.T) {
	t.Parallel()
	holding := make(chan struct{})
	release, releaseOnce := heldUntilReleased(t)
	batchErrors := make(chan error, 1)
	rig := newKeyedBatchRig(t, func(ctx context.Context, tx pgx.Tx, run int32) error {
		if run == 1 {
			close(holding)
			<-release
		}
		err := runKeyedProbeBatch(ctx, tx, run)
		if run == 1 {
			batchErrors <- err
		}
		if err != nil {
			return err
		}
		return tx.Commit(ctx)
	})
	rig.server.requestKeyRenewal = pastTheRun
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- rig.send(t, "a", nil, "alice", "batch-takeover") }()
	testwait.Receive(t, "the first attempt to open its transaction", holding)
	if _, err := rig.database.Pool.Exec(t.Context(), `update request_keys set leased_at = now() - interval '2 minutes'`); err != nil {
		t.Fatalf("lapse the lease: %v", err)
	}
	if takeover := rig.send(t, "a", nil, "alice", "batch-takeover"); takeover.Code != http.StatusCreated ||
		!strings.Contains(takeover.Body.String(), `"run":2`) {
		t.Fatalf("takeover: status=%d body=%s, want run 2 to succeed", takeover.Code, takeover.Body.String())
	}
	releaseOnce()
	if err := testwait.Receive(t, "the old holder's batch result", batchErrors); !errors.Is(err, errRequestKeyTakenOver) {
		t.Errorf("old holder's write batch returned %v, want %v", err, errRequestKeyTakenOver)
	}
	old := awaitResponse(t, answered)
	if code, _ := refusalOf(t, old); old.Code != http.StatusConflict || code != contracts.IdempotencyKeyInFlight {
		t.Errorf("old holder's answer: status=%d body=%s, want 409 %s", old.Code, old.Body.String(), contracts.IdempotencyKeyInFlight)
	}
	if writes := rig.writes(t); !slices.Equal(writes, []int32{2}) || !committedAt(t, rig.database, "batch-takeover") {
		t.Fatalf("stored writes = %v, want only run 2 and its committed mark", writes)
	}
}

func newKeyedBatchRig(t *testing.T, write func(context.Context, pgx.Tx, int32) error) *keyedRig {
	t.Helper()
	var rig *keyedRig
	rig = newKeyedRigWith(t, testServerOptions{tracer: expertPressTracer{}}, keyedRigPattern,
		func(run int32, w http.ResponseWriter, r *http.Request) {
			ctx := r.Context()
			err := func() error {
				tx, err := rig.database.Pool.Begin(ctx)
				if err != nil {
					return err
				}
				defer tx.Rollback(ctx)
				return write(ctx, tx, run)
			}()
			if err != nil {
				rig.server.writeHandlerError(w, r, err)
				return
			}
			answerRun(run, w, r)
		})
	if _, err := rig.database.Pool.Exec(t.Context(), `create table keyed_rig_writes (run integer not null)`); err != nil {
		t.Fatalf("create the rig's table: %v", err)
	}
	return rig
}

func runKeyedProbeBatch(ctx context.Context, tx pgx.Tx, run int32) error {
	return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		b.QueueLast("probe write", run, func(values []any) (string, string, []any) {
			return "", "insert into keyed_rig_writes values ($1)", values
		})
		return nil
	})
}
