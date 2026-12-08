package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// actorWriter is the session this file's writes are made by. Each route refuses its spellings
// with a lone carriage return (loneCRForms) and takes it as it is.
const actorWriter = "session-actor-writer"

// A body actor's id is the session a bearer that proves no session records as its writer, so a
// write refuses an id that holds a lone carriage return, inside it, before it or after it, with
// 400 ACTOR_KIND, and writes nothing: the row stays as it was and no event is appended. The same
// request, sent by the session with no carriage return in its id, is then written as before. Each
// route that compares the writer with a stored author, holder or setter is held to this, through
// /api/v1 and /api/v2 where both serve it, each on a server and database of its own. An id with a
// line feed or a CR LF is taken as sent, as before: its comment is stored under that exact id,
// and the same id edits it.
func TestABodyActorIDWithALoneCRIsRefusedBeforeAnyWrite(t *testing.T) {
	t.Parallel()
	stored := func(t *testing.T, database *store.Store, what, query string, args ...any) string {
		t.Helper()
		var text string
		if err := database.Pool.QueryRow(t.Context(), query, args...).Scan(&text); err != nil {
			t.Fatalf("read %s: %v", what, err)
		}
		return text
	}
	events := func(t *testing.T, database *store.Store, key, eventType string) int64 {
		t.Helper()
		return countRows(t, database, `select count(*) from events where issue_key = $1 and type = $2`, key, eventType)
	}
	as := func(session string, body map[string]any) map[string]any {
		body["actor"] = answersActor(session)
		return body
	}
	issue := func(t *testing.T) (http.Handler, *store.Store, string) {
		t.Helper()
		handler, database := newTestHandlerWithStore(t)
		return handler, database, createInteractionIssue(t, handler, "CRA", "A session's writes", "A spec\n").Key
	}
	// refused sends send as each spelling of actorWriter with a lone carriage return, requires 400
	// ACTOR_KIND of each, and runs held after each, which fails unless nothing was written.
	refused := func(t *testing.T, what string, send func(actor string) *httptest.ResponseRecorder, held func(t *testing.T)) {
		t.Helper()
		for _, actor := range loneCRForms(actorWriter) {
			expectRefusal(t, fmt.Sprintf("%s as %q", what, actor), send(actor), http.StatusBadRequest, "ACTOR_KIND")
			held(t)
		}
	}

	commentEdit := func(t *testing.T, prefix string) {
		handler, database, key := issue(t)
		comment := createdID(t, sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/comments",
			as(actorWriter, map[string]any{"body": "The first words."})))
		edit := func(actor string) *httptest.ResponseRecorder {
			return sessionRequest(t, handler, http.MethodPatch, prefix+"/comments/"+comment, as(actor, map[string]any{"body": "The second words."}))
		}
		body := func(t *testing.T) string {
			t.Helper()
			return stored(t, database, "the comment's body", `select body from comments where id = $1::uuid`, comment)
		}
		refused(t, "the edit", edit, func(t *testing.T) {
			if got := body(t); got != "The first words." {
				t.Fatalf("the refused edit left the body %q, want the first words", got)
			}
			if edits := events(t, database, key, "comment.edited"); edits != 0 {
				t.Fatalf("the refused edit appended %d comment.edited events, want none", edits)
			}
		})
		wantStatus(t, "the session's edit", edit(actorWriter), http.StatusOK)
		if got := body(t); got != "The second words." {
			t.Errorf("the session's edit left the body %q, want the second words", got)
		}
		if edits := events(t, database, key, "comment.edited"); edits != 1 {
			t.Errorf("the session's edit appended %d comment.edited events, want 1", edits)
		}
	}
	commentDelete := func(t *testing.T, prefix string) {
		handler, database, key := issue(t)
		comment := createdID(t, sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/comments",
			as(actorWriter, map[string]any{"body": "Words to take back."})))
		remove := func(actor string) *httptest.ResponseRecorder {
			return sessionRequest(t, handler, http.MethodDelete, prefix+"/comments/"+comment, as(actor, map[string]any{}))
		}
		deleted := func(t *testing.T) int64 {
			t.Helper()
			return countRows(t, database, `select count(*) from comments where id = $1::uuid and deleted_at is not null`, comment)
		}
		refused(t, "the delete", remove, func(t *testing.T) {
			if deleted(t) != 0 || events(t, database, key, "comment.deleted") != 0 {
				t.Fatalf("the refused delete deleted the comment or appended comment.deleted")
			}
		})
		wantStatus(t, "the session's delete", remove(actorWriter), http.StatusOK)
		if deleted(t) != 1 || events(t, database, key, "comment.deleted") != 1 {
			t.Errorf("the session's delete left the comment undeleted or appended no comment.deleted")
		}
	}
	message := func(t *testing.T, handler http.Handler, key, body string) string {
		t.Helper()
		return createdID(t, sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/messages",
			as(actorWriter, map[string]any{"body": body})))
	}
	messageEdit := func(t *testing.T, prefix string) {
		handler, database, key := issue(t)
		id := message(t, handler, key, "The first words.")
		edit := func(actor string) *httptest.ResponseRecorder {
			return sessionRequest(t, handler, http.MethodPatch, prefix+"/messages/"+id, as(actor, map[string]any{"body": "The second words."}))
		}
		body := func(t *testing.T) string {
			t.Helper()
			return stored(t, database, "the message's body", `select body from messages where id = $1::uuid`, id)
		}
		refused(t, "the edit", edit, func(t *testing.T) {
			if got := body(t); got != "The first words." {
				t.Fatalf("the refused edit left the body %q, want the first words", got)
			}
			if edits := events(t, database, key, "message.edited"); edits != 0 {
				t.Fatalf("the refused edit appended %d message.edited events, want none", edits)
			}
		})
		wantStatus(t, "the session's edit", edit(actorWriter), http.StatusOK)
		if got := body(t); got != "The second words." {
			t.Errorf("the session's edit left the body %q, want the second words", got)
		}
		if edits := events(t, database, key, "message.edited"); edits != 1 {
			t.Errorf("the session's edit appended %d message.edited events, want 1", edits)
		}
	}
	messageDelete := func(t *testing.T, prefix string) {
		handler, database, key := issue(t)
		id := message(t, handler, key, "Words to take back.")
		remove := func(actor string) *httptest.ResponseRecorder {
			return sessionRequest(t, handler, http.MethodDelete, prefix+"/messages/"+id, as(actor, map[string]any{}))
		}
		deleted := func(t *testing.T) int64 {
			t.Helper()
			return countRows(t, database, `select count(*) from messages where id = $1::uuid and deleted_at is not null`, id)
		}
		refused(t, "the delete", remove, func(t *testing.T) {
			if deleted(t) != 0 || events(t, database, key, "message.deleted") != 0 {
				t.Fatalf("the refused delete deleted the message or appended message.deleted")
			}
		})
		wantStatus(t, "the session's delete", remove(actorWriter), http.StatusOK)
		if deleted(t) != 1 || events(t, database, key, "message.deleted") != 1 {
			t.Errorf("the session's delete left the message undeleted or appended no message.deleted")
		}
	}
	askReword := func(t *testing.T, prefix string) {
		handler, database, key := issue(t)
		ask := openAskAs(t, handler, key, actorWriter, "Ship it today?")
		reword := func(actor string) *httptest.ResponseRecorder {
			return sessionRequest(t, handler, http.MethodPatch, prefix+"/asks/"+ask, as(actor, map[string]any{"question": "Ship it tonight?"}))
		}
		question := func(t *testing.T) string {
			t.Helper()
			return stored(t, database, "the ask's question", `select question from asks where id = $1::uuid`, ask)
		}
		refused(t, "the reword", reword, func(t *testing.T) {
			if got := question(t); got != "Ship it today?" {
				t.Fatalf("the refused reword left the question %q, want the first one", got)
			}
			if edits := events(t, database, key, "ask.edited"); edits != 0 {
				t.Fatalf("the refused reword appended %d ask.edited events, want none", edits)
			}
		})
		wantStatus(t, "the session's reword", reword(actorWriter), http.StatusOK)
		if got := question(t); got != "Ship it tonight?" {
			t.Errorf("the session's reword left the question %q, want the reword", got)
		}
		if edits := events(t, database, key, "ask.edited"); edits != 1 {
			t.Errorf("the session's reword appended %d ask.edited events, want 1", edits)
		}
	}
	claim := func(t *testing.T, prefix string) {
		live := &liveRegistry{}
		live.set(actorWriter)
		handler, database, _ := claimHandler(t, live)
		key := claimIssueKey(t, handler, "todo")
		path := prefix + "/issues/" + key + "/claim"
		send := func(method string) func(actor string) *httptest.ResponseRecorder {
			return func(actor string) *httptest.ResponseRecorder {
				return bearerRequest(t, handler, method, path, as(actor, map[string]any{}))
			}
		}
		holder := func(t *testing.T) string {
			t.Helper()
			return stored(t, database, "the claim of "+key, `select coalesce(claimed_by->>'id', '') from issues where key = $1`, key)
		}
		take := send(map[string]string{"/api/v1": http.MethodPost, "/api/v2": http.MethodPut}[prefix])
		refused(t, "the claim", take, func(t *testing.T) {
			if by := holder(t); by != "" || events(t, database, key, "issue.claimed") != 0 {
				t.Fatalf("the refused claim left the claim held by %q or appended issue.claimed", by)
			}
		})
		wantStatus(t, "the session's claim", take(actorWriter), http.StatusOK)
		if by := holder(t); by != actorWriter || events(t, database, key, "issue.claimed") != 1 {
			t.Fatalf("the session's claim left the claim held by %q, want %q with one issue.claimed", by, actorWriter)
		}
		release := send(http.MethodDelete)
		refused(t, "the release", release, func(t *testing.T) {
			if by := holder(t); by != actorWriter || events(t, database, key, "issue.released") != 0 {
				t.Fatalf("the refused release left the claim held by %q or appended issue.released", by)
			}
		})
		wantStatus(t, "the session's release", release(actorWriter), http.StatusOK)
		if by := holder(t); by != "" || events(t, database, key, "issue.released") != 1 {
			t.Errorf("the session's release left the claim held by %q, want none and one issue.released", by)
		}
	}
	retract := func(t *testing.T, prefix string) {
		handler, database, _ := newTestServer(t, testServerOptions{})
		key := createInteractionIssue(t, handler, "CRR", "A session's results", "A spec\n").Key
		uploadDocument(t, handler, "/api/v1/issues/"+key, "verification.md", twoChecks)
		result := recordResultAsSession(t, handler, key, actorWriter, resultBody("k1", "pass", headCommit, nil))
		const reason = "The run was against the wrong commit."
		send := func(actor string) *httptest.ResponseRecorder {
			if prefix == "/api/v1" {
				return retractAsSession(t, handler, result.ID, actor, reason)
			}
			return bearerRequest(t, handler, http.MethodPut, "/api/v2/results/"+result.ID+"/state",
				as(actor, map[string]any{"state": "retracted", "reason": reason}))
		}
		refused(t, "the retraction", send, func(t *testing.T) {
			if _, stands := storedRetraction(t, database, result.ID); stands || retractionEventsOn(t, database, key) != 0 {
				t.Fatalf("the refused retraction stored a retraction or appended result.retracted")
			}
		})
		wantStatus(t, "the recording session's retraction", send(actorWriter),
			map[string]int{"/api/v1": http.StatusCreated, "/api/v2": http.StatusOK}[prefix])
		if retraction, stands := storedRetraction(t, database, result.ID); !stands || retraction.Session != actorWriter {
			t.Errorf("the session's retraction stored %+v (stands %t), want one by %q", retraction, stands, actorWriter)
		}
		if retractions := retractionEventsOn(t, database, key); retractions != 1 {
			t.Errorf("the session's retraction appended %d result.retracted events, want 1", retractions)
		}
	}
	askState := func(t *testing.T, _ string) {
		handler, database, key := issue(t)
		ask := openAskAs(t, handler, key, "session-asker", "Ship it?")
		resolve := func(actor string) *httptest.ResponseRecorder {
			return bearerRequest(t, handler, http.MethodPut, "/api/v2/asks/"+ask+"/state",
				as(actor, map[string]any{"state": "resolved", "reason": "Settled in the thread."}))
		}
		setter := func(t *testing.T) string {
			t.Helper()
			return stored(t, database, "the ask's resolution", `select coalesce(resolution->'actor'->>'id', '') from asks where id = $1::uuid`, ask)
		}
		refused(t, "the resolve", resolve, func(t *testing.T) {
			if by := setter(t); by != "" || events(t, database, key, "ask.resolved") != 0 {
				t.Fatalf("the refused resolve left a resolution by %q or appended ask.resolved", by)
			}
		})
		wantStatus(t, "the session's resolve", resolve(actorWriter), http.StatusOK)
		if by := setter(t); by != actorWriter || events(t, database, key, "ask.resolved") != 1 {
			t.Errorf("the session's resolve left a resolution by %q, want %q with one ask.resolved", by, actorWriter)
		}
	}
	commentState := func(t *testing.T, _ string) {
		handler, database, key := issue(t)
		comment := createdID(t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/comments",
			map[string]any{"body": "Which day do we cut the release?"}, "alice"))
		resolve := func(actor string) *httptest.ResponseRecorder {
			return bearerRequest(t, handler, http.MethodPut, "/api/v2/comments/"+comment+"/state", as(actor, map[string]any{"state": "resolved"}))
		}
		setter := func(t *testing.T) string {
			t.Helper()
			return stored(t, database, "the comment's resolver", `select coalesce(resolved_by->>'id', '') from comments where id = $1::uuid`, comment)
		}
		refused(t, "the resolve", resolve, func(t *testing.T) {
			if by := setter(t); by != "" || events(t, database, key, "comment.resolved") != 0 {
				t.Fatalf("the refused resolve left the comment resolved by %q or appended comment.resolved", by)
			}
		})
		wantStatus(t, "the session's resolve", resolve(actorWriter), http.StatusOK)
		if by := setter(t); by != actorWriter || events(t, database, key, "comment.resolved") != 1 {
			t.Errorf("the session's resolve left the comment resolved by %q, want %q with one comment.resolved", by, actorWriter)
		}
	}
	// A line feed or a CR LF in the id is no lone carriage return: the comment is stored under the
	// id as sent, and that same id is its author when it edits the comment.
	lineEndings := func(t *testing.T, _ string) {
		handler, database, key := issue(t)
		for _, writer := range lineEndingForms(actorWriter) {
			comment := createdID(t, sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/comments",
				as(writer, map[string]any{"body": "The first words."})))
			if author := storedAuthor(t, database, comment).ID; author != writer {
				t.Fatalf("the comment by %q is stored under %q, want the id as sent", writer, author)
			}
			wantStatus(t, fmt.Sprintf("the edit by %q", writer), sessionRequest(t, handler, http.MethodPatch, "/api/v1/comments/"+comment,
				as(writer, map[string]any{"body": "The second words."})), http.StatusOK)
		}
	}

	for _, entry := range []struct {
		name, at string
		write    func(t *testing.T, at string)
	}{
		{"PATCH /api/v1/comments/{id}", "/api/v1", commentEdit},
		{"PATCH /api/v2/comments/{id}", "/api/v2", commentEdit},
		{"DELETE /api/v1/comments/{id}", "/api/v1", commentDelete},
		{"DELETE /api/v2/comments/{id}", "/api/v2", commentDelete},
		{"PATCH /api/v1/messages/{id}", "/api/v1", messageEdit},
		{"PATCH /api/v2/messages/{id}", "/api/v2", messageEdit},
		{"DELETE /api/v1/messages/{id}", "/api/v1", messageDelete},
		{"DELETE /api/v2/messages/{id}", "/api/v2", messageDelete},
		{"PATCH /api/v1/asks/{id}", "/api/v1", askReword},
		{"PATCH /api/v2/asks/{id}", "/api/v2", askReword},
		{"POST and DELETE /api/v1/issues/{key}/claim", "/api/v1", claim},
		{"PUT and DELETE /api/v2/issues/{key}/claim", "/api/v2", claim},
		{"POST /api/v1/results/{id}/retract", "/api/v1", retract},
		{"PUT /api/v2/results/{id}/state retracted", "/api/v2", retract},
		{"PUT /api/v2/asks/{id}/state resolved", "", askState},
		{"PUT /api/v2/comments/{id}/state resolved", "", commentState},
		{"POST and PATCH /api/v1 comments: an id with a line feed or a CR LF is taken as sent", "", lineEndings},
	} {
		t.Run(entry.name, func(t *testing.T) {
			t.Parallel()
			entry.write(t, entry.at)
		})
	}
}

