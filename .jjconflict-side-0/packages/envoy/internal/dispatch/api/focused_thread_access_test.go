package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// The Inbox opens one thread by a read of that thread alone: a comment thread through GET
// /api/v1/comments/{id}, an ask through GET /api/v1/asks/{id}, an issue conversation through GET
// /api/v1/issues/{key}/messages/{id}, an Agent conversation through GET
// /api/v1/agents/{session_id}/messages?root=, and a decision block through GET
// /api/v2/artifacts/{id}/blocks/{block_id}/readiness. Each but an issue's ask must answer a reader
// as the read of the thread's owner does, before and after the owner's project turns private, so
// opening a thread shows nobody more, or less, than the owner's read would. Where the owner's read
// refuses, the focused read answers as it answers an id no row holds (answerDifferences), so it
// tells the reader nothing of whether the thread exists, and a reader that sees the project gets
// the thread from both reads. An issue's ask read by its id answers a reader who cannot see the
// private project as an id no ask holds (withinSeenTarget), though the issue's ask list still lists
// it to that reader. An agent credential is held to what it reads itself (access.Resolve), as a
// browser is: a personal token lists no project, so a person's token reads none of the private
// project's document threads, the owner's included, and the owner's broker token reads them only
// where its list names the project.
func TestAFocusedThreadReadAnswersAReaderAsItsOwnerListDoesAndAPrivateIssuesAskAsAMissingOne(t *testing.T) {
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
	// A cut after every thread above was written, by the database's own clock, which stamps them.
	var cut time.Time
	if err := rig.database.Pool.QueryRow(context.Background(), `select clock_timestamp()`).Scan(&cut); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}
	// The document comment's body changes after the cut, so a read at the cut shows whether it
	// read the row as the cut holds it or as it stands today.
	const bodyAtCut, bodyAfterCut = "Use Plan.", "Use Plan, edited after the cut."
	if edit := rig.asPerson(t, http.MethodPatch, "/api/v1/comments/"+documentComment, map[string]any{"body": bodyAfterCut}); edit.Code != http.StatusOK {
		t.Fatalf("edit the document comment after the cut: status=%d body=%s", edit.Code, edit.Body.String())
	}

	type focusedRead struct {
		name, owner, focused, missing string
		// as reads the focused route's answer for the missing id as its answer for the thread's.
		as *strings.Replacer
		// holds is what the focused answer carries when it serves the thread.
		holds string
		// hidden says that the thread lives on the private project's document, which a reader that
		// cannot see the project is refused once it is private.
		hidden bool
		// byID says that the thread is an issue's ask, whose read by its id answers a reader that
		// cannot see the private project as an id no ask holds, whatever the issue's ask list
		// answers.
		byID bool
	}
	unheld := uuid.NewString()
	read := func(name, owner, focused, id, missing, holds string, hidden bool) focusedRead {
		return focusedRead{name: name, owner: owner, focused: focused, missing: strings.Replace(focused, id, missing, 1),
			as: strings.NewReplacer(missing, id), holds: holds, hidden: hidden}
	}
	documentThreads := []focusedRead{
		read("a document comment", documentPath+"/comments", "/api/v1/comments/"+documentComment, documentComment, unheld, documentComment, true),
		read("a reply in a document's thread", documentPath+"/comments", "/api/v1/comments/"+documentReply, documentReply, unheld, documentReply, true),
		read("a document ask", documentPath+"/asks", "/api/v1/asks/"+documentAsk, documentAsk, unheld, documentAsk, true),
	}
	issueAskRead := read("an issue ask", "/api/v1/issues/"+issue+"/asks", "/api/v1/asks/"+issueAsk, issueAsk, unheld, issueAsk, false)
	issueAskRead.byID = true
	reads := append([]focusedRead{
		read("an issue comment", "/api/v1/issues/"+issue+"/comments", "/api/v1/comments/"+issueComment, issueComment, unheld, issueComment, false),
		read("an issue message", "/api/v1/issues/"+issue+"/messages", "/api/v1/issues/"+issue+"/messages/"+message, message, unheld, message, false),
		issueAskRead,
		read("a decision block", documentPath+"/text", readinessTarget(document.ID, readinessRouteBlock), document.ID, missingDocument, readinessRouteBlock, true),
	}, documentThreads...)

	type reader struct {
		name string
		send func(path string) *httptest.ResponseRecorder
		// readsPrivate is whether access.Resolve lets it read the private project once it is private.
		readsPrivate bool
	}
	browser := func(login string) reader {
		return reader{login + " at a browser", func(path string) *httptest.ResponseRecorder {
			return dispatchRequest(t, rig.handler, http.MethodGet, path, nil, login)
		}, login != unlistedPerson}
	}
	ownerToken := mintPersonalToken(t, rig.handler, brokerTestPerson, "the owner's token", nil).Token
	unlistedToken := mintPersonalToken(t, rig.handler, unlistedPerson, "the unlisted person's token", nil).Token
	agents := []reader{
		{"a broker token listing the private project", func(path string) *httptest.ResponseRecorder {
			return rig.send(t, namingToken, http.MethodGet, path, nil)
		}, true},
		{"the owner's broker token listing another project", func(path string) *httptest.ResponseRecorder {
			return rig.send(t, scopedToken, http.MethodGet, path, nil)
		}, false},
		{"the owner's personal token", func(path string) *httptest.ResponseRecorder {
			return agentRequest(t, rig.handler, http.MethodGet, path, nil, ownerToken)
		}, false},
		{"the unlisted person's personal token", func(path string) *httptest.ResponseRecorder {
			return agentRequest(t, rig.handler, http.MethodGet, path, nil, unlistedToken)
		}, false},
	}
	same := func(state string, who reader, pairs []focusedRead) {
		t.Helper()
		answered := state == "public" || who.readsPrivate
		for _, pair := range pairs {
			owner, focused := who.send(pair.owner), who.send(pair.focused)
			t.Logf("%s, %s as %s: owner %d, focused %d", state, pair.name, who.name, owner.Code, focused.Code)
			asMissing := func() {
				for _, difference := range answerDifferences(focused, who.send(pair.missing), pair.as) {
					t.Errorf("%s, %s as %s: the focused read %s", state, pair.name, who.name, difference)
				}
			}
			switch {
			case answered && (owner.Code != http.StatusOK || focused.Code != http.StatusOK):
				t.Errorf("%s, %s as %s: the owner's read answers %d (%s) and the focused read %d (%s), want both 200",
					state, pair.name, who.name, owner.Code, owner.Body.String(), focused.Code, focused.Body.String())
			case pair.byID && !answered:
				asMissing()
			case pair.hidden && !answered && owner.Code != http.StatusNotFound:
				t.Errorf("%s, %s as %s: the owner's read answers %d, not the 404 of a document the reader cannot see, so this row compares nothing hidden",
					state, pair.name, who.name, owner.Code)
			case owner.Code != focused.Code:
				t.Errorf("%s, %s as %s: the owner's read answers %d (%s) but the focused read answers %d (%s)",
					state, pair.name, who.name, owner.Code, owner.Body.String(), focused.Code, focused.Body.String())
			case focused.Code == http.StatusOK:
				if !strings.Contains(focused.Body.String(), pair.holds) {
					t.Errorf("%s, %s as %s: the focused read answers 200 without %s: %s", state, pair.name, who.name, pair.holds, focused.Body.String())
				}
			default:
				asMissing()
			}
		}
	}
	sameConversation := func(state, login string) {
		t.Helper()
		conversations := func(path string) []agentConversationRead {
			t.Helper()
			response := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, login)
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
	check := func(state string, logins ...string) {
		t.Helper()
		for _, login := range logins {
			same(state, browser(login), reads)
			sameConversation(state, login)
		}
		for _, agent := range agents {
			same(state, agent, documentThreads)
		}
	}
	check("public", unlistedPerson)
	rig.makePrivate(t)
	check("private", brokerTestPerson, listedPerson, unlistedPerson)
	// At that cut the focused read takes the thread's document from its row as the cut holds it,
	// and its caller as today's (viewerOf): a reader who cannot see the project now gets the answer
	// of an id no row holds at the same cut, and one who can gets the thread.
	atCut := "?as_of=" + cut.UTC().Format(time.RFC3339Nano)
	for _, who := range []reader{browser(unlistedPerson), browser(listedPerson)} {
		for _, pair := range documentThreads {
			focused := who.send(pair.focused + atCut)
			t.Logf("private, %s at the cut as %s: focused %d", pair.name, who.name, focused.Code)
			if who.readsPrivate {
				body := focused.Body.String()
				if focused.Code != http.StatusOK || !strings.Contains(body, pair.holds) || focused.Header().Get("Dispatch-As-Of") == "" {
					t.Errorf("private, %s at the cut as %s: answers %d with Dispatch-As-Of %q (%s), want 200 at the cut with %s",
						pair.name, who.name, focused.Code, focused.Header().Get("Dispatch-As-Of"), body, pair.holds)
				}
				if pair.holds == documentComment && (!strings.Contains(body, bodyAtCut) || strings.Contains(body, bodyAfterCut)) {
					t.Errorf("private, %s at the cut as %s: answers %s, want the body %q the cut holds, not %q", pair.name, who.name, body, bodyAtCut, bodyAfterCut)
				}
				continue
			}
			for _, difference := range answerDifferences(focused, who.send(pair.missing+atCut), pair.as) {
				t.Errorf("private, %s at the cut as %s: the focused read %s", pair.name, who.name, difference)
			}
		}
	}
}

