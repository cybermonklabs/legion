//go:build testhooks

package apitest

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func RequireNoSessionNode(t *testing.T, database *store.Store, session, why string) {
	t.Helper()
	if _, held, err := graphstore.ReadNode[graphstore.NoAttributes](context.Background(), database.Pool, graphstore.KindSession, session); err != nil || held {
		t.Fatalf("the store holds a node of %s before the answer: %t (err %v), want none for %s", session, held, err, why)
	}
}

// ReachedBy is each session and role that comment reached, as the records of its deliveries name them: a copy of one of
// its events by the event's recipients and published destinations, and a send of its own by the attempt.
func ReachedBy(t *testing.T, database *store.Store, comment string) []string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select r.addressee_kind || ' ' || r.addressee as reached
		from event_recipients r join event_delivery e on e.id = r.event_id
		where r.comment_id = $1 and exists (
			select from unnest(e.published_destinations) sent
			where sent like 'notifications.' || case r.addressee_kind when 'session' then 'agent' else 'role' end || '.%'
			  and right(sent, length(r.addressee) + 1) = '.' || r.addressee)
		union
		select 'session ' || btrim(session_id) from comment_deliveries
		where comment_id = $1 and state in ('sent', 'queued') and btrim(coalesce(session_id, '')) <> ''
		order by reached`, comment)
	if err != nil {
		t.Fatalf("read whom comment %s reached: %v", comment, err)
	}
	reached, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read whom comment %s reached: %v", comment, err)
	}
	return reached
}

func FailingSendListener(t *testing.T, sessions ...string) string {
	t.Helper()
	rows := make([]map[string]any, 0, len(sessions))
	known := map[string]map[string]any{}
	for _, id := range sessions {
		row := LiveRow(id, FakeSession{Title: id, Capabilities: QueuedModes})
		rows = append(rows, row)
		known[id] = row
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_ = json.NewEncoder(w).Encode(rows)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/"):
			row, holds := known[strings.TrimPrefix(r.URL.Path, "/v1/registry/")]
			if !holds {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":"no live session","state":"gone"}`))
				return
			}
			_ = json.NewEncoder(w).Encode(row)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"the listener fell over before it took the message"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	testcleanup.Add(t, server.Close)
	return server.URL
}
