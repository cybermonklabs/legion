//go:build testhooks

package apitest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func DescribeReplyBlock(block *model.ReplyBlock) string {
	encoded, err := json.Marshal(block)
	if err != nil {
		return fmt.Sprintf("%+v (%v)", block, err)
	}
	return string(encoded)
}

func RequireReplyBlock(t *testing.T, step string, got, want *model.ReplyBlock) {
	t.Helper()
	same := (got == nil) == (want == nil)
	if same && got != nil {
		plain, wanted := *got, *want
		plain.EditedAt, wanted.EditedAt = nil, nil
		same = plain == wanted && SameInstant(got.EditedAt, want.EditedAt)
	}
	if !same {
		t.Fatalf("%s: reply_block = %s, want %s", step, DescribeReplyBlock(got), DescribeReplyBlock(want))
	}
}

func RequireRefusal(t *testing.T, step string, response *httptest.ResponseRecorder, code, message string) {
	t.Helper()
	body := response.Body.String()
	if response.Code != http.StatusBadRequest || !strings.Contains(body, `"code":"`+code+`"`) || !strings.Contains(body, message) {
		t.Fatalf("%s: status=%d body=%s, want 400 %s saying %q", step, response.Code, body, code, message)
	}
}

type CommentThreadRead struct {
	Comment model.Comment   `json:"comment"`
	Replies []model.Comment `json:"replies"`
}

func ReadCommentThread(t *testing.T, handler http.Handler, id string) CommentThreadRead {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodGet, "/api/v2/comments/"+id, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read comment %s: status=%d body=%s", id, response.Code, response.Body.String())
	}
	return DecodeCommentThread(t, response.Body.Bytes())
}

func DecodeCommentThread(t testing.TB, body []byte) CommentThreadRead {
	t.Helper()
	return DecodeThread(t, body, func(read *CommentThreadRead) any { return &read.Comment })
}
