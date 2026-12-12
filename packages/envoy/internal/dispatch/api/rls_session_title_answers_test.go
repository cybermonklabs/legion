package api

// rls_session_title_answers_test.go holds the session sight rows (access.SessionClause) for the
// answers that carry a session's stamped title under a name of their own rather than in an
// actor's origin: the Delivery timeline's session_titles, parent_agent and parent_agent facets, on
// the v2 route and in a live view; the title rule of a session group's name; and the session
// name of a person's agent thread. The session title census (session_title_census_test.go) names
// each as the row of its read.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// sightTitlePR is one pull request of a timeline answer, as the timeline rows read it.
type sightTitlePR struct {
	ID          string  `json:"id"`
	ParentAgent *string `json:"parent_agent"`
}

// sightTitleTimeline is what the timeline rows read of a timeline answer: each pull request's id
// and Parent agent, the session titles, and both facet maps.
type sightTitleTimeline struct {
	PRs           []sightTitlePR            `json:"prs"`
	FacetCounts   map[string]map[string]int `json:"facet_counts"`
	ColorCounts   map[string]map[string]int `json:"color_counts"`
	SessionTitles map[string]string         `json:"session_titles"`
}

// seedTitledPullRequest stamps T's title through T's comment on OPEN's issue, which a row makes
// while every project is public, and writes the delivery settings and acme/widgets#1, merged at
// merged, the pull request of OPEN's issue whose first session is T, so the Delivery page's
// population names T on a pull request every reader sees.
func seedTitledPullRequest(t *testing.T, w *actorSightWorld, merged time.Time) {
	t.Helper()
	titledSessionComment(t, w.rlsServer, w.issue, sightHidden, sightHiddenTitle, "The hidden tester ships acme/widgets#1.")
	seedHubSettings(t, w.database)
	pr := hubPR(1, merged)
	key := w.issue
	pr.IssueKey = &key
	pr.Sessions = []string{sightHidden}
	upsertPR(t, w.database, pr)
}

// requireTimelineNames fails t unless answer, one reader's timeline, names T as want everywhere a
// timeline names a session by its title: in session_titles, as acme/widgets#1's Parent agent, and
// in both facet maps' parent_agent counts.
func requireTimelineNames(t *testing.T, what string, answer sightTitleTimeline, want string) {
	t.Helper()
	if got := answer.SessionTitles[sightHidden]; got != want {
		t.Errorf("%s: session_titles[%s] = %q, want %q", what, sightHidden, got, want)
	}
	if len(answer.PRs) != 1 || answer.PRs[0].ID != "acme/widgets#1" || answer.PRs[0].ParentAgent == nil || *answer.PRs[0].ParentAgent != want {
		agents := []string{}
		for _, pr := range answer.PRs {
			agent := "<none>"
			if pr.ParentAgent != nil {
				agent = *pr.ParentAgent
			}
			agents = append(agents, pr.ID+" "+agent)
		}
		t.Errorf("%s: the pull requests and their Parent agents are %v, want acme/widgets#1 alone, its Parent agent %q", what, agents, want)
	}
	for name, counts := range map[string]map[string]map[string]int{"facet_counts": answer.FacetCounts, "color_counts": answer.ColorCounts} {
		if got := counts["parent_agent"][want]; got != 1 {
			t.Errorf("%s: %s.parent_agent = %v, want %q counted once", what, name, counts["parent_agent"], want)
		}
	}
}

