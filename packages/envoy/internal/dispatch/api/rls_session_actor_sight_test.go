package api

// rls_session_actor_sight_test.go holds the rows of INFRA-6168's rd-session-sight: a session its
// reader does not see (access.SessionClause) reads as a session id that does not exist, in every
// feed and live frame, in the role-holder reads, in an act, and under a held tag.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The sessions of the actor sight rows, each with the title it stamps on what it writes: T acts in
// HUSH, which bob does not see once HUSH is private; U acts in OPEN alone, which every reader sees;
// V acts in OPEN, and in HUSH once a row moves it, with no event on OPEN's issue.
const (
	sightHidden      = "ses_sight_hidden"
	sightHiddenTitle = "The tester of the hushed project"
	sightSeen        = "ses_sight_seen"
	sightSeenTitle   = "The reviewer every reader sees"
	sightMoving      = "ses_sight_moving"
	sightMovingTitle = "The agent that moves into the hushed project"
)

// actorSightWorld holds two full members, two initially public projects, OPEN's
// issue, and the three sessions placed where they act.
type actorSightWorld struct {
	*rlsServer
	issue string
	// start is the event log's head once the world is built, which a socket resumes after.
	start int64
}

func newActorSightWorld(t *testing.T) *actorSightWorld {
	t.Helper()
	return newActorSightWorldWith(t, rlsServerConfig{})
}

func newActorSightWorldWith(t *testing.T, config rlsServerConfig) *actorSightWorld {
	t.Helper()
	database := storetest.Open(t)
	seedPeople(t, database, rlsOwner, rlsMember)
	if _, err := database.Pool.Exec(t.Context(), `insert into session_projects_filled default values`); err != nil {
		t.Fatalf("mark the world's explicit session ties filled: %v", err)
	}
	w := &actorSightWorld{rlsServer: newRLSServer(t, database, config)}
	for _, project := range []string{rlsOpen, rlsHush} {
		w.asOK(t, rlsOwner, http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": "The " + project + " project"}, http.StatusCreated)
	}
	w.issue = createdIssue(t, "file "+rlsOpen+"'s issue", w.as(t, rlsOwner, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": rlsOpen, "title": "The " + rlsWord[rlsOpen] + " issue",
	})).Key
	placeSessions(t, database, rlsOpen, sightSeen, sightMoving)
	placeSessions(t, database, rlsHush, sightHidden)
	w.awaitWork(t)
	w.start = eventHead(t, database)
	return w
}

// hush makes rlsHush private, owned by rlsOwner, and holds the sight the rows rest on: alice sees
// every session, bob sees U and V and not T.
func (w *actorSightWorld) hush(t *testing.T) {
	t.Helper()
	makeRLSPrivate(t, w.database, w.deps.Events, rlsHush)
	for _, sight := range []struct {
		login, session string
		sees           bool
	}{
		{rlsOwner, sightHidden, true}, {rlsOwner, sightSeen, true}, {rlsMember, sightHidden, false}, {rlsMember, sightSeen, true}, {rlsMember, sightMoving, true},
	} {
		if got := sessionVisibleTo(t, w.rlsServer, sight.login, sight.session); got != sight.sees {
			t.Fatalf("dispatch_session_visible(%s) under %s's viewer = %t, want %t: the row proves nothing", sight.session, sight.login, got, sight.sees)
		}
	}
}

// sessionVisibleTo reports whether login's viewer sees session by the session rule.
func sessionVisibleTo(t *testing.T, server *rlsServer, login, session string) bool {
	t.Helper()
	var visible bool
	ctx := store.WithViewer(context.Background(), personViewer(t, server.database, login))
	if err := server.deps.Store.Pool.QueryRow(ctx, `select dispatch_session_visible($1)`, session).Scan(&visible); err != nil {
		t.Fatalf("read whether %s's viewer sees %s: %v", login, session, err)
	}
	return visible
}

// titledSessionComment is session's comment on issue under title, written through the deployment's
// shared token, and its id.
func titledSessionComment(t *testing.T, server *rlsServer, issue, session, title, body string) string {
	t.Helper()
	posted := server.bearer(t, "agent-token", http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
		"body": body, "actor": claimActorBody(session, title),
	})
	if posted.Code != http.StatusCreated {
		t.Fatalf("%s's comment on %s: status=%d body=%s, want 201", session, issue, posted.Code, cutBody(posted.Body.String()))
	}
	server.awaitWork(t)
	return decodeBody[model.Comment](t, posted).ID
}

