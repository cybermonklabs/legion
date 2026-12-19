package api

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/poolguard"
)

// The sessions of privateAndPublicHolders, and one the listener holds no record of.
const (
	privateHeldSession  = "priv-held-session"
	publicHeldSession   = "test-held-session"
	unregisteredSession = "never-registered-session"
)

// followerReachFixture is a server whose listener holds priv-held-session, the live holder of the
// reviewer of PRIV-1, and test-held-session, the live holder of the reviewer of TEST-1, with
// seedRestrictedCarol's people: bob owns the private PRIV, and carol, restricted, is listed on the
// public TEST alone.
type followerReachFixture struct {
	handler  http.Handler
	database *store.Store
	server   *server
}

func newFollowerReachFixture(t *testing.T) followerReachFixture {
	t.Helper()
	return newFollowerReachFixtureOn(t, false)
}

// newFollowerReachFixtureOn is newFollowerReachFixture, and with sessionsUnread its listener
// answers every read of its session list 503, as a listener that cannot answer does, so the route
// roster stays unanswered; every other route is the queueing listener's.
func newFollowerReachFixtureOn(t *testing.T, sessionsUnread bool) followerReachFixture {
	t.Helper()
	listener := newQueueingListener(t, privateAndPublicHolders())
	listenerURL := listener.url
	if sessionsUnread {
		behind, err := url.Parse(listener.url)
		if err != nil {
			t.Fatalf("parse the listener's URL: %v", err)
		}
		proxy := httputil.NewSingleHostReverseProxy(behind)
		front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet && r.URL.Path == "/v1/sessions" {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			proxy.ServeHTTP(w, r)
		}))
		testcleanup.Add(t, front.Close)
		listenerURL = front.URL
	}
	handler, database, deps, srv := newRegisteredTestServer(t, testServerOptions{envoyURL: listenerURL})
	seedRestrictedCarol(t, handler, database, deps)
	return followerReachFixture{handler: handler, database: database, server: srv}
}

// followedByBoth is an ask of TEST-1 and the first comment of a thread there, each followed by
// priv-held-session and test-held-session, both put there by bob, PRIV's owner.
func (f followerReachFixture) followedByBoth(t *testing.T) (askID, root string) {
	t.Helper()
	askID, root = createChangeableAsk(t, f.handler, "TEST-1").ID, f.rootComment(t)
	for _, path := range []string{"/api/v1/asks/" + askID, "/api/v1/comments/" + root} {
		for _, session := range []string{privateHeldSession, publicHeldSession} {
			if code, body := f.follow(t, path, session, "bob"); code != http.StatusNoContent {
				t.Fatalf("bob's follow %s of %s: status=%d body=%s", path, session, code, body)
			}
		}
	}
	return askID, root
}

// followerLists is every read that lists the followers of the ask askID or of the thread of the
// comment root.
func followerLists(askID, root string) []string {
	return []string{
		"/api/v1/asks/" + askID + "/followers",
		"/api/v1/asks/" + askID,
		"/api/v2/asks/" + askID + "?include=thread",
		"/api/v1/comments/" + root + "/followers",
		"/api/v2/comments/" + root + "/followers",
	}
}

// followersOf is which of priv-held-session and test-held-session reader's read of path lists,
// sorted, and fails t unless the read answers 200.
func (f followerReachFixture) followersOf(t *testing.T, path, reader string) []string {
	t.Helper()
	response := dispatchRequest(t, f.handler, http.MethodGet, path, nil, reader)
	if response.Code != http.StatusOK {
		t.Fatalf("%s reads %s: status=%d body=%s", reader, path, response.Code, response.Body.String())
	}
	var listed []string
	if strings.HasPrefix(path, "/api/v2/asks/") {
		for _, follower := range decodeBody[struct {
			Thread struct {
				Followers []model.AskFollower `json:"followers"`
			} `json:"thread"`
		}](t, response).Thread.Followers {
			listed = append(listed, follower.SessionID)
		}
	} else {
		for _, follower := range decodeBody[struct {
			Followers []struct {
				SessionID string `json:"session_id"`
			} `json:"followers"`
		}](t, response).Followers {
			listed = append(listed, follower.SessionID)
		}
	}
	slices.Sort(listed)
	return slices.DeleteFunc(listed, func(session string) bool {
		return session != privateHeldSession && session != publicHeldSession
	})
}

