package api

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestAnAttemptNumberAReplyNamesAboveTheColumnsRangeIsNotFoundNotAFault(t *testing.T) {
	t.Parallel()
	listener, _ := closedIssueListener(t)
	handler, database := newTargetedMessageHandler(t, listener.URL)
	issue := createInteractionIssue(t, handler, "TEST", "Reply attempts", "before")
	comment := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Look at this.", "mentions": []map[string]any{{"target": "session:s1"}},
	}))
	if settled := settledCommentDeliveries(t, database, comment.ID); len(settled) != 1 || settled[0].State != "sent" {
		t.Fatalf("the mention's attempts = %#v, want attempt 1 sent", settled)
	}
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
		"body": "Did this ship?", "target": "session:s1", "delivery": "btw",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("a message to s1: status=%d body=%s", created.Code, created.Body.String())
	}
	message := decodeBody[model.Message](t, created)

	routes := []struct {
		path, v2Path, code string
		body               func(attempt int) map[string]any
	}{
		{
			path: "/api/v1/comments/" + comment.ID + "/reply", v2Path: "/api/v2/comments/" + comment.ID + "/replies", code: "COMMENT_NOT_FOUND",
			body: func(attempt int) map[string]any {
				return map[string]any{"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": attempt,
					"target": "session:s1", "body": "Looked."}
			},
		},
		{
			path: "/api/v1/messages/" + message.ID + "/reply", v2Path: "/api/v2/messages/" + message.ID + "/replies", code: "MESSAGE_NOT_FOUND",
			body: func(attempt int) map[string]any {
				return map[string]any{"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": attempt, "body": "It shipped."}
			},
		},
	}
	for _, route := range routes {
		for _, path := range []string{route.path, route.v2Path} {
			for _, attempt := range []int{2147483648, 3000000000, 2147483647} {
				response := bearerRequest(t, handler, http.MethodPost, path, route.body(attempt))
				if response.Code != http.StatusNotFound || responseCode(t, response) != route.code {
					t.Errorf("%s with attempt %d: status=%d body=%s, want 404 %s", path, attempt, response.Code, response.Body.String(), route.code)
				}
			}
		}
		if response := bearerRequest(t, handler, http.MethodPost, route.path, route.body(1)); response.Code != http.StatusCreated {
			t.Errorf("%s with attempt 1 (the control): status=%d body=%s, want 201", route.path, response.Code, response.Body.String())
		}
	}
}
