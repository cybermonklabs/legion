package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	readHidden      = "session-of-the-hidden-project"
	readShown       = "session-of-the-shown-project"
	readUnknown     = "session-that-nobody-knows"
	readHiddenRole  = "role-that-only-the-hidden-session-holds"
	readShownRole   = "role-of-the-shown-session"
	readNobodysRole = "role-that-nobody-holds"
	readBRKRole     = "legion-brk-tester"
	readPRIVRole    = "legion-priv-tester"
	readHiddenToken = "a-token-of-the-hidden-session"
)

func newHiddenReadsRig(t *testing.T, intercepts ...func(http.ResponseWriter, *http.Request) bool) (*privateProjectRig, *answersFixture) {
	t.Helper()
	return newHiddenReadsRigWith(t, nil, intercepts...)
}

func newHiddenReadsRigWith(t *testing.T, embedder embed.Embedder, intercepts ...func(http.ResponseWriter, *http.Request) bool) (*privateProjectRig, *answersFixture) {
	t.Helper()
	listener, _ := newBroadcastListener(t, `[
		{"session_id":"`+readHidden+`","title":"Hidden","roles":["`+readHiddenRole+`"],"capabilities":["aside","btw","steer"],"last_seen":200},
		{"session_id":"`+readShown+`","title":"Shown","roles":["`+readShownRole+`","`+readBRKRole+`","`+readPRIVRole+`"],"capabilities":["aside","btw","steer"],"last_seen":100}
	]`, intercepts...)
	database := storetest.Open(t)
	database.TextVersionsReachMargin = asOfReachMargin
	rig := newPrivateProjectRig(t, testServerOptions{store: database, envoyURL: listener.URL, relay: true, testHooks: true, embedder: embedder})
	for _, reader := range followerReaders {
		rig.seedReader(t, reader)
	}
	seedExec(t, rig.database, "the sessions of both projects", `insert into agent_sessions (id, project_key, placed_by_broker, person)
		values ($1, $2, true, $5), ($3, $4, true, $5)`, readShown, brokerTestProject, readHidden, privateTestProject, brokerTestPerson)
	endSessionFill(t, rig.database)
	const title = "Questions of two sessions"
	return rig, &answersFixture{handler: rig.handler, database: rig.database, deps: rig.deps, served: rig.served,
		issue: rig.issue(t, brokerTestProject, title, nil), title: title}
}

func (rig *privateProjectRig) makePublic(t *testing.T) {
	t.Helper()
	accessWrite(t, rig.database, "make every project public", func(tx pgx.Tx) error {
		for _, project := range append([]string{privateTestProject}, rig.alsoPrivate...) {
			if _, _, err := access.SetVisibility(t.Context(), tx, rig.deps.Events, project, model.ProjectPublic, model.BrowserActor(brokerTestPerson)); err != nil {
				return err
			}
		}
		return nil
	})
}

type sessionPosts struct{ session, open, answered, comment, written, received string }

func (f *answersFixture) postsOf(t *testing.T, session string) sessionPosts {
	t.Helper()
	posts := sessionPosts{session: session, open: f.ask(t, session, "What does "+session+" wait for?"),
		answered: f.ask(t, session, "What did "+session+" learn?")}
	f.answer(t, posts.answered, []string{"Postgres"}, "Postgres", nil)
	posts.comment = f.comment(t, map[string]any{"body": "The kingfisher of " + session}, session)
	posts.written = f.message(t, map[string]any{"body": "A note from " + session}, session)
	posts.received = f.message(t, map[string]any{"body": "A word to " + session, "target": "session:" + session, "delivery": "btw"}, brokerTestPerson)
	return posts
}

type hiddenSessionRead struct {
	route, target string
	atCut         bool
	holds         func(sessionPosts) string
}

var hiddenSessionReads = []hiddenSessionRead{
	{"GET /api/v1/agents/{session_id}/answers", "/api/v1/agents/{session}/answers?since={since}", true, func(p sessionPosts) string { return p.answered }},
	{"GET /api/v1/agents/{session_id}/answers", "/api/v1/agents/{session}/answers?since={since}&max_chars=1&command_outcomes=true", false, func(p sessionPosts) string { return p.received }},
	{"GET /api/v2/agents/{session_id}/answers", "/api/v2/agents/{session}/answers?from={since}", false, func(p sessionPosts) string { return p.answered }},
	{"GET /api/v2/agents/{session_id}/answers", "/api/v2/agents/{session}/answers?from={since}&limit=1&max_chars=1&command_outcomes=true", false, func(p sessionPosts) string { return p.received }},
	{"GET /api/v1/agents/{session_id}/messages", "/api/v1/agents/{session}/messages", false, func(p sessionPosts) string { return p.received }},
	{"GET /api/v2/agents/{session_id}/messages", "/api/v2/agents/{session}/messages?limit=20", false, func(p sessionPosts) string { return p.received }},
	{"GET /api/v1/asks/open", "/api/v1/asks/open?author_session={session}", true, func(p sessionPosts) string { return p.open }},
	{"GET /api/v2/asks", "/api/v2/asks?author_session={session}&state=all", false, func(p sessionPosts) string { return p.open }},
	{"GET /api/v1/issues/{key}/asks", "/api/v1/issues/{issue}/asks?state=all&order=activity&author={session}", false, func(p sessionPosts) string { return p.open }},
	{"GET /api/v1/issues/{key}/comments", "/api/v1/issues/{issue}/comments?order=activity&author={session}", false, func(p sessionPosts) string { return p.comment }},
	{"GET /api/v1/issues/{key}/messages", "/api/v1/issues/{issue}/messages?order=activity&author={session}", false, func(p sessionPosts) string { return p.written }},
	{"GET /api/v1/search/results", "/api/v1/search/results?q=kingfisher&keywords_only=true&author={session}", true, func(p sessionPosts) string { return p.comment }},
	{"GET /api/v2/search-results", "/api/v2/search-results?q=kingfisher&keywords_only=true&author={session}", false, func(p sessionPosts) string { return p.comment }},
	{"GET /api/v1/agents/known", "/api/v1/agents/known?id={session}", false, func(p sessionPosts) string { return p.session }},
	{"GET /api/v2/known-sessions", "/api/v2/known-sessions?id={session}", false, func(p sessionPosts) string { return p.session }},
	{"GET /api/v1/agents/states", "/api/v1/agents/states?id={session}", false, func(p sessionPosts) string { return p.session }},
	{"GET /api/v2/agents/states", "/api/v2/agents/states?id={session}", false, func(p sessionPosts) string { return p.session }},
}