// TestTheDeliveryTimelineNamesASessionItsReaderDoesNotSeeByItsIDAlone (the
// Delivery page's lookups): T, tied to HUSH, is the first session of acme/widgets#1, OPEN's pull
// request, and stamped its title while every project was public. While every project is public,
// bob's v2 timeline names T by its title, as alice's does. Once HUSH is
// private, alice's timeline still names T by its title in session_titles, as the pull request's
// Parent agent and in both facet maps, and selects the pull request by that title; bob's names T
// by its id in each, as it names a session that stamped no title, holds no character of the title
// and selects nothing by it. A live timeline view alice and bob each subscribe sends each the
// body of that reader's own sight, and the stored title is as it was.
func TestTheDeliveryTimelineNamesASessionItsReaderDoesNotSeeByItsIDAlone(t *testing.T) {
	t.Parallel()
	w := newActorSightWorldWith(t, rlsServerConfig{liveSocketClock: clocktest.Held()})
	now := time.Now().UTC().Truncate(time.Second)
	seedTitledPullRequest(t, w, now.Add(-3*time.Hour))
	from, to := now.Add(-48*time.Hour), now.Add(time.Hour)
	window := url.Values{"from": {from.Format(time.RFC3339)}, "to": {to.Format(time.RFC3339)}}.Encode()
	read := func(t *testing.T, login string, selected ...string) (sightTitleTimeline, string) {
		t.Helper()
		target := "/api/v2/delivery/timeline?" + window
		for _, agent := range selected {
			target += "&parent_agent=" + url.QueryEscape(agent)
		}
		response := w.asOK(t, login, http.MethodGet, target, nil, http.StatusOK)
		return decodeBody[sightTitleTimeline](t, response), response.Body.String()
	}
	for _, login := range []string{rlsOwner, rlsMember} {
		answer, _ := read(t, login)
		requireTimelineNames(t, login+"'s v2 timeline while every project is public", answer, sightHiddenTitle)
	}

	w.hush(t)
	alice, _ := read(t, rlsOwner)
	requireTimelineNames(t, "alice's v2 timeline", alice, sightHiddenTitle)
	bob, raw := read(t, rlsMember)
	requireTimelineNames(t, "bob's v2 timeline", bob, sightHidden)
	if strings.Contains(raw, sightHiddenTitle) {
		t.Errorf("bob's v2 timeline holds T's title: %s", cutBody(raw))
	}
	if selected, _ := read(t, rlsOwner, sightHiddenTitle); len(selected.PRs) != 1 {
		t.Errorf("alice's v2 timeline selected by T's title holds %d pull requests, want acme/widgets#1", len(selected.PRs))
	}
	if selected, _ := read(t, rlsMember, sightHiddenTitle); len(selected.PRs) != 0 {
		t.Errorf("bob's v2 timeline selected by T's title holds %d pull requests, want none", len(selected.PRs))
	}
	if selected, _ := read(t, rlsMember, sightHidden); len(selected.PRs) != 1 {
		t.Errorf("bob's v2 timeline selected by T's id holds %d pull requests, want acme/widgets#1", len(selected.PRs))
	}

	origin, _ := serveSockets(t, w.rlsServer)
	view := timelineRange(from, to, "")
	for _, sight := range []struct{ login, want string }{{rlsOwner, sightHiddenTitle}, {rlsMember, sightHidden}} {
		client := openLiveSocketAt(t, gws.DefaultDialer, origin+liveSocketPattern+"?web_build=dev", asUser(sight.login)).servedBy(w.database).read()
		client.send(t, deliverySubscribe("t", view))
		snapshot := snapshotOf(t, client, "t")
		var body sightTitleTimeline
		if err := json.Unmarshal(snapshot.Body, &body); err != nil {
			t.Fatalf("decode %s's live timeline: %v", sight.login, err)
		}
		requireTimelineNames(t, sight.login+"'s live timeline", body, sight.want)
		if sight.login == rlsMember && strings.Contains(string(snapshot.Body), sightHiddenTitle) {
			t.Errorf("bob's live timeline holds T's title: %.300s", snapshot.Body)
		}
	}
	if stored := w.text(t, `select title from session_titles where session_id = $1`, sightHidden); stored != sightHiddenTitle {
		t.Errorf("session_titles holds %q for T, want its stamped title %q", stored, sightHiddenTitle)
	}
}

