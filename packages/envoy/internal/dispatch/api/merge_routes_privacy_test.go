package api

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// Both mounts use readIssueMap on the request store: its walk and the blocker read must
// omit hidden issues together, without changing the full viewer's all-public map.
func TestBothIssueMapMountsNameNoHiddenChildOrBlocker(t *testing.T) {
	t.Parallel()
	w := newHiddenParentWorld(t, false)
	w.ok(t, "alice", http.MethodPatch, "/api/v1/issues/PUBA-3", map[string]any{"blocked_by": []string{"PRIV-1"}}, http.StatusOK)
	w.ok(t, "alice", http.MethodPatch, "/api/v1/issues/PRIV-2", map[string]any{"blocked_by": []string{"PUBA-3"}}, http.StatusOK)
	public := map[string][]byte{}
	for _, version := range []string{"v1", "v2"} {
		target := "/api/" + version + "/issues/PUBA-1/map"
		answer := w.ok(t, "alice", http.MethodGet, target, nil, http.StatusOK)
		cards := issueMapCards(decodeBody[issueMapResponse](t, answer))
		if cards["PRIV-2"].Title != "The secret child of the public parent" || cards["PUBA-3"].Title == "" {
			t.Fatalf("%s's all-public map lacks its real cross-project cards: %s", version, answer.Body.String())
		}
		mapped := decodeBody[issueMapResponse](t, answer)
		if len(mapped.Arrows) != 1 || len(mapped.Outside) != 1 || mapped.Outside[0].Key != "PRIV-1" || mapped.Outside[0].Title != "The secret parent" {
			t.Fatalf("%s's all-public map lacks its cross-project arrow or blocker: %s", version, answer.Body.String())
		}
		public[version] = bytes.Clone(answer.Body.Bytes())
		if bob := w.ok(t, "bob", http.MethodGet, target, nil, http.StatusOK); !bytes.Equal(bob.Body.Bytes(), public[version]) {
			t.Fatalf("%s's all-public map differs by reader: %s / %s", version, bob.Body.String(), public[version])
		}
	}
	makeRLSPrivate(t, w.database, w.served.deps.Events, "PRIV")
	for _, version := range []string{"v1", "v2"} {
		target := "/api/" + version + "/issues/PUBA-1/map"
		bob := w.ok(t, "bob", http.MethodGet, target, nil, http.StatusOK)
		if strings.Contains(bob.Body.String(), "PRIV-") || strings.Contains(bob.Body.String(), "The secret") {
			t.Errorf("%s map names a hidden child or blocker: %s", version, bob.Body.String())
		}
		mapped := decodeBody[issueMapResponse](t, bob)
		cards := issueMapCards(mapped)
		if len(cards) != 1 || cards["PUBA-3"].Title == "" || len(mapped.Arrows) != 0 || len(mapped.Outside) != 0 || mapped.TooMany != nil {
			t.Errorf("%s map retains hidden topology or loses its visible card: %s", version, bob.Body.String())
		}
		if alice := w.ok(t, "alice", http.MethodGet, target, nil, http.StatusOK); !bytes.Equal(alice.Body.Bytes(), public[version]) {
			t.Errorf("%s's full viewer lost the all-public map:\ngot %s\nwant %s", version, alice.Body.String(), public[version])
		}
	}
}

// The body's strong validator is not authority to read or edit a hidden comment. Exercise
// both handlers, including conditional requests and a PUT carrying the actual hidden ETag.
func TestCommentBodyHiddenReadAndPutAnswerAsMissingAndChangeNothing(t *testing.T) {
	t.Parallel()
	w := newHiddenParentWorld(t, false)
	comment := createThreadComment(t, w.handler, "PRIV-1", map[string]any{"body": "The secret comment body."}, "alice")
	_, etag := commentBodyRead(t, w.handler, comment.ID)
	before := commentBodyState(t, w.handler, w.database, "PRIV-1", comment.ID)
	serve := func(method, id, tag string) *httptest.ResponseRecorder {
		t.Helper()
		request := newDispatchRequest(t, method, "/api/v2/comments/"+id+"/body", nil, "bob")
		if method == http.MethodPut {
			request = commentBodyPutRequest(t, id, "bob", nil, map[string]any{"body": "A hidden edit must not land."})
			if tag != "" {
				request.Header.Set("If-Match", tag)
			}
		} else if tag != "" {
			request.Header.Set("If-None-Match", tag)
		}
		answer := httptest.NewRecorder()
		w.handler.ServeHTTP(answer, request)
		return answer
	}
	// This same comment is visible before the access change: another person's edit is NOT_AUTHOR.
	requireBodyRefusal(t, "a visible comment owned by another person", serve(http.MethodPut, comment.ID, etag), apicode.NotAuthor)
	makeRLSPrivate(t, w.database, w.served.deps.Events, "PRIV")
	missing := uuid.NewString()
	for _, method := range []string{http.MethodGet, http.MethodPut} {
		for _, tag := range []string{"", etag, `"a-stale-tag"`, "*"} {
			hidden, absent := serve(method, comment.ID, tag), serve(method, missing, tag)
			requireBodyRefusal(t, method+" of a missing comment", absent, apicode.CommentNotFound)
			answeredAsMissing(t, method+" of a hidden comment with "+tag, hidden, absent, comment.ID, missing)
			if hidden.Header().Get("ETag") != "" {
				t.Errorf("%s of a hidden comment exposes an ETag: %q", method, hidden.Header().Get("ETag"))
			}
			if after := commentBodyState(t, w.handler, w.database, "PRIV-1", comment.ID); after != before {
				t.Fatalf("a hidden PUT changed the comment:\ngot %s\nwant %s", after, before)
			}
		}
	}
	if _, after := commentBodyRead(t, w.handler, comment.ID); after != etag {
		t.Errorf("the full viewer's comment changed from %s to %s", etag, after)
	}
}

// People is deployment machinery, not project content. A limited member reads the same
// signed-in-only directory as a full member and the shared token; the results-token gate
// is exercised for this mount by TestTheMountedServerServesAResultsTokenOnTheResultsListAlone.
func TestPeopleDirectoryKeepsSignedInOnlyForALimitedMember(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	if _, err := database.Pool.Exec(t.Context(), `
		update people set member_kind = 'restricted' where email = 'bob';
		update people set name = 'Alice' where email = 'alice';
		insert into people (email, sub, name, signed_in_at) values ('not-signed-in', 'registered-subject', 'Not signed in', null)`); err != nil {
		t.Fatalf("seed the limited member and a pre-registered person: %v", err)
	}
	for _, response := range []*httptest.ResponseRecorder{
		dispatchRequest(t, handler, http.MethodGet, "/api/v1/people", nil, "bob"),
		dispatchRequest(t, handler, http.MethodGet, "/api/v1/people", nil, "alice"),
		agentRequest(t, handler, http.MethodGet, "/api/v1/people", nil, "agent-token"),
	} {
		if response.Code != http.StatusOK {
			t.Fatalf("list people: %d %s", response.Code, response.Body.String())
		}
		name := "Alice"
		want := []directoryPerson{{Name: &name, Email: "alice"}, {Email: "bob"}}
		if got := decodeBody[[]directoryPerson](t, response); !reflect.DeepEqual(got, want) {
			t.Errorf("directory = %+v, want signed-in alice then bob: %s", got, response.Body.String())
		}
	}
}
