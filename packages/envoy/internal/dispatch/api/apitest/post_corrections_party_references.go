//go:build testhooks

package apitest

import (
	"net/http"
	"testing"
)

func EditMentionedComment(t *testing.T, handler http.Handler, id, body string) MentionedCommentRead {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodPatch, "/api/v1/comments/"+id, map[string]any{"body": body}, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("edit comment %s: status=%d body=%s", id, response.Code, response.Body.String())
	}
	return DecodeBody[MentionedCommentRead](t, response)
}