// TestAPrivateDocumentsAskAnswersItsPartiesWhoDoNotReadItsProjectAsAMissingOne: a private project's
// document ask answers each of its parties who does not read the project exactly as an ask that
// does not exist (answerDifferences), read by its id and in the asked person's answer, which writes
// nothing: every ask is held to its project for such a caller (withinSeenTarget), with no exception
// for a party. bob, a full member off the project's access list, is each kind of party: the person
// an ask waits on by name, the project's default assignee whom an ask naming no recipient waits on,
// and a person whose own thread row holds an ask he replied on (the rows GET /api/v1/me/replies
// lists). TestARequestForAPrivateProjectsAskAnswersAsAMissingOne holds a caller who is no party the
// same way.
func TestAPrivateDocumentsAskAnswersItsPartiesWhoDoNotReadItsProjectAsAMissingOne(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	seedMember(t, rig.database, rig.deps, unlistedPerson, "full", "")
	send := func(login, method, path string, body any, want int) *httptest.ResponseRecorder {
		t.Helper()
		response := dispatchRequest(t, rig.handler, method, path, body, login)
		if response.Code != want {
			t.Fatalf("%s %s as %s: status=%d body=%s, want %d", method, path, login, response.Code, response.Body.String(), want)
		}
		return response
	}
	send(brokerTestPerson, http.MethodPut, "/api/v1/projects/"+privateTestProject+"/default-assignee", map[string]any{"assignee": unlistedPerson}, http.StatusOK)
	document := createProjectDocument(t, rig.handler, privateTestProject, "Notes that turn private", "# Notes\n\nDesign.\n")
	documentPath := "/api/v1/artifacts/" + document.ID
	askID := func(response *httptest.ResponseRecorder) string {
		return decodeBody[struct {
			ID string `json:"id"`
		}](t, response).ID
	}
	replied := askID(send(brokerTestPerson, http.MethodPost, documentPath+"/asks", map[string]any{"question": "Ready?"}, http.StatusCreated))
	send(unlistedPerson, http.MethodPost, documentPath+"/comments", map[string]any{"body": "Not yet.", "ask_id": replied}, http.StatusCreated)
	send(brokerTestPerson, http.MethodPost, "/api/v1/asks/"+replied+"/answer", map[string]any{"text": "Ready now."}, http.StatusOK)
	waiting := askID(send(brokerTestPerson, http.MethodPost, documentPath+"/asks", map[string]any{
		"question": "Ship it?", "asked_of": unlistedPerson,
	}, http.StatusCreated))
	defaulted := askID(send(brokerTestPerson, http.MethodPost, documentPath+"/asks", map[string]any{"question": "Merge it?"}, http.StatusCreated))
	read := func(login, id string) *httptest.ResponseRecorder {
		return dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/asks/"+id, nil, login)
	}
	waits := func(id string) (askedOf *string, waitingOn string) {
		t.Helper()
		ask := decodeBody[struct {
			Ask struct {
				AskedOf         *string `json:"asked_of"`
				WaitingOnPerson string  `json:"waiting_on_person"`
			} `json:"ask"`
		}](t, send(unlistedPerson, http.MethodGet, "/api/v1/asks/"+id, nil, http.StatusOK)).Ask
		return ask.AskedOf, ask.WaitingOnPerson
	}
	if askedOf, waitingOn := waits(waiting); askedOf == nil || *askedOf != unlistedPerson || waitingOn != unlistedPerson {
		t.Fatalf("the ask %s names %v and waits on %q, want bob by name", waiting, askedOf, waitingOn)
	}
	if askedOf, waitingOn := waits(defaulted); askedOf != nil || waitingOn != unlistedPerson {
		t.Fatalf("the ask %s names %v and waits on %q, want no recipient and bob by the project's default", defaulted, askedOf, waitingOn)
	}
	if !listsThread(getMyReplies(t, rig.handler, unlistedPerson, "?state=inbox"), replied) {
		t.Fatalf("bob's Inbox holds no Reply row of the answered ask %s he replied on", replied)
	}
	rig.makePrivate(t)
	send(unlistedPerson, http.MethodGet, documentPath+"/asks", nil, http.StatusNotFound)

	missing := uuid.NewString()
	for _, party := range []struct{ name, ask string }{
		{"the ask that waits on him by name", waiting},
		{"the ask that waits on him as the project's default assignee", defaulted},
		{"the answered ask whose thread row he holds", replied},
	} {
		for _, difference := range answerDifferences(read(unlistedPerson, party.ask), read(unlistedPerson, missing), strings.NewReplacer(missing, party.ask)) {
			t.Errorf("bob's read of %s %s", party.name, difference)
		}
	}
	answer := func(id string) *httptest.ResponseRecorder {
		return dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/asks/"+id+"/answer", map[string]any{"text": "Ship it."}, unlistedPerson)
	}
	for _, difference := range answerDifferences(answer(waiting), answer(missing), strings.NewReplacer(missing, waiting)) {
		t.Errorf("bob's answer to the ask that waits on him by name %s", difference)
	}
	if state := decodeBody[struct {
		Ask struct {
			State string `json:"state"`
		} `json:"ask"`
	}](t, send(brokerTestPerson, http.MethodGet, "/api/v1/asks/"+waiting, nil, http.StatusOK)).Ask.State; state != "open" {
		t.Errorf("after bob's answer the ask that waits on him is %q, want it still open", state)
	}
}