// TestAGroupNameIsJudgedByTheTitlesItsWriterSees (the title rule of a
// session group's name): T, tied to HUSH, is the first session of a pull request of OPEN's and
// stamped its title while every project was public. While every project is public, bob's create of
// a group of U named T's title is refused 409 SESSION_GROUP_NAME_IS_SESSION_TITLE naming T on
// /api/v1 and /api/v2, as main refuses it. Once HUSH is private, alice, who sees T, is refused that
// create and the rename of a group to that name, each naming T; bob's create and rename answer as
// his create of a name no session holds, naming no part of T, since the title rule reads only the
// titles its writer sees. No group is left behind and T's title is as it was.
func TestAGroupNameIsJudgedByTheTitlesItsWriterSees(t *testing.T) {
	t.Parallel()
	w := newActorSightWorld(t)
	seedTitledPullRequest(t, w, time.Now().UTC().Add(-3*time.Hour))
	routes := []struct{ create, item string }{
		{"/api/v1/delivery/session-groups", "/api/v1/delivery/session-groups/"},
		{"/api/v2/session-groups", "/api/v2/session-groups/"},
	}
	group := func(name string) map[string]any { return map[string]any{"name": name, "sessions": []string{sightSeen}} }
	refusedNamingT := func(t *testing.T, what string, status int, body string) {
		t.Helper()
		if status != http.StatusConflict || refusalCode([]byte(body)) != "SESSION_GROUP_NAME_IS_SESSION_TITLE" || !strings.Contains(body, sightHidden) {
			t.Errorf("%s: status=%d body=%s, want 409 SESSION_GROUP_NAME_IS_SESSION_TITLE naming %s", what, status, cutBody(body), sightHidden)
		}
	}
	takenByBob := func(t *testing.T, what string, status, want int, body string) {
		t.Helper()
		if status != want || strings.Contains(body, sightHidden) {
			t.Errorf("%s: status=%d body=%s, want %d naming no part of %s", what, status, cutBody(body), want, sightHidden)
		}
	}
	remove := func(t *testing.T, item, id string) {
		t.Helper()
		if removed := w.as(t, rlsMember, http.MethodDelete, item+id, nil); removed.Code != http.StatusNoContent {
			t.Fatalf("bob's delete of the group %s: status=%d body=%s, want 204", id, removed.Code, cutBody(removed.Body.String()))
		}
	}

	for _, route := range routes {
		refused := w.as(t, rlsMember, http.MethodPost, route.create, group(sightHiddenTitle))
		refusedNamingT(t, "bob's create at "+route.create+" while every project is public", refused.Code, refused.Body.String())
	}

	w.hush(t)
	for _, route := range routes {
		refused := w.as(t, rlsOwner, http.MethodPost, route.create, group(sightHiddenTitle))
		refusedNamingT(t, "alice's create at "+route.create, refused.Code, refused.Body.String())

		unheld := w.as(t, rlsMember, http.MethodPost, route.create, group("A name no session holds"))
		takenByBob(t, "bob's create at "+route.create+" of a name no session holds", unheld.Code, http.StatusCreated, unheld.Body.String())
		id := idOf(t, "bob's group named as no session is", unheld)
		renamed := w.as(t, rlsOwner, http.MethodPatch, route.item+id, map[string]any{"name": sightHiddenTitle})
		refusedNamingT(t, "alice's rename at "+route.item+"{id}", renamed.Code, renamed.Body.String())
		renamed = w.as(t, rlsMember, http.MethodPatch, route.item+id, map[string]any{"name": sightHiddenTitle})
		takenByBob(t, "bob's rename at "+route.item+"{id} to T's title", renamed.Code, http.StatusOK, renamed.Body.String())
		remove(t, route.item, id)

		created := w.as(t, rlsMember, http.MethodPost, route.create, group(sightHiddenTitle))
		takenByBob(t, "bob's create at "+route.create+" of T's title", created.Code, http.StatusCreated, created.Body.String())
		if created.Code == http.StatusCreated {
			remove(t, route.item, idOf(t, "bob's group named T's title", created))
		}
	}
	if groups := w.text(t, `select count(*)::text from delivery_session_groups`); groups != "0" {
		t.Errorf("delivery_session_groups holds %s groups after the row, want none", groups)
	}
	if stored := w.text(t, `select title from session_titles where session_id = $1`, sightHidden); stored != sightHiddenTitle {
		t.Errorf("session_titles holds %q for T, want its stamped title %q", stored, sightHiddenTitle)
	}
}

