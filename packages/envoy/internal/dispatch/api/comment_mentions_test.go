package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type commentMentionRead struct {
	Target    string  `json:"target"`
	Delivery  string  `json:"delivery"`
	SessionID *string `json:"session_id"`
}

type commentDeliveryRead struct {
	CommentID string  `json:"comment_id"`
	Target    string  `json:"target"`
	Attempt   int     `json:"attempt"`
	Delivery  string  `json:"delivery"`
	SessionID *string `json:"session_id"`
	State     string  `json:"state"`
	Error     *string `json:"error"`
	ReplyID   *string `json:"reply_id"`
}

type mentionedCommentRead struct {
	ID         string                `json:"id"`
	Body       string                `json:"body"`
	ReplyTo    *string               `json:"reply_to"`
	Mentions   []commentMentionRead  `json:"mentions"`
	Deliveries []commentDeliveryRead `json:"deliveries"`
}

func postMentionedComment(t *testing.T, handler http.Handler, issueKey string, input map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/comments", input, "alice")
}

func TestAnAgentMentionOfTheControllerIsRefused(t *testing.T) {
	t.Parallel()
	var sent []map[string]any
	listener := controllerContactListener(t, new(true), &sent)
	handler, database := newTargetedMessageHandlerOn(t, listener.URL, clocktest.Held())
	issue := createInteractionIssue(t, handler, "TEST", "Comment mentions", "A spec")
	path := "/api/v2/issues/" + issue.Key + "/comments"
	for _, test := range []struct {
		target string
		body   string
	}{
		{target: "session:s1", body: "[controller](dispatch://agent/s1) Can you act on this?"},
		{target: "role:legion-test-controller", body: "Can you act on this?"},
		{target: "role:reviewer", body: "Can you act on this as reviewer?"},
	} {
		t.Run(test.target, func(t *testing.T) {
			input := map[string]any{
				"body": test.body, "actor": map[string]any{"kind": "session", "id": "worker"},
			}
			if test.target != "session:s1" {
				input["mentions"] = []map[string]string{{"target": test.target}}
			}
			response := bearerRequest(t, handler, http.MethodPost, path, input)
			requireControllerContactRefusal(t, response, test.target)
		})
	}
	allowed := bearerRequest(t, handler, http.MethodPost, path, map[string]any{
		"body":     "Architect, please read this.",
		"actor":    map[string]any{"kind": "session", "id": "worker"},
		"mentions": []map[string]string{{"target": "session:s2"}},
	})
	other := decodeMentionedComment(t, allowed)
	attempts := settledCommentDeliveries(t, database, other.ID)
	if len(attempts) != 1 || attempts[0].State != model.DeliveryStateSent || deref(attempts[0].SessionID) != "s2" {
		t.Fatalf("non-controller mention delivery = %+v", attempts)
	}
	human := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Human board request", "mentions": []map[string]string{{"target": "role:legion-test-controller"}},
	}))
	attempts = settledCommentDeliveries(t, database, human.ID)
	if len(attempts) != 1 || attempts[0].State != model.DeliveryStateSent || deref(attempts[0].SessionID) != "s1" {
		t.Fatalf("human controller mention delivery = %+v", attempts)
	}
}

func decodeMentionedComment(t *testing.T, response *httptest.ResponseRecorder) mentionedCommentRead {
	t.Helper()
	if response.Code != http.StatusCreated {
		t.Fatalf("create mentioned comment: status=%d body=%s", response.Code, response.Body.String())
	}
	return decodeBody[mentionedCommentRead](t, response)
}

// settledCommentDeliveries waits until no attempt of the comment is pending - the mention sender
// settles each after the create has answered - and returns its attempts by target and attempt.
func settledCommentDeliveries(t *testing.T, database *store.Store, commentID string) []model.CommentDelivery {
	t.Helper()
	return waitForCommentDeliveries(t, database, commentID, "no attempt pending", attemptsSettled)
}

// settledCommentDeliveriesOn is settledCommentDeliveries for a server on a fake clock whose
// stand-in listener holds calls it never answers: each pass of the wait first moves that clock
// through the waits the sender is in - each held call's window, and the take-over's backoff
// between two tries - so the attempts settle without any of it costing wall clock.
func settledCommentDeliveriesOn(
	t *testing.T, database *store.Store, commentID string, fake *clocktest.Fake, calls *listenerCalls,
) []model.CommentDelivery {
	t.Helper()
	return waitForCommentDeliveries(t, database, commentID, "no attempt pending", func(attempts []model.CommentDelivery) bool {
		stepListenerWaits(fake, calls)
		return attemptsSettled(attempts)
	})
}

// attemptsSettled reports whether the comment has attempts and none of them is pending.
func attemptsSettled(attempts []model.CommentDelivery) bool {
	for _, attempt := range attempts {
		if attempt.State == "pending" {
			return false
		}
	}
	return len(attempts) > 0
}

// waitForCommentDeliveries reads the comment's attempts, by target and attempt, until done accepts
// them; want says what done waits for. A send on the mention sender's lanes may wait a take-over
// window out after the comment's response - a mention of an ended session does, under a server
// running the production window (listenerTakeoverWindow) - before its attempt settles, so the wait
// has no bound of its own: it ends on the attempts, and its one bound is the test binary's deadline
// (testwait.Until), whose failure prints the attempts it last read.
func waitForCommentDeliveries(
	t *testing.T, database *store.Store, commentID, want string, done func([]model.CommentDelivery) bool,
) []model.CommentDelivery {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("comment %s's attempts to be %s", commentID, want), func() ([]model.CommentDelivery, bool) {
		rows, err := database.Pool.Query(context.Background(), `
			select `+commentDeliveryColumns+` from comment_deliveries where comment_id = $1 order by target, attempt
		`, commentID)
		if err != nil {
			t.Fatalf("read comment %s attempts: %v", commentID, err)
		}
		attempts, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.CommentDelivery, error) {
			return scanCommentDelivery(row)
		})
		if err != nil {
			t.Fatalf("read comment %s attempts: %v", commentID, err)
		}
		return attempts, done(attempts)
	})
}

