package daemon

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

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
		{5, "LEGION", "tick", store.PublishedControllerNoticeRetention + time.Minute},
	} {
		// Keep the expired control in the database when staging it. Sorting the fixture
		// writes by id means no later retention prune can remove this last row.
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
		t.Fatalf("withdrawals = %+v; want two attempts for the tick and no third after success", requests)
	}
	for _, req := range requests {
		if req.Role != string(claim.ControllerToken("legion")) || !slices.Equal(req.Keys, []string{keyOf(1)}) {
			t.Fatalf("withdrawal = %+v; want only this project's retained tick (%s)", req, keyOf(1))
		}
	}
}