var searchRunField = regexp.MustCompile(`"(took_ms|search_id)":("[^"]*"|[0-9]+)`)

// TestAReadThatNamesAHiddenSessionAnswersAsForAnUnknownOne holds each read to one answer, with its status, its headers
// and its body, for a hidden session and for an id that nobody has. A member of the hidden project reads what the
// others do not, and each reader reads a visible session.
func TestAReadThatNamesAHiddenSessionAnswersAsForAnUnknownOne(t *testing.T) {
	t.Parallel()
	rig, f := newHiddenReadsRig(t)
	hidden, shown := f.postsOf(t, readHidden), f.postsOf(t, readShown)
	f.publishOutbox(t)
	rig.makePrivate(t)
	(&asOfRig{brokerTokenRig: rig.brokerTokenRig, key: rig.caller}).settle(t)
	cut := databaseCut(t, rig.database)
	fillTextVersionsPast(t, rig.database, cut)
	since := url.QueryEscape(time.Now().Add(-time.Hour).UTC().Format(time.RFC3339))

	for _, read := range hiddenSessionReads {
		for _, atCut := range []bool{false, true} {
			if atCut && !read.atCut {
				continue
			}
			ask := func(login, session string) *httptest.ResponseRecorder {
				t.Helper()
				target := strings.NewReplacer("{session}", session, "{issue}", f.issue, "{since}", since).Replace(read.target)
				if atCut {
					target = withAsOf(t, target, cut)
				}
				response := dispatchRequest(t, rig.handler, http.MethodGet, target, nil, login)
				requireTaken(t, "GET "+target+" as "+login, response, http.StatusOK)
				response.Body = bytes.NewBuffer(searchRunField.ReplaceAll(response.Body.Bytes(), nil))
				if strings.Contains(target, "/comments?") {
					response.Header().Del("Etag")
				}
				return response
			}
			if inside := ask(brokerTestPerson, readHidden); !strings.Contains(inside.Body.String(), read.holds(hidden)) {
				t.Errorf("a member of the hidden project reads %s (at a past time: %t) as %s, want %s in it", read.target, atCut, inside.Body, read.holds(hidden))
			}
			for _, reader := range followerReaders {
				outside, unknown := ask(reader.login, readHidden), ask(reader.login, readUnknown)
				if differences := answerDifferences(outside, unknown, strings.NewReplacer(readUnknown, readHidden)); len(differences) > 0 {
					t.Errorf("%s reads %s (at a past time: %t) apart for a hidden and an unknown session: %s", reader.login, read.target, atCut, strings.Join(differences, "; "))
				}
				if strings.Contains(outside.Body.String(), read.holds(hidden)) {
					t.Errorf("%s reads %s (at a past time: %t) as %s, want no %s in it", reader.login, read.target, atCut, outside.Body, read.holds(hidden))
				}
				if visible := ask(reader.login, readShown); !strings.Contains(visible.Body.String(), read.holds(shown)) {
					t.Errorf("%s reads %s (at a past time: %t) for a visible session as %s, want %s in it", reader.login, read.target, atCut, visible.Body, read.holds(shown))
				}
			}
		}
	}

	awaitBackgroundWrites(t, rig.served)
	if sent := countRows(t, rig.database, `select count(*) from search_records where filters->>'author' = $1`, readHidden); sent == 0 {
		t.Error("no search record keeps the author that the request sent")
	}
	if replaced := countRows(t, rig.database, `select count(*) from search_records where filters->>'author' = $1`, noSession); replaced != 0 {
		t.Errorf("%d search records keep the id that stands in for a hidden session", replaced)
	}
}

// TestTheCountsBySessionLeaveOutAHiddenSession: a hidden and a visible session each wait on an answer to a question on a
// visible issue.
func TestTheCountsBySessionLeaveOutAHiddenSession(t *testing.T) {
	t.Parallel()
	rig, f := newHiddenReadsRig(t)
	for _, session := range []string{readHidden, readShown} {
		f.ask(t, session, "What does "+session+" wait for?")
	}
	rig.makePrivate(t)
	require := func(login string, want ...string) {
		t.Helper()
		for _, version := range []string{"v1", "v2"} {
			response := dispatchRequest(t, rig.handler, http.MethodGet, "/api/"+version+"/me/asks/by-session", nil, login)
			requireTaken(t, "count the questions by session on "+version+" as "+login, response, http.StatusOK)
			var got []string
			for _, entry := range decodeBody[sessionAskCountsRead](t, response).Sessions {
				got = append(got, entry.SessionID)
			}
			if !slices.Equal(got, want) {
				t.Errorf("%s reads the counts of the sessions %q on %s, want %q", login, got, version, want)
			}
		}
	}
	require(brokerTestPerson, readHidden, readShown)
	for _, reader := range followerReaders {
		require(reader.login, readShown)
	}
}