// A mention of a session the listener holds no record of fails its attempt, and the comment's
// event log records that receipt. "no live session" is what a listener take-over answers too, so
// the mention's sender tries the session again through the take-over window before it settles:
// the server runs on a fake clock that the wait for the attempt moves through each backoff of
// that window (settledCommentDeliveriesOn), and the stand-in counts every call it serves, so no
// move cuts one short.
func TestMentionedCommentRecordsFailedOfflineSession(t *testing.T) {
	t.Parallel()
	clock := clocktest.New(time.Now())
	var calls listenerCalls
	calls.on(clock)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer calls.took()()
		if r.Method == http.MethodGet && r.URL.Path == "/v1/sessions" {
			_, _ = w.Write([]byte(`[]`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer listener.Close()
	handler, database := newTargetedMessageHandlerOn(t, listener.URL, clock)
	issue := createInteractionIssue(t, handler, "TEST", "Offline mention", "before")

	created := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Please investigate this.", "mentions": []map[string]any{{"target": "session:gone"}},
	}))
	if len(created.Mentions) != 1 || created.Mentions[0].SessionID != nil {
		t.Fatalf("offline mention = %#v, want an unresolved mention", created.Mentions)
	}
	if len(created.Deliveries) != 1 || created.Deliveries[0].State != "pending" {
		t.Fatalf("offline delivery in the create response = %#v, want its pending attempt", created.Deliveries)
	}
	if settled := settledCommentDeliveriesOn(t, database, created.ID, clock, &calls); len(settled) != 1 || settled[0].State != "failed" ||
		settled[0].SessionID != nil || settled[0].Error == nil || *settled[0].Error != contracts.NoLiveSession+" gone" {
		t.Fatalf("offline delivery = %#v, want a failed delivery with no resolved session", settled)
	}
	events := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/events", nil, "alice")
	if events.Code != http.StatusOK || !strings.Contains(events.Body.String(), `"type":"comment.delivery"`) ||
		!strings.Contains(events.Body.String(), `"state":"failed"`) {
		t.Fatalf("offline mention events: status=%d body=%s", events.Code, events.Body.String())
	}
}

func TestMentionedCommentUsesRequestedOrDefaultDeliveryMode(t *testing.T) {
	t.Parallel()
	capabilities := []string{"btw", "steer"}
	sent := []map[string]any{}
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"session_id": "s1", "title": "planner", "capabilities": capabilities,
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_ = json.NewEncoder(w).Encode([]map[string]any{{
				"session_id": "s1", "title": "planner", "capabilities": capabilities,
			}})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			var input map[string]any
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
				t.Errorf("decode mention send: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			sent = append(sent, input)
			_, _ = w.Write([]byte(`{"event_id":"mention-envelope","recipient":"s1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer listener.Close()
	handler, database := newTargetedMessageHandler(t, listener.URL)
	issue := createInteractionIssue(t, handler, "TEST", "Mention mode", "before")

	defaultMode := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Default mode.", "mentions": []map[string]any{{"target": "session:s1"}},
	}))
	if len(defaultMode.Mentions) != 1 || defaultMode.Mentions[0].Delivery != "steer" {
		t.Fatalf("default mode result = %#v", defaultMode)
	}
	if settled := settledCommentDeliveries(t, database, defaultMode.ID); len(settled) != 1 ||
		settled[0].Delivery != "steer" || settled[0].State != "sent" {
		t.Fatalf("default mode delivery = %#v", settled)
	}
	btwMode := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "BTW mode.", "mentions": []map[string]any{{"target": "session:s1"}}, "delivery": "btw",
	}))
	if settled := settledCommentDeliveries(t, database, btwMode.ID); len(settled) != 1 ||
		settled[0].Delivery != "btw" || settled[0].State != "sent" {
		t.Fatalf("btw mode delivery = %#v", settled)
	}
	if len(sent) != 2 {
		t.Fatalf("mention sends = %#v, want default and btw sends", sent)
	}
	var frame struct {
		Delivery struct {
			Mode string `json:"mode"`
		} `json:"delivery"`
	}
	if err := json.Unmarshal([]byte(sent[1]["payload"].(string)), &frame); err != nil {
		t.Fatalf("decode BTW frame: %v", err)
	}
	if frame.Delivery.Mode != "btw" {
		t.Fatalf("BTW frame mode = %q, want btw", frame.Delivery.Mode)
	}
	capabilities = []string{"btw"}
	unadvertisedSteer := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Unavailable steer mode.", "mentions": []map[string]any{{"target": "session:s1"}}, "delivery": "steer",
	}))
	if settled := settledCommentDeliveries(t, database, unadvertisedSteer.ID); len(settled) != 1 ||
		settled[0].State != "failed" || settled[0].Error == nil ||
		*settled[0].Error != "session s1 (planner) does not advertise steer" {
		t.Fatalf("unadvertised steer result = %#v", settled)
	}

	capabilities = nil
	unadvertised := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Unavailable BTW mode.", "mentions": []map[string]any{{"target": "session:s1"}}, "delivery": "btw",
	}))
	if settled := settledCommentDeliveries(t, database, unadvertised.ID); len(settled) != 1 ||
		settled[0].State != "failed" || settled[0].Error == nil ||
		*settled[0].Error != "session s1 (planner) does not advertise btw" {
		t.Fatalf("unadvertised mode result = %#v", settled)
	}
}

func TestMentionedCommentRejectsInvalidMentionInput(t *testing.T) {
	t.Parallel()
	handler, _ := newTargetedMessageHandler(t, "")
	issue := createInteractionIssue(t, handler, "TEST", "Mention validation", "before")
	tooMany := make([]map[string]any, 11)
	for index := range tooMany {
		tooMany[index] = map[string]any{"target": fmt.Sprintf("session:s%d", index)}
	}
	for _, tc := range []struct {
		name  string
		input map[string]any
	}{
		{"invalid target", map[string]any{"body": "Bad target.", "mentions": []map[string]any{{"target": "agent:s1"}}}},
		{"duplicate target", map[string]any{"body": "Duplicate target.", "mentions": []map[string]any{{"target": "session:s1"}, {"target": "session:s1"}}}},
		{"more than ten targets", map[string]any{"body": "Too many targets.", "mentions": tooMany}},
		{"delivery without target", map[string]any{"body": "No target.", "delivery": "btw"}},
		{"invalid delivery", map[string]any{"body": "Bad mode.", "mentions": []map[string]any{{"target": "session:s1"}}, "delivery": "interrupt"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response := postMentionedComment(t, handler, issue.Key, tc.input)
			if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"MENTION_INPUT"`) {
				t.Fatalf("%s: status=%d body=%s", tc.name, response.Code, response.Body.String())
			}
		})
	}
}

