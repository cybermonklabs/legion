package api

// rls_thread_followers_test.go holds the comment thread follower rows: the list of a thread's
// followers leaves out a session its reader does not see (access.SessionClause), whichever way the
// thread reaches that session (readCommentThreadFollowers), and the followers of a comment of a
// project its reader does not read answer as those of a comment that does not exist
// (readsProjectOf).

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox/threadreach"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// threadFollowerSight is one session of TestAThreadFollowerItsReaderDoesNotSeeIsLeftOutOfTheList:
// how the thread reaches it, its id, and the title it stamps on what it writes.
type threadFollowerSight struct {
	how, session, title string
}

// threadFollowerSights is the row's four sessions, each acting in HUSH alone and each reached by
// the thread in one way of its own: the writer replies in it, the thread's document credits the
// note taker, the follower follows it without writing there, and the issue's spec credits the
// spec writer.
var threadFollowerSights = []threadFollowerSight{
	{threadreach.HowWriter, "ses_follower_hidden_writer", "The writer of the hushed project"},
	{threadreach.HowDocument, "ses_follower_hidden_document", "The note taker of the hushed project"},
	{threadreach.HowExplicit, "ses_follower_hidden_explicit", "The follower of the hushed project"},
	{threadreach.HowSpec, "ses_follower_hidden_spec", "The spec writer of the hushed project"},
}

