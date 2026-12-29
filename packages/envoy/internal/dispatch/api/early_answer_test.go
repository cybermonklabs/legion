package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestASessionAnswersAnAttemptBeforeItsFirstTry: the attempt a post opens for session:S names no
// session until the relay tries it, and its committed intent names S. So S's answer is taken
// before that try, on an issue comment and on a direct post, and another session's is refused.
// The answer ends the attempt, and the relay then sends nothing for it.
//
// Production change that fails it: judge an answer by the attempt's recorded session alone, and S
// is refused; or send an attempt whose intent is still pending whatever the attempt's state, and
// the listener is given the answered post.
func TestASessionAnswersAnAttemptBeforeItsFirstTry(t *testing.T) {
	t.Parallel()
	target := "session:" + directSession
	for _, post := range []struct {
		name   string
		write  func(rig *directPostRig) *httptest.ResponseRecorder
		answer string
	}{
		{
			name: "an issue comment",
			write: func(rig *directPostRig) *httptest.ResponseRecorder {
				return dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+rig.issue+"/comments", map[string]any{
					"body": directText("A question on the issue"), "mentions": []map[string]any{{"target": target}},
				}, "alice")
			},
			answer: "/reply",
		},
		{
			name: "a direct post",
			write: func(rig *directPostRig) *httptest.ResponseRecorder {
				return dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/agents/"+directSession+"/comments", map[string]any{
					"body": directText("A question in the conversation"), "delivery": "steer",
				}, "alice")
			},
			answer: "/direct-replies",
		},
	} {
		t.Run(post.name, func(t *testing.T) {
			t.Parallel()
			modes := []string{"btw", "aside", "steer"}
			listener := newReadAsBeforeListener(t, map[string]readAsBeforeSession{
				directSession:   {title: "alpha", capabilities: modes},
				strangerSession: {title: "beta", capabilities: modes},
			}, nil)
			rig := &directPostRig{intentRig: newIntentRig(t, "REL", listener, nil, testServerOptions{})}
			written := post.write(rig)
			if written.Code != http.StatusCreated {
				t.Fatalf("write %s: status=%d body=%s, want 201", post.name, written.Code, written.Body.String())
			}
			id := decodeBody[model.Comment](t, written).ID
			attempt := func() model.CommentDelivery {
				t.Helper()
				read, err := loadCommentDelivery(t.Context(), rig.database.Pool, id, target, 1)
				if err != nil {
					t.Fatalf("read the attempt of %s: %v", post.name, err)
				}
				return read
			}
			if intents := intentsOf(t, rig.database, id); len(intents) != 1 || intents[0].State != model.IntentPending || intents[0].FirstTriedAt != nil {
				t.Fatalf("the intents of %s are %+v, want one the relay has not tried", post.name, intents)
			}
			if opened := attempt(); opened.State != model.DeliveryStatePending || opened.SessionID != nil {
				t.Fatalf("the attempt of %s is %+v, want it pending for no recorded session", post.name, opened)
			}
			answer := func(session string) *httptest.ResponseRecorder {
				return bearerRequest(t, rig.handler, http.MethodPost, "/api/v1/comments/"+id+post.answer, map[string]any{
					"actor": sessionActorOf(session), "target": target, "attempt": 1, "body": "The answer of " + session,
				})
			}
			if refused := answer(strangerSession); refused.Code != http.StatusForbidden {
				t.Errorf("another session's answer to %s: status=%d body=%s, want 403", post.name, refused.Code, refused.Body.String())
			}
			taken := answer(directSession)
			if taken.Code != http.StatusCreated {
				t.Fatalf("the session's answer to %s: status=%d body=%s, want 201", post.name, taken.Code, taken.Body.String())
			}
			reply := decodeBody[model.Comment](t, taken)
			answered := attempt()
			if answered.State == model.DeliveryStatePending || answered.ReplyID == nil || *answered.ReplyID != reply.ID {
				t.Errorf("the answered attempt of %s is %+v, want it ended with the reply %s", post.name, answered, reply.ID)
			}
			if reply.ReplyTo == nil || *reply.ReplyTo != id || reply.Body != "The answer of "+directSession {
				t.Errorf("the stored answer is %+v, want the session's text under %s", reply, id)
			}
			mark := rig.listened.mark()
			awaitIntentsSettled(t, rig.database, id)
			for _, request := range rig.listened.since(mark) {
				if request.path == "/v1/messages/send" {
					t.Errorf("the relay sent %s after the session had answered %s", request, post.name)
				}
			}
			if after := attempt(); after.State != answered.State || after.ReplyID == nil || *after.ReplyID != reply.ID {
				t.Errorf("the attempt of %s after the relay is %+v, want it as the answer left it, %+v", post.name, after, answered)
			}
		})
	}
}
