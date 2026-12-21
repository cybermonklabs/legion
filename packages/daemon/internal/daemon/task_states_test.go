package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestTaskStatesSettleOnMissingRouteOrAcknowledgement(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		status      int
		body        string
		wantPending int
		retry       bool
		wantLog     string
	}{
		{"older router", 404, `{"code":"NO_ROUTE","error":"no route for PUT /api/v2/issues/LEGION-1/task-state-set"}`, 1, true, "waits for a Dispatch that serves the route"},
		{"bare 404", 404, `404 page not found`, 1, true, "404 page not found"},
		{"missing issue", 404, `{"code":"ISSUE_NOT_FOUND","error":"issue does not exist"}`, 0, false, "ISSUE_NOT_FOUND"},
		{"invalid snapshot", 400, `{"code":"INVALID_BODY","error":"invalid task state snapshot"}`, 0, false, "INVALID_BODY"},
		{"refused writer", 403, `{"code":"STEP_WRITER","error":"only a proven Legion daemon can publish task states"}`, 0, false, "STEP_WRITER"},
		{"superseded", 200, `{"plan_generation":2,"seq":1,"superseded":true}`, 0, false, ""},
		{"missing acknowledgement", 200, `{}`, 1, false, ""},
		{"wrong acknowledgement then exact retry", 200, `{"plan_generation":1,"seq":1,"superseded":false}`, 1, true, ""},
		{"retryable server failure", 503, `{"error":"try again"}`, 1, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			pool := isolatedOutboxPool(t)
			var logs bytes.Buffer
			const kind record.OutboxKind = "task_states"
			now := time.Now
			var requests atomic.Int32
			var rowID int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				attempt := requests.Add(1)
				if r.Method != http.MethodPut || r.URL.Path != "/api/v2/issues/LEGION-1/task-state-set" {
					t.Errorf("request = %s %s", r.Method, r.URL.Path)
				}
				var body struct {
					record.TaskStates
					Seq int64 `json:"seq"`
				}
				var tasks []map[string]string
				err := json.NewDecoder(r.Body).Decode(&body)
				tasksErr := json.Unmarshal(body.Tasks, &tasks)
				if err != nil || tasksErr != nil || body.Generation != 1 || body.Seq != rowID ||
					len(tasks) != 1 || tasks[0]["task_id"] != "default" || tasks[0]["state"] != "running" {
					t.Errorf("snapshot = generation %d seq %d tasks %s, errors %v and %v", body.Generation, body.Seq, body.Tasks, err, tasksErr)
				}
				w.Header().Set("Content-Type", "application/json")
				if tc.retry && attempt == 2 {
					fmt.Fprintf(w, `{"plan_generation":1,"seq":%d,"superseded":false}`, rowID)
					return
				}
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			}))
			t.Cleanup(server.Close)
			records := record.NewStore()
			runner := &outbox{pool: pool, records: records, dispatch: dispatch.New(server.URL, nil), dispatchProject: "LEGION",
				now: now, log: slog.New(slog.NewTextHandler(&logs, nil))}
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, `select nextval(pg_get_serial_sequence('outbox','id'))`); err != nil {
					return err
				}
				var err error
				rowID, err = records.EnqueueID(ctx, tx, record.OutboxRow{Kind: kind, Issue: "LEGION-1", NextAt: now(),
					Payload: json.RawMessage(`{"plan_generation":1,"tasks":[{"task_id":"default","state":"running"}]}`)})
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if drained, _ := runner.drain(ctx, "LEGION-1", []record.OutboxKind{kind}); !drained {
				t.Fatalf("lane did not drain: %s", logs.String())
			}
			var pending int
			if err := pool.QueryRow(ctx, "select count(*) from outbox where kind = $1", string(kind)).Scan(&pending); err != nil {
				t.Fatal(err)
			}
			if n := requests.Load(); pending != tc.wantPending || n != 1 || tc.wantLog != "" && !strings.Contains(logs.String(), tc.wantLog) {
				t.Fatalf("pending=%d (want %d), requests=%d (want 1), logs: %s", pending, tc.wantPending, n, logs.String())
			}
			if tc.retry {
				if _, err := pool.Exec(ctx, "update outbox set next_at = now() where id = $1", rowID); err != nil {
					t.Fatal(err)
				}
				if drained, _ := runner.drain(ctx, "LEGION-1", []record.OutboxKind{kind}); !drained {
					t.Fatalf("retry did not drain: %s", logs.String())
				}
				if err := pool.QueryRow(ctx, "select count(*) from outbox where id = $1", rowID).Scan(&pending); err != nil {
					t.Fatal(err)
				}
				if pending != 0 || requests.Load() != 2 {
					t.Fatalf("exact acknowledgement left %d rows after %d attempts", pending, requests.Load())
				}
			}
		})
	}
}