// TestAThreadFollowerItsReaderDoesNotSeeIsLeftOutOfTheList (the comment thread followers):
// GET /api/v1/comments/{id}/followers and GET /api/v2/comments/{id}/followers name no session that
// the session rule hides from their reader (access.SessionClause, dispatch_session_visible),
// whichever way the thread reaches it: no row of it, no id and no title. The list is masked once
// it is whole (readCommentThreadFollowers, hiddenDeliverySessions), so each of the four ways is
// held: a writer and an explicit follower (threadreach.RecipientsQuery), a credit of the thread's
// document (the same read), and a credit of the issue's spec (specCredits). The session rule is
// read in one statement per answer under the request's viewer, and in none while every project is
// public.
//
// While every project is public, alice files an issue of OPEN with a spec and a second document,
// the release notes, and opens a thread on a passage of the notes. The note taker writes a version
// of the notes and the spec writer one of the spec; the writer, then U, which acts in OPEN alone,
// reply in the thread; and the follower follows it. Each session stamps a title of its own, through
// the shared token. The issue has no route and no claimant, so the spec's credits reach the thread.
// alice and bob read the same bytes: the writer and U as writers, the note taker as document, the
// follower as explicit and the spec writer as spec, each with its title. Once HUSH is private,
// alice, a full member who owns it, reads those bytes again, and bob, a full member that HUSH's
// list does not name, reads U alone.
//
// Control: readCommentThreadFollowers without its read of hiddenDeliverySessions and the two
// deletions that follow it fails the row: bob's list names each of the four sessions, by its how
// and with an empty title (session_titles' policy hides the title alone), so each subtest fails on
// its own session, and the session rule is read in no statement.
func TestAThreadFollowerItsReaderDoesNotSeeIsLeftOutOfTheList(t *testing.T) {
	t.Parallel()
	recorder := &storetest.StatementRecorder{}
	w := newActorSightWorldWith(t, rlsServerConfig{requestTracer: recorder})
	hidden := map[string]threadFollowerSight{}
	sessions := make([]string, 0, len(threadFollowerSights))
	for _, sight := range threadFollowerSights {
		hidden[sight.how] = sight
		sessions = append(sessions, sight.session)
	}
	placeSessions(t, w.database, rlsHush, sessions...)

	key := createdIssue(t, "file OPEN's followed issue", w.as(t, rlsOwner, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": rlsOpen, "title": "The followed issue", "spec": "The followed issue's spec.",
	})).Key
	const quote = "The notes of the release."
	notes := decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, w.asOK(t, rlsOwner, http.MethodPost, "/api/v1/issues/"+key+"/artifacts", map[string]any{
		"name": "Release notes", "content": quote,
	}, http.StatusCreated)).Artifact
	root := decodeBody[model.Comment](t, w.asOK(t, rlsOwner, http.MethodPost, "/api/v1/issues/"+key+"/comments", map[string]any{
		"body": "Do these notes hold?", "anchor": map[string]any{"artifact": notes.Slug, "quote": quote},
	}, http.StatusCreated)).ID
	for _, credit := range []struct {
		slug  string
		sight threadFollowerSight
	}{{notes.Slug, hidden[threadreach.HowDocument]}, {"spec", hidden[threadreach.HowSpec]}} {
		wantStatus(t, credit.sight.session+"'s version of "+credit.slug, w.bearer(t, "agent-token", http.MethodPost,
			"/api/v1/issues/"+key+"/artifacts/"+credit.slug+"/edits", map[string]any{
				"ops":     []map[string]string{{"op": "insert", "after": "end", "markdown": "A line " + credit.sight.session + " wrote."}},
				"summary": credit.sight.session + "'s line",
				"actor":   claimActorBody(credit.sight.session, credit.sight.title),
			}), http.StatusOK)
	}
	for _, writer := range []struct{ session, title string }{
		{hidden[threadreach.HowWriter].session, hidden[threadreach.HowWriter].title}, {sightSeen, sightSeenTitle},
	} {
		wantStatus(t, writer.session+"'s reply", w.bearer(t, "agent-token", http.MethodPost, "/api/v1/issues/"+key+"/comments", map[string]any{
			"body": "Noted, says " + writer.session + ".", "reply_to": root, "actor": claimActorBody(writer.session, writer.title),
		}), http.StatusCreated)
	}
	follower := hidden[threadreach.HowExplicit]
	wantStatus(t, follower.session+"'s follow", w.bearer(t, "agent-token", http.MethodPut, "/api/v1/comments/"+root+"/followers/"+follower.session,
		map[string]any{"actor": claimActorBody(follower.session, follower.title)}), http.StatusNoContent)
	w.awaitWork(t)

	everyone := []commentThreadFollower{
		{SessionID: hidden[threadreach.HowWriter].session, Title: hidden[threadreach.HowWriter].title, How: threadreach.HowWriter},
		{SessionID: sightSeen, Title: sightSeenTitle, How: threadreach.HowWriter},
		{SessionID: hidden[threadreach.HowDocument].session, Title: hidden[threadreach.HowDocument].title, How: threadreach.HowDocument},
		{SessionID: follower.session, Title: follower.title, How: threadreach.HowExplicit},
		{SessionID: hidden[threadreach.HowSpec].session, Title: hidden[threadreach.HowSpec].title, How: threadreach.HowSpec},
	}
	// read is login's read of the thread's followers on version, which reads the session rule
	// (agentSessionsSeenQuery) on the request store sightReads times.
	read := func(t *testing.T, login, version string, sightReads int) *httptest.ResponseRecorder {
		t.Helper()
		before := len(recorder.Statements())
		response := w.asOK(t, login, http.MethodGet, "/api/"+version+"/comments/"+root+"/followers", nil, http.StatusOK)
		if reads := countStatements(recorder.Statements()[before:], agentSessionsSeenQuery); reads != sightReads {
			t.Errorf("%s's %s read of the followers read the session rule %d times, want %d", login, version, reads, sightReads)
		}
		return response
	}

	versions := []string{"v1", "v2"}
	public := map[string]string{}
	for _, version := range versions {
		alice := read(t, rlsOwner, version, 0)
		if got := decodeBody[commentThreadFollowers](t, alice).Followers; !slices.Equal(got, everyone) {
			t.Errorf("alice's %s list while every project is public = %+v\nwant every session the thread reaches: %+v", version, got, everyone)
		}
		public[version] = alice.Body.String()
		if bob := read(t, rlsMember, version, 0).Body.String(); bob != public[version] {
			t.Errorf("bob's %s list while every project is public:\n%s\nwant alice's:\n%s", version, bob, public[version])
		}
	}

	w.hush(t)
	for _, sight := range threadFollowerSights {
		for _, viewer := range []struct {
			login string
			sees  bool
		}{{rlsOwner, true}, {rlsMember, false}} {
			if got := sessionVisibleTo(t, w.rlsServer, viewer.login, sight.session); got != viewer.sees {
				t.Fatalf("dispatch_session_visible(%s) under %s's viewer = %t, want %t: the row proves nothing", sight.session, viewer.login, got, viewer.sees)
			}
		}
	}
	alice := map[string][]commentThreadFollower{}
	bob := map[string][]commentThreadFollower{}
	bobBodies := map[string]string{}
	for _, version := range versions {
		response := read(t, rlsOwner, version, 1)
		if body := response.Body.String(); body != public[version] {
			t.Errorf("alice's %s list once %s is private:\n%s\nwant it as before:\n%s", version, rlsHush, body, public[version])
		}
		alice[version] = decodeBody[commentThreadFollowers](t, response).Followers
		response = read(t, rlsMember, version, 1)
		bobBodies[version] = response.Body.String()
		bob[version] = decodeBody[commentThreadFollowers](t, response).Followers
		if want := []commentThreadFollower{{SessionID: sightSeen, Title: sightSeenTitle, How: threadreach.HowWriter}}; !slices.Equal(bob[version], want) {
			t.Errorf("bob's %s list once %s is private = %+v\nwant U alone: %+v", version, rlsHush, bob[version], want)
		}
	}
	for _, sight := range threadFollowerSights {
		t.Run(sight.how, func(t *testing.T) {
			whole := commentThreadFollower{SessionID: sight.session, Title: sight.title, How: sight.how}
			for _, version := range versions {
				if !slices.Contains(alice[version], whole) {
					t.Errorf("alice's %s list once %s is private = %+v, want it to name %+v: a full member who sees the session reads it",
						version, rlsHush, alice[version], whole)
				}
				if index := slices.IndexFunc(bob[version], func(row commentThreadFollower) bool { return row.SessionID == sight.session }); index >= 0 {
					t.Errorf("bob's %s list names %+v, a session he does not see that the thread reaches by how %s", version, bob[version][index], sight.how)
				}
				for _, mark := range []string{sight.session, sight.title} {
					if strings.Contains(bobBodies[version], mark) {
						t.Errorf("bob's %s body holds %q, of the session the thread reaches by how %s: %s", version, mark, sight.how, bobBodies[version])
					}
				}
			}
		})
	}
}