// TestAnAgentThreadWithASessionItsReaderDoesNotSeeIsNoneOfHis (the session
// name of an Agent row): alice and bob each send T, tied to HUSH, a message of their own while
// every project is public, and T, which stamped its title, answers each. While every project is
// public, each reader's GET /api/v1/me/replies?kind=agent and GET /api/v2/me/threads?kind=agent
// name T by its title.
// Once HUSH is private, alice's still do; bob's hold no row of T's thread and no character of its
// title or its answer, as a thread with a session that does not exist is none: a thread on no
// issue is its reader's only while each session party passes the session rule
// (access.PartyClause). The stored messages and title are as they were.
func TestAnAgentThreadWithASessionItsReaderDoesNotSeeIsNoneOfHis(t *testing.T) {
	t.Parallel()
	// Unlike an unconfigured listener, this listener resolves T before attempt 1 is settled.
	// answerMessageDelivery accepts a reply only from the session that attempt names.
	const sessions = `[{"session_id":"` + sightHidden + `","title":"` + sightHiddenTitle + `","capabilities":["btw"],"state":"live"}]`
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/"):
			writeSessionRecord(t, w, sessions, strings.TrimPrefix(r.URL.Path, "/v1/registry/"))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(sessions))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			_, _ = w.Write([]byte(`{"event_id":"title-answer","recipient":"` + sightHidden + `"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	testcleanup.Add(t, listener.Close)
	w := newActorSightWorldWith(t, rlsServerConfig{envoyURL: listener.URL})
	// A thread on no issue is held to each session party's content rule (access.PartyClause): the
	// listener lists no projects for T, so the people tied to T bound it. alice's credential proved
	// T (session_owners), as a token T's broker issued for her records, so alice, who sees HUSH,
	// keeps T's thread once HUSH is private and bob, who does not, loses it.
	if _, err := w.database.Pool.Exec(t.Context(), `insert into session_owners (session_id, login) values ($1, $2)`, sightHidden, rlsOwner); err != nil {
		t.Fatalf("tie %s to %s: %v", sightHidden, rlsOwner, err)
	}
	titledSessionComment(t, w.rlsServer, w.issue, sightHidden, sightHiddenTitle, "The hidden tester names itself.")
	answers := map[string]string{}
	roots := map[string]string{}
	for _, login := range []string{rlsOwner, rlsMember} {
		sent := keyedRequest(t, w.handler, http.MethodPost, "/api/v1/agents/"+sightHidden+"/messages",
			map[string]any{"body": "Is the hushed suite green? asks " + login, "delivery": "btw"}, login, uuid.NewString())
		if sent.Code != http.StatusCreated {
			t.Fatalf("%s's message to %s: status=%d body=%s, want 201", login, sightHidden, sent.Code, cutBody(sent.Body.String()))
		}
		roots[login] = decodeBody[model.Message](t, sent).ID
		attempts := messageAttempts(t, w.database, roots[login])
		if len(attempts) != 1 || attempts[0].Attempt != 1 || attempts[0].SessionID != sightHidden || attempts[0].State != "sent" {
			t.Fatalf("%s's real send did not settle attempt 1 for T: %+v", login, attempts)
		}
		answers[login] = "Green, the hidden tester answers " + login + "."
		replied := bearerRequest(t, w.handler, http.MethodPost, "/api/v1/messages/"+roots[login]+"/reply?follow_up=true", map[string]any{
			"actor": map[string]any{"kind": "session", "id": sightHidden}, "attempt": 1, "body": answers[login],
		})
		if replied.Code != http.StatusCreated {
			t.Fatalf("%s's answer to %s: status=%d body=%s, want 201", sightHidden, login, replied.Code, cutBody(replied.Body.String()))
		}
	}
	w.awaitWork(t)
	reads := []string{"/api/v1/me/replies?kind=agent", "/api/v2/me/threads?kind=agent"}
	read := func(t *testing.T, login, target string) ([]displaymodel.MyReplyRow, int, string) {
		t.Helper()
		response := w.asOK(t, login, http.MethodGet, target, nil, http.StatusOK)
		if strings.HasPrefix(target, "/api/v1/") {
			page := decodeBody[displaymodel.MyRepliesResponse](t, response)
			return page.Rows, page.Total, response.Body.String()
		}
		page := decodeBody[myThreadsV2](t, response)
		if page.Total == nil {
			t.Fatalf("%s's unread threads have no total: %s", login, response.Body.String())
		}
		return page.Items, *page.Total, response.Body.String()
	}
	whole := func(t *testing.T, login, target string) {
		t.Helper()
		rows, total, raw := read(t, login, target)
		if len(rows) != 1 || total != 1 || rows[0].ThreadID != roots[login] ||
			rows[0].Session == nil || rows[0].Session.ID != sightHidden || rows[0].Session.Name != sightHiddenTitle {
			t.Errorf("%s's %s does not hold exactly its own titled T thread: %s", login, target, cutBody(raw))
		}
		requireHolds(t, login+"'s "+target, raw, sightHiddenTitle)
	}
	for _, login := range []string{rlsOwner, rlsMember} {
		for _, target := range reads {
			whole(t, login, target)
		}
	}

	w.hush(t)
	for _, target := range reads {
		whole(t, rlsOwner, target)
		rows, total, bob := read(t, rlsMember, target)
		if len(rows) != 0 || total != 0 {
			t.Errorf("bob's %s holds %d rows and total %d, want an absent thread: %s", target, len(rows), total, cutBody(bob))
		}
		for _, mark := range []string{sightHidden, sightHiddenTitle, answers[rlsMember], roots[rlsMember]} {
			if strings.Contains(bob, mark) {
				t.Errorf("bob's %s holds %q of T's thread: %s", target, mark, cutBody(bob))
			}
		}
	}
	if count := w.text(t, `select count(*)::text from messages where target = $1 and in_reply_to is null`, "session:"+sightHidden); count != "2" {
		t.Errorf("messages holds %s roots to T, want alice's and bob's", count)
	}
	if count := w.text(t, `select count(*)::text from messages where in_reply_to::text = any($1::text[])`, []string{roots[rlsOwner], roots[rlsMember]}); count != "2" {
		t.Errorf("messages holds %s replies to the two roots, want both", count)
	}
	if stored := w.text(t, `select title from session_titles where session_id = $1`, sightHidden); stored != sightHiddenTitle {
		t.Errorf("session_titles holds %q for T, want its stamped title %q", stored, sightHiddenTitle)
	}
}