func TestMentionedCommentPinsRoleHolderBeforeSending(t *testing.T) {
	t.Parallel()
	roleHolder := "s1"
	roleLookups := 0
	sent := []map[string]any{}
	const sessions = `[{"session_id":"s1","title":"planner","capabilities":["btw","steer"]}]`
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/roles/reviewer":
			roleLookups++
			holder := roleHolder
			roleHolder = "s2"
			_ = json.NewEncoder(w).Encode(map[string]any{
				"role": "reviewer", "holder": holder, "title": "reviewer", "capabilities": []string{"btw", "steer"},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
			writeSessionRecord(t, w, sessions, "s1")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(sessions))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			var input map[string]any
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
				t.Errorf("decode role mention send: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			sent = append(sent, input)
			_, _ = w.Write([]byte(`{"event_id":"mention-envelope","recipient":"s1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer listener.Close()
	// A clock whose timers never fire: the comment's one lookup of the role is answered as the
	// listener answers it, s1, and is never left unanswered by its bound (mentionLookupTimeout) or
	// the listener client's window, after which the send would look the role up a second time and
	// find s2. Nothing here meets a take-over's failure, so no timer of the server's has to fire.
	handler, database := newTargetedMessageHandlerOn(t, listener.URL, clocktest.Held())
	issue := createInteractionIssue(t, handler, "TEST", "Pinned mention", "before")
	patched := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"route": "role:reviewer"}, "alice")
	if patched.Code != http.StatusOK {
		t.Fatalf("set route: status=%d body=%s", patched.Code, patched.Body.String())
	}

	created := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Review this exact version.", "mentions": []map[string]any{{"target": "role:reviewer"}},
	}))
	settledCommentDeliveries(t, database, created.ID)
	if roleLookups != 1 || roleHolder != "s2" || len(created.Mentions) != 1 || created.Mentions[0].SessionID == nil ||
		*created.Mentions[0].SessionID != "s1" || len(sent) != 1 || sent[0]["target_session"] != "s1" {
		t.Fatalf("role resolution/sends = holder:%s lookups:%d mentions:%#v sends:%#v, want one pinned s1 delivery after role moves to s2", roleHolder, roleLookups, created.Mentions, sent)
	}
	events := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/events", nil, "alice")
	if events.Code != http.StatusOK || !strings.Contains(events.Body.String(), `"suppress_route":true`) ||
		!strings.Contains(events.Body.String(), `"suppressed_route":"role:reviewer"`) ||
		!strings.Contains(events.Body.String(), `"suppressed_route_session_id":"s1"`) {
		t.Fatalf("pinned mention payload: status=%d body=%s", events.Code, events.Body.String())
	}
}

func TestMentionReplyRequiresItsAttemptTargetAndIsIdempotent(t *testing.T) {
	t.Parallel()
	const sessions = `[{"session_id":"s1","title":"planner","capabilities":["btw","steer"]}]`
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
			writeSessionRecord(t, w, sessions, "s1")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(sessions))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			_, _ = w.Write([]byte(`{"event_id":"mention-envelope","recipient":"s1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer listener.Close()
	handler, database := newTargetedMessageHandler(t, listener.URL)
	issue := createInteractionIssue(t, handler, "TEST", "Mention reply", "before")
	comment := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Can this ship?", "mentions": []map[string]any{{"target": "session:s1"}},
	}))
	settledCommentDeliveries(t, database, comment.ID)

	human := dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 1, "body": "Human cannot answer.",
	}, "alice")
	if human.Code != http.StatusForbidden || !strings.Contains(human.Body.String(), `"code":"REPLY_FORBIDDEN"`) {
		t.Fatalf("human comment reply: status=%d body=%s", human.Code, human.Body.String())
	}
	wrongSession := bearerRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s2"}, "attempt": 1, "body": "Wrong session.",
	})
	if wrongSession.Code != http.StatusForbidden || !strings.Contains(wrongSession.Body.String(), `"code":"REPLY_FORBIDDEN"`) {
		t.Fatalf("wrong-session comment reply: status=%d body=%s", wrongSession.Code, wrongSession.Body.String())
	}
	answered := bearerRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 1, "body": "Yes, it can ship.",
	})
	if answered.Code != http.StatusCreated {
		t.Fatalf("answer mention: status=%d body=%s", answered.Code, answered.Body.String())
	}
	answer := decodeBody[mentionedCommentRead](t, answered)
	if answer.ReplyTo == nil || *answer.ReplyTo != comment.ID || answer.Body != "Yes, it can ship." {
		t.Fatalf("answered comment = %#v", answer)
	}
	repeated := bearerRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 1, "body": "A duplicate answer.",
	})
	if repeated.Code != http.StatusOK || decodeBody[mentionedCommentRead](t, repeated).ID != answer.ID {
		t.Fatalf("repeated answer: status=%d body=%s", repeated.Code, repeated.Body.String())
	}
	retry := dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/deliveries", map[string]any{
		"delivery": "steer",
	}, "alice")
	if retry.Code != http.StatusCreated || decodeBody[commentDeliveryRead](t, retry).Attempt != 2 {
		t.Fatalf("create stale reply attempt: status=%d body=%s", retry.Code, retry.Body.String())
	}
	staleAnswer := bearerRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 2, "body": "The stale attempt also arrived.",
	})
	if staleAnswer.Code != http.StatusCreated {
		t.Fatalf("answer stale mention attempt: status=%d body=%s", staleAnswer.Code, staleAnswer.Body.String())
	}
	if stale := decodeBody[mentionedCommentRead](t, staleAnswer); stale.ID == answer.ID || stale.ReplyTo == nil || *stale.ReplyTo != comment.ID {
		t.Fatalf("stale attempt answer = %#v, want its own reply to %s", stale, comment.ID)
	}
	events := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/events", nil, "alice")
	if events.Code != http.StatusOK || !strings.Contains(events.Body.String(), `"type":"comment.answered"`) {
		t.Fatalf("answer events: status=%d body=%s", events.Code, events.Body.String())
	}
}