// sightEvent is what the rows read of one event: its id, type, actor and payload as the answer
// wrote them.
type sightEvent struct {
	ID      int64           `json:"id"`
	Type    string          `json:"type"`
	Actor   json.RawMessage `json:"actor"`
	Payload json.RawMessage `json:"payload"`
}

// feed is login's read of the issue's event feed on version, "v1" or "v2", and its body.
func (w *actorSightWorld) feed(t *testing.T, login, version string) ([]sightEvent, string) {
	t.Helper()
	response := w.asOK(t, login, http.MethodGet, "/api/"+version+"/issues/"+w.issue+"/events", nil, http.StatusOK)
	if version == "v1" {
		return decodeBody[[]sightEvent](t, response), response.Body.String()
	}
	return decodeBody[page[sightEvent]](t, response).Items, response.Body.String()
}

// sightFeedUntil reads sub's events on client until one whose payload holds marker, each with its
// actor (feedUntil reads none).
func sightFeedUntil(t *testing.T, client *socketClient, sub, marker string) []sightEvent {
	t.Helper()
	var events []sightEvent
	for {
		switch frame := eventFeedFrame(t, client, "the event holding "+strconv.Quote(marker)+" on "+sub).(type) {
		case LiveEventFrame:
			var event sightEvent
			if err := json.Unmarshal(frame.Event, &event); err != nil {
				t.Fatalf("decode %s's event %s: %v", sub, frame.ID, err)
			}
			events = append(events, event)
			if strings.Contains(string(event.Payload), marker) {
				return events
			}
		default:
			t.Fatalf("frame = %+v, want %s's events up to the marker", frame, sub)
		}
	}
}

// storedEvent is the actor and the payload event id stores.
func storedEvent(t *testing.T, database *store.Store, id int64) (model.Actor, map[string]json.RawMessage) {
	t.Helper()
	var actor, payload []byte
	if err := database.Pool.QueryRow(context.Background(), `select actor, payload from events where id = $1`, id).Scan(&actor, &payload); err != nil {
		t.Fatalf("read event %d: %v", id, err)
	}
	var stored model.Actor
	var members map[string]json.RawMessage
	if err := json.Unmarshal(actor, &stored); err != nil {
		t.Fatalf("decode event %d's actor: %v", id, err)
	}
	if err := json.Unmarshal(payload, &members); err != nil {
		t.Fatalf("decode event %d's payload: %v", id, err)
	}
	return stored, members
}

// bareSession is the one actor a reader that does not see session reads of it.
func bareSession(session string) string { return `{"kind":"session","id":"` + session + `"}` }

// requireBareActor fails unless raw is exactly the actor of session as a session id that does not
// exist reads: its kind and its id, and no other member.
func requireBareActor(t *testing.T, what string, raw json.RawMessage, session string) {
	t.Helper()
	var got, want map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("%s: decode %s: %v", what, raw, err)
	}
	_ = json.Unmarshal([]byte(bareSession(session)), &want)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s = %s, want exactly %s", what, raw, bareSession(session))
	}
}

// requireWholeActor fails unless raw is the stored actor want, every field of it.
func requireWholeActor(t *testing.T, what string, raw json.RawMessage, want model.Actor) {
	t.Helper()
	var got model.Actor
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("%s: decode %s: %v", what, raw, err)
	}
	if !reflect.DeepEqual(got, want) || got.Origin == nil {
		t.Errorf("%s = %s, want the stored actor whole, its origin included: %+v", what, raw, want)
	}
}

// holderSessions is the sessions of a role-holder list, in its order.
func holderSessions(t *testing.T, raw json.RawMessage) []string {
	t.Helper()
	var holders []issueRoleHolderRecord
	if err := json.Unmarshal(raw, &holders); err != nil {
		t.Fatalf("decode the holders %s: %v", raw, err)
	}
	sessions := make([]string, len(holders))
	for index, holder := range holders {
		sessions[index] = holder.Session
	}
	return sessions
}

