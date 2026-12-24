package daemon

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestAPersonAskRetriesTheSameDispatchWrite(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	var firstKey atomic.Value
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v2/issues/LEGION-17/asks" {
			t.Errorf("request = %s %s, want POST to the issue's v2 asks", r.Method, r.URL.Path)
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode ask: %v", err)
		}
		want := map[string]any{
			"question": "Is this a defect to fix?", "urgency": "med",
			"options": []any{map[string]any{"label": "Fix in a new issue"}, map[string]any{"label": "Not a defect"}},
			"actor":   map[string]any{"kind": "session", "id": "legion-daemon:LEGION"},
		}
		if !reflect.DeepEqual(body, want) {
			t.Errorf("ask = %#v, want %#v without an explicit recipient", body, want)
		}
		key := r.Header.Get(dispatch.IdempotencyKeyHeader)
		if key == "" || len(key) > dispatch.IdempotencyKeyMax {
			t.Errorf("request key = %q, want a nonempty key within Dispatch's bound", key)
		}
		w.Header().Set(dispatch.IdempotencyKeyHeader, key)
		w.Header().Set("Content-Type", "application/json")
		switch calls.Add(1) {
		case 1:
			firstKey.Store(key)
			w.WriteHeader(http.StatusConflict)
			_, _ = io.WriteString(w, `{"code":"KEY_IN_FLIGHT","error":"The write is still running."}`)
		case 2:
			if key != firstKey.Load() {
				t.Errorf("retry key = %q, first key = %q", key, firstKey.Load())
			}
			w.WriteHeader(http.StatusConflict)
			_, _ = io.WriteString(w, `{"code":"KEY_COMMITTED","error":"The write committed."}`)
		case 3:
			if key == firstKey.Load() {
				t.Errorf("another episode used first key %q", key)
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"id":"3e58cbd3-d03a-4a7e-a02f-a368968e7878"}`)
		default:
			t.Error("unexpected fourth write")
		}
	}))
	defer server.Close()
	client := dispatch.New(server.URL, api.DaemonAPIVersion(), dispatch.BearerTransport("fixture-token", nil))
	ctx := context.Background()
	runner := outbox{dispatch: client}
	row := record.OutboxRow{ID: 1, Issue: "LEGION-17", Kind: "person_ask",
		Payload: []byte(`{"question":"Is this a defect to fix?","options":["Fix in a new issue","Not a defect"],"urgency":"med","episode":"closed-check-failed:1"}`)}
	if err := runner.run(ctx, row); dispatch.VerdictOf(err) != dispatch.Unsettled || calls.Load() != 1 {
		t.Fatalf("first attempt: %v, requests = %d; want one unsettled Dispatch write", err, calls.Load())
	}
	row.ID++
	if err := runner.run(ctx, row); err != nil {
		t.Fatalf("retry after commit: %v, want success", err)
	}
	row.Payload = []byte(`{"question":"Is this a defect to fix?","options":["Fix in a new issue","Not a defect"],"urgency":"med","episode":"closed-check-failed:2"}`)
	if err := runner.run(ctx, row); err != nil || calls.Load() != 3 {
		t.Fatalf("next episode: %v, requests = %d; want third request and success", err, calls.Load())
	}
}