func TestMentionReplyErrorRecordsAttemptWithoutComment(t *testing.T) {
	t.Parallel()
	live := true
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1" {
			if live {
				_, _ = w.Write([]byte(`{"session_id":"s1","title":"planner","capabilities":["steer"]}`))
			} else {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":"no live session s1"}`))
			}
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/v1/sessions" {
			if live {
				_, _ = w.Write([]byte(`[{"session_id":"s1","title":"planner","capabilities":["steer"]}]`))
			} else {
				_, _ = w.Write([]byte(`[]`))
			}
			return
		}
		if r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send" {
			_, _ = w.Write([]byte(`{"event_id":"mention-envelope","recipient":"s1"}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer listener.Close()
	handler, database := newTargetedMessageHandler(t, listener.URL)
	issue := createInteractionIssue(t, handler, "TEST", "Mention error reply", "before")
	comment := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Are you there?", "mentions": []map[string]any{{"target": "session:s1"}},
	}))
	settledCommentDeliveries(t, database, comment.ID)
	failure := bearerRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 1, "error": "No active model.",
	})
	if failure.Code != http.StatusOK {
		t.Fatalf("report mention failure: status=%d body=%s", failure.Code, failure.Body.String())
	}
	attempt := decodeBody[commentDeliveryRead](t, failure)
	if attempt.State != "failed" || attempt.Error == nil || *attempt.Error != "No active model." || attempt.ReplyID != nil {
		t.Fatalf("failed answer attempt = %#v", attempt)
	}
	reloaded := dispatchRequest(t, handler, http.MethodGet, "/api/v1/comments/"+comment.ID, nil, "alice")
	if reloaded.Code != http.StatusOK {
		t.Fatalf("reload comment after failed answer: status=%d body=%s", reloaded.Code, reloaded.Body.String())
	}
	var thread struct {
		Comment mentionedCommentRead   `json:"comment"`
		Replies []mentionedCommentRead `json:"replies"`
	}
	if err := json.Unmarshal(reloaded.Body.Bytes(), &thread); err != nil {
		t.Fatalf("decode reloaded comment: %v", err)
	}
	if len(thread.Replies) != 0 || len(thread.Comment.Deliveries) != 1 || thread.Comment.Deliveries[0].Error == nil ||
		*thread.Comment.Deliveries[0].Error != "No active model." {
		t.Fatalf("failed answer readback = %#v", thread)
	}
}

// A Retry of a mention resolves its target again, as a person or a session asks for it, and a
// comment with several mentions has the Retry name the one it is for.
//
// "no live session" is what a listener take-over answers too, so the first mention, of s1 while
// the listener holds no record of it, is tried again through the take-over window before its
// attempt settles failed: the server runs on a fake clock that the wait for that attempt moves
// through each backoff of the window (settledCommentDeliveriesOn), and the stand-in counts every
// call it serves, so no move cuts one short. Every other request is answered at once, with the
// fake standing still. What the stand-in answers is moved under its lock, since a request may be
// reading it.
func TestMentionRetrySelectsOneTargetAndReresolvesIt(t *testing.T) {
	t.Parallel()
	var listenerState struct {
		sync.Mutex
		live       bool
		roleHolder string
	}
	listenerState.roleHolder = "s1"
	clock := clocktest.New(time.Now())
	var calls listenerCalls
	calls.on(clock)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer calls.took()()
		listenerState.Lock()
		live, roleHolder := listenerState.live, listenerState.roleHolder
		listenerState.Unlock()
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/"):
			session := strings.TrimPrefix(r.URL.Path, "/v1/registry/")
			if !live || (session != "s1" && session != "s2") {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":"no live session ` + session + `"}`))
				return
			}
			title := "planner"
			if session == "s2" {
				title = "reviewer"
			}
			_, _ = w.Write([]byte(`{"session_id":"` + session + `","title":"` + title + `","capabilities":["btw","steer"]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			if live {
				_, _ = w.Write([]byte(`[{"session_id":"s1","title":"planner","capabilities":["btw","steer"]},{"session_id":"s2","title":"reviewer","capabilities":["btw","steer"]}]`))
			} else {
				_, _ = w.Write([]byte(`[]`))
			}
		case r.Method == http.MethodGet && r.URL.Path == "/v1/roles/reviewer":
			if roleHolder == "" {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":"no holder for role reviewer"}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"role": "reviewer", "holder": roleHolder, "title": "reviewer", "capabilities": []string{"btw", "steer"},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			if err := json.NewDecoder(r.Body).Decode(new(map[string]any)); err != nil {
				t.Errorf("decode retry send: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_, _ = w.Write([]byte(`{"event_id":"retry-envelope","recipient":"s1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer listener.Close()
	answer := func(live bool, roleHolder string) {
		listenerState.Lock()
		defer listenerState.Unlock()
		listenerState.live, listenerState.roleHolder = live, roleHolder
	}
	handler, database := newTargetedMessageHandlerOn(t, listener.URL, clock)
	issue := createInteractionIssue(t, handler, "TEST", "Mention retry", "before")
	single := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Retry a single mention.", "mentions": []map[string]any{{"target": "session:s1"}},
	}))
	if settled := settledCommentDeliveriesOn(t, database, single.ID, clock, &calls); len(settled) != 1 || settled[0].State != "failed" {
		t.Fatalf("initial retry candidate = %#v", settled)
	}
	answer(true, "s1")
	humanRetry := dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+single.ID+"/deliveries", map[string]any{"delivery": "steer"}, "alice")
	if humanRetry.Code != http.StatusCreated {
		t.Fatalf("human retry: status=%d body=%s", humanRetry.Code, humanRetry.Body.String())
	}
	if attempt := decodeBody[commentDeliveryRead](t, humanRetry); attempt.Attempt != 2 || attempt.Target != "session:s1" || attempt.State != "sent" {
		t.Fatalf("human retry attempt = %#v", attempt)
	}
	bearerRetry := bearerRequest(t, handler, http.MethodPost, "/api/v1/comments/"+single.ID+"/deliveries", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s2"}, "delivery": "btw",
	})
	if bearerRetry.Code != http.StatusCreated {
		t.Fatalf("bearer retry: status=%d body=%s", bearerRetry.Code, bearerRetry.Body.String())
	}
	if attempt := decodeBody[commentDeliveryRead](t, bearerRetry); attempt.Attempt != 3 || attempt.Delivery != "btw" || attempt.State != "sent" {
		t.Fatalf("bearer retry attempt = %#v", attempt)
	}

	multiple := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Select exactly one retry target.", "mentions": []map[string]any{{"target": "session:s1"}, {"target": "session:s2"}},
	}))
	settledCommentDeliveries(t, database, multiple.ID)
	missingTarget := dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+multiple.ID+"/deliveries", map[string]any{"delivery": "steer"}, "alice")
	if missingTarget.Code != http.StatusBadRequest || !strings.Contains(missingTarget.Body.String(), `"code":"MENTION_INPUT"`) {
		t.Fatalf("multi-target retry without target: status=%d body=%s", missingTarget.Code, missingTarget.Body.String())
	}
	namedRetry := dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+multiple.ID+"/deliveries", map[string]any{
		"target": "session:s2", "delivery": "steer",
	}, "alice")
	if namedRetry.Code != http.StatusCreated {
		t.Fatalf("named retry: status=%d body=%s", namedRetry.Code, namedRetry.Body.String())
	}
	if attempt := decodeBody[commentDeliveryRead](t, namedRetry); attempt.Target != "session:s2" || attempt.Attempt != 2 || attempt.SessionID == nil || *attempt.SessionID != "s2" {
		t.Fatalf("named retry attempt = %#v", attempt)
	}

	role := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Retry current role holder.", "mentions": []map[string]any{{"target": "role:reviewer"}},
	}))
	settledCommentDeliveries(t, database, role.ID)
	answer(true, "s2")
	roleRetry := dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+role.ID+"/deliveries", map[string]any{"delivery": "steer"}, "alice")
	if roleRetry.Code != http.StatusCreated {
		t.Fatalf("role retry: status=%d body=%s", roleRetry.Code, roleRetry.Body.String())
	}
	if attempt := decodeBody[commentDeliveryRead](t, roleRetry); attempt.SessionID == nil || *attempt.SessionID != "s2" || attempt.State != "sent" {
		t.Fatalf("role retry attempt = %#v", attempt)
	}
	answer(true, "")
	noHolderRetry := dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+role.ID+"/deliveries", map[string]any{"delivery": "steer"}, "alice")
	if noHolderRetry.Code != http.StatusCreated {
		t.Fatalf("no-holder retry: status=%d body=%s", noHolderRetry.Code, noHolderRetry.Body.String())
	}
	if attempt := decodeBody[commentDeliveryRead](t, noHolderRetry); attempt.SessionID != nil || attempt.State != "failed" ||
		attempt.Error == nil || *attempt.Error != "no holder for role reviewer" {
		t.Fatalf("no-holder retry attempt = %#v", attempt)
	}
}