// TestTheFollowersOfACommentItsReaderDoesNotReadAnswerAsAMissingComment: on both versions, the
// followers of a comment of a project its reader does not read answer exactly as those of a comment
// that does not exist, 404 COMMENT_NOT_FOUND with that answer's body, and the project's owner reads
// them. While every project is public, alice opens a thread on an issue of HUSH and T replies in
// it; then HUSH turns private. Bob, a full member that HUSH's list does not name, reads the thread's
// first comment as missing, and alice reads T as its writer.
//
// The answer is the followers route's own check of the comment's project (readsProjectOf through
// projectOfComment, which reads the project as the owner and answers one the viewer does not see as
// none), and not the comments' policy alone. Control: listCommentThreadFollowers without its call
// of readsProjectOf fails the row on each version: under the comments' policy bob's walk up from
// the hidden comment finds no row, as from an id no comment has, so both answer 409 THREAD_ROOTLESS
// (INVALID_COMMENT under /api/v1), not 404 COMMENT_NOT_FOUND.
func TestTheFollowersOfACommentItsReaderDoesNotReadAnswerAsAMissingComment(t *testing.T) {
	t.Parallel()
	w := newActorSightWorld(t)
	issue := createdIssue(t, "file "+rlsHush+"'s issue", w.as(t, rlsOwner, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": rlsHush, "title": "The hushed issue",
	})).Key
	comment := decodeBody[model.Comment](t, w.asOK(t, rlsOwner, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
		"body": "Which day do we cut the hushed release?",
	}, http.StatusCreated)).ID
	wantStatus(t, sightHidden+"'s reply", w.bearer(t, "agent-token", http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
		"body": "Friday.", "reply_to": comment, "actor": claimActorBody(sightHidden, sightHiddenTitle),
	}), http.StatusCreated)
	w.awaitWork(t)
	w.hush(t)

	const missing = "00000000-0000-4000-8000-000000000001"
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			followers := func(id string) string { return "/api/" + version + "/comments/" + id + "/followers" }
			absent := w.as(t, rlsMember, http.MethodGet, followers(missing), nil)
			if absent.Code != http.StatusNotFound || responseCode(t, absent) != "COMMENT_NOT_FOUND" {
				t.Errorf("bob's read of the followers of a comment that does not exist: status=%d body=%s, want 404 COMMENT_NOT_FOUND",
					absent.Code, absent.Body.String())
			}
			hiddenRead := w.as(t, rlsMember, http.MethodGet, followers(comment), nil)
			if hiddenRead.Code != http.StatusNotFound || responseCode(t, hiddenRead) != "COMMENT_NOT_FOUND" {
				t.Errorf("bob's read of the followers of comment %s, of %s: status=%d body=%s, want 404 COMMENT_NOT_FOUND",
					comment, rlsHush, hiddenRead.Code, hiddenRead.Body.String())
			}
			answeredAsMissing(t, "bob's read of the followers of a comment of "+rlsHush, hiddenRead, absent, comment, missing)
			owner := w.asOK(t, rlsOwner, http.MethodGet, followers(comment), nil, http.StatusOK)
			want := []commentThreadFollower{{SessionID: sightHidden, Title: sightHiddenTitle, How: threadreach.HowWriter}}
			if got := decodeBody[commentThreadFollowers](t, owner).Followers; !slices.Equal(got, want) {
				t.Errorf("alice's read of the followers of comment %s = %+v, want %+v", comment, got, want)
			}
		})
	}
}