// TestAHiddenSessionsAnswerReachesNoOutsidersCursor: a person answers a question that a hidden session follows. The
// session's own read after its cursor gives the answer, and so does a member's. A reader outside gets what an unknown
// session's cursor gives.
func TestAHiddenSessionsAnswerReachesNoOutsidersCursor(t *testing.T) {
	t.Parallel()
	rig, f := newHiddenReadsRig(t)
	followed := f.ask(t, readShown, "Which day do we ship?")
	f.follow(t, http.MethodPut, followed, readHidden)
	rig.makePrivate(t)
	itself := liveNamedToken(rig.caller.jkt)
	itself.Session = readHidden
	rig.broker.Says(readHiddenToken, itself)

	readers := map[string]func(path string) *httptest.ResponseRecorder{
		"the session itself": func(path string) *httptest.ResponseRecorder {
			return rig.send(t, readHiddenToken, http.MethodGet, path, nil)
		},
	}
	for _, login := range []string{brokerTestPerson, followerReaders[0].login, followerReaders[1].login, followerReaders[2].login} {
		readers[login] = func(path string) *httptest.ResponseRecorder {
			return dispatchRequest(t, rig.handler, http.MethodGet, path, nil, login)
		}
	}
	f.publishOutbox(t)
	safeHorizon(t, rig.served)
	cursors := map[string]string{}
	for name, read := range readers {
		first := read("/api/v1/agents/" + readHidden + "/answers")
		requireTaken(t, "the first read of "+name, first, http.StatusOK)
		cursors[name] = decodeBody[displaymodel.SessionAnswersResponse](t, first).Cursor
	}
	f.answer(t, followed, []string{"Postgres"}, "Postgres", nil)
	f.publishOutbox(t)
	safeHorizon(t, rig.served)

	for name, read := range readers {
		after := func(session string) *httptest.ResponseRecorder {
			response := read("/api/v1/agents/" + session + "/answers?after=" + url.QueryEscape(cursors[name]))
			requireTaken(t, "the read of "+name+" after its cursor", response, http.StatusOK)
			return response
		}
		changes := after(readHidden)
		var changed []string
		for _, item := range decodeBody[displaymodel.SessionAnswersChanges](t, changes).Changed {
			changed = append(changed, item.ID)
		}
		if name == "the session itself" || name == brokerTestPerson {
			if !slices.Equal(changed, []string{followed}) {
				t.Errorf("%s reads the changes %q, want the answered question %s", name, changed, followed)
			}
			continue
		}
		if len(changed) != 0 {
			t.Errorf("%s reads the changes %q of a hidden session, want none", name, changed)
		}
		if differences := answerDifferences(changes, after(readUnknown), strings.NewReplacer(readUnknown, readHidden)); len(differences) > 0 {
			t.Errorf("%s reads the changes of a hidden and an unknown session apart: %s", name, strings.Join(differences, "; "))
		}
	}
}

// TestAMessageStandsInTheListOfItsSendersSide: a reader who may not see a session gets the messages of writers who
// could not see it, as for an unknown id. The session and its project's members get the others. With nothing private a
// full member gets both.
func TestAMessageStandsInTheListOfItsSendersSide(t *testing.T) {
	t.Parallel()
	rig, f := newHiddenReadsRig(t)
	rig.makePrivate(t)
	itself := personScopedTokenAnswer(rig.caller.jkt)
	itself.Session = readHidden
	rig.broker.Says(readHiddenToken, itself)
	send := func(login, session string) string {
		t.Helper()
		return f.message(t, map[string]any{"body": "From " + login + ".", "target": "session:" + session, "delivery": "btw"}, login)
	}
	var fromOutside, toNobody []string
	for _, reader := range followerReaders {
		fromOutside = append(fromOutside, send(reader.login, readHidden))
		toNobody = append(toNobody, send(reader.login, readUnknown))
	}
	fromInside := []string{send(brokerTestPerson, readHidden)}
	toShown := []string{send(brokerTestPerson, readShown)}
	direct := f.direct(t, readHidden, map[string]any{"body": "Outside every issue.", "delivery": "btw"}, followerReaders[0].login)

	require := func(when, login, session string, want []string) {
		t.Helper()
		read := func(path string) *httptest.ResponseRecorder {
			t.Helper()
			var response *httptest.ResponseRecorder
			if login == readHidden {
				response = rig.send(t, readHiddenToken, http.MethodGet, path, nil)
			} else {
				response = dispatchRequest(t, rig.handler, http.MethodGet, path, nil, login)
			}
			requireTaken(t, "GET "+path+" as "+login, response, http.StatusOK)
			return response
		}
		var first, second []string
		for _, row := range decodeBody[[]agentConversationRead](t, read("/api/v1/agents/"+session+"/messages")) {
			first = append(first, row.Message.ID)
		}
		listed := decodeBody[page[agentMessageV2]](t, read("/api/v2/agents/"+session+"/messages"))
		for _, row := range listed.Items {
			second = append(second, row.ID)
		}
		want = slices.Sorted(slices.Values(want))
		for version, got := range map[string][]string{"v1": first, "v2": second} {
			if slices.Sort(got); !slices.Equal(got, want) {
				t.Errorf("%s, %s reads %s's messages on %s as %q, want %q", when, login, session, version, got, want)
			}
		}
		if last := decodeBody[page[agentMessageV2]](t, read("/api/v2/agents/"+session+"/messages?limit=1&offset=1")); listed.Total != len(want) ||
			last.Total != len(want) || len(last.Items) != min(1, max(0, len(want)-1)) {
			t.Errorf("%s, %s reads a total of %d and, on a page of one, %d with %d items; want %d", when, login, listed.Total, last.Total, len(last.Items), len(want))
		}
	}
	for _, reader := range followerReaders {
		want := slices.Clone(fromOutside)
		if reader.kind == "full" {
			want = append(want, direct)
		}
		require("while a project is private", reader.login, readHidden, want)
		require("while a project is private", reader.login, readUnknown, toNobody)
		require("while a project is private", reader.login, readShown, toShown)
	}
	for _, inside := range []string{brokerTestPerson, readHidden} {
		require("while a project is private", inside, readHidden, fromInside)
		require("while a project is private", inside, readUnknown, toNobody)
	}

	rig.makePublic(t)
	both := append(append(slices.Clone(fromOutside), fromInside...), direct)
	for _, login := range []string{brokerTestPerson, followerReaders[0].login, followerReaders[2].login} {
		require("with nothing private", login, readHidden, both)
	}
}

