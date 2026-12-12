package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A failed-forward report can arrive before the successful HTTP body, or after that answer
// while the row still awaits its finish. Neither ordering may become a durable delivery.
func TestAFailedForwardBeforeThePublishAnswerCannotBecomeADelivery(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		beforeFinish bool
		duringFinish bool
		retired      bool
		resends      int
	}{
		{name: "before_http_answer_active"},
		{name: "before_http_answer_retired", retired: true, resends: 6},
		{name: "before_row_finish_active", beforeFinish: true},
		{name: "before_row_finish_retired", beforeFinish: true, retired: true, resends: 6},
		{name: "retained_copy_before_http_answer", resends: 6},
		{name: "retained_copy_before_row_finish", beforeFinish: true, resends: 6},
		{name: "between_the_outcome_and_row_deletion", duringFinish: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			var rig *noReaderReholdRig
			var reported atomic.Bool
			var report func() error
			reportResult := make(chan error, 1)
			architect := architectTopic(t, "LEGION-1")
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/roles/") {
					_, _ = w.Write([]byte(`{"holder":"ses_arch","holder_state":"live"}`))
					return
				}
				if r.Method != http.MethodPost || r.URL.Path != "/v1/messages/publish" {
					http.Error(w, "unexpected listener route", http.StatusNotFound)
					return
				}
				var body struct {
					Topic   string `json:"topic"`
					Payload string `json:"payload"`
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				var notice record.Notice
				if err := json.Unmarshal([]byte(body.Payload), &notice); err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				if !tc.beforeFinish && !tc.duringFinish && body.Topic == architect && notice.Kind == record.WorkspaceNoReaderNotice &&
					notice.Resends == tc.resends && reported.CompareAndSwap(false, true) {
					w.WriteHeader(http.StatusOK)
					w.(http.Flusher).Flush()
					reportResult <- report()
				}
				_, _ = w.Write([]byte(`{"event_id":"tester-publish","holder":"ses_arch","holder_state":"live"}`))
			}))
			defer listener.Close()
			rig = newNoReaderReholdRig(t, false, notify.New(listener.URL, ""))
			failure := rig.report(t, "evt-before-row-finish", tc.resends)
			token := mustClaimToken(t, "LEGION-1", claim.RoleArchitect)
			machine, ok := rig.runner.supervisor.supervisedMachine(token)
			if !ok {
				t.Fatal("the architect claim is not supervised")
			}
			exceptions := rig.runner
			var reportPID uint32
			if tc.duringFinish {
				config, err := store.PoolConfig(rig.pool.Config().ConnString())
				if err != nil {
					t.Fatal(err)
				}
				config.MaxConns = 1
				raw, err := pgxpool.NewWithConfig(ctx, config)
				if err != nil {
					t.Fatal(err)
				}
				reportPool := store.NewPool(raw)
				defer reportPool.Close()
				if err := reportPool.QueryRow(ctx, "select pg_backend_pid()").Scan(&reportPID); err != nil {
					t.Fatal(err)
				}
				exceptions = &outbox{log: rig.runner.log, pool: reportPool, records: rig.records,
					supervisor: rig.runner.supervisor, project: rig.runner.project,
					dispatchProject: rig.runner.dispatchProject, now: rig.runner.now}
			}
			report = func() error {
				if tc.retired {
					if err := machine.Handle(ctx, supervise.RequestTreeClose{Claim: token}); err != nil {
						return err
					}
					machine.Wait()
					if state := machine.Claim().State; state != supervise.StateRetired {
						return fmt.Errorf("the architect is %s after its tree closed, want retired", state)
					}
				}
				return exceptions.rehold(ctx, failure)
			}
			if tc.resends != 0 {
				enqueueOutbox(t, rig.pool, rig.records, mustOutboxRow(t, "LEGION-1", rig.copyOf(tc.resends), rig.clock))
			}
			if tc.beforeFinish {
				rig.runner.failFinish = func(row record.OutboxRow) error {
					if row.Kind != record.OutboxKindNotice {
						return nil
					}
					payload, err := record.DecodeOutboxPayload(row)
					if err != nil {
						return err
					}
					notice := payload.(record.Notice)
					if notice.Kind == record.WorkspaceNoReaderNotice && notice.Resends == tc.resends &&
						reported.CompareAndSwap(false, true) {
						reportResult <- report()
					}
					return nil
				}
			}
			if tc.duringFinish {
				rig.runner.records = &noReaderFinishGate{Store: rig.records, before: func(ctx context.Context, tx pgx.Tx, id int64) {
					if id != rig.row || !reported.CompareAndSwap(false, true) {
						return
					}
					go func() { reportResult <- report() }()
					testwait.Eventually(t, "the report to wait behind the outcome transaction before row deletion", func() bool {
						var waiting bool
						err := rig.pool.QueryRow(ctx, `select $1 = any(pg_blocking_pids($2))`,
							tx.Conn().PgConn().PID(), reportPID).Scan(&waiting)
						if err != nil {
							t.Fatalf("read the report's lock wait: %v", err)
						}
						return waiting
					})
				}}
			}
			if err := rig.runner.RunOnce(ctx); err != nil {
				t.Fatalf("run the real HTTP publish: %v", err)
			}
			if !reported.Load() {
				t.Fatal("the failed-forward report was never emitted")
			}
			if err := testwait.Receive(t, "the failed-forward report to finish", reportResult); err != nil {
				t.Fatalf("process the failed-forward report: %v", err)
			}

			records := httptest.NewServer(api.NewServer("127.0.0.1", 0, api.Options{
				Pool: rig.pool, Project: "legion", DispatchProject: "LEGION", Log: quietLogger(),
			}).Handler)
			defer records.Close()
			readNotice := func() api.NoReaderNoticeView {
				t.Helper()
				response, err := http.Get(records.URL + "/legion/v1/issues/pod-release-records?issue=LEGION-1")
				if err != nil {
					t.Fatal(err)
				}
				defer response.Body.Close()
				if response.StatusCode != http.StatusOK {
					t.Fatalf("records HTTP status %d", response.StatusCode)
				}
				var view api.PodReleaseRecordsView
				if err := json.NewDecoder(response.Body).Decode(&view); err != nil {
					t.Fatal(err)
				}
				if len(view.Observations) != 1 {
					t.Fatalf("records contain %d observations, want one", len(view.Observations))
				}
				return view.Observations[0].ArchitectNotice
			}
			got := readNotice()
			if got.DeliveredAt != nil || got.Outcome == store.NoReaderDelivered {
				t.Fatalf("failed forward became a delivery after its HTTP answer: %+v", got)
			}
			if tc.retired {
				if got.Queued || !strings.Contains(got.Outcome, "not delivered:") {
					t.Fatalf("a failed forward to the retired architect must end undelivered, got %+v", got)
				}
				return
			}
			if !got.Queued || got.Outcome != "" {
				t.Fatalf("the failed publish must remain queued with no delivered outcome, got %+v", got)
			}
			id := rig.row
			wantCopies := 0
			if tc.resends != 0 || tc.duringFinish {
				id = oneCopyOfNotice(t, rig.pool, rig.row).id
				wantCopies = 1
			}
			if copies := rig.copies(t); copies != wantCopies {
				t.Fatalf("the failed publish left %d copies, want %d and no additional copy", copies, wantCopies)
			}
			if err := rig.runner.rehold(ctx, failure); err != nil {
				t.Fatalf("repeat the report while the same row waits: %v", err)
			}
			rig.clock, _, _, _ = rowWait(t, rig.pool, id)
			if err := rig.runner.RunOnce(ctx); err != nil {
				t.Fatalf("retry the same row through HTTP: %v", err)
			}
			if got := readNotice(); got.Queued || got.Outcome != store.NoReaderDelivered ||
				got.DeliveredAt == nil || !got.DeliveredAt.Equal(rig.clock) {
				t.Fatalf("the later successful lease must record its delivery, got %+v", got)
			}
		})
	}
}

// noReaderFinishGate pauses only the real store's delete. The outcome has been written in the
// same uncommitted transaction; the report must wait on its serializer, then see the row gone.
type noReaderFinishGate struct {
	record.Store
	before func(context.Context, pgx.Tx, int64)
}

func (gate *noReaderFinishGate) FinishLeasedOutbox(ctx context.Context, tx pgx.Tx, id int64, lease string) error {
	gate.before(ctx, tx, id)
	return gate.Store.FinishLeasedOutbox(ctx, tx, id, lease)
}
