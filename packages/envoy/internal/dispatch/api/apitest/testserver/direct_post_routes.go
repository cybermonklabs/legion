//go:build testhooks

package testserver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func (rig *DirectPostRig) CallAs(t *testing.T, caller apitest.DirectCaller, method, path string, row apitest.DirectPostRoute, text string) *httptest.ResponseRecorder {
	t.Helper()
	var body map[string]any
	if row.Body != nil {
		body = row.Body(text)
	}
	var request *http.Request
	if caller.Person {
		request = apitest.NewDispatchRequest(t, method, path, body, "alice")
	} else {
		if caller.Session != "" {
			separator := "?"
			if strings.Contains(path, "?") {
				separator = "&"
			}
			path += separator + "session=" + caller.Session
			if body != nil {
				body["actor"] = apitest.SessionActorOf(caller.Session)
			}
		}
		request = apitest.NewDispatchRequest(t, method, path, body, "")
		request.Header.Set("Authorization", "Bearer agent-token")
	}
	for key, value := range row.Header {
		request.Header.Set(key, value)
	}
	response := httptest.NewRecorder()
	rig.Handler.ServeHTTP(response, request)
	return response
}

func DirectPostState(t *testing.T, rig *DirectPostRig, post string) string {
	t.Helper()
	var state string
	if err := rig.Database.Pool.QueryRow(context.Background(), `
		select concat_ws(' | ',
			(select row(c.body, c.edited_at, c.deleted_at, c.resolved, c.direct_session_id, c.suggestion)::text from comments c where c.id = $1),
			(select string_agg(row(d.target, d.attempt, d.state, d.session_id, d.accepted_at)::text, ',' order by d.target, d.attempt) from comment_deliveries d where d.comment_id = $1),
			(select string_agg(m.target, ',' order by m.target) from comment_mentions m where m.comment_id = $1),
			(select count(*)::text from comments r where r.reply_to = $1 or r.answers = $1),
			(select count(*)::text from graph_tuples f where f.from_kind = 'comment' and f.from_id = $1::text and f.kind = 'followed_by'))`, post).Scan(&state); err != nil {
		t.Fatalf("read what the writes of %s could change: %v", post, err)
	}
	return state
}
