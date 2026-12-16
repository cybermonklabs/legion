package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// The Inbox opens one thread by a read of that thread alone: a comment thread through GET
// /api/v1/comments/{id}, an ask through GET /api/v1/asks/{id}, an issue conversation through GET
// /api/v1/issues/{key}/messages/{id}, an Agent conversation through GET
// /api/v1/agents/{session_id}/messages?root=, and a decision block through GET
// /api/v2/artifacts/{id}/blocks/{block_id}/readiness. Each must answer a reader as the read of the
// thread's owner does, before and after the owner's project turns private, so opening a thread
// shows nobody more, or less, than the owner's read would. Where the owner's read refuses, the
// focused read answers as it answers an id no row holds (answerDifferences), so it tells the reader
// nothing of whether the thread exists.
func TestAFocusedThreadReadAnswersAReaderAsItsOwnerListDoes(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	seedMember(t, rig.database, rig.deps, unlistedPerson, "full", "")
	seedMember(t, rig.database, rig.deps, listedPerson, "full", privateTestProject)
	created := func(what string, response *httptest.ResponseRecorder) string {
		t.Helper()
		if response.Code != http.StatusCreated {
			t.Fatalf("%s: status=%d body=%s", what, response.Code, response.Body.String())
		}
		return decodeBody[struct {
			ID string `json:"id"`
		}](t, response).ID
	}
	issue := rig.issue(t, privateTestProject, "An issue whose project turns private", map[string]any{"spec": "# Spec"})
	document := createProjectDocument(t, rig.handler, privateTestProject, "Notes that turn private", "# Notes\n\nDesign.\n\n:::ask{#"+
		readinessRouteBlock+" urgency=\"med\" multiple=\"false\"}\nShip it?\n\n- Ship: Now.\n- Hold: Later.\n:::\n")
	documentPath := "/api/v1/artifacts/" + document.ID
	anchor := map[string]string{"artifact": document.Slug, "quote": "Design"}
	issueComment := created("comment on the issue", rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "A remark."}))
	documentComment := created("comment on the document", rig.asPerson(t, http.MethodPost, documentPath+"/comments", map[string]any{
		"body": "Use Plan.", "anchor": anchor,
	}))
	documentReply := created("reply in the document's thread", rig.asPerson(t, http.MethodPost, documentPath+"/comments", map[string]any{
		"body": "Plan it is.", "reply_to": documentComment,
	}))
	message := created("message on the issue", rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/messages", map[string]any{"body": "A note."}))
	issueAsk := created("ask on the issue", rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{"question": "Which?"}))
	documentAsk := created("ask on the document", rig.asPerson(t, http.MethodPost, documentPath+"/asks", map[string]any{
		"question": "Ready?", "anchor": anchor,
	}))
	var conversation string
	if err := rig.database.Pool.QueryRow(context.Background(), `
		insert into messages (issue_key, author, body, target)
		values ($1, jsonb_build_object('kind', 'user', 'id', $2::text), 'A note for the session.', 'session:s1')
		returning id::text
	`, issue, brokerTestPerson).Scan(&conversation); err != nil {
		t.Fatalf("send the session a message on the issue: %v", err)
	}

	type focusedRead struct {
		name, owner, focused, missing string
		// as reads the focused route's answer for the missing id as its answer for the thread's.
		as *strings.Replacer
		// holds is what the focused answer carries when it serves the thread.
		holds string
		// hidden says that the thread lives on the private project's document, which the
		// unlisted reader cannot read once the project is private.
		hidden bool
	}
	unheld := uuid.NewString()
	read := func(name, owner, focused, id, missing, holds string, hidden bool) focusedRead {
		return focusedRead{name: name, owner: owner, focused: focused, missing: strings.Replace(focused, id, missing, 1),
			as: strings.NewReplacer(missing, id), holds: holds, hidden: hidden}
	}
	reads := []focusedRead{
		read("an issue comment", "/api/v1/issues/"+issue+"/comments", "/api/v1/comments/"+issueComment, issueComment, unheld, issueComment, false),
		read("a document comment", documentPath+"/comments", "/api/v1/comments/"+documentComment, documentComment, unheld, documentComment, true),
		read("a reply in a document's thread", documentPath+"/comments", "/api/v1/comments/"+documentReply, documentReply, unheld, documentReply, true),
		read("an issue message", "/api/v1/issues/"+issue+"/messages", "/api/v1/issues/"+issue+"/messages/"+message, message, unheld, message, false),
		read("an issue ask", "/api/v1/issues/"+issue+"/asks", "/api/v1/asks/"+issueAsk, issueAsk, unheld, issueAsk, false),
		read("a document ask", documentPath+"/asks", "/api/v1/asks/"+documentAsk, documentAsk, unheld, documentAsk, true),
		read("a decision block", documentPath+"/text", readinessTarget(document.ID, readinessRouteBlock), document.ID, missingDocument, readinessRouteBlock, true),
	}
	get := func(path, login string) *httptest.ResponseRecorder {
		t.Helper()
		return dispatchRequest(t, rig.handler, http.MethodGet, path, nil, login)
	}
	same := func(state, login string) {
		t.Helper()
		for _, pair := range reads {
			owner, focused := get(pair.owner, login), get(pair.focused, login)
			t.Logf("%s, %s as %s: owner %d, focused %d", state, pair.name, login, owner.Code, focused.Code)
			switch {
			case pair.hidden && state == "private" && login == unlistedPerson && owner.Code == http.StatusOK:
				t.Errorf("%s, %s as %s: the owner's read answers 200, so this row compares nothing hidden", state, pair.name, login)
			case owner.Code != focused.Code:
				t.Errorf("%s, %s as %s: the owner's read answers %d (%s) but the focused read answers %d (%s)",
					state, pair.name, login, owner.Code, owner.Body.String(), focused.Code, focused.Body.String())
			case focused.Code == http.StatusOK:
				if !strings.Contains(focused.Body.String(), pair.holds) {
					t.Errorf("%s, %s as %s: the focused read answers 200 without %s: %s", state, pair.name, login, pair.holds, focused.Body.String())
				}
			default:
				for _, difference := range answerDifferences(focused, get(pair.missing, login), pair.as) {
					t.Errorf("%s, %s as %s: the focused read %s", state, pair.name, login, difference)
				}
			}
		}
		conversations := func(path string) []agentConversationRead {
			t.Helper()
			response := get(path, login)
			if response.Code != http.StatusOK {
				t.Fatalf("%s, GET %s as %s: status=%d body=%s", state, path, login, response.Code, response.Body.String())
			}
			return decodeBody[[]agentConversationRead](t, response)
		}
		const sessionConversations = "/api/v1/agents/s1/messages"
		want := slices.DeleteFunc(conversations(sessionConversations), func(listed agentConversationRead) bool { return listed.Message.ID != conversation })
		got := conversations(sessionConversations + "?root=" + conversation)
		if (state == "public" || login != unlistedPerson) && len(want) != 1 {
			t.Errorf("%s, the session's conversations as %s hold the issue's message %d times, want once", state, login, len(want))
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s, an Agent conversation as %s: the session's list holds %#v but the read by its root answers %#v", state, login, want, got)
		}
	}
	same("public", unlistedPerson)
	rig.makePrivate(t)
	for _, login := range []string{brokerTestPerson, listedPerson, unlistedPerson} {
		same("private", login)
	}
}
