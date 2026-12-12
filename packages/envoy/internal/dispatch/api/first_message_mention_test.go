package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/legionclaim"
)

// A comment's mention of a Legion role of its own issue, which no session holds and whose project
// states no answering, is published for the role's first holder (unheldCommentRole), and its
// attempt reads queued for that holder with the kept copy's envelope, as main's kept mention of a
// role reads (TestAMentionKeptForARolesFirstHolderWaitsForAnEarlierEventOwedToTheRole).
func TestAnUnheldLegionRoleMentionPublishesTheCommentForItsFirstHolder(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var published []map[string]any
	// The listener's answers as #6218's stand-in gives them (newStoppedAgentListener): a role lookup's
	// no-holder 404 with no answering field, and a 202 that keeps the publish for the first holder.
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/roles/"):
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"no holder for role ` + strings.TrimPrefix(r.URL.Path, "/v1/roles/") +
				`","reason":"unclaimed","claim_revision":0}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/publish":
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode publish: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			mu.Lock()
			published = append(published, body)
			mu.Unlock()
			topic, _ := body["topic"].(string)
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"event_id": "kept-first-message", "topic": topic, "kept": true,
				"kept_reason": "unclaimed", "kept_until": 2000000000000,
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(listener.Close)
	handler, database := newTargetedMessageHandler(t, listener.URL)
	issue := createInteractionIssue(t, handler, "TEST", "A future reviewer", "before")
	role := legionclaim.RoleToken("test", issue.Key, "reviewer")
	comment := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Review this change.", "mentions": []map[string]any{{"target": "role:" + role}},
	}))
	deliveries := settledCommentDeliveries(t, database, comment.ID)
	if len(deliveries) != 1 || deliveries[0].State != "queued" || deliveries[0].EnvelopeID == nil ||
		*deliveries[0].EnvelopeID != "kept-first-message" {
		t.Fatalf("deliveries = %+v, want one queued for the role's first holder with the kept copy's envelope", deliveries)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(published) != 1 {
		t.Fatalf("role publishes = %+v, want exactly one", published)
	}
	post, ok := published[0]["dispatch_post"].(map[string]any)
	if published[0]["topic"] != "notifications.role."+role || published[0]["source"] != "dispatch" ||
		!ok || post["kind"] != "comment" || post["id"] != comment.ID {
		t.Fatalf("role publish = %+v, want the comment addressed to %s", published[0], role)
	}
}
