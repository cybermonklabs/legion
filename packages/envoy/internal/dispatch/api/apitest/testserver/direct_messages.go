//go:build testhooks

package testserver

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func DirectConversationFrom(t *testing.T, login string) (http.Handler, *store.Store, model.Message, func(body string) *httptest.ResponseRecorder, *[]map[string]any) {
	t.Helper()
	return DirectConversationOn(t, login, TestServerOptions{})
}

func DirectConversationOn(t *testing.T, login string, options TestServerOptions) (http.Handler, *store.Store, model.Message, func(body string) *httptest.ResponseRecorder, *[]map[string]any) {
	t.Helper()
	live := true
	sent := []map[string]any{}
	listener := apitest.SessionListener(t, &live, &sent)
	testcleanup.Add(t, listener.Close)
	options.EnvoyURL = listener.URL
	handler, database, _ := NewTestServer(t, options)
	created := apitest.PostAgentMessage(t, handler, "s1", map[string]any{
		"body": "Where is the dashboard?", "delivery": "aside",
	}, login)
	if created.Code != http.StatusCreated {
		t.Fatalf("direct message: status=%d body=%s", created.Code, created.Body.String())
	}
	root := apitest.DecodeBody[model.Message](t, created)
	AwaitIntentsSettled(t, database, root.ID)
	reply := func(body string) *httptest.ResponseRecorder {
		return apitest.ReplyTo(t, handler, root.ID, body)
	}
	return handler, database, root, reply, &sent
}

func UnreadReplies(t *testing.T, handler http.Handler, login, sessionID string) core.UserAgentStateForTest {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/me/agents/state", nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("%s agent state: status=%d body=%s", login, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[map[string]core.UserAgentStateForTest](t, response)[sessionID]
}

func WindowEntry(t *testing.T, handler http.Handler, login, sessionID, rootID string) conversations.AgentConversationReadForTest {
	t.Helper()
	window := apitest.DecodeBody[[]conversations.AgentConversationReadForTest](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/agents/"+sessionID+"/messages", nil, login))
	for _, read := range window {
		if read.Message.ID == rootID {
			return read
		}
	}
	t.Fatalf("window of %d conversations does not hold %s", len(window), rootID)
	return conversations.AgentConversationReadForTest{}
}

func UnreadRepliesShownInWindow(t *testing.T, handler http.Handler, sessionID string, state core.UserAgentStateForTest) int {
	t.Helper()
	watermark := time.Time{}
	for _, at := range []*string{state.ReadThrough, state.ClearedBefore} {
		if at == nil {
			continue
		}
		if parsed := apitest.ParseTimestamp(t, *at); parsed.After(watermark) {
			watermark = parsed
		}
	}
	window := apitest.DecodeBody[[]conversations.AgentConversationReadForTest](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/agents/"+sessionID+"/messages", nil, "ALICE"))
	shown := 0
	for _, read := range window {
		if !read.Unread {
			continue
		}
		for _, reply := range read.Replies {
			if reply.Author.Kind == "session" && reply.Author.ID == sessionID && reply.CreatedAt.After(watermark) {
				shown++
			}
		}
	}
	return shown
}