// A follower route's path names the session it puts on or takes off an ask's followers or a
// comment thread's choices, so a session id that holds a lone carriage return, inside it, before
// it or after it, is refused 400 FOLLOWER_INPUT and writes nothing: no follower row or choice
// appears, a follower row an earlier write stored under that exact spelling stays, and no event is
// appended. Each request is a person's (X-Dispatch-User), whose credential may follow any session,
// so only the path decides the refusal. A session id with no carriage return is then followed and
// unfollowed as before, and so is one with a line feed or a CR LF, stored as sent. Each route runs
// on a server and database of its own.
func TestAFollowerPathSessionWithALoneCRIsRefusedBeforeAnyWrite(t *testing.T) {
	t.Parallel()
	const follower = "session-follower"
	since := time.Date(2026, 11, 2, 9, 30, 0, 0, time.UTC)
	followed := map[string]int{"/api/v1": http.StatusNoContent, "/api/v2": http.StatusOK}
	asks := func(t *testing.T, prefix string) {
		handler, database := newTestHandlerWithStore(t)
		key := createInteractionIssue(t, handler, "CRF", "Followers of an ask", "A spec\n").Key
		askID := openAskAs(t, handler, key, "session-asker", "Ship it?")
		send := func(method, session string) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, method, prefix+"/asks/"+askID+"/followers/"+url.PathEscape(session), nil, "alice")
		}
		rows := func(t *testing.T, session string) int64 {
			t.Helper()
			return countRows(t, database, `select count(*) from ask_followers where ask_id = $1::uuid and session_id = $2`, askID, session)
		}
		changes := func(t *testing.T, session string) int64 {
			t.Helper()
			return countRows(t, database, `
				select count(*) from events where type like 'ask.follower_%' and payload->>'ask_id' = $1 and payload->>'session_id' = $2
			`, askID, session)
		}
		for _, session := range loneCRForms(follower) {
			expectRefusal(t, fmt.Sprintf("the follow of %q", session), send(http.MethodPut, session), http.StatusBadRequest, "FOLLOWER_INPUT")
			if rows(t, session) != 0 || changes(t, session) != 0 {
				t.Fatalf("the refused follow of %q stored a follower row or appended a follower event", session)
			}
			// A row an earlier write stored under this spelling stays as it stands.
			seedExec(t, database, fmt.Sprintf("the follower row of %q", session),
				`insert into ask_followers (ask_id, session_id, since) values ($1::uuid, $2, $3)`, askID, session, since)
			expectRefusal(t, fmt.Sprintf("the unfollow of %q", session), send(http.MethodDelete, session), http.StatusBadRequest, "FOLLOWER_INPUT")
			if rows(t, session) != 1 || changes(t, session) != 0 {
				t.Fatalf("the refused unfollow of %q took the earlier row or appended a follower event", session)
			}
		}
		for _, session := range append([]string{follower}, lineEndingForms(follower)...) {
			wantStatus(t, fmt.Sprintf("the follow of %q", session), send(http.MethodPut, session), followed[prefix])
			if rows(t, session) != 1 || changes(t, session) != 1 {
				t.Fatalf("the follow of %q stored no follower row under the id as sent, or no one follower event", session)
			}
			wantStatus(t, fmt.Sprintf("the unfollow of %q", session), send(http.MethodDelete, session), http.StatusNoContent)
			if rows(t, session) != 0 || changes(t, session) != 2 {
				t.Fatalf("the unfollow of %q left its follower row, or appended no follower event", session)
			}
		}
	}
	thread := func(t *testing.T, _ string) {
		f := newAnswersFixture(t)
		root := f.comment(t, map[string]any{"body": "Which day do we cut the release?"}, "alice")
		send := func(method, session string) *httptest.ResponseRecorder {
			return dispatchRequest(t, f.handler, method, "/api/v1/comments/"+root+"/followers/"+url.PathEscape(session), nil, "alice")
		}
		choices := func(t *testing.T, session string, follows bool) int64 {
			t.Helper()
			return countRows(t, f.database, `
				select count(*) from comment_thread_follows where comment_id = $1::uuid and session_id = $2 and follows = $3
			`, root, session, follows)
		}
		changes := func(t *testing.T, session string) int64 {
			t.Helper()
			return countRows(t, f.database, `
				select count(*) from events where type like 'thread.follower_%' and payload->>'comment_id' = $1 and payload->>'session_id' = $2
			`, root, session)
		}
		for _, session := range loneCRForms(follower) {
			for _, method := range []string{http.MethodPut, http.MethodDelete} {
				expectRefusal(t, fmt.Sprintf("%s of %q", method, session), send(method, session), http.StatusBadRequest, "FOLLOWER_INPUT")
				if choices(t, session, true)+choices(t, session, false) != 0 || changes(t, session) != 0 {
					t.Fatalf("the refused %s of %q stored a choice or appended a follower event", method, session)
				}
			}
		}
		for _, session := range append([]string{follower}, lineEndingForms(follower)...) {
			wantStatus(t, fmt.Sprintf("the follow of %q", session), send(http.MethodPut, session), http.StatusNoContent)
			if choices(t, session, true) != 1 || changes(t, session) != 1 {
				t.Fatalf("the follow of %q stored no follow under the id as sent, or no one follower event", session)
			}
			wantStatus(t, fmt.Sprintf("the leave of %q", session), send(http.MethodDelete, session), http.StatusNoContent)
			if choices(t, session, false) != 1 || changes(t, session) != 2 {
				t.Fatalf("the leave of %q stored no leave under the id as sent, or no second follower event", session)
			}
		}
	}

	for _, entry := range []struct {
		name, at string
		write    func(t *testing.T, at string)
	}{
		{"PUT and DELETE /api/v1/asks/{id}/followers/{session_id}", "/api/v1", asks},
		{"PUT and DELETE /api/v2/asks/{id}/followers/{session_id}", "/api/v2", asks},
		{"PUT and DELETE /api/v1/comments/{id}/followers/{session_id}", "", thread},
	} {
		t.Run(entry.name, func(t *testing.T) {
			t.Parallel()
			entry.write(t, entry.at)
		})
	}
}

