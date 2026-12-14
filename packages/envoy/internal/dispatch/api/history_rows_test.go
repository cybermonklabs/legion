package api

import (
	"context"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// An edit of a comment or of a message through its own route, to a body longer than its event
// carries (body_truncated), commits the post's typed history row with the whole body (INFRA-7377,
// R4): the trigger on events reads the post's row as the event's insert finds it, and each route
// queues the post's row, and the post_body_history row of the body it replaces, before its event,
// which docs.Ledger and store.RunWrite send in the order queued. The row also copies the body the
// edit replaced.
func TestAHistoryRowCommitsWithItsWrite(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "HIST", "History rows", "before")
	long := paragraphBody(2, 20_000)
	part, truncated := model.EventBody(long)
	if !truncated {
		t.Fatalf("a body of %d units rides whole in an event; the test needs one the event cuts", itemblocks.Units16(long))
	}
	comment := createThreadComment(t, handler, issue.Key, map[string]any{"body": "The comment as first written."}, "alice")
	message := createIssueMessage(t, handler, issue.Key, map[string]any{"body": "The message as first written."}, "alice")

	for _, post := range []struct {
		name, route, history, column, id, kind, replaced string
	}{
		{"a comment", "/api/v1/comments/", "comments_history", "comment_id", comment.ID, "comment.edited", "The comment as first written."},
		{"a message", "/api/v1/messages/", "messages_history", "message_id", message.ID, "message.edited", "The message as first written."},
	} {
		t.Run(post.name, func(t *testing.T) {
			if edited := dispatchRequest(t, handler, http.MethodPatch, post.route+post.id, map[string]any{"body": long}, "alice"); edited.Code != http.StatusOK {
				t.Fatalf("edit %s: status=%d body=%.300s", post.name, edited.Code, edited.Body.String())
			}
			var body, payloadBody, replaced string
			var bodyTruncated bool
			if err := database.Pool.QueryRow(context.Background(), `
				select h.body, h.payload_body, h.body_truncated, h.replaced_body
				from public.`+post.history+` h
				where h.`+post.column+` = $1 and h.kind = $2
				order by h.event_id desc limit 1`, post.id, post.kind).Scan(&body, &payloadBody, &bodyTruncated, &replaced); err != nil {
				t.Fatalf("read the history row of %s's edit: %v", post.name, err)
			}
			if body != long || !bodyTruncated || payloadBody != part {
				t.Errorf("the history row of %s's edit holds a body of %d units (body_truncated %t, payload_body of %d units), want the whole %d units (true, %d units)",
					post.name, itemblocks.Units16(body), bodyTruncated, itemblocks.Units16(payloadBody), itemblocks.Units16(long), itemblocks.Units16(part))
			}
			if replaced != post.replaced {
				t.Errorf("the history row of %s's edit copies the replaced body %q, want %q", post.name, replaced, post.replaced)
			}
		})
	}
}