// rootComment posts a comment that heads a thread on TEST-1 as alice, and answers its id.
func (f followerReachFixture) rootComment(t *testing.T) string {
	t.Helper()
	created := dispatchRequest(t, f.handler, http.MethodPost, "/api/v1/issues/TEST-1/comments",
		map[string]any{"body": "Which day do we cut the release?"}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("alice's comment: status=%d body=%s", created.Code, created.Body.String())
	}
	return decodeBody[model.Comment](t, created).ID
}

// comment posts writer's comment on TEST-1 with the fields of body beside its text, and answers
// the id of the comment.created event it appended.
func (f followerReachFixture) comment(t *testing.T, writer string, body map[string]any) int64 {
	t.Helper()
	body["body"] = writer + "'s words."
	created := dispatchRequest(t, f.handler, http.MethodPost, "/api/v1/issues/TEST-1/comments", body, writer)
	if created.Code != http.StatusCreated {
		t.Fatalf("%s's comment %v: status=%d body=%s", writer, body, created.Code, created.Body.String())
	}
	return f.latestEvent(t, "comment.created", writer)
}

// latestEvent is the id of the newest event of eventType whose actor is writer.
func (f followerReachFixture) latestEvent(t *testing.T, eventType, writer string) int64 {
	t.Helper()
	var id int64
	if err := f.database.Pool.QueryRow(t.Context(),
		`select id from events where type = $1 and actor->>'id' = $2 order by id desc limit 1`, eventType, writer).Scan(&id); err != nil {
		t.Fatalf("read %s's newest %s: %v", writer, eventType, err)
	}
	return id
}

// destinations is what the outbox selects for the event eventID on the server's own wiring
// (Background.WriterReaches), as "session:<id>" and "role:<token>", and what it logged meanwhile.
// A role destination's holder is read from no claim store here, so the selection's error is
// a role's and is not read.
func (f followerReachFixture) destinations(t *testing.T, eventID int64) ([]string, string) {
	t.Helper()
	var logged bytes.Buffer
	selected, _ := outbox.SelectWriteDestinations(t.Context(), outbox.Deps{
		Store:         f.database,
		WriterReaches: f.server.background().WriterReaches,
		Logger:        slog.New(slog.NewTextHandler(&logged, nil)),
	}, []int64{eventID})
	if len(selected) != 1 {
		t.Fatalf("the outbox selected %d events for event %d, want it alone", len(selected), eventID)
	}
	var found []string
	for _, item := range selected[0].Items {
		found = append(found, item.Kind+":"+item.ID)
	}
	return found, logged.String()
}

// follow puts session on the followers of the ask or the thread path names (…/followers/<session>),
// as writer at a browser, and answers the response.
func (f followerReachFixture) follow(t *testing.T, path, session, writer string) (int, string) {
	t.Helper()
	response := dispatchRequest(t, f.handler, http.MethodPut, path+"/followers/"+session, nil, writer)
	return response.Code, response.Body.String()
}