// A person's credential that proves no session, a personal token, names the agent it acts for in
// ?session= or in its body's actor, and the write stores that session on the actor's act. A session
// that holds a lone carriage return, inside it, before it or after it, is refused, 400
// INVALID_SESSION_ID for the parameter and 400 ACTOR_KIND for the body's actor, and the answer is
// not written: the ask holds no answer and no ask.answered event is appended. The same answer
// naming a session with no carriage return, or with a line feed or a CR LF, is written, its act
// naming that session exactly as sent.
func TestAnActSessionWithALoneCRIsRefusedBeforeAnyWrite(t *testing.T) {
	t.Parallel()
	for _, named := range []struct {
		name, code string
		repeat     bool
		send       func(t *testing.T, handler http.Handler, askID, token, session string) *httptest.ResponseRecorder
	}{
		{"POST /api/v1/asks/{id}/answer: ?session=", "INVALID_SESSION_ID", false,
			func(t *testing.T, handler http.Handler, askID, token, session string) *httptest.ResponseRecorder {
				return answerAsToken(t, handler, askID, token, url.QueryEscape(session), map[string]any{"selected": []string{"Yes"}})
			}},
		{"POST /api/v1/asks/{id}/answer: the body's actor", "ACTOR_KIND", false,
			func(t *testing.T, handler http.Handler, askID, token, session string) *httptest.ResponseRecorder {
				return answerAsToken(t, handler, askID, token, "", map[string]any{"selected": []string{"Yes"}, "actor": answersActor(session)})
			}},
		{"PUT /api/v2/asks/{id}/state answered: ?session=", "INVALID_SESSION_ID", true,
			func(t *testing.T, handler http.Handler, askID, token, session string) *httptest.ResponseRecorder {
				return agentRequest(t, handler, http.MethodPut, "/api/v2/asks/"+askID+"/state?session="+url.QueryEscape(session),
					map[string]any{"state": "answered", "selected": []string{"Yes"}, "expected_edited_at": nil}, token)
			}},
		{"PUT /api/v2/asks/{id}/state answered: the body's actor", "ACTOR_KIND", true,
			func(t *testing.T, handler http.Handler, askID, token, session string) *httptest.ResponseRecorder {
				return agentRequest(t, handler, http.MethodPut, "/api/v2/asks/"+askID+"/state",
					map[string]any{"state": "answered", "selected": []string{"Yes"}, "expected_edited_at": nil, "actor": answersActor(session)}, token)
			}},
	} {
		t.Run(named.name, func(t *testing.T) {
			t.Parallel()
			handler, database := newTestHandlerWithStore(t)
			key := createInteractionIssue(t, handler, "CRS", "An agent acting for its person", "A spec\n").Key
			token := mintPersonalToken(t, handler, "alice", actingTokenName, nil)
			askID := openAskAs(t, handler, key, "session-asking", "Which option?")
			for _, session := range append(loneCRForms(actingSession), "\r") {
				expectRefusal(t, fmt.Sprintf("the answer acting for %q", session), named.send(t, handler, askID, token.Token, session),
					http.StatusBadRequest, named.code)
				if countRows(t, database, `select count(*) from asks where id = $1::uuid and answer is not null`, askID) != 0 ||
					countRows(t, database, `select count(*) from events where issue_key = $1 and type = 'ask.answered'`, key) != 0 {
					t.Fatalf("the refused answer acting for %q stored an answer or appended ask.answered", session)
				}
			}
			for index, session := range append([]string{actingSession}, lineEndingForms(actingSession)...) {
				if index > 0 {
					askID = openAskAs(t, handler, key, "session-asking", fmt.Sprintf("Which option, %d?", index))
				}
				wantStatus(t, fmt.Sprintf("the answer acting for %q", session), named.send(t, handler, askID, token.Token, session), http.StatusOK)
				if act := storedAskAnswer(t, database, askID).Act; act == nil || act.Session != session {
					t.Errorf("the answer acting for %q stored the act %+v, want its session as sent", session, act)
				}
				if named.repeat {
					before := countRows(t, database, `select count(*) from events where issue_key = $1 and type = 'ask.answered'`, key)
					for _, invalid := range loneCRForms(actingSession) {
						expectRefusal(t, fmt.Sprintf("a repeat acting for %q", invalid), named.send(t, handler, askID, token.Token, invalid),
							http.StatusBadRequest, named.code)
					}
					if countRows(t, database, `select count(*) from events where issue_key = $1 and type = 'ask.answered'`, key) != before {
						t.Fatal("a refused repeat appended ask.answered")
					}
					if act := storedAskAnswer(t, database, askID).Act; act == nil || act.Session != session {
						t.Fatalf("a refused repeat changed the stored act to %+v, want session %q", act, session)
					}
				}
			}
		})
	}
}