// TestADirectThreadRefusesAHiddenParticipantAsAnUnknownOne: a caller without the person scope names a session of a
// direct thread that they may read. A hidden one answers as an id that nobody has, where it is the thread's recipient and
// where the listener says that it replaced the recipient, and also while the listener is silent. The session itself, a
// member of its project and, with nothing private, each full member read the thread.
func TestADirectThreadRefusesAHiddenParticipantAsAnUnknownOne(t *testing.T) {
	t.Parallel()
	var silent atomic.Bool
	rig, f := newHiddenReadsRig(t, func(w http.ResponseWriter, r *http.Request) bool {
		if !strings.HasSuffix(r.URL.Path, "/successors") {
			return false
		}
		if silent.Load() {
			http.Error(w, "listener restarting", http.StatusServiceUnavailable)
		} else if err := json.NewEncoder(w).Encode(listenerwire.SessionSuccessors{Successors: []string{readHidden}}); err != nil {
			t.Errorf("answer the successors: %v", err)
		}
		return true
	})
	rig.makePrivate(t)
	itself := liveNamedToken(rig.caller.jkt)
	itself.Session = readHidden
	rig.broker.Says(readHiddenToken, itself)
	minted := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{
		"name": "a member's threads", "scopes": []string{}, "projects": []string{brokerTestProject, privateTestProject},
	}, brokerTestPerson)
	requireTaken(t, "mint the member's token", minted, http.StatusCreated)
	member := decodeBody[agentTokenResponse](t, minted).Token

	targets := func(message, session string) []string {
		reads := []string{"/api/v1/messages/{id}", "/api/v1/messages/{id}/blocks", "/api/v1/messages/{id}/history", "/api/v2/messages/{id}", "/api/v2/messages/{id}/corrections"}
		for index, read := range reads {
			reads[index] = strings.Replace(read, "{id}", message, 1) + "?session=" + session
		}
		return reads
	}
	type outsider struct {
		followerReader
		token, toHidden, toShown string
	}
	var outsiders []outsider
	for _, reader := range followerReaders {
		send := func(session string) string {
			return f.direct(t, session, map[string]any{"body": "From " + reader.login + ".", "delivery": "btw"}, reader.login)
		}
		var lists []string
		if reader.kind == "restricted" {
			lists = []string{reader.project}
		}
		outsiders = append(outsiders, outsider{reader, mintPersonalToken(t, rig.handler, reader.login, "threads", []string{}, lists...).Token, send(readHidden), send(readShown)})
	}
	alike := strings.NewReplacer(readUnknown, readHidden)
	for _, reader := range outsiders {
		read := func(target string) *httptest.ResponseRecorder {
			return bearerTokenRequest(t, rig.handler, http.MethodGet, target, reader.token, nil)
		}
		for _, message := range []string{reader.toHidden, reader.toShown} {
			hidden, unknown := targets(message, readHidden), targets(message, readUnknown)
			for index := range hidden {
				for _, quiet := range []bool{false, true} {
					silent.Store(quiet)
					status, code := http.StatusForbidden, "THREAD_FORBIDDEN"
					if quiet {
						status, code = http.StatusServiceUnavailable, "ENVOY_UNAVAILABLE"
					}
					refused := read(hidden[index])
					if refused.Code != status || responseCode(t, refused) != code {
						t.Errorf("%s reads %s (listener silent: %t): %d %s, want %d %s", reader.login, hidden[index], quiet, refused.Code, refused.Body, status, code)
					}
					if differences := answerDifferences(refused, read(unknown[index]), alike); len(differences) > 0 {
						t.Errorf("%s reads %s (listener silent: %t) apart from an unknown session: %s", reader.login, hidden[index], quiet, strings.Join(differences, "; "))
					}
				}
				silent.Store(false)
			}
		}
		for _, target := range targets(reader.toShown, readShown) {
			requireTaken(t, reader.login+" names the visible recipient: "+target, read(target), http.StatusOK)
		}
		for _, target := range targets(reader.toHidden, readHidden) {
			requireTaken(t, "the hidden session names itself: "+target, rig.send(t, readHiddenToken, http.MethodGet, target, nil), http.StatusOK)
			requireTaken(t, "a member names the hidden session: "+target, bearerTokenRequest(t, rig.handler, http.MethodGet, target, member, nil), http.StatusOK)
		}
	}

	rig.makePublic(t)
	for _, reader := range outsiders {
		if reader.kind != "full" {
			continue
		}
		for _, target := range append(targets(reader.toHidden, readHidden), targets(reader.toShown, readHidden)...) {
			requireTaken(t, "with nothing private, "+reader.login+" reads "+target, bearerTokenRequest(t, rig.handler, http.MethodGet, target, reader.token, nil), http.StatusOK)
		}
	}
}

