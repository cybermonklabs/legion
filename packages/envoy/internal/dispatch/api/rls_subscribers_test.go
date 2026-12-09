package api

// rls_subscribers_test.go holds the subscriber-list rows of INFRA-6168's rd-session-sight: a
// session its reader does not see (access.SessionClause) is listed as a session id that neither
// the listener's registry nor its session cache knows (subscribersOf), and a list whose read of
// that sight fails is not answered.

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The listener's times of the subscriber sight rows (Unix ms), each distinct.
// subscriberRowUpdatedAt is the updated_at newFakeListener answers for every interest row. T
// (sightHidden) has a heartbeat in the listener's session cache and a later one in the registry.
// U (sightSeen) has a registry heartbeat between T's updated_at and both of T's heartbeats, so a
// list sorted by either heartbeat of T lists T before U, and a list sorted by T's updated_at lists
// T after U.
const (
	subscriberRowUpdatedAt    int64 = 1700000000000
	subscriberSeenSeen        int64 = 1700000100000
	subscriberHiddenCacheSeen int64 = 1700000300000
	subscriberHiddenSeen      int64 = 1700000400000
)

// subscriberRoute is one subscriber list: its route, its path, whether it is a page of /api/v2,
// and the rows its answer is made of. hidden is T's row as a session id that neither the registry
// nor the listener's session cache knows reads. seen is U's row, which every reader reads whole.
type subscriberRoute struct {
	name, path   string
	paged        bool
	hidden, seen subscriber
}

// subscriberSight is the world of the subscriber sight rows: the actor sight world served with a
// fake listener and the request store's tracer a row passes, and OPEN's document. T follows OPEN's
// issue through that issue's own topic, and every document through a topic broader than OPEN's
// document, so its document row is not removable and names that topic as via. U follows both
// through their own topics. The listener holds T's cache heartbeat and both sessions' registry
// records.
type subscriberSight struct {
	*actorSightWorld
	listener *fakeListener
	// stored is the interests the listener holds, as they were written.
	stored map[string][]string
	// routes is the four subscriber lists of OPEN's issue and document.
	routes []subscriberRoute
}

func newSubscriberSight(t *testing.T, requestTracer pgx.QueryTracer) *subscriberSight {
	t.Helper()
	envoyURL, listener := newFakeListener(t, nil, nil)
	w := newActorSightWorldWith(t, rlsServerConfig{envoyURL: envoyURL, requestTracer: requestTracer})
	document := createProjectDocument(t, w.handler, rlsOpen, "Subscriber notes", "# Subscriber notes\n")
	w.awaitWork(t)

	issueTopic := issueSubscriberBase(w.issue) + ".>"
	documentTopic := documentSubscriberBase(document.Project, document.Slug) + ".>"
	const everyDocument = "notifications.dispatch.document.>"
	stored := map[string][]string{
		sightHidden: {issueTopic, everyDocument},
		sightSeen:   {issueTopic, documentTopic},
	}
	listener.mu.Lock()
	for session, topics := range stored {
		listener.interests[session] = slices.Clone(topics)
	}
	listener.lastSeen = map[string]int64{sightHidden: subscriberHiddenCacheSeen}
	listener.sessions = []map[string]any{
		{"session_id": sightHidden, "title": sightHiddenTitle, "state": envoy.StateLive, "last_seen": subscriberHiddenSeen},
		{"session_id": sightSeen, "title": sightSeenTitle, "state": envoy.StateUnresponsive, "last_seen": subscriberSeenSeen},
	}
	listener.mu.Unlock()

	issueHidden := subscriber{SessionID: sightHidden, LastSeen: subscriberRowUpdatedAt, Topics: []string{issueTopic}, Removable: true}
	issueSeen := subscriber{
		SessionID: sightSeen, Title: sightSeenTitle, State: envoy.StateUnresponsive, LastSeen: subscriberSeenSeen,
		Topics: []string{issueTopic}, Removable: true,
	}
	documentHidden := subscriber{SessionID: sightHidden, LastSeen: subscriberRowUpdatedAt, Topics: []string{everyDocument}, Via: everyDocument}
	documentSeen := subscriber{
		SessionID: sightSeen, Title: sightSeenTitle, State: envoy.StateUnresponsive, LastSeen: subscriberSeenSeen,
		Topics: []string{documentTopic}, Removable: true,
	}
	return &subscriberSight{actorSightWorld: w, listener: listener, stored: stored, routes: []subscriberRoute{
		{"GET /api/v1/issues/{key}/subscribers", "/api/v1/issues/" + w.issue + "/subscribers", false, issueHidden, issueSeen},
		{"GET /api/v2/issues/{key}/subscribers", "/api/v2/issues/" + w.issue + "/subscribers", true, issueHidden, issueSeen},
		{"GET /api/v1/artifacts/{id}/subscribers", "/api/v1/artifacts/" + document.ID + "/subscribers", false, documentHidden, documentSeen},
		{"GET /api/v2/artifacts/{id}/subscribers", "/api/v2/artifacts/" + document.ID + "/subscribers", true, documentHidden, documentSeen},
	}}
}

