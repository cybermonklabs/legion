//go:build testhooks

package testserver

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/conversations"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
)

func (f *AnswersFixture) FollowThread(t *testing.T, method, commentID, session string) {
	t.Helper()
	response := apitest.SessionRequest(t, f.Handler, method, "/api/v1/comments/"+commentID+"/followers/"+session, map[string]any{
		"actor": apitest.AnswersActor(session),
	})
	if response.Code != http.StatusNoContent {
		t.Fatalf("%s %s as a follower of the thread of comment %s: status=%d body=%s", method, session, commentID, response.Code, response.Body.String())
	}
}

func (f *AnswersFixture) Reaches(t *testing.T, commentID, session string) bool {
	t.Helper()
	return slices.Contains(f.Destinations(t, "comment.created", commentID), contracts.LegacyAgentSubject(session))
}

func (f *AnswersFixture) ThreadFollowersOf(t *testing.T, version, commentID string) []conversations.CommentThreadFollowerForTest {
	t.Helper()
	response := apitest.DispatchRequestBearer(t, f.Handler, version+"/comments/"+commentID+"/followers")
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"followers":[`) {
		t.Fatalf("GET %s/comments/%s/followers under the shared token: status=%d body=%s, want 200 and a list of followers",
			version, commentID, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[conversations.CommentThreadFollowersForTest](t, response).Followers
}

func (f *AnswersFixture) RequireThreadFollowers(t *testing.T, commentID, when string, want []conversations.CommentThreadFollowerForTest) {
	t.Helper()
	for _, version := range []string{"/api/v1", "/api/v2"} {
		if got := f.ThreadFollowersOf(t, version, commentID); !slices.Equal(got, want) {
			t.Fatalf("%s, %s/comments/%s/followers lists %+v, want %+v", when, version, commentID, got, want)
		}
	}
}