// TestAnIDWithoutARowIsReadAsItWasSent: a session that wrote has no row before the fill and one without a project after it.
// A limited member sees Dispatch as its writer both times, so its id finds them nothing. An id that only an old message
// names never has a row, and each reader still reads that message.
func TestAnIDWithoutARowIsReadAsItWasSent(t *testing.T) {
	t.Parallel()
	rig, f := newHiddenReadsRig(t)
	const ended, addressed = "session-that-ended-before-its-row", "session-that-only-a-message-names"
	question := f.ask(t, ended, "Did the old session write this?")
	forgetStoredSession(t, rig.database, ended)
	seedEndedSession(t, rig.database, ended)
	message := f.message(t, map[string]any{"body": "To a session of the past.", "target": "session:" + addressed, "delivery": "btw"}, brokerTestPerson)
	reopenSessionFill(t, rig.database)
	rig.makePrivate(t)
	require := func(when string, reader followerReader, path, id string, holds bool) {
		t.Helper()
		response := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, reader.login)
		requireTaken(t, "GET "+path+" as "+reader.login, response, http.StatusOK)
		if got := strings.Contains(response.Body.String(), id); got != holds {
			t.Errorf("%s, %s reads %s as %s; it holds %s: %t, want %t", when, reader.login, path, response.Body, id, got, holds)
		}
	}
	for _, reader := range followerReaders {
		require("before the fill", reader, "/api/v1/asks/"+question, ended, reader.kind == "full")
		require("before the fill", reader, "/api/v1/asks/open?author_session="+ended, question, reader.kind == "full")
	}
	if err := rig.database.FillKeys(t.Context(), testServerLogger(t)); err != nil {
		t.Fatal(err)
	}
	withoutTriggers(t, rig.database, func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `update messages set recipient_decided = null where id = $1`, message)
		return err
	})
	if rows := countRows(t, rig.database, `select count(*) from agent_sessions where id = any($1)`, []string{ended, addressed}); rows != 1 {
		t.Fatalf("the fill made %d rows of the two sessions, want one for the session that wrote", rows)
	}
	for _, reader := range followerReaders {
		require("after the fill", reader, "/api/v1/asks/"+question, ended, reader.kind == "full")
		require("after the fill", reader, "/api/v1/asks/open?author_session="+ended, question, reader.kind == "full")
		for _, version := range []string{"v1", "v2"} {
			require("after the fill", reader, "/api/"+version+"/agents/"+addressed+"/messages", message, true)
		}
	}
}

// TestAReadThatNamesASessionAsksOnlyForWhoSeesIt holds the cost that sessionToRead states, and that a silent listener
// stops no read.
func TestAReadThatNamesASessionAsksOnlyForWhoSeesIt(t *testing.T) {
	t.Parallel()
	reads := &seenSessionReads{}
	var asked atomic.Int64
	rig := newSeenSessionsRig(t, reads, func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/v1/sessions" {
			return false
		}
		asked.Add(1)
		http.Error(w, "listener restarting", http.StatusServiceUnavailable)
		return true
	})
	require := func(ctx context.Context, name, session, want string, cost ...string) {
		t.Helper()
		reads.take()
		got, err := rig.served.sessionToRead(ctx, session)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got != want {
			t.Errorf("%s is read as %q, want %q", name, got, want)
		}
		if sent := reads.take(); !slices.Equal(sent, cost) {
			t.Errorf("%s costs the reads %q, want %q", name, sent, cost)
		}
	}
	full, limited := model.BrowserActor(followerReaders[0].login), model.BrowserActor(followerReaders[1].login)
	require(rig.asCaller(t, full), "a session of a public project", seenHidden, seenHidden)
	rig.makePrivate(t)
	outside, member := rig.asCaller(t, full), rig.asCaller(t, limited)
	require(outside, "no session", "", "")
	require(outside, "a visible session", seenPlaced, seenPlaced, "listed sessions")
	require(outside, "a hidden session", seenHidden, noSession, "listed sessions")
	require(outside, "an unknown id", seenNever, seenNever, "listed sessions")
	require(member, "to a limited member, a visible session", seenPlaced, seenPlaced, "listed sessions")
	require(member, "to a limited member, a hidden session", seenHidden, noSession, "listed sessions", "stored row")
	require(member, "to a limited member, an unknown id", seenNever, seenNever, "listed sessions", "stored row")
	require(member, "to a limited member, a person's login", brokerTestPerson, brokerTestPerson, "listed sessions", "stored row")
	itself := model.Actor{Kind: "session", ID: seenHidden, Owner: &followerReaders[0].login,
		Credential: &model.Credential{Session: seenHidden, Projects: []string{brokerTestProject}}}
	require(rig.asCaller(t, itself), "the session of the credential", seenHidden, seenHidden)

	issue := rig.issue(t, brokerTestProject, "Read while the listener is silent", nil)
	comment := createdID(t, rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "Written by a person."}))
	expireStoredRoster(t, rig.served)
	before := asked.Load()
	for _, reader := range followerReaders {
		for _, session := range []string{seenLiveOnly, seenHiddenLive, seenNever} {
			for _, path := range []string{"/api/v1/agents/" + session + "/answers", "/api/v2/agents/" + session + "/messages", "/api/v2/asks?author_session=" + session} {
				requireTaken(t, "GET "+path+" as "+reader.login+" while the listener is silent",
					dispatchRequest(t, rig.handler, http.MethodGet, path, nil, reader.login), http.StatusOK)
			}
		}
		byPerson := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/issues/"+issue+"/comments?order=activity&author="+brokerTestPerson, nil, reader.login)
		requireTaken(t, "read a person's threads as "+reader.login, byPerson, http.StatusOK)
		if !strings.Contains(byPerson.Body.String(), comment) {
			t.Errorf("%s reads a person's threads as %s, want %s in them", reader.login, byPerson.Body, comment)
		}
	}
	if sent := asked.Load() - before; sent != 0 {
		t.Errorf("the reads asked the listener for its sessions %d times, want none", sent)
	}
}

