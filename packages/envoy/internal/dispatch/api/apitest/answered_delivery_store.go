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

func RecipientsOf(t *testing.T, database *store.Store, comment string) []string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select distinct addressee_kind || ' ' || addressee from event_recipients where comment_id = $1 order by 1`, comment)
	if err != nil {
		t.Fatalf("read the recipients of comment %s: %v", comment, err)
	}
	recipients, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the recipients of comment %s: %v", comment, err)
	}
	return recipients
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
