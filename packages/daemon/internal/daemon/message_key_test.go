package daemon

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestPostMessageSendsTheRowsKeyOnEveryTry(t *testing.T) {
	var keys []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, "[]")
			return
		}
		key := r.Header.Get("Idempotency-Key")
		keys = append(keys, key)
		if len(keys) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Idempotency-Key", key)
		w.WriteHeader(http.StatusCreated)
	}))
	defer server.Close()

	payload := record.MessagePost{Body: "A durable message"}
	row := record.OutboxRow{ID: 42, Issue: "LEGION-1", CreatedAt: time.Now()}
	runner := &outbox{dispatchProject: "LEGION", dispatch: dispatch.New(server.URL, nil)}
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
	want := []string{"legion-LEGION-outbox-42", "legion-LEGION-outbox-42", "legion-LEGION-outbox-43", "legion-OTHR-outbox-43"}
	if fmt.Sprint(keys) != fmt.Sprint(want) {
		t.Fatalf("post keys = %q, want %q", keys, want)
	}
}