func TestCommentMentionReadProjectionIncludesReplyChain(t *testing.T) {
	t.Parallel()
	const sessions = `[{"session_id":"s1","title":"planner","capabilities":["steer"]}]`
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
			writeSessionRecord(t, w, sessions, "s1")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(sessions))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			_, _ = w.Write([]byte(`{"event_id":"projection-envelope","recipient":"s1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer listener.Close()
	handler, _ := newTargetedMessageHandler(t, listener.URL)
	issue := createInteractionIssue(t, handler, "TEST", "Mention projection", "before")
	root := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Root mention.", "mentions": []map[string]any{{"target": "session:s1"}},
	}))
	reply := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Reply mention.", "reply_to": root.ID, "mentions": []map[string]any{{"target": "session:s1"}},
	}))
	if reply.ReplyTo == nil || *reply.ReplyTo != root.ID {
		t.Fatalf("reply mention = %#v", reply)
	}
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/comments/"+root.ID, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read mention thread: status=%d body=%s", response.Code, response.Body.String())
	}
	var thread struct {
		Comment mentionedCommentRead   `json:"comment"`
		Replies []mentionedCommentRead `json:"replies"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &thread); err != nil {
		t.Fatalf("decode mention thread: %v", err)
	}
	if len(thread.Comment.Mentions) != 1 || len(thread.Comment.Deliveries) != 1 ||
		len(thread.Replies) != 1 || thread.Replies[0].ID != reply.ID || len(thread.Replies[0].Mentions) != 1 ||
		len(thread.Replies[0].Deliveries) != 1 {
		t.Fatalf("mention thread projection = %#v", thread)
	}
}

func TestMentionedCommentDoesNotReresolveMissingRoleHolder(t *testing.T) {
	t.Parallel()
	roleLookups := 0
	sends := 0
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/roles/reviewer":
			roleLookups++
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"no holder for role reviewer"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			sends++
			w.WriteHeader(http.StatusInternalServerError)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer listener.Close()
	// A clock whose timers never fire: the comment's one lookup of the role is answered as the
	// listener answers it, no holder, and is never left unanswered by its bound
	// (mentionLookupTimeout) or the listener client's window, after which the sender would look the
	// role up a second time. "no holder" is no take-over's failure, so no timer of the server's has
	// to fire.
	handler, database := newTargetedMessageHandlerOn(t, listener.URL, clocktest.Held())
	issue := createInteractionIssue(t, handler, "TEST", "Missing role holder", "before")
	patched := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"route": "role:reviewer"}, "alice")
	if patched.Code != http.StatusOK {
		t.Fatalf("set role route: status=%d body=%s", patched.Code, patched.Body.String())
	}

	created := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "No holder should remain unresolved.", "mentions": []map[string]any{{"target": "role:reviewer"}},
	}))
	settled := settledCommentDeliveries(t, database, created.ID)
	if roleLookups != 1 || sends != 0 || len(created.Mentions) != 1 || created.Mentions[0].SessionID != nil ||
		len(settled) != 1 || settled[0].SessionID != nil || settled[0].State != "failed" {
		t.Fatalf("missing-holder mention = lookups:%d sends:%d comment:%#v attempts:%#v, want one unresolved failed attempt",
			roleLookups, sends, created, settled)
	}
	events := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/events", nil, "alice")
	if events.Code != http.StatusOK || !strings.Contains(events.Body.String(), `"suppress_route":false`) {
		t.Fatalf("missing-holder payload: status=%d body=%s", events.Code, events.Body.String())
	}
}

