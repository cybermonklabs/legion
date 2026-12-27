package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestConversationChangesWakeOtherReadersOnce(t *testing.T) {
	t.Parallel()
	r := newSettleRig(t)
	source := conversationSource(t, r, true)
	key := r.issue.Key
	published, unsubscribe := r.deps.Events.Subscribe()
	defer unsubscribe()
	const editedText = "The second writer kept eleven rows."
	var events int
	want := func(change bool) {
		t.Helper()
		if change {
			events++
		}
		var count int
		var newest int64
		err := r.database.Pool.QueryRow(t.Context(), `select count(*),coalesce(max(id),0) from events
			where issue_key=$1 and type='issue.updated' and payload->'changed'='["nodes"]'::jsonb`, key).Scan(&count, &newest)
		if err != nil || count != events {
			t.Fatalf("saved node refreshes: got %d, want %d, err=%v", count, events, err)
		}
		if !change {
			return
		}
		for {
			event := testwait.Receive(t, "the committed issue.updated on the live stream", published)
			if event.Type == "" {
				t.Fatal("the live subscription closed without a refresh")
			}
			if event.Type != "issue.updated" || event.IssueKey == nil || *event.IssueKey != key {
				continue
			}
			data, err := json.Marshal(event.Payload)
			var payload model.IssueEventPayload
			if err != nil || json.Unmarshal(data, &payload) != nil || event.Notify || event.ID != newest || payload.Key != key || !slices.Equal(payload.Changed, []string{"nodes"}) || strings.Contains(string(data), editedText) || strings.Contains(string(data), source) {
				t.Fatalf("wrong live refresh %d (want %d), notify=%t payload=%s", event.ID, newest, event.Notify, data)
			}
			return
		}
	}
	post := func(body map[string]any, requestKey string) *httptest.ResponseRecorder {
		t.Helper()
		request := newDispatchRequest(t, http.MethodPost, "/api/v2/issues/"+key+"/node-operations", body, "bob")
		request.Header.Set("Idempotency-Key", requestKey)
		return r.serve(request)
	}
	batch := map[string]any{"ops": []any{requirementFrom(source), requirementFrom(source)}}
	response := post(batch, "batch")
	requireTaken(t, "create two graph nodes", response, http.StatusOK)
	want(true)
	nodes := decodeBody[conversationNodeAnswer](t, response).Nodes
	if len(nodes) != 2 {
		t.Fatalf("two created nodes required, got %v", nodes)
	}
	node := nodes[0]
	edit := map[string]any{"op": "text", "node": node.Address, "revision": node.Revision, "text": editedText}
	body := map[string]any{"ops": []any{edit}}
	requireTaken(t, "edit as Bob", post(body, "edit"), http.StatusOK)
	want(true)
	requireTaken(t, "replay Bob's edit", post(body, "edit"), http.StatusOK)
	want(false)
	requireRefusedNaming(t, "refuse a stale edit", post(body, "stale"), http.StatusConflict, "NODE_CHANGED")
	want(false)
	delete(edit, "revision")
	requireTaken(t, "the same words have no effect", post(body, "unchanged"), http.StatusOK)
	want(false)
	read := r.asAlice(http.MethodGet, "/api/v2/issues/"+key+"/conversation-nodes", nil)
	requireTaken(t, "reopen after the refresh", read, http.StatusOK)
	if !strings.Contains(read.Body.String(), editedText) {
		t.Fatal("Alice could not read Bob's committed words")
	}
	requireTaken(t, "return a requirement to proposed", writeStateAs(t, r.handler, key, node.Address, "proposed", "alice"), http.StatusOK)
	want(true)
	requireTaken(t, "settle that proposal", r.asAlice(http.MethodPost, statePath(key, node.Address, "settle"), nil), http.StatusOK)
	want(true)
}