// requireInterestsKept fails t unless the listener still holds the interests as they were written
// and was asked to remove none.
func (w *subscriberSight) requireInterestsKept(t *testing.T) {
	t.Helper()
	w.listener.mu.Lock()
	interests := maps.Clone(w.listener.interests)
	w.listener.mu.Unlock()
	if !reflect.DeepEqual(interests, w.stored) {
		t.Errorf("the listener stores the interests %v, want them as written: %v", interests, w.stored)
	}
	if calls := w.listener.unsubscribeCalls(); len(calls) != 0 {
		t.Errorf("the listener was asked to unsubscribe %+v, want nothing", calls)
	}
}

// TestASubscriberItsReaderDoesNotSeeReadsAsASessionIDNoListenerStoreKnows (rd-session-sight proof
// 3, the subscriber lists): GET /api/v1/issues/{key}/subscribers, GET
// /api/v1/artifacts/{id}/subscribers and their /api/v2 pages list a session that the reader does
// not see as its persisted interest row. The row has the form of a session id that neither the
// listener's registry nor its session cache knows: last_seen is the interest's own updated_at, the
// list is sorted by it, and the row has an empty title, live false and no state. The row keeps its
// topics, removable and via. The listener's stored interests are not changed. The session rule is
// read in one statement per answer under the request's viewer, and in none while every project is
// public.
//
// While every project is public, alice and bob read the same bytes: T whole, its registry title,
// state and heartbeat, before U. Once HUSH, where T acts, is private, alice reads those bytes
// again, and bob reads U, then T with last_seen the interest's updated_at, which differs from T's
// cache and registry heartbeats. Bob's bytes are then exactly what alice and bob read once T's
// registry record and cache heartbeat are gone.
//
// Controls: in subscribersOf, replacing `if !hidden[interest.SessionID] {` with
// `if true || !hidden[interest.SessionID] {` gives bob T's title, state and registry heartbeat, and
// the row fails. Moving `if interest.LastSeen > 0 { entry.LastSeen = interest.LastSeen }` out of
// that gate, above it, gives bob T's cache heartbeat while the registry's record stays out. The row
// then fails on T's last_seen and on the order.
func TestASubscriberItsReaderDoesNotSeeReadsAsASessionIDNoListenerStoreKnows(t *testing.T) {
	t.Parallel()
	recorder := &storetest.StatementRecorder{}
	w := newSubscriberSight(t, recorder)

	// read is login's read of route, which reads the session rule (agentSessionsSeenQuery) on the
	// request store sightReads times.
	read := func(t *testing.T, login string, route subscriberRoute, sightReads int) *httptest.ResponseRecorder {
		t.Helper()
		before := len(recorder.Statements())
		response := w.asOK(t, login, http.MethodGet, route.path, nil, http.StatusOK)
		if reads := countStatements(recorder.Statements()[before:], agentSessionsSeenQuery); reads != sightReads {
			t.Errorf("%s's %s read the session rule %d times, want %d", login, route.name, reads, sightReads)
		}
		return response
	}

	public := map[string]string{}
	for _, route := range w.routes {
		alice := read(t, rlsOwner, route, 0)
		whole := route.hidden
		whole.Title, whole.State, whole.Live, whole.LastSeen = sightHiddenTitle, envoy.StateLive, true, subscriberHiddenSeen
		if rows, _ := subscriberRowsOf(t, route, alice); !reflect.DeepEqual(rows, []subscriber{whole, route.seen}) {
			t.Errorf("alice's %s while every project is public = %+v\nwant T whole, then U: %+v", route.name, rows, []subscriber{whole, route.seen})
		}
		public[route.name] = alice.Body.String()
		if bob := read(t, rlsMember, route, 0).Body.String(); bob != public[route.name] {
			t.Errorf("bob's %s while every project is public:\n%s\nwant alice's:\n%s", route.name, bob, public[route.name])
		}
	}

	w.hush(t)
	for _, route := range w.routes {
		if alice := read(t, rlsOwner, route, 1).Body.String(); alice != public[route.name] {
			t.Errorf("alice's %s once %s is private:\n%s\nwant it as before:\n%s", route.name, rlsHush, alice, public[route.name])
		}
	}
	hidden := map[string]string{}
	for _, route := range w.routes {
		bob := read(t, rlsMember, route, 1)
		body := bob.Body.String()
		hidden[route.name] = body
		what := "bob's " + route.name + " once " + rlsHush + " is private"
		rows, raw := subscriberRowsOf(t, route, bob)
		if ids := subscriberIDs(rows); !slices.Equal(ids, []string{sightSeen, sightHidden}) {
			t.Errorf("%s lists %v, want [%s %s]: U's heartbeat %d is later than the updated_at %d of T's interest: %s",
				what, ids, sightSeen, sightHidden, subscriberSeenSeen, subscriberRowUpdatedAt, body)
		}
		if strings.Contains(body, sightHiddenTitle) {
			t.Errorf("%s names %q, T's title: %s", what, sightHiddenTitle, body)
		}
		index := slices.IndexFunc(rows, func(row subscriber) bool { return row.SessionID == sightHidden })
		if index < 0 {
			t.Errorf("%s lists no row of %s, whose interest the listener stores: %s", what, sightHidden, body)
			continue
		}
		row := rows[index]
		if row.LastSeen != subscriberRowUpdatedAt {
			t.Errorf("%s gives T last_seen %d, want its interest's updated_at %d", what, row.LastSeen, subscriberRowUpdatedAt)
		}
		if row.LastSeen == subscriberHiddenCacheSeen {
			t.Errorf("%s gives T last_seen %d, the heartbeat the listener's session cache knows", what, row.LastSeen)
		}
		if row.LastSeen == subscriberHiddenSeen {
			t.Errorf("%s gives T last_seen %d, the registry's heartbeat", what, row.LastSeen)
		}
		if !slices.Equal(row.Topics, route.hidden.Topics) || row.Removable != route.hidden.Removable || row.Via != route.hidden.Via {
			t.Errorf("%s gives T topics %v, removable %t and via %q, want its interest's %v, %t and %q",
				what, row.Topics, row.Removable, row.Via, route.hidden.Topics, route.hidden.Removable, route.hidden.Via)
		}
		requireUnknownSessionRow(t, what, raw[index], route.hidden.Via != "")
		if !reflect.DeepEqual(rows, []subscriber{route.seen, route.hidden}) {
			t.Errorf("%s = %+v\nwant U, then T as a session id no listener store knows: %+v", what, rows, []subscriber{route.seen, route.hidden})
		}
	}

	w.listener.mu.Lock()
	w.listener.sessions = slices.DeleteFunc(w.listener.sessions, func(session map[string]any) bool { return session["session_id"] == sightHidden })
	delete(w.listener.lastSeen, sightHidden)
	w.listener.mu.Unlock()
	for _, route := range w.routes {
		for _, login := range []string{rlsOwner, rlsMember} {
			if got := read(t, login, route, 1).Body.String(); got != hidden[route.name] {
				t.Errorf("%s's %s once T's registry record and cache heartbeat are gone:\n%s\nwant bob's answer while both were held:\n%s",
					login, route.name, got, hidden[route.name])
			}
		}
	}
	w.requireInterestsKept(t)
}