// TestOneReadOfKnownSessionsNamesOnlyTheVisibleOne names a hidden, an unknown and a visible session in one request.
func TestOneReadOfKnownSessionsNamesOnlyTheVisibleOne(t *testing.T) {
	t.Parallel()
	rig, _ := newHiddenReadsRig(t)
	rig.makePrivate(t)
	logins := []string{brokerTestPerson}
	for _, reader := range followerReaders {
		logins = append(logins, reader.login)
	}
	for _, login := range logins {
		for _, path := range []string{knownSessionsPath(readHidden, readUnknown, readShown), "/api/v2/known-sessions?" + url.Values{"id": {readHidden, readUnknown, readShown}}.Encode()} {
			requireTaken(t, "list the agents", dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/agents", nil, login), http.StatusOK)
			response := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, login)
			requireTaken(t, "GET "+path+" as "+login, response, http.StatusOK)
			body := response.Body.String()
			if strings.Contains(body, readHidden) != (login == brokerTestPerson) || strings.Contains(body, readUnknown) || !strings.Contains(body, readShown) {
				t.Errorf("%s reads %s as %s, want the visible sessions alone", login, path, body)
			}
			if strings.HasPrefix(path, "/api/v2/") {
				want := 1
				if login == brokerTestPerson {
					want = 2
				}
				if total := decodeBody[page[knownSession]](t, response).Total; total != want {
					t.Errorf("%s reads %s with a total of %d, want %d", login, path, total, want)
				}
			}
		}
	}
}

// TestARoleOfAHiddenSessionAnswersAsARoleThatNobodyHolds: so does a role whose name gives a hidden project, and a visible
// agent that holds one is listed without it.
func TestARoleOfAHiddenSessionAnswersAsARoleThatNobodyHolds(t *testing.T) {
	t.Parallel()
	rig, _ := newHiddenReadsRig(t)
	rig.makePrivate(t)
	for _, version := range []string{"v1", "v2"} {
		read := func(login, role string) *httptest.ResponseRecorder {
			t.Helper()
			path := "/api/" + version + "/agents/states?role=" + role
			response := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, login)
			requireTaken(t, "GET "+path+" as "+login, response, http.StatusOK)
			return response
		}
		listed := func(login string) *httptest.ResponseRecorder {
			t.Helper()
			response := dispatchRequest(t, rig.handler, http.MethodGet, "/api/"+version+"/agents", nil, login)
			requireTaken(t, "list the agents on "+version+" as "+login, response, http.StatusOK)
			return response
		}
		if inside := read(brokerTestPerson, readHiddenRole); !strings.Contains(inside.Body.String(), readHidden) {
			t.Errorf("a member of the hidden project reads the role on %s as %s, want its session", version, inside.Body)
		}
		every := `"roles":["` + readShownRole + `","` + readBRKRole + `","` + readPRIVRole + `"]`
		for what, inside := range map[string]*httptest.ResponseRecorder{"the role of the hidden project": read(brokerTestPerson, readPRIVRole), "the list": listed(brokerTestPerson)} {
			if !strings.Contains(inside.Body.String(), every) {
				t.Errorf("a member of the hidden project reads %s on %s as %s, want %s", what, version, inside.Body, every)
			}
		}
		for _, reader := range followerReaders {
			for _, role := range []string{readHiddenRole, readPRIVRole} {
				if differences := answerDifferences(read(reader.login, role), read(reader.login, readNobodysRole), strings.NewReplacer()); len(differences) > 0 {
					t.Errorf("%s reads the role %s on %s apart from one that nobody holds: %s", reader.login, role, version, strings.Join(differences, "; "))
				}
			}
			visible := `"roles":["` + readShownRole + `","` + readBRKRole + `"]`
			for what, outside := range map[string]*httptest.ResponseRecorder{"a visible role": read(reader.login, readShownRole), "the list": listed(reader.login)} {
				if !strings.Contains(outside.Body.String(), visible) {
					t.Errorf("%s reads %s on %s as %s, want %s", reader.login, what, version, outside.Body, visible)
				}
			}
			if visible := read(reader.login, readShownRole); !strings.Contains(visible.Body.String(), readShown) {
				t.Errorf("%s reads a visible session's role on %s as %s, want its session", reader.login, version, visible.Body)
			}
		}
	}
}

// TestTheAgentsListCountsWhatItsReaderReads: a visible session has one open question on a visible issue, and later ones
// on a hidden document and a hidden issue. Its count of open questions and the time of its last activity follow what the
// reader may read. The count also reads the issue of a question, so only the one on the document shows its own policy.
func TestTheAgentsListCountsWhatItsReaderReads(t *testing.T) {
	t.Parallel()
	rig, f := newHiddenReadsRig(t)
	f.ask(t, readShown, "Which day do we ship?")
	notes := createProjectDocument(t, rig.handler, privateTestProject, "hidden-notes", "# Notes\n")
	f.write(t, http.MethodPost, "/api/v1/artifacts/"+notes.ID+"/asks", map[string]any{"question": "Who reads these notes?"}, readShown)
	hidden := rig.issue(t, privateTestProject, "The hidden issue", nil)
	f.write(t, http.MethodPost, "/api/v1/issues/"+hidden+"/asks", map[string]any{"question": "Who signs?"}, readShown)
	rig.makePrivate(t)
	lastOf := func(issues ...string) string {
		t.Helper()
		var at time.Time
		if err := rig.database.Pool.QueryRow(t.Context(), `select max(created_at) from events where actor->>'id' = $1 and issue_key = any($2)`, readShown, issues).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return timestampValue(at)
	}
	require := func(login string, open int, last string) {
		t.Helper()
		for _, version := range []string{"v1", "v2"} {
			response := dispatchRequest(t, rig.handler, http.MethodGet, "/api/"+version+"/agents", nil, login)
			requireTaken(t, "list the agents on "+version+" as "+login, response, http.StatusOK)
			var rows []agentResponse
			if version == "v1" {
				rows = decodeBody[[]agentResponse](t, response)
			} else {
				rows = decodeBody[page[agentResponse]](t, response).Items
			}
			index := slices.IndexFunc(rows, func(row agentResponse) bool { return row.SessionID == readShown })
			if index < 0 {
				t.Fatalf("%s reads the agents on %s without %s: %s", login, version, readShown, response.Body)
			}
			if row := rows[index]; row.OpenAsks != open || row.LastActivity == nil || *row.LastActivity != last {
				t.Errorf("%s reads the session on %s with %d open questions and the activity %v, want %d and %s", login, version, row.OpenAsks, deref(row.LastActivity), open, last)
			}
		}
	}
	require(brokerTestPerson, 3, lastOf(f.issue, hidden))
	for _, reader := range followerReaders {
		require(reader.login, 1, lastOf(f.issue))
	}
}

