package daemon

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch/dispatchtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestPostCommentSendsTheRowsKeyOnEveryTry(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var keys []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(dispatchtest.RawPage([]byte("[]")))
			return
		}
		key := r.Header.Get("Idempotency-Key")
		mu.Lock()
		keys = append(keys, key)
		first := len(keys) == 1
		mu.Unlock()
		if first {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Idempotency-Key", key)
		w.WriteHeader(http.StatusCreated)
	}))
	defer server.Close()

	payload := record.MessagePost{Body: "A durable message"}
	row := record.OutboxRow{ID: 42, Issue: "LEGION-1", CreatedAt: time.Now()}
	runner := &outbox{dispatchProject: "LEGION", dispatch: dispatch.New(server.URL, api.DaemonAPIVersion(), server.Client().Transport), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	if err := runner.message(context.Background(), row, payload); err == nil {
		t.Fatal("the first post unexpectedly succeeded")
	}
	if err := runner.message(context.Background(), row, payload); err != nil {
		t.Fatalf("retry: %v", err)
	}
	row.ID++
	if err := runner.message(context.Background(), row, payload); err != nil {
		t.Fatalf("another row: %v", err)
	}
	runner.dispatchProject = "OTHR"
	if err := runner.message(context.Background(), row, payload); err != nil {
		t.Fatalf("another project: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	want := []string{"legion-LEGION-outbox-42", "legion-LEGION-outbox-42", "legion-LEGION-outbox-43", "legion-OTHR-outbox-43"}
	if fmt.Sprint(keys) != fmt.Sprint(want) {
		t.Fatalf("post keys = %q, want %q", keys, want)
	}
}

func TestMessageKeyAnswersSettleOnlyWhenTheySaySo(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name               string
		status             int
		code, message      string
		echo               bool
		wantNil, permanent bool
	}{
		{name: "committed", status: 409, code: "KEY_COMMITTED", echo: true, wantNil: true},
		{name: "committed without echo", status: 409, code: "KEY_COMMITTED"},
		{name: "in flight", status: 409, code: "KEY_IN_FLIGHT", echo: true},
		{name: "reused", status: 422, code: "KEY_REUSED", echo: true},
		{name: "route absent", status: 404, code: "NO_ROUTE", message: "no route for POST /api/v2/issues/LEGION-1/notice-comments"},
		{name: "handler not found", status: 404, code: "ISSUE_NOT_FOUND", message: "issue not found", permanent: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					_, _ = w.Write(dispatchtest.RawPage([]byte("[]")))
					return
				}
				if tc.echo {
					w.Header().Set("Idempotency-Key", r.Header.Get("Idempotency-Key"))
				}
				w.WriteHeader(tc.status)
				_, _ = fmt.Fprintf(w, `{"code":%q,"error":%q}`, tc.code, tc.message)
			}))
			defer server.Close()
			row := record.OutboxRow{ID: 42, Issue: "LEGION-1", Kind: record.OutboxKindDispatchMessage, CreatedAt: time.Now()}
			runner := &outbox{dispatchProject: "LEGION", dispatch: dispatch.New(server.URL, api.DaemonAPIVersion(), server.Client().Transport), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
			err := runner.message(context.Background(), row, record.MessagePost{Body: "message"})
			if (err == nil) != tc.wantNil || permanentRefusal(row, err) != tc.permanent {
				t.Fatalf("message error = %v, permanent = %v; want nil=%v permanent=%v", err, permanentRefusal(row, err), tc.wantNil, tc.permanent)
			}
		})
	}
}
