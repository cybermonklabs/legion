//go:build testhooks

package apitest

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

type CommentMentionRead struct {
	Target    string  `json:"target"`
	Delivery  string  `json:"delivery"`
	SessionID *string `json:"session_id"`
}

type CommentDeliveryRead struct {
	CommentID string  `json:"comment_id"`
	Target    string  `json:"target"`
	Attempt   int     `json:"attempt"`
	Delivery  string  `json:"delivery"`
	SessionID *string `json:"session_id"`
	State     string  `json:"state"`
	Error     *string `json:"error"`
	ReplyID   *string `json:"reply_id"`
}

type MentionedCommentRead struct {
	ID         string                `json:"id"`
	Body       string                `json:"body"`
	ReplyTo    *string               `json:"reply_to"`
	Mentions   []CommentMentionRead  `json:"mentions"`
	Deliveries []CommentDeliveryRead `json:"deliveries"`
}

func PostMentionedComment(t *testing.T, handler http.Handler, issueKey string, input map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/comments", input, "alice")
}

func DecodeMentionedComment(t *testing.T, response *httptest.ResponseRecorder) MentionedCommentRead {
	t.Helper()
	if response.Code != http.StatusCreated {
		t.Fatalf("create mentioned comment: status=%d body=%s", response.Code, response.Body.String())
	}
	return DecodeBody[MentionedCommentRead](t, response)
}

func AttemptsSettled(attempts []model.CommentDelivery) bool {
	for _, attempt := range attempts {
		if attempt.State == "pending" {
			return false
		}
	}
	return len(attempts) > 0
}
