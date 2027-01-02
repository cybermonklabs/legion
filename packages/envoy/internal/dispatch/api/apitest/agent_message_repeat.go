//go:build testhooks

package apitest

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sort"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const AgentSessions = `[
	{"session_id":"s1","title":"planner","capabilities":["aside","btw","steer"],"last_seen":200},
	{"session_id":"s2","title":"reviewer","capabilities":["aside","btw","steer"],"last_seen":100}
]`

func PostAgentMessage(t *testing.T, handler http.Handler, sessionID string, input map[string]any, login string) *httptest.ResponseRecorder {
	t.Helper()
	return PostAgentMessageKeyed(t, handler, sessionID, input, login, uuid.NewString())
}

func PostAgentMessageKeyed(t *testing.T, handler http.Handler, sessionID string, input map[string]any, login, key string) *httptest.ResponseRecorder {
	t.Helper()
	return KeyedRequest(t, handler, http.MethodPost, "/api/v1/agents/"+sessionID+"/messages", input, login, key)
}

func CommitKeyedDelivery(t *testing.T, database *store.Store, messageID, delivery string) {
	t.Helper()
	SeedExec(t, database, "the post's mention of its session", `
		insert into comment_mentions (comment_id, target, delivery, resolved_session_id) values ($1, 'session:s1', $2, 's1')
	`, messageID, delivery)
	if _, err := database.Pool.Exec(context.Background(), `
		insert into comment_deliveries (comment_id, target, attempt, delivery, state, claimed_at, requested_by, queues_unknown_session)
		values ($1, 'session:s1', 1, $2, 'pending', now(), '{"kind":"user","id":"alice"}', true)
	`, messageID, delivery); err != nil {
		t.Fatalf("commit the first attempt of %s: %v", messageID, err)
	}
	QueueStrandedMessage(t, database, messageID, 0)
}

// QueueStrandedMessage gives attempt 1 of a message to s1 the row of the queue that its sender wrote with it. The relay
// takes it once wait has passed.
func QueueStrandedMessage(t *testing.T, database *store.Store, messageID string, wait time.Duration) {
	t.Helper()
	if queued, err := database.Pool.Exec(context.Background(), `
		insert into delivery_intents (
			post_kind, post_id, target, attempt, addressee, reason, delivery, dedupe_id, claimed_at, next_attempt_at
		)
		select $1, comment_id, target, attempt, 's1', $2, delivery, comment_id::text || ':' || delivery, claimed_at,
		       case when $4::float8 > 0 then now() + make_interval(secs => $4::float8) end
		from comment_deliveries where comment_id = $3 and attempt = 1
	`, model.IntentPostMessage, model.IntentReasonDirect, messageID, wait.Seconds()); err != nil || queued.RowsAffected() != 1 {
		t.Fatalf("queue the attempt of %s: %v %v", messageID, queued, err)
	}
}

func KeysOf(l *BroadcastListener) []string {
	l.Lock()
	defer l.Unlock()
	keys := make([]string, 0, len(l.Sends))
	for _, send := range l.Sends {
		keys = append(keys, send.key)
	}
	sort.Strings(keys)
	return keys
}