// An unfollow of a session its writer may not reach answers exactly as an unfollow of a session
// that does not follow, and changes nothing, so its answer tells the writer no more of whether
// the session follows than the follower lists do. Bob, PRIV's owner, puts priv-held-session, the
// holder of PRIV-1's reviewer, on the followers of an ask of TEST-1 and on the follows of a thread
// there. Carol, restricted and listed on TEST alone, unfollows priv-held-session from the ask by
// /api/v1 and /api/v2, and from the thread: each answers as her unfollow of
// never-registered-session, which follows neither and which she reaches (404 FOLLOWER_NOT_FOUND
// for the ask, 204 for the thread), and priv-held-session still follows both, with no unfollow
// event written. Bob's same unfollows, the control, take it off both.
func TestAnUnfollowOfASessionItsWriterMayNotReachAnswersAsANonFollowers(t *testing.T) {
	t.Parallel()
	f := newFollowerReachFixture(t)
	askID, root := f.followedByBoth(t)
	unfollow := func(path, session, writer string) (int, string) {
		t.Helper()
		response := dispatchRequest(t, f.handler, http.MethodDelete, path+"/followers/"+session, nil, writer)
		return response.Code, response.Body.String()
	}
	for _, path := range []string{"/api/v1/asks/" + askID, "/api/v2/asks/" + askID, "/api/v1/comments/" + root} {
		wantCode, wantBody := unfollow(path, unregisteredSession, restrictedCarol)
		if code, body := unfollow(path, privateHeldSession, restrictedCarol); code != wantCode || body != wantBody {
			t.Errorf("carol's unfollow %s of %s: status=%d body=%s, want her answer for a session that does not follow, status=%d body=%s",
				path, privateHeldSession, code, body, wantCode, wantBody)
		}
	}
	var followers, follows, removed int
	if err := f.database.Pool.QueryRow(t.Context(), `
		select (select count(*) from ask_followers where session_id = $1),
		       (select count(*) from comment_thread_follows where session_id = $1 and follows),
		       (select count(*) from events where type in ('ask.follower_removed', 'thread.follower_removed') and payload->>'session_id' = $1)
	`, privateHeldSession).Scan(&followers, &follows, &removed); err != nil {
		t.Fatalf("read what carol's unfollows changed: %v", err)
	}
	if followers != 1 || follows != 1 || removed != 0 {
		t.Fatalf("after carol's unfollows %s has %d follower rows and %d thread follows, and %d unfollow events were written; want 1, 1 and none",
			privateHeldSession, followers, follows, removed)
	}
	for _, path := range []string{"/api/v1/asks/" + askID, "/api/v1/comments/" + root} {
		if code, body := unfollow(path, privateHeldSession, "bob"); code != http.StatusNoContent {
			t.Errorf("bob's unfollow %s of %s: status=%d body=%s, want 204", path, privateHeldSession, code, body)
		}
	}
	if err := f.database.Pool.QueryRow(t.Context(), `
		select (select count(*) from ask_followers where session_id = $1),
		       (select count(*) from comment_thread_follows where session_id = $1 and follows)
	`, privateHeldSession).Scan(&followers, &follows); err != nil {
		t.Fatalf("read what bob's unfollows changed: %v", err)
	}
	if followers != 0 || follows != 0 {
		t.Fatalf("after bob's unfollows %s has %d follower rows and %d thread follows, want none", privateHeldSession, followers, follows)
	}
}

// A person may put on an ask's or a comment thread's followers only a session a message of theirs
// would reach (routeReached), the session being told it stands where the ask or the thread is: a
// follower is sent every later answer and reply there, so a follow of a session the writer may not
// reach would reach it by another way. Carol, restricted and listed on TEST alone, follows
// priv-held-session, the live holder of the reviewer of the private PRIV-1, to an ask of TEST-1,
// by /api/v1 and by /api/v2, and to a thread of TEST-1. Each is refused 400 FOLLOWER_INPUT with
// the text her message to the session fails with, and writes no follower, no follow and no event.
// The controls in the same run: carol's follows of test-held-session, the holder of TEST-1's
// reviewer, and of a session the listener holds no record of, which a message of hers reaches
// too, and bob's follows of priv-held-session, since bob owns PRIV, are each accepted.
func TestAFollowOfASessionItsWriterMayNotReachIsRefused(t *testing.T) {
	t.Parallel()
	f := newFollowerReachFixture(t)
	ask := createChangeableAsk(t, f.handler, "TEST-1")
	root := f.rootComment(t)
	refused := contracts.NoLiveSession + " " + privateHeldSession
	paths := map[string]string{
		"v1 ask":    "/api/v1/asks/" + ask.ID,
		"v2 ask":    "/api/v2/asks/" + ask.ID,
		"v1 thread": "/api/v1/comments/" + root,
	}

	for name, path := range paths {
		code, body := f.follow(t, path, privateHeldSession, restrictedCarol)
		if code != http.StatusBadRequest || !strings.Contains(body, "FOLLOWER_INPUT") || !strings.Contains(body, refused) {
			t.Errorf("carol's %s follow of %s: status=%d body=%s, want 400 FOLLOWER_INPUT %q", name, privateHeldSession, code, body, refused)
		}
	}
	var followers, follows, events int
	if err := f.database.Pool.QueryRow(t.Context(), `
		select (select count(*) from ask_followers where session_id = $1),
		       (select count(*) from comment_thread_follows where session_id = $1),
		       (select count(*) from events where type in ('ask.follower_added', 'thread.follower_added') and payload->>'session_id' = $1)
	`, privateHeldSession).Scan(&followers, &follows, &events); err != nil {
		t.Fatalf("read what carol's follows wrote: %v", err)
	}
	if followers != 0 || follows != 0 || events != 0 {
		t.Fatalf("carol's refused follows wrote %d follower rows, %d thread follows and %d follow events, want none", followers, follows, events)
	}

	for name, path := range paths {
		for _, session := range []string{publicHeldSession, unregisteredSession} {
			if code, body := f.follow(t, path, session, restrictedCarol); code != http.StatusNoContent && code != http.StatusOK {
				t.Errorf("carol's %s follow of %s: status=%d body=%s, want it taken", name, session, code, body)
			}
		}
		if code, body := f.follow(t, path, privateHeldSession, "bob"); code != http.StatusNoContent && code != http.StatusOK {
			t.Errorf("bob's %s follow of %s: status=%d body=%s, want it taken", name, privateHeldSession, code, body)
		}
	}
}

