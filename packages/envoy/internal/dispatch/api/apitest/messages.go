//go:build testhooks

package apitest

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func CreateIssueMessage(t testing.TB, handler http.Handler, issueKey string, input map[string]any, login string) model.Message {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/messages", input, login)
	if response.Code != http.StatusCreated {
		t.Fatalf("create message: status=%d body=%s", response.Code, response.Body.String())
	}
	return DecodeBody[model.Message](t, response)
}

func BearerRequest(t *testing.T, handler http.Handler, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode bearer request: %v", err)
	}
	request := httptest.NewRequest(method, path, bytes.NewReader(data))
	request.Header.Set("Authorization", "Bearer agent-token")
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder
}

func SessionListener(t *testing.T, live *bool, sent *[]map[string]any) *httptest.Server {
	t.Helper()
	return httptest.NewServer(SessionListenerHandler(t, live, sent))
}

func SessionListenerHandler(t *testing.T, live *bool, sent *[]map[string]any) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
			if !*live {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":"no live session s1"}`))
				return
			}
			_, _ = w.Write([]byte(`{"session_id":"s1","title":"planner","dir":"/w/legion","machine_id":"m1","roles":[],"capabilities":["aside","btw","steer"],"last_seen":42}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			if !*live {
				_, _ = w.Write([]byte(`[]`))
				return
			}
			_, _ = w.Write([]byte(`[{"session_id":"s1","title":"planner","dir":"/w/legion","machine_id":"m1","roles":[],"capabilities":["aside","btw","steer"],"last_seen":42}]`))
		case r.Method == http.MethodPost && (r.URL.Path == "/v1/messages/send" || r.URL.Path == "/v1/messages/send/routine-v1"):
			if r.URL.Path == "/v1/messages/send/routine-v1" {
				w.Header().Set("Envoy-Routine-Delivery", "1")
			}
			var request map[string]any
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Errorf("decode listener send: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			*sent = append(*sent, request)
			_, _ = w.Write([]byte(`{"event_id":"envelope-1","recipient":"s1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"not found"}`))
		}
	}
}

type DeliveryReceipt struct {
	Attempt int
	State   string
}

func MessageDeliveryReceiptRows(t *testing.T, database *store.Store, messageID string) []DeliveryReceipt {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select (payload ->> 'attempt')::int, payload ->> 'state'
		from events
		where type = 'message.delivery' and payload ->> 'message_id' = $1
		order by id
	`, messageID)
	if err != nil {
		t.Fatalf("read delivery receipts: %v", err)
	}
	defer rows.Close()
	receipts := []DeliveryReceipt{}
	for rows.Next() {
		var receipt DeliveryReceipt
		if err := rows.Scan(&receipt.Attempt, &receipt.State); err != nil {
			t.Fatalf("scan delivery receipt: %v", err)
		}
		receipts = append(receipts, receipt)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read delivery receipts: %v", err)
	}
	return receipts
}

func MessageDeliveryReceipts(t *testing.T, database *store.Store, messageID string, attempt int) string {
	t.Helper()
	var receipts string
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(string_agg(
			(payload ->> 'state') || '/' || coalesce(payload ->> 'error', ''), ' | ' order by id
		), '')
		from events
		where type = 'message.delivery' and payload ->> 'message_id' = $1 and (payload ->> 'attempt')::int = $2
	`, messageID, attempt).Scan(&receipts); err != nil {
		t.Fatalf("read delivery receipts: %v", err)
	}
	return receipts
}
