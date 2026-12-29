package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

type deployedMention struct {
	database *store.Store
	listener *mentionListener
	comment  string
}

func handPreviousBuildsFrame(t *testing.T, listenerURL, session, body, key string) {
	t.Helper()
	encoded, err := json.Marshal(map[string]string{
		"target_session": session, "source": "dispatch", "message": body, "idempotency_key": key,
	})
	if err != nil {
		t.Fatalf("encode the previous build's send: %v", err)
	}
	response, err := http.Post(listenerURL+"/v1/messages/send", "application/json", bytes.NewReader(encoded))
	if err != nil {
		t.Fatalf("the previous build's send: %v", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("the previous build's send: status=%d, want 200", response.StatusCode)
	}
}

func aMentionThePreviousBuildDelivered(t *testing.T, body string) deployedMention {
	t.Helper()
	listener, state := newMentionListener(t)
	state.dropRepeats()
	stopping, stop := context.WithCancel(t.Context())
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{
		envoyURL: listener.URL, lifetime: stopping,
	})
	issue := createInteractionIssue(t, handler, "TEST", "A mention across a deploy", "before")
	stop()
	comment := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body": body, "mentions": []map[string]any{{"target": "session:s1"}},
	}))
	asAnOlderBuildsAttempts(t, database, comment.ID, 0)
	if !unclaimedPending(t, database, comment.ID, "session:s1") {
		t.Fatal("the stopping process sent the mention itself, so the frame the previous build sent is not the test's")
	}
	handPreviousBuildsFrame(t, listener.URL, "s1", body, comment.ID+":session:s1:steer")
	ageAttempts(t, database, comment.ID)
	next, stopNext := context.WithCancel(t.Context())
	mux := http.NewServeMux()
	deployed := register(mux, next, deps)
	runRelayBeside(t, deployed)
	testcleanup.Add(t, func() {
		stopNext()
		waitBackgroundOf(t, deployed)
	})
	return deployedMention{
		database: database, listener: state, comment: comment.ID,
	}
}

// A mention the previous build delivered is handed to its session once when this build's relay
// adopts and resends the attempt that build left behind: the resend goes under the key the frame
// that landed went under, so the recipient's host drops it and the attempt records a duplicate. The
// attempt is old before the outbox starts: an outbox adopts when it takes its hold, and then once a
// minute.
func TestAMentionThePreviousBuildDeliveredIsDroppedAsARepeatAfterTheDeploy(t *testing.T) {
	t.Parallel()
	const body = "The build that sent this one is gone."
	deployed := aMentionThePreviousBuildDelivered(t, body)
	waitForCommentDeliveries(t, deployed.database, deployed.comment, "no attempt pending", attemptsSettled)

	sends, keys, handedOver := framesOf(deployed.listener, "s1", body)
	if handedOver != 1 {
		t.Fatalf("s1 was handed %d frames of the comment, want the previous build's alone: this "+
			"build's resend repeats its key and the host drops it", handedOver)
	}
	wantKey := model.CommentMentionIdempotencyKey(deployed.comment, "session:s1", "steer", 1)
	if sends != 2 || !slices.Equal(keys, []string{wantKey}) {
		t.Fatalf("the listener took %d sends of the comment under keys %v, want the previous "+
			"build's and this build's resend, both under the attempt's key %q", sends, keys, wantKey)
	}
	var state string
	var duplicate bool
	if err := deployed.database.Pool.QueryRow(context.Background(), `
		select state, duplicate from comment_deliveries where comment_id = $1 and target = 'session:s1'
	`, deployed.comment).Scan(&state, &duplicate); err != nil {
		t.Fatalf("read the attempt this build sent: %v", err)
	}
	if state != "sent" || !duplicate {
		t.Fatalf("the attempt this build sent = %s/duplicate=%v, want it sent and recorded a "+
			"duplicate of the frame the previous build delivered", state, duplicate)
	}
}