// The outbox sends a session what a writer wrote through an issue's route, an ask's followers and
// a thread's follows only where a message of the writer's would reach that session (routeReached),
// judged when it publishes, whoever made the route or the follow and whenever: a follower row
// written before the follow routes refused one, or a writer whose reach changed since, sends
// nothing a message could not. Bob, PRIV's owner, routes TEST-1 to priv-held-session, the live
// holder of the reviewer of PRIV-1, and puts it on the followers of an ask of TEST-1 and on the
// follows of a thread there. Carol, restricted and listed on TEST alone, answers the ask, replies
// in its thread, comments on TEST-1 and replies in the thread: no copy of hers is selected for
// priv-held-session, and each skip is logged naming the session. Bob's reply in the ask's
// thread, comment and reply in the thread, the controls, are each selected for it. A role route
// is held alike: TEST-1 routed to PRIV-1's reviewer takes bob's comment and not carol's.
func TestAWritersTextReachesNoSessionTheWriterMayNotReachByARouteOrAFollow(t *testing.T) {
	t.Parallel()
	f := newFollowerReachFixture(t)
	privateSession := "session:" + privateHeldSession
	if patched := dispatchRequest(t, f.handler, http.MethodPatch, "/api/v1/issues/TEST-1",
		map[string]any{"route": privateSession}, "bob"); patched.Code != http.StatusOK {
		t.Fatalf("bob's route write: status=%d body=%s", patched.Code, patched.Body.String())
	}
	ask := createChangeableAsk(t, f.handler, "TEST-1")
	root := f.rootComment(t)
	for _, path := range []string{"/api/v1/asks/" + ask.ID, "/api/v1/comments/" + root} {
		if code, body := f.follow(t, path, privateHeldSession, "bob"); code != http.StatusNoContent {
			t.Fatalf("bob's follow %s of %s: status=%d body=%s", path, privateHeldSession, code, body)
		}
	}
	answered := dispatchRequest(t, f.handler, http.MethodPost, "/api/v1/asks/"+ask.ID+"/answer", map[string]any{
		"selected": []string{"Ship"}, "text": "carol's words", "expected_answer_at": nil,
	}, restrictedCarol)
	if answered.Code != http.StatusOK {
		t.Fatalf("carol's answer: status=%d body=%s", answered.Code, answered.Body.String())
	}
	writes := []struct {
		name    string
		writer  string
		eventID int64
	}{
		{"carol's answer", restrictedCarol, f.latestEvent(t, "ask.answered", restrictedCarol)},
		{"carol's reply to the ask", restrictedCarol, f.comment(t, restrictedCarol, map[string]any{"ask_id": ask.ID})},
		{"carol's comment", restrictedCarol, f.comment(t, restrictedCarol, map[string]any{})},
		{"carol's reply in the thread", restrictedCarol, f.comment(t, restrictedCarol, map[string]any{"reply_to": root})},
		{"bob's reply to the ask", "bob", f.comment(t, "bob", map[string]any{"ask_id": ask.ID})},
		{"bob's comment", "bob", f.comment(t, "bob", map[string]any{})},
		{"bob's reply in the thread", "bob", f.comment(t, "bob", map[string]any{"reply_to": root})},
	}
	for _, write := range writes {
		found, logged := f.destinations(t, write.eventID)
		selected := slices.Contains(found, privateSession)
		switch {
		case write.writer == "bob" && !selected:
			t.Errorf("%s is selected for %v, want %s among them", write.name, found, privateSession)
		case write.writer == restrictedCarol && selected:
			t.Errorf("%s is selected for %v, want no %s", write.name, found, privateSession)
		case write.writer == restrictedCarol && !strings.Contains(logged, privateHeldSession):
			t.Errorf("%s's skip of %s logged %q, want a line naming the session", write.name, privateHeldSession, logged)
		}
	}

	privateRole := "role:legion-priv-priv-1-reviewer"
	if patched := dispatchRequest(t, f.handler, http.MethodPatch, "/api/v1/issues/TEST-1",
		map[string]any{"route": privateRole}, "bob"); patched.Code != http.StatusOK {
		t.Fatalf("bob's role route write: status=%d body=%s", patched.Code, patched.Body.String())
	}
	if found, _ := f.destinations(t, f.comment(t, "bob", map[string]any{})); !slices.Contains(found, privateRole) {
		t.Errorf("bob's comment on TEST-1 routed to %s is selected for %v, want the role among them", privateRole, found)
	}
	if found, _ := f.destinations(t, f.comment(t, restrictedCarol, map[string]any{})); slices.Contains(found, privateRole) {
		t.Errorf("carol's comment on TEST-1 routed to %s is selected for %v, want no copy for the role", privateRole, found)
	}
}

