package daemon

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestWorkflowShutdownDuringHeldControllerTodoSettlement(t *testing.T) {
	t.Parallel()
	pool, err := pgxpool.New(t.Context(), "postgres://127.0.0.1:1/unused")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	w := &workflowRuntime{outbox: &outbox{pool: store.NewPool(pool), dispatchProject: "LEGION"}}
	t.Run("shutdown is clean", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if err := w.run(ctx); err != nil {
			t.Fatalf("shutdown during held controller todo settlement returned %v", err)
		}
	})
	t.Run("store failure is reported", func(t *testing.T) {
		pool.Close()
		err := w.run(t.Context())
		if err == nil || !strings.Contains(err.Error(), "settle old held controller todo rows: closed pool") {
			t.Fatalf("settlement error = %v; want the closed pool error", err)
		}
	})
}

func TestTheDaemonWithdrawsRetainedNoticesOfKindsItsBuildRetires(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	now := time.Now().UTC()
	keyOf := func(id int64) string { return record.OutboxPublishKey(id, now.Add(-time.Minute)) }
	for _, fixture := range []struct {
		id      int64
		project string
		kind    record.NoticeKind
		age     time.Duration
	}{
		{1, "LEGION", "tick", time.Minute},
		{2, "LEGION", "architect-stalled", time.Minute},
		{3, "LEGION", "tree-stalled", time.Minute},
		{4, "OTHER", "tick", time.Minute},
		{6, "LEGION", "provider-errors", time.Minute},
		{5, "LEGION", "tick", store.PublishedControllerNoticeRetention + time.Minute},
	} {
		payload, err := json.Marshal(markedNotice{Notice: record.Notice{Kind: fixture.kind}, Origin: "daemon", Key: keyOf(fixture.id)})
		if err != nil {
			t.Fatal(err)
		}
		if err := store.RetainControllerNotice(ctx, pool, fixture.project, fixture.id, fixture.project+"-1", payload, now.Add(-fixture.age)); err != nil {
			t.Fatal(err)
		}
	}
	type request struct {
		Role string   `json:"role"`
		Keys []string `json:"keys"`
	}
	var mu sync.Mutex
	var requests []request
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/messages/withdraw" {
			t.Errorf("listener got %s %s; want POST /v1/messages/withdraw", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		var body request
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode withdrawal: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		requests = append(requests, body)
		deny := len(requests) == 1
		mu.Unlock()
		if deny {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(listener.Close)
	out := &outbox{pool: pool, records: record.NewStore(), project: "legion", dispatchProject: "LEGION",
		notices: notify.NewWithBrokerTransport(listener.URL, http.DefaultTransport), now: func() time.Time { return now }, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	for range 3 {
		if err := out.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(requests) != 2 {
		t.Fatalf("withdrawals = %+v; want two attempts for the retired notices and no third after success", requests)
	}
	want := []string{keyOf(1), keyOf(2), keyOf(6)}
	for _, req := range requests {
		if req.Role != string(claim.ControllerToken("legion")) || !slices.Equal(req.Keys, want) {
			t.Fatalf("withdrawal = %+v; want only this project's retained notices %v", req, want)
		}
	}
}

func TestAWithdrawalWaitingOnTheListenerDoesNotStopOutboxRecovery(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	clock := microClock()
	hold := newGate()
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages/withdraw" {
			t.Errorf("listener got %s; want /v1/messages/withdraw", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		hold.enter()
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(listener.Close)
	records := record.NewStore()
	client := &blockingDispatch{issue: dispatch.Issue{Key: "LEGION-208", Status: "todo"}}
	runner := &outbox{pool: pool, records: records, project: "legion", dispatchProject: "LEGION", dispatch: client,
		notices: notify.NewWithBrokerTransport(listener.URL, http.DefaultTransport), log: quietLogger(),
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: clock.Now}
	runLanes(t, runner, clock, hold.open)
	const publication = 100
	key := record.OutboxPublishKey(publication, clock.Now())
	payload, err := json.Marshal(markedNotice{Notice: record.Notice{Kind: record.TickNotice}, Origin: "daemon", Key: key})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.RetainControllerNotice(ctx, pool, "LEGION", publication, "LEGION", payload, clock.Now()); err != nil {
		t.Fatal(err)
	}
	if got := clock.fire(runner.sweepInterval()); got != 1 {
		t.Fatalf("first recovery sweep fired %d timers; want one", got)
	}
	testwait.Eventually(t, "the listener received the withdrawal", func() bool { return hold.entries() == 1 })
	pending, err := store.PendingControllerWithdrawals(ctx, pool, "LEGION", []string{"tick"}, clock.Now(), 10)
	if err != nil || !slices.Equal(pending, []string{key}) {
		t.Fatalf("before HTTP answered, pending withdrawals = %v, %v; want %s", pending, err, key)
	}
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-208", record.OrdinaryStatusWrite("in_progress", "todo", ""), clock.Now()))
	if !testwait.Holds(3*time.Second, 10*time.Millisecond, func() bool {
		live, _ := clock.armed(runner.sweepInterval())
		return live == 1
	}) {
		t.Fatal("the next recovery sweep was not armed while withdrawal waited")
	}
	fireSweep(t, clock)
	testwait.Eventually(t, "the missed status write recovered before withdrawal finished", func() bool {
		return client.count() == 1 && outboxRows(t, pool) == 0
	})
	hold.open()
	testwait.Eventually(t, "the successful withdrawal is recorded", func() bool {
		pending, err := store.PendingControllerWithdrawals(ctx, pool, "LEGION", []string{"tick"}, clock.Now(), 10)
		return err == nil && len(pending) == 0
	})
}