// TestAHiddenSessionReadsAsASessionIDThatDoesNotExistInEveryFeed (rd-session-sight proof 2): alice,
// who sees T, and bob, who does not, read the same events of OPEN's issue on the /api/v1 and
// /api/v2 feeds and on the live events socket, a replay and a frame relayed live. bob's actor of
// T's comment.created is exactly {"kind":"session","id":T}, and so is its payload.author, while
// alice reads both as stored, T's origin whole; bob's issue.role_holders_changed names U and not T,
// and alice's names both. While every project is public bob reads alice's bytes.
func TestAHiddenSessionReadsAsASessionIDThatDoesNotExistInEveryFeed(t *testing.T) {
	t.Parallel()
	w := newActorSightWorld(t)
	publishRoleHolders(t, w.handler, w.issue, []issueRoleHolder{{Role: "tester", Session: sightHidden}, {Role: "reviewer", Session: sightSeen}})
	replayed := titledSessionComment(t, w.rlsServer, w.issue, sightHidden, sightHiddenTitle, "Tests pass, says the hidden tester.")
	for _, version := range []string{"v1", "v2"} {
		_, alice := w.feed(t, rlsOwner, version)
		requireHolds(t, "alice's "+version+" feed while every project is public", alice, sightHiddenTitle)
		if _, bob := w.feed(t, rlsMember, version); bob != alice {
			t.Fatalf("bob's %s feed while every project is public:\n%s\nwant alice's:\n%s", version, cutBody(bob), cutBody(alice))
		}
	}
	w.hush(t)

	url, _ := serveSockets(t, w.rlsServer)
	sockets := map[string]*socketClient{}
	for _, login := range []string{rlsOwner, rlsMember} {
		sockets[login] = openLiveSocketAt(t, gws.DefaultDialer, url+liveSocketPattern, asUser(login)).servedBy(w.database).read()
		start := w.start
		subscribeEvents(t, sockets[login], "e", &start)
	}
	live := titledSessionComment(t, w.rlsServer, w.issue, sightHidden, sightHiddenTitle, "And again, says the hidden tester, live.")
	marker := w.retitleIssue(t, w.issue, "OPEN retitled once the hidden tester spoke live")

	check := func(t *testing.T, login, what string, events []sightEvent, comments ...string) {
		t.Helper()
		for _, comment := range comments {
			found := false
			for _, event := range events {
				var post struct {
					ID     string          `json:"id"`
					Author json.RawMessage `json:"author"`
				}
				if event.Type != "comment.created" || json.Unmarshal(event.Payload, &post) != nil || post.ID != comment {
					continue
				}
				found = true
				stored, payload := storedEvent(t, w.database, event.ID)
				var author model.Actor
				if err := json.Unmarshal(payload["author"], &author); err != nil {
					t.Fatalf("decode the stored author of event %d: %v", event.ID, err)
				}
				if login == rlsMember {
					requireBareActor(t, what+": bob's actor of T's comment.created", event.Actor, sightHidden)
					requireBareActor(t, what+": bob's payload.author of T's comment.created", post.Author, sightHidden)
					continue
				}
				requireWholeActor(t, what+": alice's actor of T's comment.created", event.Actor, stored)
				requireWholeActor(t, what+": alice's payload.author of T's comment.created", post.Author, author)
			}
			if !found {
				t.Errorf("%s: %s reads no comment.created of %s", what, login, comment)
			}
		}
		var changes []sightEvent
		for _, event := range events {
			if event.Type == "issue.role_holders_changed" {
				changes = append(changes, event)
			}
		}
		if len(changes) == 0 {
			t.Errorf("%s: %s reads no issue.role_holders_changed", what, login)
			return
		}
		var payload struct {
			Holders json.RawMessage `json:"holders"`
		}
		if err := json.Unmarshal(changes[len(changes)-1].Payload, &payload); err != nil {
			t.Fatalf("%s: decode the role holders change: %v", what, err)
		}
		want := []string{sightHidden, sightSeen}
		if login == rlsMember {
			want = []string{sightSeen}
		}
		if got := holderSessions(t, payload.Holders); !slices.Equal(slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(want))) {
			t.Errorf("%s: %s's issue.role_holders_changed names %v, want %v", what, login, got, want)
		}
	}
	for _, login := range []string{rlsOwner, rlsMember} {
		for _, version := range []string{"v1", "v2"} {
			events, _ := w.feed(t, login, version)
			check(t, login, login+"'s "+version+" feed", events, replayed, live)
		}
		check(t, login, login+"'s live events socket", sightFeedUntil(t, sockets[login], "e", marker), replayed, live)
	}
}