// The lists of an ask's and of a comment thread's followers leave out a session that holds a
// Legion role of a project their reader does not see (hiddenSessions), as the subscriber lists
// do. Bob, PRIV's owner, puts priv-held-session, the holder of PRIV-1's reviewer, and
// test-held-session, the holder of TEST-1's, on the followers of an ask of TEST-1 and on the
// follows of a thread there. Carol, restricted and listed on TEST alone, reads test-held-session
// alone in GET /api/v1/asks/{id}/followers, in the followers of GET /api/v1/asks/{id} and of GET
// /api/v2/asks/{id}?include=thread, and in GET /api/v1/comments/{id}/followers and its /api/v2
// twin. Bob's same reads, the controls, list both.
func TestAFollowerListLeavesOutAnAgentOfAProjectItsReaderDoesNotSee(t *testing.T) {
	t.Parallel()
	f := newFollowerReachFixture(t)
	askID, root := f.followedByBoth(t)
	both := []string{privateHeldSession, publicHeldSession}
	for _, path := range followerLists(askID, root) {
		if got := f.followersOf(t, path, "bob"); !slices.Equal(got, both) {
			t.Errorf("bob reads %s as %v, want %v", path, got, both)
		}
		if got := f.followersOf(t, path, restrictedCarol); !slices.Equal(got, []string{publicHeldSession}) {
			t.Errorf("carol reads %s as %v, want %s alone", path, got, publicHeldSession)
		}
	}
}

// A follower list whose reader does not see every project names no session the listener's
// roster could not clear: while the listener answers no read of its session list, the roster
// stays unanswered, and every follower is left out, as a subscriber list leaves out a session
// whose read failed, rather than every follower being shown. The same fixture as
// TestAFollowerListLeavesOutAnAgentOfAProjectItsReaderDoesNotSee, whose answered roster is the
// control, behind a listener whose session list answers 503: carol's five reads each answer 200
// and list neither priv-held-session nor test-held-session.
func TestAFollowerListTheRosterCouldNotClearNamesNoSession(t *testing.T) {
	t.Parallel()
	f := newFollowerReachFixtureOn(t, true)
	askID, root := f.followedByBoth(t)
	for _, path := range followerLists(askID, root) {
		if got := f.followersOf(t, path, restrictedCarol); len(got) != 0 {
			t.Errorf("carol reads %s as %v while the listener answers no session list, want neither session", path, got)
		}
	}
}

// A judgment of a writer's reach whose read fails is an error, never "not reached": the outbox
// backs the event off on an error and sends the copy on a later pass, where "not reached" drops the
// copy for good, and a follow route answers the error rather than calling the session
// unreachable. The read is made to fail as a held poolguard mark fails every guarded statement of
// the pool. Bob's judgment of the reviewer of PRIV-1 on TEST-1, which reads the role's project
// first, answers an error under the held mark; the same judgment on an unmarked context, the
// control, reaches the role.
func TestAWritersReachWhoseReadFailsIsAnErrorNotARefusal(t *testing.T) {
	t.Parallel()
	f := newFollowerReachFixture(t)
	issue := "TEST-1"
	bob := model.Actor{Kind: "user", ID: "bob"}
	route := model.Route{Kind: "role", ID: "legion-priv-priv-1-reviewer"}
	if reached, err := f.server.writerReaches(t.Context(), bob, &issue, nil, route); !reached || err != nil {
		t.Fatalf("bob's reach of role:%s on TEST-1 answered %t, %v; want true, nil", route.ID, reached, err)
	}
	held := poolguard.WithTransactionTracking(t.Context())
	release := poolguard.Hold(held)
	defer release()
	if reached, err := f.server.writerReaches(held, bob, &issue, nil, route); err == nil {
		t.Fatalf("bob's reach of role:%s on TEST-1 whose reads fail answered %t with no error, want the failed read as the error", route.ID, reached)
	}
}