// TestAPlanOnAQuestionNamesNoHiddenFollower: a person's session follows a question that a hidden session follows too.
// The plan reads the followers, and shows only whether that person's session is one.
func TestAPlanOnAQuestionNamesNoHiddenFollower(t *testing.T) {
	t.Parallel()
	for _, reader := range followerReaders {
		t.Run(reader.login, func(t *testing.T) {
			t.Parallel()
			rig, f := newHiddenReadsRig(t)
			question := f.ask(t, readShown, "Which day do we ship?")
			f.follow(t, http.MethodPut, question, readHidden)
			rig.makePrivate(t)
			person := func(method, path string, body any) *httptest.ResponseRecorder {
				return rig.serve(withPerson(brokerRequest(t, method, path, body, "", ""), reader.login))
			}
			created := person(http.MethodPost, commandBarRuns, goingRunInput{Words: "Follow the question"})
			requireTaken(t, "create the run", created, http.StatusCreated)
			id := decodeBody[struct{ ID string }](t, created).ID
			ctx := store.WithSystemWork(t.Context())
			claim, err := goingrun.Claim(ctx, rig.database.Pool, "hidden-follower", 1)
			if err != nil || claim == nil || claim.ID != id {
				t.Fatalf("claim = %+v, %v; want %s", claim, err, id)
			}
			arguments, err := json.Marshal(map[string]string{"ask": question})
			if err != nil {
				t.Fatal(err)
			}
			proposal := agentwire.PlanProposal{Summary: "Follow the question", Changes: []agentwire.PlanChange{{Tool: "dispatch_follow", Arguments: arguments}}}
			caller := model.BrowserActor(reader.login)
			credential := *caller.Credential
			credential.Session = readShown + "-of-" + reader.kind
			caller.Credential = &credential
			if err := goingrun.WithLeasedPlan(ctx, rig.database.Pool, id, claim.LeaseToken, func(tx pgx.Tx) (int, error) {
				backend, err := rig.served.goingPlanBackend(ctx, tx, caller)
				if err != nil {
					return 0, err
				}
				plan, _, err := goingplan.KeepPlan(ctx, tx, id, reader.login, 1, proposal, func() (goingplan.Plan, error) {
					return goingplan.Build(ctx, claim.Run, proposal, backend)
				})
				if err != nil {
					return 0, err
				}
				return plan.Number, keepGoingPlanProtection(ctx, tx, id, plan.Number, backend.protection)
			}, func(pgx.Tx) error { return nil }); err != nil {
				t.Fatal(err)
			}
			for _, path := range []string{commandBarRuns + "/" + id, commandBarRuns + "/" + id + "/plan"} {
				shown := person(http.MethodGet, path, nil)
				requireTaken(t, "GET "+path, shown, http.StatusOK)
				if body := shown.Body.String(); strings.Contains(body, readHidden) || !strings.Contains(body, question) || !strings.Contains(body, `"following":false`) {
					t.Errorf("GET %s answers %s, want the question that the person does not follow, and no hidden follower", path, body)
				}
			}
			followers := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/asks/"+question+"/followers", nil, brokerTestPerson)
			requireTaken(t, "read the followers as a member of the hidden project", followers, http.StatusOK)
			if !strings.Contains(followers.Body.String(), readHidden) {
				t.Errorf("the question's followers are %s, want the hidden session among them", followers.Body)
			}
		})
	}
}

