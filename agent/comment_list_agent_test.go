//go:build testhooks

package conversations_test

import (
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

// TestTheCommentListHoldsTheConversationsWithAnAgent compares agent= with GET /api/v2/agents/{session_id}/comments for two readers:
// the threads, their order, the replies, what is unread, and the request key that the sender alone is told.
func TestTheCommentListHoldsTheConversationsWithAnAgent(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDirectPostRig(t)
	key, direct := uuid.NewString(), "/api/v2/agents/"+apitest.DirectSession+"/comments"
	sent := testserver.CreatedID(t, apitest.KeyedRequest(t, rig.Handler, http.MethodPost, direct,
		map[string]any{"body": apitest.DirectText("A keyed direct post"), "delivery": "steer"}, "alice", key))
	testserver.AwaitIntentsSettled(t, rig.Database, sent)
	quiet := rig.Post(t, apitest.DirectSession, apitest.DirectText("A direct post that nobody answers"))
	rig.Post(t, apitest.StrangerSession, apitest.DirectText("A direct post to another agent"))
	naming := testserver.CreatedID(t, rig.AnsweredComment(t, "/api/v1/issues/"+rig.Issue+"/comments",
		apitest.Mentioning("A comment that names the agent", "session:"+apitest.DirectSession)))
	answer := testserver.CreatedID(t, apitest.BearerRequest(t, rig.Handler, http.MethodPost, "/api/v1/comments/"+sent+"/direct-replies",
		map[string]any{"actor": apitest.SessionActorOf(apitest.DirectSession), "attempt": 1, "body": "The agent answers."}))

	read := func(login, address string) agentCommentsPage {
		t.Helper()
		return readAgentComments(t, apitest.DispatchRequest(t, rig.Handler, http.MethodGet, address, nil, login))
	}
	list := "/api/v2/comments?agent=" + apitest.DirectSession
	threads := list + "&reply_to=none&include=replies&sort=-last_activity_at"
	for _, login := range []string{"alice", "bob"} {
		for _, unread := range []string{"unread=false", "unread=true"} {
			got, want := read(login, threads+"&"+unread), read(login, direct+"?"+unread)
			if !reflect.DeepEqual(got, want) {
				t.Errorf("%s reads the conversations %s\n%+v\nwant those of the agent's own address\n%+v", login, unread, got, want)
			}
		}
	}
	whole := read("alice", threads)
	if len(whole.Items) != 3 || whole.Items[0].ID != sent || !whole.Items[0].Unread || whole.Items[0].SendRequestKey == nil || *whole.Items[0].SendRequestKey != key {
		t.Errorf("alice's conversations are %+v, want three and first the answered one, unread and with its key %s", whole, key)
	}
	for address, want := range map[string][]string{
		list:                                   {sent, quiet, naming, answer},
		list + "&issue=" + rig.Issue:           {naming},
		"/api/v2/comments?agent=no-such-agent": {},
	} {
		if got := read("alice", address); !slices.Equal(got.roots(), want) || got.Total != len(want) {
			t.Errorf("GET %s gives %q, %d in all, want %q", address, got.roots(), got.Total, want)
		}
	}
	apitest.RequireDirectRefusal(t, "the agent's own token", rig.AsSession(t, rig.SessionToken(apitest.DirectSession, true), http.MethodGet, list, nil),
		http.StatusForbidden, "OAUTH_SCOPE_REQUIRED", apitest.DirectText("A keyed direct post"))
}
