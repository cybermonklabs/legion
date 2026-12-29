//go:build testhooks

package apitest

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	ServedRole = "legion-test-planner"
	RoleHolder = "s-role-holder"
)

func Holds(session string, capabilities ...string) http.HandlerFunc {
	held := ReadAsBeforeSession{Title: "Holder", Capabilities: capabilities}
	return func(w http.ResponseWriter, r *http.Request) {
		if id, registry := strings.CutPrefix(r.URL.Path, "/v1/registry/"); registry {
			_ = json.NewEncoder(w).Encode(ReadAsBeforeLiveRow(id, held))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"role": ServedRole, "holder": session, "title": held.Title, "capabilities": capabilities,
			"holder_state": envoy.StateLive, "last_seen": ReadAsBeforeLastSeen,
		})
	}
}

func UndeliveredComments(t *testing.T, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select coalesce(issue_key, artifact_id::text) || ': ' || body
		from comments where author ->> 'kind' = 'system' order by created_at, id
	`)
	if err != nil {
		t.Fatalf("read the undelivered comments: %v", err)
	}
	comments, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the undelivered comments: %v", err)
	}
	return comments
}

type RecordedAttempt struct {
	State, Session, Failure, Envelope, ResolveError string
}

func AttemptOfPost(t *testing.T, database *store.Store, post listenerwire.DispatchPost, attempt int) RecordedAttempt {
	t.Helper()
	read := `
		select state, coalesce(session_id, ''), coalesce(error, ''), coalesce(envelope_id, ''), coalesce(resolve_error, '')
		from comment_deliveries where comment_id = $1 and attempt = $2`
	if post.Kind == listenerwire.DispatchPostMessage {
		read = `
		select state, session_id, coalesce(error, ''), coalesce(envelope_id, ''), ''
		from message_deliveries where message_id = $1 and attempt = $2`
	}
	var row RecordedAttempt
	if err := database.Pool.QueryRow(t.Context(), read, post.ID, attempt).
		Scan(&row.State, &row.Session, &row.Failure, &row.Envelope, &row.ResolveError); err != nil {
		t.Fatalf("read attempt %d of %s %s: %v", attempt, post.Kind, post.ID, err)
	}
	return row
}
