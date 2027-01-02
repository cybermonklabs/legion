//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func MentionRole(t *testing.T, handler http.Handler, database *store.Store, issue, role, writer string) (string, model.CommentDelivery) {
	t.Helper()
	comment := apitest.DecodeMentionedComment(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
		"body": "Can the role explain this?", "delivery": "btw", "mentions": []map[string]any{{"target": "role:" + role}},
	}, writer))
	settled := SettledCommentDeliveries(t, database, comment.ID)
	if len(settled) != 1 {
		t.Fatalf("the mention of role:%s has attempts %#v, want one", role, settled)
	}
	return comment.ID, settled[0]
}

func MessageRole(t *testing.T, handler http.Handler, database *store.Store, issue, role, writer string) (string, model.MessageDelivery) {
	t.Helper()
	message := apitest.CreateIssueMessage(t, handler, issue, map[string]any{
		"body": "Who holds this?", "target": "role:" + role, "delivery": "aside",
	}, writer)
	if len(message.Deliveries) != 1 {
		t.Fatalf("the message to role:%s has attempts %#v, want one", role, message.Deliveries)
	}
	return message.ID, SettledMessageDelivery(t, database, message.ID, 1)
}
