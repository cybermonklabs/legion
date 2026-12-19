package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
)

// A stream refusal settles the comment's attempt, rather than looking like a listener
// replacement that the sender or delivery sweep should send through again.
func TestACommentDeliveryTheStreamRefusesIsRecordedAsTheListenersRefusal(t *testing.T) {
	t.Parallel()
	const refusal = "envoy: the message bus stream refused the message, and refuses it however often it is sent: nats: invalid operation on sealed stream"
	lookup, _ := newMentionListener(t)
	var sends atomic.Int32
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send" {
			sends.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"code":"stream_refused","error":"` + refusal + `"}`))
			return
		}
		lookup.Config.Handler.ServeHTTP(w, r)
	}))
	defer listener.Close()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{
		envoyURL: listener.URL, clock: clocktest.Held(),
	})
	issue := createInteractionIssue(t, handler, "TEST", "A stream refuses a comment", "before")
	comment := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "This comment cannot be stored.", "mentions": []map[string]any{{"target": "session:s1"}},
	}))
	attempts := settledCommentDeliveries(t, database, comment.ID)
	if len(attempts) != 1 {
		t.Fatalf("the refused comment has %d attempts, want one: %+v", len(attempts), attempts)
	}
	attempt := attempts[0]
	if attempt.State != "failed" || attempt.Error == nil || *attempt.Error != refusal || attempt.EnvelopeID != nil {
		t.Fatalf("the stream-refused attempt = %+v (error %v), want failed with exactly the listener's refusal %q and no envelope", attempt, attempt.Error, refusal)
	}
	ageAttempts(t, database, comment.ID)
	if err := served.resumeOwedDeliveries(context.Background()); err != nil {
		t.Fatalf("sweep after the refusal: %v", err)
	}
	if got := sends.Load(); got != 1 {
		t.Fatalf("the listener received %d sends, want the one refused attempt and no resend", got)
	}
	if after := settledCommentDeliveries(t, database, comment.ID); len(after) != 1 || after[0].State != "failed" {
		t.Fatalf("attempts after the delivery sweep = %+v, want the original failed attempt alone", after)
	}
}
