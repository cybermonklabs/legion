//go:build testhooks

package testserver

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/inbox"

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
	root := SettledDirectMessage(t, handler, database, login)
	reply := func(body string) *httptest.ResponseRecorder {
		return apitest.ReplyTo(t, handler, root.ID, body)
	}
	return handler, database, root, reply, &sent
}

func SettledDirectMessage(t *testing.T, handler http.Handler, database *store.Store, login string) model.Message {
	t.Helper()
	created := apitest.PostAgentMessage(t, handler, "s1", map[string]any{
		"body": "Where is the dashboard?", "delivery": "aside",
	}, login)
	if created.Code != http.StatusCreated {
		t.Fatalf("direct message: status=%d body=%s", created.Code, created.Body.String())
	}
	message := apitest.DecodeBody[model.Message](t, created)
	AwaitIntentsSettled(t, database, message.ID)
	return message
}

func UnreadReplies(t *testing.T, handler http.Handler, login, sessionID string) inbox.UserAgentStateForTest {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/me/agents/state", nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("%s agent state: status=%d body=%s", login, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[map[string]inbox.UserAgentStateForTest](t, response)[sessionID]
}

func AgentConversations(t *testing.T, handler http.Handler, sessionID, login string) []conversations.AgentConversationReadForTest {
	t.Helper()
	rows := apitest.ReadWholeList[json.RawMessage](t, handler, "/api/v2/agents/"+sessionID+"/messages", login)
	reads := make([]conversations.AgentConversationReadForTest, len(rows))
	for index, row := range rows {
		reads[index] = apitest.DecodeThread(t, row, func(read *conversations.AgentConversationReadForTest) any { return &read.Message })
	}
	return reads
}

func WindowEntry(t *testing.T, handler http.Handler, login, sessionID, rootID string) conversations.AgentConversationReadForTest {
	t.Helper()
	window := AgentConversations(t, handler, sessionID, login)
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
	window := apitest.DecodeBody[[]api.AgentConversationReadForTest](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/agents/"+sessionID+"/messages", nil, "ALICE"))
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