// TestTheRoleHolderReadsNameNoSessionTheirReaderDoesNotSee (rd-session-sight (b)):
// GET /api/v1/issues/{key}/role-holders and GET /api/v2/issues/{key}/role-holder-set leave out
// each holder their reader does not see: bob reads U and not T once HUSH is private, alice reads
// both byte for byte as before, and the stored set still names T. While every project is public
// bob reads alice's bytes.
func TestTheRoleHolderReadsNameNoSessionTheirReaderDoesNotSee(t *testing.T) {
	t.Parallel()
	w := newActorSightWorld(t)
	publishRoleHolders(t, w.handler, w.issue, []issueRoleHolder{{Role: "tester", Session: sightHidden}, {Role: "reviewer", Session: sightSeen}})
	targets := []string{"/api/v1/issues/" + w.issue + "/role-holders", "/api/v2/issues/" + w.issue + "/role-holder-set"}
	before := map[string]string{}
	for _, target := range targets {
		before[target] = w.asOK(t, rlsOwner, http.MethodGet, target, nil, http.StatusOK).Body.String()
		requireHolds(t, "alice's "+target+" while every project is public", before[target], sightHidden)
		if bob := w.asOK(t, rlsMember, http.MethodGet, target, nil, http.StatusOK).Body.String(); bob != before[target] {
			t.Fatalf("bob's %s while every project is public = %s, want alice's %s", target, bob, before[target])
		}
	}
	w.hush(t)
	for _, target := range targets {
		if alice := w.asOK(t, rlsOwner, http.MethodGet, target, nil, http.StatusOK).Body.String(); alice != before[target] {
			t.Errorf("alice's %s once HUSH is private = %s, want it as before: %s", target, alice, before[target])
		}
		bob := decodeBody[issueRoleHolders](t, w.asOK(t, rlsMember, http.MethodGet, target, nil, http.StatusOK))
		var sessions []string
		for _, holder := range bob.Holders {
			sessions = append(sessions, holder.Session)
		}
		if !slices.Equal(sessions, []string{sightSeen}) {
			t.Errorf("bob's %s names %v, want %s alone", target, sessions, sightSeen)
		}
	}
	if stored := w.text(t, `select string_agg(session, ',' order by session) from issue_role_holders where issue_key = $1`, w.issue); stored != sightHidden+","+sightSeen {
		t.Errorf("the stored role holders of %s are %s, want both sessions still", w.issue, stored)
	}
}