// A mention inside an ask's thread is delivered to a session, and that session answers through
// the delivery callback. Both the receipt and the answer have to name the ask: the ask card and
// the Inbox row select every reply on ask_id, and the stream keys its refresh on the event's
// own ask_id.
func TestCallbackReplyUnderAnAskJoinsTheAskThread(t *testing.T) {
	t.Parallel()
	live := true
	sent := []map[string]any{}
	listener := sessionListener(t, &live, &sent)
	defer listener.Close()
	handler, database := newTargetedMessageHandler(t, listener.URL)
	issue := createInteractionIssue(t, handler, "TEST", "Ask thread callback", "before")
	askResponse := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Which approach?", "actor": sessionActor(),
	})
	if askResponse.Code != http.StatusCreated {
		t.Fatalf("create ask: status=%d body=%s", askResponse.Code, askResponse.Body.String())
	}
	ask := decodeBody[model.Ask](t, askResponse)
	clarification := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Say more, @session:s1.", "ask_id": ask.ID,
		"mentions": []map[string]any{{"target": "session:s1"}},
	}))
	settledCommentDeliveries(t, database, clarification.ID)

	answered := bearerRequest(t, handler, http.MethodPost, "/api/v1/comments/"+clarification.ID+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 1, "body": "The second approach.",
	})
	if answered.Code != http.StatusCreated {
		t.Fatalf("callback reply: status=%d body=%s", answered.Code, answered.Body.String())
	}
	reply := decodeBody[model.Comment](t, answered)
	if reply.AskID == nil || *reply.AskID != ask.ID || reply.ReplyTo != nil {
		t.Fatalf("callback reply ask_id=%#v reply_to=%#v, want the ask and no reply_to", reply.AskID, reply.ReplyTo)
	}
	if reply.Turn == nil || *reply.Turn != "human" {
		t.Fatalf("callback reply turn = %#v, want human", reply.Turn)
	}

	thread := dispatchRequest(t, handler, http.MethodGet, "/api/v1/asks/"+ask.ID, nil, "alice")
	if thread.Code != http.StatusOK {
		t.Fatalf("read ask thread: status=%d body=%s", thread.Code, thread.Body.String())
	}
	read := decodeBody[struct {
		Replies []model.Comment `json:"replies"`
	}](t, thread)
	if len(read.Replies) != 2 || read.Replies[1].ID != reply.ID {
		t.Fatalf("ask replies = %#v, want the clarification then the callback reply", read.Replies)
	}

	events := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/events", nil, "alice")
	if events.Code != http.StatusOK {
		t.Fatalf("read events: status=%d body=%s", events.Code, events.Body.String())
	}
	log := decodeBody[[]struct {
		Type    string         `json:"type"`
		Payload map[string]any `json:"payload"`
	}](t, events)
	receipts := map[string]int{}
	for _, entry := range log {
		if entry.Type != "comment.delivery" && entry.Type != "comment.answered" {
			continue
		}
		receipts[entry.Type]++
		if entry.Payload["ask_id"] != ask.ID {
			t.Fatalf("%s ask_id = %#v, want %s", entry.Type, entry.Payload["ask_id"], ask.ID)
		}
	}
	if receipts["comment.delivery"] != 1 || receipts["comment.answered"] != 1 {
		t.Fatalf("receipts = %#v, want one comment.delivery and one comment.answered, each naming %s", receipts, ask.ID)
	}
}

