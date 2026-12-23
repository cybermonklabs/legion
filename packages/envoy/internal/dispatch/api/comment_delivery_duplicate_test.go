package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestCommentMentionThatLandedThenMissedTheReceiptIsNotDeliveredTwiceOnRetry(t *testing.T) {
	t.Parallel()
	var calls listenerCalls
	var listenerState struct {
		sync.Mutex
		keys      []string
		delivered map[string]struct{}
		answering bool
	}
	listenerState.delivered = map[string]struct{}{}
	const sessions = `[{"session_id":"s1","title":"planner","capabilities":["steer"]}]`
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer calls.took()()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
			writeSessionRecord(t, w, sessions, "s1")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(sessions))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			var request struct {
				TargetSession  string `json:"target_session"`
				IdempotencyKey string `json:"idempotency_key"`
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Errorf("decode mention send: %v", err)
			}
			listenerState.Lock()
			listenerState.keys = append(listenerState.keys, request.IdempotencyKey)
			missing := !listenerState.answering
			key := request.IdempotencyKey + "@" + request.TargetSession
			_, held := listenerState.delivered[key]
			listenerState.delivered[key] = struct{}{}
			listenerState.Unlock()
			if missing {
				done := calls.holding()
				<-r.Context().Done()
				done()
				return
			}
			if held {
				_, _ = w.Write([]byte(`{"event_id":"mention-envelope-2","recipient":"s1","duplicate":true}`))
				return
			}
			_, _ = w.Write([]byte(`{"event_id":"mention-envelope","recipient":"s1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer listener.Close()
	clock := clocktest.New(time.Now())
	calls.on(clock)
	handler, database := newTargetedMessageHandlerOn(t, listener.URL, clock)
	issue := createInteractionIssue(t, handler, "TEST", "A mention that landed then timed out", "before")
	comment := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "The mention landed; the answer did not.", "mentions": []map[string]any{{"target": "session:s1"}},
	}))
	relayOutOfItsRetriesOn(t, database, clock, &calls, comment.ID)
	deliveries := settledCommentDeliveriesOn(t, database, comment.ID, clock, &calls)
	if len(deliveries) != 1 || deliveries[0].State != "failed" {
		t.Fatalf("first attempt = %#v, want it recorded failed once every try missed its receipt", deliveries)
	}
	listenerState.Lock()
	listenerState.answering = true
	listenerState.Unlock()

	retry := dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/deliveries", map[string]any{
		"delivery": "steer",
	}, "alice")
	if retry.Code != http.StatusCreated {
		t.Fatalf("retry the failed mention: status=%d body=%s", retry.Code, retry.Body.String())
	}

	listenerState.Lock()
	keys := append([]string(nil), listenerState.keys...)
	delivered := len(listenerState.delivered)
	listenerState.Unlock()
	original := comment.ID + ":session:s1:steer"
	if len(keys) < 2 || slices.ContainsFunc(keys, func(key string) bool { return key != original }) {
		t.Fatalf("mention send keys = %#v, want every send under the target-and-mode key %q", keys, original)
	}
	if delivered != 1 {
		t.Fatalf("the listener delivered %d distinct keys %#v, want the agent to receive the mention once", delivered, keys)
	}

	var state string
	var duplicate bool
	if err := database.Pool.QueryRow(context.Background(), `
		select state, duplicate from comment_deliveries
		where comment_id = $1 and target = 'session:s1' order by attempt desc limit 1
	`, comment.ID).Scan(&state, &duplicate); err != nil {
		t.Fatalf("read the retried mention attempt: %v", err)
	}
	if state != "sent" || !duplicate {
		t.Fatalf("retried mention attempt = %s/duplicate=%v, want sent and duplicate", state, duplicate)
	}
}

func TestResolutionTimeoutDoesNotClaimTheMessageMayHaveLanded(t *testing.T) {
	t.Parallel()
	held := make(chan struct{})
	var calls listenerCalls
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer calls.took()()
		if r.Method == http.MethodGet && (r.URL.Path == "/v1/registry/s1" || r.URL.Path == "/v1/sessions") {
			defer calls.holding()()
			select {
			case <-held:
			case <-r.Context().Done():
			}
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer func() {
		close(held)
		listener.Close()
	}()
	clock := clocktest.New(time.Now())
	calls.on(clock)
	handler, database := newTargetedMessageHandlerOn(t, listener.URL, clock)
	issue := createInteractionIssue(t, handler, "TEST", "A resolution that timed out", "before")

	sent := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		sent <- dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
			"body": "The listener never answered the lookup.", "target": "session:s1", "delivery": "steer",
		}, "alice")
	}()
	created := answerWhileCallsAreHeld(t, clock, &calls, sent)
	if created.Code != http.StatusCreated {
		t.Fatalf("create targeted message: status=%d body=%s", created.Code, created.Body.String())
	}
	message := decodeBody[model.Message](t, created)
	relayOutOfItsRetriesOn(t, database, clock, &calls, message.ID)
	settled := settledMessageDeliveryOn(t, database, message.ID, 1, clock, &calls)
	if settled.State != "failed" {
		t.Fatalf("attempt = %#v, want it recorded failed", settled)
	}
	failure := ""
	if settled.Error != nil {
		failure = *settled.Error
	}
	if strings.Contains(failure, "may already have been delivered") {
		t.Fatalf("resolution-timeout error = %q, but nothing was sent", failure)
	}
	if failure == "" {
		t.Fatalf("resolution-timeout attempt recorded no error at all")
	}
}