var sessionRoutesElsewhere = []struct{ route, holds string }{
	{"GET /agents", "it names each session that it lists: TestAgentReadsHoldAPrivateProjectsSessionToItsViewers, TestTheAgentsListCountsWhatItsReaderReads"},
	{"GET /agents/pods", "TestAgentReadsHoldAPrivateProjectsSessionToItsViewers, TestAgentPodsReadsServerMetricsOnlyForVisibleSessions"},
	{"GET /agents/{session_id}/artifacts", "TestTheConversationFileIsReadByWhoSeesItsSession, TestEachVersionOfAConversationFileIsItsWritersOwn"},
	{"POST /agents/{session_id}/artifacts", "TestConversationUploadRejectsUnseenSessionsBeforeReadingBody, TestAFileToAHiddenConversationStaysItsWritersOwn"},
	{"GET /agents/{session_id}/artifacts/{slug}", "TestTheConversationFileIsReadByWhoSeesItsSession"},
	{"GET /agents/{session_id}/artifacts/{slug}/versions/{number}", "TestEachVersionOfAConversationFileIsItsWritersOwn"},
	{"POST /agents/{session_id}/messages", "a send is taken as for an unknown id, and TestAMessageStandsInTheListOfItsSendersSide reads both"},
	{"POST /agents/{session_id}/interrupts", "closed to every caller while a project is private (sightUntilPrivate): TestTheMountedServerHoldsAHiddenViewerOnEveryRow"},
	{"GET /agents/{session_id}/stream/history", "closed to every caller while a project is private (sightUntilPrivate): TestTheMountedServerHoldsAHiddenViewerOnEveryRow"},
	{"POST /agents/{session_id}/stream/_test/publish", "a test hook, which no deployment serves"},
	{"POST /_test/agents/{session_id}/stream/publish", "a test hook, which no deployment serves"},
	{"PUT /me/agents/{session_id}/state", "TestAgentMarkEventsKeepHiddenAndMissingEqualForTheirMaker"},
	{"GET /me/marks", "TestAgentMarksKeepEqualOwnedStateForHiddenMissingAndVisibleSessions"},
	{"GET /me/marks/{kind}/{id}", "TestAgentMarksKeepEqualOwnedStateForHiddenMissingAndVisibleSessions"},
	{"PATCH /me/marks/{kind}/{id}", "TestAgentMarkEventsKeepHiddenAndMissingEqualForTheirMaker"},
	{"PUT /asks/{id}/followers/{session_id}", "TestFollowerMutationsRefuseUnseenSessionsWithoutWriting"},
	{"DELETE /asks/{id}/followers/{session_id}", "TestFollowerMutationsRefuseUnseenSessionsWithoutWriting"},
	{"PUT /comments/{id}/followers/{session_id}", "TestFollowerMutationsRefuseUnseenSessionsWithoutWriting"},
	{"DELETE /comments/{id}/followers/{session_id}", "TestFollowerMutationsRefuseUnseenSessionsWithoutWriting"},
	{"GET /comments/{id}", "delivery_session is dropped unless the caller's credential proves that session (commentDeliveryPredecessor)"},
	{"GET /issues/{key}/subscribers", "INFRA-10021 builds it"},
	{"GET /artifacts/{id}/subscribers", "INFRA-10021 builds it"},
	{"DELETE /issues/{key}/subscribers/{session_id}", "INFRA-10021 builds it"},
	{"DELETE /artifacts/{id}/subscribers/{session_id}", "INFRA-10021 builds it"},
}

var pathPlaceholder = regexp.MustCompile(`\{([^{}.]+)`)

func sessionNamesOf(route apiRoute) []string {
	var parameters []string
	for _, match := range pathPlaceholder.FindAllStringSubmatch(route.Pattern, -1) {
		parameters = append(parameters, match[1])
	}
	if declared := route.shape().Params; declared != nil {
		for _, field := range reflect.VisibleFields(reflect.TypeOf(declared)) {
			name, _, _ := strings.Cut(field.Tag.Get("query"), ",")
			parameters = append(parameters, name)
		}
	}
	ofSessions := strings.Contains(route.Pattern, "/agents") || strings.Contains(route.Pattern, "sessions") || strings.Contains(route.Pattern, "/me/marks")
	names := slices.DeleteFunc(parameters, func(name string) bool {
		return !strings.Contains(name, "session") && name != "author" && !(ofSessions && (name == "id" || name == "role"))
	})
	if route.Key == "{session_id}" {
		names = append(names, "the key of a list")
	}
	return names
}

func unheldSessionRoutes(routes []apiRoute) (unheld, unused []string) {
	rows := map[string]bool{}
	for _, read := range hiddenSessionReads {
		rows[read.route] = false
	}
	for _, row := range sessionRoutesElsewhere {
		rows[row.route] = false
	}
	for _, route := range routes {
		if len(sessionNamesOf(route)) == 0 {
			continue
		}
		held := false
		for _, name := range []string{route.Pattern, strings.TrimPrefix(strings.TrimPrefix(route.Pattern, "/api/v1"), "/api/v2")} {
			if _, listed := rows[route.Method+" "+name]; listed {
				rows[route.Method+" "+name], held = true, true
			}
		}
		if !held {
			unheld = append(unheld, route.Method+" "+route.Pattern)
		}
	}
	for name, used := range rows {
		if !used {
			unused = append(unused, name)
		}
	}
	slices.Sort(unused)
	return unheld, unused
}

// TestEveryRouteThatNamesASessionHoldsAHiddenOne reads the mounted table. A route that names a session needs a row in
// hiddenSessionReads, or a line in sessionRoutesElsewhere. A made-up route of each kind is the control.
func TestEveryRouteThatNamesASessionHoldsAHiddenOne(t *testing.T) {
	t.Parallel()
	routes := (&server{deps: Deps{TestHooksEnabled: true}}).routes()
	unheld, unused := unheldSessionRoutes(routes)
	for _, name := range unheld {
		t.Errorf("%s names a session: add it to hiddenSessionReads, or say in sessionRoutesElsewhere what holds the rule there", name)
	}
	for _, name := range unused {
		t.Errorf("%s names no session, or is not mounted: remove its row", name)
	}

	byPath, byQuery, byKey := madeUpRow(), madeUpRow(), madeUpRow()
	byPath.Pattern = "/widgets/{session_id}"
	byQuery.Query = struct {
		Author string `query:"author"`
	}{}
	byKey.Key = "{session_id}"
	for name, row := range map[string]routeRow{"a path": byPath, "a query": byQuery, "a list's key": byKey} {
		made := mountRow(row)
		if missed, _ := unheldSessionRoutes(made); len(made) == 0 || len(missed) != len(made) {
			t.Errorf("a made-up route that names a session by %s is reported as %q, want each of its %d mounts", name, missed, len(made))
		}
	}
}