// subscriberSightRefusal is the error the session rule raises in
// TestASubscriberListWhoseSessionSightReadFailsAnswersNoList when it is asked about T.
const subscriberSightRefusal = "the session rule was asked about " + sightHidden

// TestASubscriberListWhoseSessionSightReadFailsAnswersNoList: a subscriber list whose read of its
// sessions' sight (hiddenSubscriberSessions) fails answers the database error writeHandlerError
// maps it to, 500 INTERNAL with "internal server error", and no list: no row, whole or reduced, of
// either session.
//
// Once HUSH is private, the test database's session rule (session_clause_visible) is renamed and a
// function of that name takes its place that raises subscriberSightRefusal when it is asked about T
// and otherwise answers what the renamed rule answers. A policy expression holds the renamed rule
// by its OID, and a statement or a function body that names the rule calls the replacement. Of the
// statements bob's read of a list runs, only the list's read of the session rule
// (agentSessionsSeenQuery), whose ids are T and U, asks about T. That read comes after his sign-in,
// the person scope, the read of the document or the /api/v2 issue the list names, and both
// listener reads. It is the one statement refused, and it is refused with subscriberSightRefusal.
// Once the rule is back, bob's list answers U, then T as a session id no listener store knows, and
// the listener's stored interests are unchanged.
func TestASubscriberListWhoseSessionSightReadFailsAnswersNoList(t *testing.T) {
	t.Parallel()
	refused := &refusedStatements{}
	w := newSubscriberSight(t, refused)
	w.hush(t)
	exec := func(what, sql string) {
		t.Helper()
		if _, err := w.database.Pool.Exec(t.Context(), sql); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	exec("set the session rule aside", `alter function public.session_clause_visible(text, jsonb, boolean) rename to session_clause_visible_kept`)
	exec("put a session rule that refuses T in its place", `
		create function public.session_clause_visible(session_id text, viewer jsonb, filled boolean) returns boolean
		language plpgsql stable as $$
		begin
			if session_id = '`+sightHidden+`' then
				raise exception '`+subscriberSightRefusal+`';
			end if;
			return public.session_clause_visible_kept(session_id, viewer, filled);
		end $$`)

	sightHead := strings.Join(strings.Fields(agentSessionsSeenQuery), " ")
	sightHead = sightHead[:min(len(sightHead), 60)]
	for _, route := range w.routes {
		what := "bob's " + route.name + " while the session rule refuses T"
		before := refused.count()
		answer := w.as(t, rlsMember, http.MethodGet, route.path, nil)
		body := answer.Body.String()
		version := apiV1
		if route.paged {
			version = apiV2
		}
		mapped := httptest.NewRecorder()
		writeVersionedError(mapped, version, apicode.InternalError, 0, "internal server error")
		if answer.Code != mapped.Code || body != mapped.Body.String() {
			t.Errorf("%s: status=%d body=%s, want the database error's answer: status=%d body=%s", what, answer.Code, body, mapped.Code, mapped.Body.String())
		}
		for _, mark := range []string{sightHidden, sightHiddenTitle, sightSeen, sightSeenTitle} {
			if strings.Contains(body, mark) {
				t.Errorf("%s names %q: %s", what, mark, body)
			}
		}
		if refused.count() == before {
			t.Errorf("%s: the request store refused no statement, want its read of the session rule refused", what)
			continue
		}
		for _, refusal := range strings.Split(refused.since(before), "\n\t") {
			if !strings.HasPrefix(refusal, subscriberSightRefusal+" (SQLSTATE P0001) :: "+sightHead) {
				t.Errorf("%s: the request store refused %q, want only its read of the session rule (%s…), refused with %q",
					what, refusal, sightHead, subscriberSightRefusal)
			}
		}
	}

	exec("take the refusing session rule away", `drop function public.session_clause_visible(text, jsonb, boolean)`)
	exec("put the session rule back", `alter function public.session_clause_visible_kept(text, jsonb, boolean) rename to session_clause_visible`)
	before := refused.count()
	route := w.routes[0]
	answer := w.asOK(t, rlsMember, http.MethodGet, route.path, nil, http.StatusOK)
	if rows, _ := subscriberRowsOf(t, route, answer); !reflect.DeepEqual(rows, []subscriber{route.seen, route.hidden}) {
		t.Errorf("bob's %s once the session rule is back = %+v\nwant U, then T as a session id no listener store knows: %+v",
			route.name, rows, []subscriber{route.seen, route.hidden})
	}
	if refused.count() != before {
		t.Errorf("bob's %s once the session rule is back: the request store refused %s", route.name, refused.since(before))
	}
	w.requireInterestsKept(t)
}

// subscriberRowsOf is the rows of response, an answer of route, typed and as their raw members.
// For a page of /api/v2, it fails t unless the page holds the whole list.
func subscriberRowsOf(t *testing.T, route subscriberRoute, response *httptest.ResponseRecorder) ([]subscriber, []map[string]json.RawMessage) {
	t.Helper()
	if !route.paged {
		return decodeBody[[]subscriber](t, response), decodeBody[[]map[string]json.RawMessage](t, response)
	}
	typed := decodeBody[page[subscriber]](t, response)
	if typed.Total != len(typed.Items) || typed.Offset != 0 {
		t.Errorf("%s pages %d of %d rows from offset %d, want the whole list: %s",
			route.name, len(typed.Items), typed.Total, typed.Offset, response.Body.String())
	}
	return typed.Items, decodeBody[page[map[string]json.RawMessage]](t, response).Items
}

// subscriberIDs is the session ids of rows, in their order.
func subscriberIDs(rows []subscriber) []string {
	ids := make([]string, len(rows))
	for index, row := range rows {
		ids[index] = row.SessionID
	}
	return ids
}

// requireUnknownSessionRow fails t unless raw, one row of a subscriber list, holds exactly the
// members of the row of a session id that neither the registry nor the listener's session cache
// knows: an empty title and live false, no state, and its id, last_seen, topics, removable and,
// where via is true, via.
func requireUnknownSessionRow(t *testing.T, what string, raw map[string]json.RawMessage, via bool) {
	t.Helper()
	want := []string{"last_seen", "live", "removable", "session_id", "title", "topics"}
	if via {
		want = append(want, "via")
	}
	if got := slices.Sorted(maps.Keys(raw)); !slices.Equal(got, want) {
		t.Errorf("%s gives T the members %v, want %v", what, got, want)
	}
	if title, live := string(raw["title"]), string(raw["live"]); title != `""` || live != "false" {
		t.Errorf("%s gives T title %s and live %s, want \"\" and false", what, title, live)
	}
}
