package api

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// acceptedSendAnswered: alice sends body to s1 as a Send, s1 accepts attempt 1 as its user turn
// (as pi-envoy does before it runs a typed command) and answers it with reply, carrying the
// command outcome when one is given (pi-envoy's typedInputAnswer).
func acceptedSendAnswered(t *testing.T, body, reply, outcome string) (http.Handler, string) {
	t.Helper()
	live := true
	sent := []map[string]any{}
	listener := sessionListener(t, &live, &sent)
	testcleanup.Add(t, listener.Close)
	handler, _, _ := newTestServer(t, testServerOptions{envoyURL: listener.URL})
	created := postAgentMessage(t, handler, "s1", map[string]any{"body": body, "delivery": "steer"}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("send: %d %s", created.Code, created.Body.String())
	}
	root := decodeBody[model.Message](t, created)
	if accepted := acceptDelivery(t, handler, root.ID, 1, "s1"); accepted.Code != http.StatusOK {
		t.Fatalf("accept: %d %s", accepted.Code, accepted.Body.String())
	}
	input := map[string]any{"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 1, "body": reply}
	if outcome != "" {
		input["command_outcome"] = outcome
	}
	answered := bearerRequest(t, handler, http.MethodPost, "/api/v1/messages/"+root.ID+"/reply", input)
	if answered.Code != http.StatusCreated {
		t.Fatalf("reply: %d %s", answered.Code, answered.Body.String())
	}
	return handler, root.ID
}

// A live-view command receipt is not an Inbox row: the person ran /model from the live view, the
// session took it as a turn and answered with the command's printout, and the Inbox lists no row
// for it in any state.
func TestLiveViewCommandReceiptIsNoInboxRow(t *testing.T) {
	t.Parallel()
	handler, root := acceptedSendAnswered(t, "/model claude-sonnet", "Model: claude-sonnet", "ran")
	for _, state := range []string{"unread", "inbox"} {
		page := getMyReplies(t, handler, "alice", "?kind=reply,agent&state="+state)
		if listsThread(page, root) {
			t.Errorf("state=%s: the live view's /model command receipt %s is an Inbox row: total=%d", state, root, page.Total)
		}
	}
}

// Control: the same setup, same login and same reads list an accepted Send's ordinary answer,
// so the probe's reads can see an accepted root's row.
func TestAcceptedSendAnswerIsAnInboxRow(t *testing.T) {
	t.Parallel()
	handler, root := acceptedSendAnswered(t, "Why are you flooded?", "Because of the fan-out.", "")
	for _, state := range []string{"unread", "inbox"} {
		page := getMyReplies(t, handler, "alice", "?kind=reply,agent&state="+state)
		if !listsThread(page, root) {
			t.Errorf("state=%s: the accepted Send's answer %s is not an Inbox row: total=%d", state, root, page.Total)
		}
	}
}