// TestAnActThroughASessionItsReaderDoesNotSeeNamesItsSessionAlone (rd-session-sight proof 6): bob
// stops stopSeen's turn through a broker-issued token of his that proves stopStopper,
// so the stop's message.withdrawn events carry bob as their actor with stopStopper in act. Once
// stopStopper acts in rlsHush, bob, who does not see rlsHush, reads that act as exactly
// {"session":stopStopper} on both feeds, and alice, who sees it, reads the stored act whole.
func TestAnActThroughASessionItsReaderDoesNotSeeNamesItsSessionAlone(t *testing.T) {
	t.Parallel()
	stream := agentstream.NewMemory()
	stream.SetInterrupt(stopStopper, agentstream.Frame(`{"v":1,"outcome":"nothing_to_stop"}`))
	w := newStopWorld(t, stream)
	broker, caller := ciphertokentest.NewStubBroker(t), newBrokerCaller(t)
	tokens := newRLSServer(t, w.database, rlsServerConfig{broker: broker, agentStream: stream})
	const token = "a-broker-token-of-bobs-stopping-agent"
	answer := personScopedTokenAnswer(caller.jkt)
	answer.Session, answer.Person = stopStopper, rlsMember
	broker.Says(token, answer)
	open := w.messageTo(t, rlsOwner, rlsOpen, "session:"+stopSeen)
	const turn = "turn-of-the-open-session"
	answerStopped(t, stream, stopSeen, open)
	stopped := tokens.serve(t, caller.presenting(t, http.MethodPost, "/api/v1/agents/"+stopSeen+"/interrupts", token, map[string]string{"turn_id": turn}))
	if stopped.Code != http.StatusOK {
		t.Fatalf("bob's stop through his broker-issued token: status=%d body=%s, want 200: the row proves nothing", stopped.Code, cutBody(stopped.Body.String()))
	}
	tokens.awaitWork(t)
	placeSessions(t, w.database, rlsHush, stopStopper)
	if sessionVisibleTo(t, w.rlsServer, rlsMember, stopStopper) || !sessionVisibleTo(t, w.rlsServer, rlsOwner, stopStopper) {
		t.Fatalf("%s is visible to bob %t and to alice %t, want to alice alone: the row proves nothing",
			stopStopper, sessionVisibleTo(t, w.rlsServer, rlsMember, stopStopper), sessionVisibleTo(t, w.rlsServer, rlsOwner, stopStopper))
	}
	for _, version := range []string{"v1", "v2"} {
		for _, login := range []string{rlsMember, rlsOwner} {
			target := "/api/" + version + "/issues/" + w.issue[rlsOpen] + "/events"
			response := w.asOK(t, login, http.MethodGet, target, nil, http.StatusOK)
			var events []sightEvent
			if version == "v1" {
				events = decodeBody[[]sightEvent](t, response)
			} else {
				events = decodeBody[page[sightEvent]](t, response).Items
			}
			found := false
			for _, event := range events {
				var withdrawn struct {
					MessageID string `json:"message_id"`
				}
				if event.Type != "message.withdrawn" || json.Unmarshal(event.Payload, &withdrawn) != nil || withdrawn.MessageID != open {
					continue
				}
				found = true
				stored, _ := storedEvent(t, w.database, event.ID)
				if stored.Kind != "user" || stored.ID != rlsMember || stored.Act == nil || stored.Act.Session != stopStopper ||
					reflect.DeepEqual(*stored.Act, model.ActorAct{Session: stopStopper}) {
					t.Fatalf("event %d stores the actor %+v, want bob acting through %s with more than its session: the row proves nothing", event.ID, stored, stopStopper)
				}
				var actor struct {
					Kind string          `json:"kind"`
					ID   string          `json:"id"`
					Act  json.RawMessage `json:"act"`
				}
				if err := json.Unmarshal(event.Actor, &actor); err != nil {
					t.Fatalf("decode event %d's actor: %v", event.ID, err)
				}
				if login == rlsMember {
					var act map[string]any
					if err := json.Unmarshal(actor.Act, &act); err != nil || !reflect.DeepEqual(act, map[string]any{"session": stopStopper}) {
						t.Errorf("bob's %s act of the withdrawal = %s, want exactly {\"session\":%q}", target, actor.Act, stopStopper)
					}
					if actor.Kind != "user" || actor.ID != rlsMember {
						t.Errorf("bob's %s actor of the withdrawal = %s, want bob's own", target, event.Actor)
					}
					continue
				}
				var whole model.Actor
				if err := json.Unmarshal(event.Actor, &whole); err != nil || !reflect.DeepEqual(whole, stored) {
					t.Errorf("alice's %s actor of the withdrawal = %s, want the stored actor whole: %+v", target, event.Actor, stored)
				}
			}
			if !found {
				t.Errorf("%s's %s holds no message.withdrawn of %s", login, target, open)
			}
		}
	}
}

