package dispatch

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync/atomic"
	"testing"
)

func TestTakeOverUsesTheSeparateKeyedRoute(t *testing.T) {
	t.Parallel()
	const op = "840d71c8-24e5-49ba-bfe0-cb361505930a"
	for _, supported := range []bool{true, false} {
		name := "receipt_after_a_later_parent_move"
		if !supported {
			name = "no_route_no_fallback"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var sent atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				sent.Add(1)
				if r.Method != http.MethodPost || r.URL.Path != "/api/v2/issues/LEGION-208/takeovers" || r.Header.Get(IdempotencyKeyHeader) != op {
					t.Errorf("takeover request = %s %s under key %q", r.Method, r.URL.Path, r.Header.Get(IdempotencyKeyHeader))
				}
				var got, want map[string]any
				_ = json.Unmarshal([]byte(`{"tree":"LEGION-209","parent":"LEGION-209","session":"new-manager","operation":"`+op+`","expected_revision":0,"acknowledged":["old-manager"],"include_children":true,"block_id":"task-block"}`), &want)
				if err := json.NewDecoder(r.Body).Decode(&got); err != nil || !reflect.DeepEqual(got, want) {
					t.Errorf("takeover body = %v, %v; want %v", got, err, want)
				}
				w.Header().Set("Content-Type", "application/json")
				if !supported {
					w.WriteHeader(http.StatusNotFound)
					_, _ = io.WriteString(w, `{"code":"NO_ROUTE","error":"no route for POST /api/v2/issues/LEGION-208/takeovers"}`)
					return
				}
				w.Header().Set(IdempotencyKeyHeader, op)
				_, _ = io.WriteString(w, `{"issue":{"key":"LEGION-208","parent":"LEGION-212"},"taken_over":{"operation":"`+op+`","session":"new-manager","block_id":"task-block","tree":"LEGION-209","kind":"takeover","revision":1,"issues":["LEGION-208","LEGION-210"]},"changed":false}`)
			}))
			defer server.Close()
			client := New(server.URL, BearerTransport(dispatchToken, nil))
			answer, err := client.TakeOver(t.Context(), "LEGION-208", TakeOverRequest{Tree: "LEGION-209", Parent: new("LEGION-209"),
				Session: "new-manager", Operation: op, BlockID: "task-block", IncludeChildren: true, Acknowledged: []string{"old-manager"}})
			if count := sent.Load(); count != 1 {
				t.Fatalf("takeover sent %d HTTP requests, want one", count)
			}
			if !supported {
				if !NoRouteAtV2(err) {
					t.Fatalf("takeover on an older Dispatch = %v, want NO_ROUTE", err)
				}
				return
			}
			want := TakeInReceipt{Operation: op, Session: "new-manager", BlockID: "task-block", Tree: "LEGION-209", Kind: "takeover", Revision: 1, Issues: []string{"LEGION-208", "LEGION-210"}}
			if err != nil || !reflect.DeepEqual(answer.TakenOver, want) || answer.Changed || answer.Issue.Key != "LEGION-208" || answer.Issue.Parent == nil || *answer.Issue.Parent != "LEGION-212" {
				t.Fatalf("replayed takeover = %+v, %v; want stored receipt %+v and current issue", answer, err, want)
			}
		})
	}
}
