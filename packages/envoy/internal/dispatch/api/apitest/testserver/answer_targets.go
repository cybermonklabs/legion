//go:build testhooks

package testserver

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
)

func RequireAnswerTargetInThread(t *testing.T, handler http.Handler, path, id, target string) {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", path, response.Code, response.Body.String())
	}
	var thread conversations.MessageReadForTest
	if strings.HasPrefix(path, "/api/v2/") {
		read := apitest.DecodeBody[conversations.MessageReadV2ForTest](t, response)
		thread = conversations.MessageReadForTest{Message: conversations.MessageReadV2ShapedMessageForTest(&read), Replies: read.Replies}
	} else {
		thread = apitest.DecodeBody[conversations.MessageReadForTest](t, response)
	}
	if thread.Message.ID == id {
		apitest.RequireStoredAnswerTarget(t, path, thread.Message.Message, id, target)
		return
	}
	for _, reply := range thread.Replies {
		if reply.ID == id {
			apitest.RequireStoredAnswerTarget(t, path, reply.Message, id, target)
			return
		}
	}
	t.Fatalf("GET %s holds no post %s: %s", path, id, response.Body.String())
}

func RequireAnswerTargetInIssueList(t *testing.T, handler http.Handler, issue, id, target string) {
	t.Helper()
	path := "/api/v1/issues/" + issue + "/messages"
	response := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", path, response.Code, response.Body.String())
	}
	for _, thread := range apitest.DecodeBody[[]conversations.MessageReadForTest](t, response) {
		for _, reply := range thread.Replies {
			if reply.ID == id {
				apitest.RequireStoredAnswerTarget(t, path, reply.Message, id, target)
				return
			}
		}
	}
	t.Fatalf("GET %s holds no reply %s: %s", path, id, response.Body.String())
}