// TestAHeldTagStopsMatchingWhenASessionLeavesItsReadersSight (rd-session-sight proof 7, and the
// reference targets' validators): V (sendsOutside) wrote a comment on OPEN's issue under a title
// while bob saw it. Bob holds the tags of the /api/v1 and /api/v2 feeds, comment lists and
// reference targets that name V; V then acts in rlsHush, which bob does not see, with no event on
// OPEN's issue. Each held tag is answered 200 with V's actor as its kind and id alone, never 304,
// and the tag of that answer, held, 304 (requireNoShortcutOutlivesTheSight). alice's held tags,
// whose answers do not change, are answered 304.
func TestAHeldTagStopsMatchingWhenASessionLeavesItsReadersSight(t *testing.T) {
	t.Parallel()
	const title = "Bob's agent at work on OPEN"
	w := newSendsWorld(t, sendsSessions, nil)
	open := w.issue[rlsOpen]
	comment := titledSessionComment(t, w.rlsServer, open, sendsOutside, title, "The open agent's remark.")
	ref := "dispatch://" + open + "/comment/" + comment
	lists := []sightList{
		{"v1", "/api/v1/issues/" + open + "/events"},
		{"v2", "/api/v2/issues/" + open + "/events"},
		{"v1", "/api/v1/issues/" + open + "/comments"},
		{"v2", "/api/v2/issues/" + open + "/comments"},
		{"v1", "/api/v1/reference-targets?ref=" + ref},
		{"v2", "/api/v2/reference-targets?ref=" + ref},
	}
	actorsOf := func(t *testing.T, list sightList, response *httptest.ResponseRecorder) []json.RawMessage {
		t.Helper()
		var actors []json.RawMessage
		switch {
		case strings.HasSuffix(list.target, "/events"):
			var events []sightEvent
			if list.version == "v1" {
				events = decodeBody[[]sightEvent](t, response)
			} else {
				events = decodeBody[page[sightEvent]](t, response).Items
			}
			for _, event := range events {
				var post struct {
					ID     string          `json:"id"`
					Author json.RawMessage `json:"author"`
				}
				if event.Type == "comment.created" && json.Unmarshal(event.Payload, &post) == nil && post.ID == comment {
					actors = append(actors, event.Actor, post.Author)
				}
			}
		case strings.HasSuffix(list.target, "/comments"):
			type listed struct {
				ID     string          `json:"id"`
				Author json.RawMessage `json:"author"`
			}
			var comments []listed
			if list.version == "v1" {
				comments = decodeBody[[]listed](t, response)
			} else {
				comments = decodeBody[page[listed]](t, response).Items
			}
			for _, read := range comments {
				if read.ID == comment {
					actors = append(actors, read.Author)
				}
			}
		default:
			type target struct {
				Author json.RawMessage `json:"author"`
			}
			var targets []target
			if list.version == "v1" {
				targets = decodeBody[struct {
					Targets []target `json:"targets"`
				}](t, response).Targets
			} else {
				targets = decodeBody[page[target]](t, response).Items
			}
			for _, read := range targets {
				actors = append(actors, read.Author)
			}
		}
		if len(actors) == 0 {
			t.Fatalf("%s holds no actor of %s's comment: the row proves nothing", list.target, sendsOutside)
		}
		return actors
	}
	shows := func(t *testing.T, list sightList, response *httptest.ResponseRecorder, seen bool) {
		t.Helper()
		for _, actor := range actorsOf(t, list, response) {
			if seen {
				if !strings.Contains(string(actor), title) {
					t.Fatalf("%s: bob reads %s's actor as %s while he sees it, want its title: the row proves nothing", list.target, sendsOutside, actor)
				}
				continue
			}
			requireBareActor(t, list.target+": bob's actor of "+sendsOutside+" once it left his sight", actor, sendsOutside)
		}
	}
	alice := map[string]string{}
	for _, list := range lists {
		alice[list.target] = listETagOf(t, w.readHolding(t, rlsOwner, list.target, ""), "alice's read of "+list.target)
	}
	w.requireNoShortcutOutlivesTheSight(t, rlsMember, lists, shows, func(t *testing.T) {
		head := eventHead(t, w.database)
		placeSessions(t, w.database, rlsHush, sendsOutside)
		if sessionVisibleTo(t, w.rlsServer, rlsMember, sendsOutside) {
			t.Fatalf("bob still sees %s once it acted in %s: the row proves nothing", sendsOutside, rlsHush)
		}
		if after := eventHead(t, w.database); after != head {
			t.Fatalf("the move appended events %d to %d: the row proves nothing", head, after)
		}
	})
	for _, list := range lists {
		requireNotModified(t, w.readHolding(t, rlsOwner, list.target, alice[list.target]), alice[list.target], "alice's read of "+list.target+" holding her tag")
	}
}

// TestAHeldTagOfEveryProjectsReaderStandsWhenASessionMoves is that row's control, with every
// project public: V acts in HUSH, public, and bob, who sees every project, is answered 304 on each
// held tag of the feeds and comment lists, under the route's own validator, as main answers him.
func TestAHeldTagOfEveryProjectsReaderStandsWhenASessionMoves(t *testing.T) {
	t.Parallel()
	w := newActorSightWorld(t)
	titledSessionComment(t, w.rlsServer, w.issue, sightMoving, sightMovingTitle, "The moving agent's remark.")
	targets := []string{
		"/api/v1/issues/" + w.issue + "/events", "/api/v2/issues/" + w.issue + "/events",
		"/api/v1/issues/" + w.issue + "/comments", "/api/v2/issues/" + w.issue + "/comments",
	}
	held := map[string]string{}
	for _, target := range targets {
		first := w.readHolding(t, rlsMember, target, "")
		requireHolds(t, "bob's "+target, first.Body.String(), sightMovingTitle)
		held[target] = listETagOf(t, first, "bob's read of "+target)
	}
	placeSessions(t, w.database, rlsHush, sightMoving)
	for _, target := range targets {
		requireNotModified(t, w.readHolding(t, rlsMember, target, held[target]), held[target], "bob's read of "+target+" holding his tag once "+sightMoving+" acted in public "+rlsHush)
	}
}