// The issue's route is resolved through the Envoy listener before the comment's transaction
// opens, so the route can move between that resolution and the transaction's read of the issue
// under its owner lock. The locked issue row is the authority: a resolution it contradicts is taken
// again against the route the lock found, and a route that keeps moving is a conflict rather than
// a comment whose route suppression was decided from a route the issue no longer has.
//
// Each move is a route change as a PATCH makes one: the issue's owner lock and the route written,
// in a transaction of the test's own on the test's context, committed only once the comment's
// write waits behind that lock (storetest.WaitForQueuedBehind, on the one connection the comment
// runs on). So the comment resolved the route before the move and reads it after the move however
// slow the machine is. The listener only answers. A move it made itself, inside the lookup, would
// run on that lookup's request context, which in production ends when Dispatch stops waiting for
// the lookup (mentionLookupTimeout, 250 ms): a write slower than that was cancelled, and one that
// started later than that raced the comment's locked read. So the moves are made outside the
// lookup.
func TestCommentRouteResolutionIsVerifiedAgainstTheLockedIssue(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	var lookupsMu sync.Mutex
	var lookups []string
	readLookups := func() []string {
		lookupsMu.Lock()
		defer lookupsMu.Unlock()
		return slices.Clone(lookups)
	}
	const sessions = `[{"session_id":"s1","title":"planner","capabilities":["btw","steer"]}]`
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/v1/roles/"):
			role := strings.TrimPrefix(r.URL.Path, "/v1/roles/")
			lookupsMu.Lock()
			lookups = append(lookups, role)
			lookupsMu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"role": role, "holder": "s1", "title": "planner", "capabilities": []string{"btw", "steer"},
			})
		case r.URL.Path == "/v1/registry/s1":
			writeSessionRecord(t, w, sessions, "s1")
		case r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(sessions))
		case r.URL.Path == "/v1/messages/send":
			_, _ = w.Write([]byte(`{"event_id":"mention-envelope","recipient":"s1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer listener.Close()
	// A clock whose timers never fire: each route lookup is answered as the listener answers it,
	// however slow the machine, and is never cut short by its bound (mentionLookupTimeout), which
	// failed a lookup the listener answered late. The comments are posted through
	// oneConnectionHandler, a server of its own built from deps, so a bound set on this test's
	// server (mentionLookupBound) does not reach them; the clock in deps does. It freezes the
	// take-over's backoff and the related-item check's allowance too, so a retryable failure here
	// would wait to the binary's deadline, where testwait ends it by name.
	handler, database, deps := newTestServer(t, testServerOptions{envoyURL: listener.URL, clock: clocktest.Held()})
	issue := createInteractionIssue(t, handler, "TEST", "Route moves mid-resolution", "before")
	patched := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{
		"route": "role:reviewer",
	}, "alice")
	if patched.Code != http.StatusOK {
		t.Fatalf("set route: status=%d body=%s", patched.Code, patched.Body.String())
	}
	// beginRouteChange opens a route change's transaction; takeLock takes the issue's owner lock in
	// it, and moveRoute writes the route it moves to.
	beginRouteChange := func() pgx.Tx {
		change, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin a route change: %v", err)
		}
		testcleanup.Add(t, func() { _ = change.Rollback(context.Background()) })
		return change
	}
	takeLock := func(change pgx.Tx) error {
		return store.LockOwner(ctx, change, store.IssueOwner(issue.Key))
	}
	moveRoute := func(change pgx.Tx, route string) error {
		_, err := change.Exec(ctx, `update issues set route = $2 where key = $1`, issue.Key, route)
		return err
	}
	// queuedBehind returns once the comment's backend waits behind the route change, and fails the
	// row when the comment answers first: it never read the route under its lock after the move.
	// Its one bound is the test binary's deadline (storetest.WaitForQueuedBehind).
	queuedBehind := func(change pgx.Tx, callPID uint32, answered <-chan *httptest.ResponseRecorder, what string) {
		t.Helper()
		if response, early := storetest.WaitForQueuedBehind(t, change, callPID, answered); early {
			t.Fatalf("%s answered %d before its write waited behind the route change: %s", what, response.Code, response.Body.String())
		}
	}

	// One move: the redo resolves the route the locked row actually carries.
	callHandler, callPID := oneConnectionHandler(t, deps)
	change := beginRouteChange()
	if err := takeLock(change); err != nil {
		t.Fatalf("take the issue's owner lock for the route change: %v", err)
	}
	if err := moveRoute(change, "role:auditor"); err != nil {
		t.Fatalf("move the route to role:auditor: %v", err)
	}
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- postMentionedComment(t, callHandler, issue.Key, map[string]any{
			"body": "Mentioning the session the new route holds.", "mentions": []map[string]any{{"target": "session:s1"}},
		})
	}()
	queuedBehind(change, callPID, answered, "the comment across one route move")
	if err := change.Commit(ctx); err != nil {
		t.Fatalf("commit the move to role:auditor: %v", err)
	}
	created := testwait.Receive(t, "the answer of the comment across one route move", answered)
	if created.Code != http.StatusCreated {
		t.Fatalf("comment across one route move: status=%d body=%s", created.Code, created.Body.String())
	}
	settledCommentDeliveries(t, database, decodeMentionedComment(t, created).ID)
	if got := readLookups(); !slices.Equal(got, []string{"reviewer", "auditor"}) {
		t.Fatalf("route lookups = %#v, want the stale reviewer then the locked auditor", got)
	}
	events := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/events", nil, "alice")
	if events.Code != http.StatusOK || !strings.Contains(events.Body.String(), `"suppressed_route":"role:auditor"`) {
		t.Fatalf("suppression after the route moved: status=%d body=%s", events.Code, events.Body.String())
	}

	// A route that keeps moving is refused rather than decided from a stale resolution: each of the
	// two resolutions finds the route moved under the lock. The second change asks for the lock
	// once the comment's first write waits for it, so that write is granted it first and reads the
	// first move, and the second change then holds the lock while the comment resolves again.
	lookupsMu.Lock()
	lookups = nil
	lookupsMu.Unlock()
	callHandler, callPID = oneConnectionHandler(t, deps)
	first := beginRouteChange()
	if err := takeLock(first); err != nil {
		t.Fatalf("take the issue's owner lock for the first move: %v", err)
	}
	if err := moveRoute(first, "role:moved-1"); err != nil {
		t.Fatalf("move the route to role:moved-1: %v", err)
	}
	refused := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		refused <- postMentionedComment(t, callHandler, issue.Key, map[string]any{
			"body": "The route will not hold still.", "mentions": []map[string]any{{"target": "session:s1"}},
		})
	}()
	queuedBehind(first, callPID, refused, "the comment's first resolution")
	second := beginRouteChange()
	secondPID := second.Conn().PgConn().PID()
	secondMoved := make(chan error, 1)
	go func() {
		err := takeLock(second)
		if err == nil {
			err = moveRoute(second, "role:moved-2")
		}
		secondMoved <- err
	}()
	testwait.Until(t, "the second route change to queue behind the comment's first write", func() (string, bool) {
		queued, err := storetest.QueuedBehind(ctx, first, secondPID)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("backend %d queued: %t", secondPID, queued), queued
	})
	if err := first.Commit(ctx); err != nil {
		t.Fatalf("commit the move to role:moved-1: %v", err)
	}
	if err := testwait.Receive(t, "the second route change's lock and move to role:moved-2", secondMoved); err != nil {
		t.Fatalf("move the route to role:moved-2: %v", err)
	}
	queuedBehind(second, callPID, refused, "the comment's second resolution")
	if err := second.Commit(ctx); err != nil {
		t.Fatalf("commit the move to role:moved-2: %v", err)
	}
	conflict := testwait.Receive(t, "the answer of the comment across a moving route", refused)
	if conflict.Code != http.StatusConflict || !strings.Contains(conflict.Body.String(), "ROUTE_CHANGED") {
		t.Fatalf("comment across a moving route: status=%d body=%s", conflict.Code, conflict.Body.String())
	}
	if got := readLookups(); !slices.Equal(got, []string{"auditor", "moved-1"}) {
		t.Fatalf("route lookups = %#v, want the resolution taken exactly twice before the conflict: auditor, then the first move's moved-1", got)
	}
}

// A comment the write is going to refuse costs the Envoy listener nothing. Its mentions are
// resolved before the transaction opens - one lookup each - so an owner that does not exist, or
// a suggestion on a closed issue (which still takes every other comment), has to be found first,
// from the pool, or every doomed request wakes the listener once per mention it names.
func TestACommentItsOwnerRefusesResolvesNoMention(t *testing.T) {
	t.Parallel()
	lookups := 0
	const sessions = `[{"session_id":"s1","title":"planner","capabilities":["steer"]},` +
		`{"session_id":"s2","title":"tester","capabilities":["steer"]}]`
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lookups++
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
			writeSessionRecord(t, w, sessions, "s1")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s2":
			writeSessionRecord(t, w, sessions, "s2")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(sessions))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer listener.Close()
	handler, database := newTargetedMessageHandler(t, listener.URL)
	issue := createInteractionIssue(t, handler, "TEST", "Refused before the listener", "before")
	if _, err := database.Pool.Exec(context.Background(), `
		update issues set status = 'done', closed_at = now() where key = $1
	`, issue.Key); err != nil {
		t.Fatalf("close the issue: %v", err)
	}
	mentions := map[string]any{
		"body": "Two mentions the listener must never be asked about.",
		"mentions": []map[string]any{
			{"target": "session:s1"}, {"target": "session:s2"},
		},
	}
	lookups = 0

	missing := postMentionedComment(t, handler, "TEST-404", mentions)
	if missing.Code != http.StatusNotFound {
		t.Fatalf("comment on an issue that does not exist: status=%d body=%s", missing.Code, missing.Body.String())
	}
	suggestion := map[string]any{
		"body": mentions["body"], "mentions": mentions["mentions"],
		"anchor": map[string]any{"artifact": "spec", "quote": "before"}, "suggestion": map[string]string{"replace_with": "after"},
	}
	closed := postMentionedComment(t, handler, issue.Key, suggestion)
	if closed.Code != http.StatusConflict || !strings.Contains(closed.Body.String(), `"code":"ISSUE_CLOSED"`) {
		t.Fatalf("suggestion on a closed issue: status=%d body=%s", closed.Code, closed.Body.String())
	}
	if lookups != 0 {
		t.Fatalf("the listener answered %d lookups, want none for a missing owner and a closed issue's suggestion", lookups)
	}
}

// A mention's attempt row is committed pending before its send, so the mentioned session can
// answer the frame while it is still in flight. replyComment's body branch appends
// comment.answered and records the reply, leaving no comment.delivery of its own, so the settle
// transaction still owes the receipt: without it an answered mention carries none at all, and
// neither the comment's delivery projection nor the issue event log describes the delivery that
// plainly happened.
func TestReplyDuringAMentionSendStillRecordsTheDeliveryReceipt(t *testing.T) {
	t.Parallel()
	var handler http.Handler
	replied := 0
	const sessions = `[{"session_id":"s1","title":"planner","capabilities":["btw","steer"]}]`
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
			writeSessionRecord(t, w, sessions, "s1")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(sessions))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			var request struct {
				Payload string `json:"payload"`
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Errorf("decode mention send: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			var frame struct {
				Delivery struct {
					Attempt   int    `json:"attempt"`
					CommentID string `json:"comment_id"`
					Target    string `json:"target"`
				} `json:"delivery"`
			}
			if err := json.Unmarshal([]byte(request.Payload), &frame); err != nil {
				t.Errorf("decode mention delivery frame: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			// The session answers the mention it was just woken with, before this send returns.
			reply := bearerRequest(t, handler, http.MethodPost, "/api/v1/comments/"+frame.Delivery.CommentID+"/reply", map[string]any{
				"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": frame.Delivery.Attempt,
				"target": frame.Delivery.Target, "body": "Answered before the send returned.",
			})
			if reply.Code != http.StatusCreated {
				t.Errorf("reply from inside the mention send: status=%d body=%s", reply.Code, reply.Body.String())
			}
			replied++
			_, _ = w.Write([]byte(`{"event_id":"mention-envelope","recipient":"s1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer listener.Close()
	// The server's clock is held, so the listener client's window on the mention's send never ends
	// while the session's reply is written from inside it: the send answers only once that reply
	// is done, however long it takes. The comment's lookup is answered at once and nothing here
	// meets a take-over's failure, so no timer of the server's has to fire.
	handler, database := newTargetedMessageHandlerOn(t, listener.URL, clocktest.Held())
	issue := createInteractionIssue(t, handler, "TEST", "Mention answered mid-send", "before")
	comment := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Answer this while it is still in flight.", "mentions": []map[string]any{{"target": "session:s1"}},
	}))
	// The reply settles the row while the send is in flight; the sender's settle transaction,
	// after the send returns, is what appends the receipt the answered row owes.
	receipts := awaitCommentDeliveryReceipts(t, database, comment.ID, "session:s1", 1)
	if replied != 1 {
		t.Fatalf("the session answered %d times, want exactly one reply from inside the send", replied)
	}

	attempt := commentAttemptRow(t, database, comment.ID, "session:s1", 1)
	if !strings.HasPrefix(attempt, "sent//") || strings.HasPrefix(attempt, "sent///") {
		t.Fatalf("attempt row = %q, want the reply recorded against a sent attempt", attempt)
	}
	if receipts != attempt {
		t.Fatalf("comment.delivery events for attempt 1 = %q, want the one receipt %q the answered row owes", receipts, attempt)
	}
	var answers int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from events where type = 'comment.answered'
	`).Scan(&answers); err != nil {
		t.Fatalf("count answers: %v", err)
	}
	if answers != 1 {
		t.Fatalf("comment.answered events = %d, want the session's one reply", answers)
	}
}
