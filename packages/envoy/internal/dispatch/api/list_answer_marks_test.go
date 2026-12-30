package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const marksSession = "0f000000-0000-4000-8000-0000000000a1"

func TestTheListAnswerKeyNamesTheReadersOwnMarks(t *testing.T) {
	t.Parallel()
	sight := func(viewer model.Viewer) string {
		return listAnswerSight(withHeldViewer(context.Background(), viewer))
	}
	keys := map[string]string{}
	for _, reader := range []struct {
		name, as string
		viewer   model.Viewer
	}{
		{"alice's browser", "", model.Viewer{Person: "alice"}},
		{"alice's personal token that names a session", "alice's browser", model.Viewer{Person: "alice", Session: marksSession}},
		{"alice's proven session", "", model.Viewer{Person: "alice", Session: marksSession, SessionProven: true}},
		{"another proven session of alice", "", model.Viewer{Person: "alice", Session: "another", SessionProven: true}},
		{"bob's browser", "", model.Viewer{Person: "bob"}},
		{"nobody", "", model.Viewer{}},
		{"nobody, under a session's name", "nobody", model.Viewer{Session: marksSession}},
		{"a proven session of nobody", "", model.Viewer{Session: marksSession, SessionProven: true}},
	} {
		reader.viewer.Open, reader.viewer.Sees = true, []string{"A"}
		if open := sight(reader.viewer); open != "" {
			t.Errorf("%s, who sees every row, is keyed %q, want no sight", reader.name, open)
		}
		reader.viewer.AnyPrivate = true
		key := sight(reader.viewer)
		for other, taken := range keys {
			if shares := taken == key; shares != (other == reader.as) {
				t.Errorf("%s shares the key of %s: %t, want %t", reader.name, other, shares, !shares)
			}
		}
		if reader.as == "" {
			keys[reader.name] = key
		}
	}
}

func TestAKeptCommentListShowsAWaitingErrorOnlyToItsWriter(t *testing.T) {
	t.Parallel()
	const writer, outsider = "dora", "bob"
	const sessionsError, tokensError = "The session itself reported this.", "A personal token reported this."
	rig := newPrivateProjectRig(t, testServerOptions{})
	issue := rig.issue(t, brokerTestProject, "A public issue", nil)
	path := "/api/v1/issues/" + issue + "/comments"
	posted := rig.asPerson(t, http.MethodPost, path, map[string]any{"body": "A comment that a role is asked about."})
	requireTaken(t, "comment on the issue", posted, http.StatusCreated)
	comment := decodeBody[model.Comment](t, posted).ID
	rig.makePrivate(t)
	for _, login := range []string{writer, outsider} {
		seedMember(t, rig.database, rig.deps, login, "full", "")
	}
	const token = "a-token-of-the-unsealed-session"
	credential := personScopedTokenAnswer(rig.caller.jkt)
	credential.Session, credential.Person = marksSession, writer
	rig.broker.Says(token, credential)
	for index, report := range []struct{ words, proof string }{
		{sessionsError, `"proven":true`},
		{tokensError, `"act":{"token_id":"7a000000-0000-4000-8000-000000000001"}`},
	} {
		seedExec(t, rig.database, "an error that a session reported", `insert into comment_deliveries (comment_id, target, attempt, delivery, state, error, error_author)
			values ($1::uuid, 'role:reviewer', $2, 'steer', 'failed', $3, $4::jsonb)`,
			comment, index+1, report.words, fmt.Sprintf(`{"kind":"session","id":%q,"owner":%q,%s}`, marksSession, writer, report.proof))
	}
	awaitBackgroundWrites(t, rig.served)

	browser := func(login, etag string) *httptest.ResponseRecorder {
		return listRead(t, rig.handler, path, listReadOptions{login: login, trees: true, etag: etag})
	}
	proven := func() *httptest.ResponseRecorder {
		request := rig.caller.presenting(t, http.MethodGet, path, token, nil)
		request.Header.Set(displayTreesHeader, "1")
		return rig.serve(request)
	}
	person := func() *httptest.ResponseRecorder { return browser(writer, "") }
	stranger := func() *httptest.ResponseRecorder { return browser(outsider, "") }
	readers := map[string]struct {
		read                      func() *httptest.ResponseRecorder
		sessionsWords, tokenWords bool
	}{
		"the session": {proven, true, true},
		"its person":  {person, false, true},
		"an outsider": {stranger, false, false},
	}
	for _, order := range [][]string{
		{"the session", "its person", "an outsider", "the session"},
		{"an outsider", "its person", "the session", "an outsider"},
	} {
		t.Run(strings.Join(order, ", then "), func(t *testing.T) {
			rig.served.commentLists, rig.served.listAnswers = newCommentListCache(commentListCacheBytes), newListAnswerCache(listAnswerCacheBytes)
			for _, name := range order {
				reader := readers[name]
				answer := string(commentListBody(t, reader.read(), name+"'s read"))
				if sees := strings.Contains(answer, sessionsError); sees != reader.sessionsWords {
					t.Errorf("%s reads the session's own error: %t, want %t", name, sees, reader.sessionsWords)
				}
				if sees := strings.Contains(answer, tokensError); sees != reader.tokenWords {
					t.Errorf("%s reads the personal token's error: %t, want %t", name, sees, reader.tokenWords)
				}
			}
			for _, login := range []string{writer, outsider} {
				if rig.served.commentLists.get(commentListKeyFor(t, rig.served, issue, login)) == nil {
					t.Errorf("the server kept no list for %s, so this order proves nothing about a kept one", login)
				}
			}
		})
	}
	etag := browser(writer, "").Header().Get("ETag")
	if etag == "" {
		t.Fatal("the writer's list has no ETag")
	}
	if answer := browser(outsider, etag); answer.Code != http.StatusOK {
		t.Errorf("an outsider's read with the writer's ETag: status=%d, want 200", answer.Code)
	}
}
