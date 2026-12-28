package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const (
	hiddenFollower  = "follower-of-the-hidden-project"
	shownFollower   = "follower-of-the-shown-project"
	unknownFollower = "follower-that-names-no-session"
	liveFollower    = "follower-that-only-the-listener-lists"
)

type followerReader struct{ login, kind, project string }

var followerReaders = []followerReader{
	{login: "bob@example.com", kind: "full"},
	{login: "carol@example.com", kind: "restricted", project: brokerTestProject},
	{login: "erin@example.com", kind: "full", project: secondPrivateProject},
}

func (rig *privateProjectRig) seedReader(t *testing.T, reader followerReader) {
	t.Helper()
	if reader.project == secondPrivateProject {
		requireTaken(t, "create "+secondPrivateProject, rig.asPerson(t, http.MethodPost, "/api/v1/projects",
			map[string]any{"key": secondPrivateProject, "name": secondPrivateProject}), http.StatusCreated)
		rig.alsoPrivate = append(rig.alsoPrivate, secondPrivateProject)
	}
	seedMember(t, rig.database, rig.deps, reader.login, reader.kind, reader.project)
}

func liveFollowerListener(t *testing.T) string {
	t.Helper()
	listener, _ := newBroadcastListener(t, `[{"session_id":"`+liveFollower+`"}]`)
	return listener.URL
}

func newFollowerRig(t *testing.T, reader followerReader) *privateProjectRig {
	t.Helper()
	rig := newPrivateProjectRig(t, testServerOptions{lifetime: t.Context(), envoyURL: liveFollowerListener(t)})
	rig.seedReader(t, reader)
	seedExec(t, rig.database, "the sessions of both projects", `insert into agent_sessions (id, project_key, placed_by_broker, person)
		values ($1, $2, true, $5), ($3, $4, true, $5), ($6, $4, true, $5)`,
		hiddenFollower, privateTestProject, shownFollower, brokerTestProject, brokerTestPerson, brokerTestSession)
	rig.makePrivate(t)
	return rig
}

func (rig *privateProjectRig) changeFollowers(t *testing.T, login, method, base string, sessions ...string) {
	t.Helper()
	for _, session := range sessions {
		path := base + "/followers/" + session
		requireTaken(t, login+": "+method+" "+path, dispatchRequest(t, rig.handler, method, path, nil, login), http.StatusNoContent)
	}
}

func (rig *privateProjectRig) followUnknown(t *testing.T, login, base string) {
	t.Helper()
	seedStoredSessions(t, rig.database, unknownFollower)
	rig.changeFollowers(t, login, http.MethodPut, base, unknownFollower)
	forgetStoredSession(t, rig.database, unknownFollower)
}

func forgetStoredSession(t *testing.T, database *store.Store, session string) {
	t.Helper()
	seedExec(t, database, "forget the session "+session, `delete from agent_sessions where id = $1`, session)
}

func followerEventLines(t *testing.T, events []json.RawMessage, subject string) []string {
	t.Helper()
	var lines []string
	for _, raw := range events {
		var event struct {
			Type    string `json:"type"`
			Payload struct {
				AskID     string    `json:"ask_id"`
				CommentID string    `json:"comment_id"`
				SessionID *string   `json:"session_id"`
				Sessions  *[]string `json:"ask_sessions"`
			} `json:"payload"`
		}
		if err := json.Unmarshal(raw, &event); err != nil {
			t.Fatal(err)
		}
		if event.Payload.AskID != subject && event.Payload.CommentID != subject {
			continue
		}
		switch {
		case event.Payload.Sessions != nil:
			lines = append(lines, "reply "+strings.Join(*event.Payload.Sessions, ","))
		case event.Payload.SessionID != nil:
			lines = append(lines, event.Type+" "+*event.Payload.SessionID)
		default:
			lines = append(lines, event.Type+" -")
		}
	}
	return lines
}

func (rig *privateProjectRig) followerEvents(t *testing.T, issue, login, subject string) []string {
	t.Helper()
	listed := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/issues/"+issue+"/events", nil, login)
	requireTaken(t, "list the events as "+login, listed, http.StatusOK)
	lines := followerEventLines(t, decodeBody[[]json.RawMessage](t, listed), subject)
	paged := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/issues/"+issue+"/events?limit=200", nil, login)
	requireTaken(t, "page the events as "+login, paged, http.StatusOK)
	if again := followerEventLines(t, decodeBody[page[json.RawMessage]](t, paged).Items, subject); !slices.Equal(again, lines) {
		t.Errorf("/api/v2 gives %s the events %q, and /api/v1 %q", login, again, lines)
	}
	return lines
}

func followOf(t *testing.T, response *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	if response.Code == http.StatusNoContent {
		return nil
	}
	follow := decodeBody[map[string]any](t, response)
	delete(follow, "write_recipients")
	return follow
}

func (rig *privateProjectRig) followerFeed(t *testing.T, server *httptest.Server, login string) *socketClient {
	t.Helper()
	return openLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/live?web_build=follower-privacy-test",
		asUser(login)).servedBy(rig.database).read()
}

// liveEventsBefore are the events that client's feed sends before those of the issue marker.
func liveEventsBefore(t *testing.T, client *socketClient, marker string) []json.RawMessage {
	t.Helper()
	var events []json.RawMessage
	for {
		frame, event := nextEvent(t, client, "events")
		if event.IssueKey != nil && *event.IssueKey == marker {
			return events
		}
		events = append(events, frame.Event)
	}
}

// TestAQuestionsHiddenFollowersLeaveEveryAnswer: each answer, event and live event of a question names only the followers
// that its reader may see. An id without a stored session is stored for a moment to be added, and a full member may see
// it then, so an open event write keeps every event from the live feed until the last such row is gone.
func TestAQuestionsHiddenFollowersLeaveEveryAnswer(t *testing.T) {
	t.Parallel()
	for _, reader := range followerReaders {
		t.Run(reader.login, func(t *testing.T) {
			t.Parallel()
			rig := newFollowerRig(t, reader)
			server := httptest.NewServer(rig.handler)
			testcleanup.Add(t, server.Close)
			after := eventHead(t, rig.database)
			live := rig.followerFeed(t, server, reader.login)
			subscribeEvents(t, live, "events", nil)

			issue := rig.issue(t, brokerTestProject, "Followed questions", map[string]any{"spec": "# Spec\n\nReadable specification."})
			spec := decodeBody[model.Issue](t, rig.asPerson(t, http.MethodGet, "/api/v1/issues/"+issue, nil)).PrimaryArtifactID
			question := createdID(t, rig.send(t, scopedToken, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{"question": "Which day do we ship?"}))
			requested := rig.send(t, scopedToken, http.MethodPost, "/api/v1/artifacts/"+spec+"/approval-requests", map[string]any{})
			requireTaken(t, "request approval", requested, http.StatusCreated)
			approval := decodeBody[struct {
				Ask model.Ask `json:"ask"`
			}](t, requested).Ask.ID
			questions := map[string]string{"question": question, "approval": approval}
			reads := []struct {
				path  string
				lists int
			}{
				{"/api/v1/issues/" + issue + "/asks?thread=1", 2},
				{"/api/v2/issues/" + issue + "/asks?include=thread", 2},
				{"/api/v2/asks?project=" + brokerTestProject + "&include=thread", 2},
			}
			for _, ask := range questions {
				for _, path := range []string{"/api/v1/asks/" + ask, "/api/v1/asks/" + ask + "/followers", "/api/v2/asks/" + ask + "?include=thread"} {
					reads = append(reads, struct {
						path  string
						lists int
					}{path, 1})
				}
			}
			if reader.kind == "full" {
				for _, path := range []string{"/api/v1/inbox?project=" + brokerTestProject, "/api/v2/me/inbox?waiting_on=anyone&issue=" + issue} {
					reads = append(reads, struct {
						path  string
						lists int
					}{path, 2})
				}
			}
			requireFollowers := func(when, login string, want ...string) {
				t.Helper()
				for _, read := range reads {
					response := dispatchRequest(t, rig.handler, http.MethodGet, read.path, nil, login)
					requireTaken(t, read.path+" as "+login, response, http.StatusOK)
					body := response.Body.String()
					for _, session := range []string{brokerTestSession, hiddenFollower, shownFollower, unknownFollower, liveFollower} {
						lists := 0
						if slices.Contains(want, session) {
							lists = read.lists
						}
						if got := strings.Count(body, `"session_id":"`+session+`"`); got != lists {
							t.Errorf("%s: %s lists %s to %s in %d follower lists, want %d: %s", when, read.path, session, login, got, lists, body)
						}
					}
				}
			}
			requireEdges := func(want ...string) {
				t.Helper()
				for kind, ask := range questions {
					path := "/api/v1/references?kind=followed_by&from=dispatch://" + issue + "/ask/" + ask
					response := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, reader.login)
					requireTaken(t, path, response, http.StatusOK)
					var got []string
					for _, edge := range decodeBody[struct {
						Edges []model.GraphEdge `json:"edges"`
					}](t, response).Edges {
						got = append(got, edge.Node.ID)
					}
					slices.Sort(got)
					slices.Sort(want)
					if !slices.Equal(got, want) {
						t.Errorf("%s: the reader's followed_by edges end at %q, want %q", kind, got, want)
					}
				}
			}
			visible := []string{brokerTestSession, shownFollower}
			listed := "-"
			if reader.kind == "full" {
				visible = append(visible, liveFollower)
				listed = liveFollower
			}
			agents := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/agents", nil, reader.login)
			requireTaken(t, "list the agents as "+reader.login, agents, http.StatusOK)
			if shown := strings.Contains(agents.Body.String(), liveFollower); shown != (listed == liveFollower) {
				t.Fatalf("the reader's own list shows the live agent without a row: %t, so the followers prove nothing: %s", shown, agents.Body)
			}
			release := holdEventWrite(t, rig.database)
			for _, ask := range questions {
				rig.changeFollowers(t, brokerTestPerson, http.MethodPut, "/api/v1/asks/"+ask, hiddenFollower, shownFollower)
				rig.followUnknown(t, brokerTestPerson, "/api/v1/asks/"+ask)
				rig.changeFollowers(t, brokerTestPerson, http.MethodPut, "/api/v1/asks/"+ask, liveFollower)
			}
			requireFollowers("added by another person", reader.login, visible...)
			requireEdges(slices.Clone(visible)...)
			requireFollowers("added by another person", brokerTestPerson, brokerTestSession, hiddenFollower, shownFollower, unknownFollower, liveFollower)
			for _, ask := range questions {
				requireTaken(t, "reply in the thread", rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
					map[string]any{"ask_id": ask, "body": "Readable reply."}), http.StatusCreated)
				rig.changeFollowers(t, brokerTestPerson, http.MethodDelete, "/api/v1/asks/"+ask, hiddenFollower, unknownFollower, liveFollower)
				rig.changeFollowers(t, brokerTestPerson, http.MethodPut, "/api/v1/asks/"+ask, hiddenFollower)
				rig.followUnknown(t, brokerTestPerson, "/api/v1/asks/"+ask)
				rig.changeFollowers(t, brokerTestPerson, http.MethodPut, "/api/v1/asks/"+ask, liveFollower)
			}
			release()
			want := []string{
				"ask.follower_added -", "ask.follower_added " + shownFollower, "ask.follower_added -", "ask.follower_added " + listed,
				"reply " + strings.Join(visible, ","),
				"ask.follower_removed -", "ask.follower_removed -", "ask.follower_removed " + listed,
				"ask.follower_added -", "ask.follower_added -", "ask.follower_added " + listed,
			}
			inside := []string{
				"ask.follower_added " + hiddenFollower, "ask.follower_added " + shownFollower, "ask.follower_added " + unknownFollower, "ask.follower_added " + liveFollower,
				"reply " + strings.Join([]string{brokerTestSession, hiddenFollower, shownFollower, unknownFollower, liveFollower}, ","),
				"ask.follower_removed " + hiddenFollower, "ask.follower_removed " + unknownFollower, "ask.follower_removed " + liveFollower,
				"ask.follower_added " + hiddenFollower, "ask.follower_added " + unknownFollower, "ask.follower_added " + liveFollower,
			}
			for kind, ask := range questions {
				if got := rig.followerEvents(t, issue, reader.login, ask); !slices.Equal(got, want) {
					t.Errorf("%s: the reader's events are\n%q, want\n%q", kind, got, want)
				}
				if got := rig.followerEvents(t, issue, brokerTestPerson, ask); !slices.Equal(got, inside) {
					t.Errorf("%s: the owner's events are\n%q, want\n%q", kind, got, inside)
				}
			}
			marker := rig.issue(t, brokerTestProject, "End of the followed questions", nil)
			requireSocket := func(what string, client *socketClient) {
				t.Helper()
				events := liveEventsBefore(t, client, marker)
				for kind, ask := range questions {
					if got := followerEventLines(t, events, ask); !slices.Equal(got, want) {
						t.Errorf("%s: %s gives the reader\n%q, want\n%q", kind, what, got, want)
					}
				}
			}
			requireSocket("the live feed", live)
			replay := rig.followerFeed(t, server, reader.login)
			if start := subscribeEventsStart(t, replay, "events", &after); !start.ReplayComplete {
				t.Fatalf("the replay left out events: %+v", start)
			}
			requireSocket("the replay", replay)
		})
	}
}

func TestAThreadsHiddenFollowersLeaveItsList(t *testing.T) {
	t.Parallel()
	for _, reader := range followerReaders {
		t.Run(reader.login, func(t *testing.T) {
			t.Parallel()
			rig := newFollowerRig(t, reader)
			server := httptest.NewServer(rig.handler)
			testcleanup.Add(t, server.Close)
			live := rig.followerFeed(t, server, reader.login)
			subscribeEvents(t, live, "events", nil)
			const token = "a-token-of-the-hidden-follower"
			answer := liveNamedToken(rig.caller.jkt)
			answer.Session, answer.Projects = hiddenFollower, []string{privateTestProject}
			rig.broker.Says(token, answer)
			issue := rig.issue(t, brokerTestProject, "A followed thread", nil)
			at := "/api/v1/issues/" + issue + "/comments"
			requireTaken(t, "stamp the hidden session's title", rig.send(t, token, http.MethodPost, at, map[string]any{
				"body":  "Another thread.",
				"actor": model.Actor{Kind: "session", ID: hiddenFollower, Origin: &model.ActorOrigin{SessionTitle: "The hidden session's title"}},
			}), http.StatusCreated)
			root := createdID(t, rig.asPerson(t, http.MethodPost, at, map[string]any{"body": "Which day do we ship?"}))
			list := func(login string) []commentThreadFollower {
				t.Helper()
				var followers []commentThreadFollower
				for _, version := range []string{"/api/v1", "/api/v2"} {
					response := dispatchRequest(t, rig.handler, http.MethodGet, version+"/comments/"+root+"/followers", nil, login)
					requireTaken(t, "list the thread's followers as "+login, response, http.StatusOK)
					got := decodeBody[commentThreadFollowers](t, response).Followers
					if followers != nil && !slices.Equal(got, followers) {
						t.Errorf("%s lists %+v, want v1's %+v", version, got, followers)
					}
					followers = got
				}
				return followers
			}
			explicit := func(sessions ...string) []commentThreadFollower {
				followers := make([]commentThreadFollower, len(sessions))
				for index, session := range sessions {
					followers[index] = commentThreadFollower{SessionID: session, How: "explicit"}
				}
				return followers
			}
			visible, listed := []string{shownFollower}, "-"
			if reader.kind == "full" {
				visible, listed = append(visible, liveFollower), liveFollower
			}
			base := "/api/v1/comments/" + root
			rig.changeFollowers(t, brokerTestPerson, http.MethodPut, base, hiddenFollower, shownFollower)
			rig.followUnknown(t, brokerTestPerson, base)
			rig.changeFollowers(t, brokerTestPerson, http.MethodPut, base, liveFollower)
			if got := list(reader.login); !slices.Equal(got, explicit(visible...)) {
				t.Errorf("the reader's followers = %+v, want %v", got, visible)
			}
			inside := explicit(hiddenFollower, shownFollower, unknownFollower, liveFollower)
			inside[0].Title = "The hidden session's title"
			if got := list(brokerTestPerson); !slices.Equal(got, inside) {
				t.Errorf("the owner's followers = %+v, want %+v", got, inside)
			}
			rig.changeFollowers(t, brokerTestPerson, http.MethodDelete, base, hiddenFollower, unknownFollower, liveFollower)
			want := []string{
				"thread.follower_added -", "thread.follower_added " + shownFollower, "thread.follower_added -", "thread.follower_added " + listed,
				"thread.follower_removed -", "thread.follower_removed -", "thread.follower_removed " + listed,
			}
			if got := rig.followerEvents(t, issue, reader.login, root); !slices.Equal(got, want) {
				t.Errorf("the reader's events are\n%q, want\n%q", got, want)
			}
			for _, kind := range []string{"thread.follower_added", "thread.follower_removed"} {
				if !liveEventNeedsProjection(model.Event{Type: kind, Actor: model.Actor{Kind: "user", ID: brokerTestPerson}, Payload: json.RawMessage(`{}`)}) {
					t.Errorf("a live %s goes out without a read of its reader", kind)
				}
			}
			marker := rig.issue(t, brokerTestProject, "End of the followed thread", nil)
			if got := followerEventLines(t, liveEventsBefore(t, live, marker), root); !slices.Equal(got, want) {
				t.Errorf("the live feed gives the reader\n%q, want\n%q", got, want)
			}
		})
	}
}

func followerStoredState(t *testing.T, rig *privateProjectRig, issue, ask, root string) string {
	t.Helper()
	var state string
	if err := rig.database.Pool.QueryRow(t.Context(), `select jsonb_build_array(
		(select coalesce(jsonb_agg(to_jsonb(f) order by f.session_id), '[]'::jsonb) from ask_followers f where f.ask_id = $1::uuid),
		(select coalesce(jsonb_agg(to_jsonb(f) order by f.session_id), '[]'::jsonb) from comment_thread_follows f where f.comment_id = $2::uuid),
		(select coalesce(jsonb_agg(to_jsonb(e) order by e.id), '[]'::jsonb) from events e where e.issue_key = $3),
		(select coalesce(jsonb_agg(to_jsonb(s) order by s.id), '[]'::jsonb) from agent_sessions s),
		(select coalesce(jsonb_agg(jsonb_build_array(n.kind, n.id, n.made_at, n.made_by, n.source_event) order by n.kind, n.id), '[]'::jsonb) from graph_nodes n),
		(select coalesce(jsonb_agg(jsonb_build_array(g.seq, g.from_kind, g.from_id, g.kind, g.to_kind, g.to_id, g.at, g.who, g.source_event, g.asserted) order by g.seq), '[]'::jsonb) from graph_tuples g)
	)::text`, ask, root, issue).Scan(&state); err != nil {
		t.Fatal(err)
	}
	return state
}

func TestFollowerMutationsRefuseUnseenSessionsWithoutWriting(t *testing.T) {
	t.Parallel()
	for _, reader := range followerReaders {
		t.Run(reader.login, func(t *testing.T) {
			t.Parallel()
			rig := newFollowerRig(t, reader)
			const absentHidden = "another-hidden-session"
			seedExec(t, rig.database, "a hidden session that follows neither thread", `insert into agent_sessions (id, project_key, placed_by_broker, person)
				values ($1, $2, true, $3)`, absentHidden, privateTestProject, brokerTestPerson)
			issue := rig.issue(t, brokerTestProject, "Follower write admission", nil)
			ask := createdID(t, rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{"question": "Ship?"}))
			root := createdID(t, rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "A thread."}))
			rig.changeFollowers(t, brokerTestPerson, http.MethodPut, "/api/v1/asks/"+ask, hiddenFollower)
			rig.changeFollowers(t, brokerTestPerson, http.MethodPut, "/api/v1/comments/"+root, hiddenFollower)
			for _, surface := range []struct {
				name, base, list string
			}{
				{"ask-v1", "/api/v1/asks/" + ask, "/api/v1/asks/" + ask + "/followers"},
				{"ask-v2", "/api/v2/asks/" + ask, "/api/v2/asks/" + ask + "?include=thread"},
				{"thread-v1", "/api/v1/comments/" + root, "/api/v2/comments/" + root + "/followers"},
			} {
				t.Run(surface.name, func(t *testing.T) {
					refused := map[string]string{}
					for _, method := range []string{http.MethodPut, http.MethodDelete} {
						for _, session := range []string{hiddenFollower, absentHidden, unknownFollower} {
							before := followerStoredState(t, rig, issue, ask, root)
							response := dispatchRequest(t, rig.handler, method, surface.base+"/followers/"+session, nil, reader.login)
							status, code := http.StatusBadRequest, "FOLLOWER_INPUT"
							if method == http.MethodDelete {
								status, code = http.StatusNotFound, "FOLLOWER_NOT_FOUND"
							}
							if response.Code != status || responseCode(t, response) != code {
								t.Errorf("%s %s: %d %s, want %d %s", method, session, response.Code, response.Body, status, code)
							}
							if after := followerStoredState(t, rig, issue, ask, root); after != before {
								t.Errorf("%s %s changed follower rows, events, nodes or tuples", method, session)
							}
							if first, sent := refused[method]; !sent {
								refused[method] = response.Body.String()
							} else if response.Body.String() != first {
								t.Errorf("%s %s shows whether the session is hidden, unknown or a follower: %s versus %s", method, session, response.Body, first)
							}
							if method == http.MethodPut {
								if _, message := refusalOf(t, response); message != "this id cannot be added" {
									t.Errorf("the refused add says %q, want only the generic refusal", message)
								}
								if strings.Contains(response.Body.String(), `"since"`) {
									t.Errorf("the refused add returned the existing follower's since: %s", response.Body)
								}
							}
						}
					}
					inside := dispatchRequest(t, rig.handler, http.MethodGet, surface.list, nil, brokerTestPerson)
					requireTaken(t, "the owner reads the preserved follow", inside, http.StatusOK)
					if !strings.Contains(inside.Body.String(), `"session_id":"`+hiddenFollower+`"`) {
						t.Errorf("the refused removal lost the original follow: %s", inside.Body)
					}
				})
			}
		})
	}
}

// TestFollowerMutationKeepsParentNotFoundAheadOfSessionRefusal: a hidden question or thread refuses a follower write as a
// missing one does, before anything is said of the session. A session that names another one is refused by the caller
// rule of a question, which comes before the question is read.
func TestFollowerMutationKeepsParentNotFoundAheadOfSessionRefusal(t *testing.T) {
	t.Parallel()
	rig := newFollowerRig(t, followerReaders[0])
	issue := rig.issue(t, privateTestProject, "Hidden follower parents", nil)
	ask := createdID(t, rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{"question": "Ship?"}))
	root := createdID(t, rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "A thread."}))
	const missing = "00000000-0000-4000-8000-000000000001"
	for _, parent := range []struct {
		base, hidden string
		otherSession int
	}{
		{"/api/v1/asks/", ask, http.StatusForbidden},
		{"/api/v2/asks/", ask, http.StatusForbidden},
		{"/api/v1/comments/", root, http.StatusNotFound},
	} {
		for _, method := range []string{http.MethodPut, http.MethodDelete} {
			for _, caller := range []struct {
				name     string
				send     func(path string) *httptest.ResponseRecorder
				status   int
				follower bool
			}{
				{"a person outside", func(path string) *httptest.ResponseRecorder {
					return dispatchRequest(t, rig.handler, method, path, nil, followerReaders[0].login)
				}, http.StatusNotFound, false},
				{"a token of another project", func(path string) *httptest.ResponseRecorder {
					return rig.send(t, scopedToken, method, path, map[string]any{})
				}, http.StatusForbidden, false},
				{"a session that names nobody", func(path string) *httptest.ResponseRecorder {
					return sessionRequest(t, rig.handler, method, path, map[string]any{})
				}, http.StatusNotFound, false},
				{"a session that names another", func(path string) *httptest.ResponseRecorder {
					return sessionRequest(t, rig.handler, method, path, map[string]any{"actor": answersActor("another-session")})
				}, parent.otherSession, parent.otherSession == http.StatusForbidden},
			} {
				ofHidden, ofMissing := caller.send(parent.base+parent.hidden+"/followers/"+hiddenFollower), caller.send(parent.base+missing+"/followers/"+hiddenFollower)
				if ofHidden.Code != caller.status || strings.HasPrefix(responseCode(t, ofHidden), "FOLLOWER_") != caller.follower {
					t.Errorf("%s %s as %s: %d %s, want %d from the follower rule: %t", method, parent.base, caller.name, ofHidden.Code, ofHidden.Body, caller.status, caller.follower)
				}
				if differences := answerDifferences(ofHidden, ofMissing, strings.NewReplacer(missing, parent.hidden)); len(differences) > 0 {
					t.Errorf("%s %s as %s refuses a hidden parent apart from a missing one: %s", method, parent.base, caller.name, strings.Join(differences, "; "))
				}
			}
		}
	}
}

// TestAFollowerWriteWithTwoFaultsNamesTheFirst holds the order of the refusals for a caller who sees
// every row: the body and its writer, then the question or the comment, then the followed id. Only
// /api/v2 looks for the question first.
func TestAFollowerWriteWithTwoFaultsNamesTheFirst(t *testing.T) {
	t.Parallel()
	rig := newSeenSessionsRig(t, nil)
	issue := rig.issue(t, brokerTestProject, "Follower writes with two faults", nil)
	ask := createdID(t, rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{"question": "Ship?"}))
	root := createdID(t, rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "A thread."}))
	reply := createdID(t, rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"ask_id": ask, "body": "A reply in the ask's thread."}))
	personal := mintPersonalToken(t, rig.handler, followerReaders[0].login, "two faults", nil).Token
	const brokered = "a-person-token-of-one-session"
	rig.broker.Says(brokered, personScopedTokenAnswer(rig.caller.jkt))
	const missing, another = "00000000-0000-4000-8000-000000000001", `{"actor":{"kind":"session","id":"two-faults-writer"}}`
	bearer := func(token, query, body string) func(method, path string) *httptest.ResponseRecorder {
		return func(method, path string) *httptest.ResponseRecorder {
			request := rawJSONRequest(method, path+query, body)
			request.Header.Set("Authorization", "Bearer "+token)
			response := httptest.NewRecorder()
			rig.handler.ServeHTTP(response, request)
			return response
		}
	}
	person := func(method, path string) *httptest.ResponseRecorder {
		return dispatchRequest(t, rig.handler, method, path, nil, followerReaders[0].login)
	}
	require := func(what, method, base string, send func(method, path string) *httptest.ResponseRecorder, status int, code string) {
		t.Helper()
		response := send(method, base+"/followers/"+seenNever)
		if response.Code != status || responseCode(t, response) != code {
			t.Errorf("%s, %s %s: %d %s, want %d %s", what, method, base, response.Code, response.Body, status, code)
		}
	}
	for _, parent := range []struct {
		base, code string
		status     int
	}{
		{"/api/v1/asks/" + ask, "", 0},
		{"/api/v1/asks/" + missing, "NOT_FOUND", http.StatusNotFound},
		{"/api/v1/comments/" + root, "", 0},
		{"/api/v1/comments/" + missing, "NOT_FOUND", http.StatusNotFound},
		{"/api/v1/comments/" + reply, "ASK_THREAD", http.StatusConflict},
	} {
		for _, method := range []string{http.MethodPut, http.MethodDelete} {
			for _, writer := range []struct {
				what, code string
				status     int
				send       func(method, path string) *httptest.ResponseRecorder
			}{
				{"a body that is no JSON", "INVALID_JSON", http.StatusBadRequest, bearer("agent-token", "", `{`)},
				{"a body that names no session", "ACTOR_KIND", http.StatusBadRequest, bearer("agent-token", "", `{}`)},
				{"a session acting for another", "FOLLOWER_FORBIDDEN", http.StatusForbidden, bearer("agent-token", "", another)},
				{"an actor that the session parameter contradicts", "ACTOR_SESSION_MISMATCH", http.StatusForbidden, bearer(personal, "?session=two-faults-agent", another)},
			} {
				require(writer.what, method, parent.base, writer.send, writer.status, writer.code)
			}
			if parent.code != "" {
				require("an id that Dispatch has never seen", method, parent.base, person, parent.status, parent.code)
			}
		}
		if parent.code == "" {
			require("an id that Dispatch has never seen", http.MethodPut, parent.base, person, http.StatusBadRequest, "FOLLOWER_INPUT")
		}
	}
	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		require("a session acting for another", method, "/api/v2/asks/"+missing, bearer("agent-token", "", another), http.StatusForbidden, "FOLLOWER_FORBIDDEN")
		require("an id that Dispatch has never seen", method, "/api/v2/asks/"+missing, person, http.StatusNotFound, "ASK_NOT_FOUND")
		require("a session acting for another", method, "/api/v2/asks/"+ask, bearer("agent-token", "", another), http.StatusForbidden, "FOLLOWER_FORBIDDEN")
	}
	require("an actor that the credential's session contradicts", http.MethodPut, "/api/v2/asks/"+ask, func(method, path string) *httptest.ResponseRecorder {
		return rig.send(t, brokered, method, path, map[string]any{"actor": answersActor("two-faults-writer")})
	}, http.StatusForbidden, "ACTOR_SESSION_MISMATCH")
	require("an id that Dispatch has never seen", http.MethodPut, "/api/v2/asks/"+ask, person, http.StatusBadRequest, "FOLLOWER_INPUT")
}

// TestAnIDWithNoRowIsTakenUntilTheSessionFillEnds follows a session that has events and no row, as one
// that ended before agent_sessions existed. Before the fill nothing tells it from an id that
// Dispatch has never seen, so while everything is public a full member adds both.
func TestAnIDWithNoRowIsTakenUntilTheSessionFillEnds(t *testing.T) {
	t.Parallel()
	const ended = "session-that-ended-before-its-row"
	for _, private := range []bool{false, true} {
		for _, filled := range []bool{false, true} {
			t.Run(fmt.Sprintf("private=%t/filled=%t", private, filled), func(t *testing.T) {
				t.Parallel()
				rig := newSeenSessionsRig(t, nil)
				reopenSessionFill(t, rig.database)
				seedEndedSession(t, rig.database, ended)
				issue := rig.issue(t, brokerTestProject, "Followers from before the fill", nil)
				ask := createdID(t, rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{"question": "Ship?"}))
				root := createdID(t, rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "A thread."}))
				if filled {
					if err := rig.database.FillKeys(t.Context(), testServerLogger(t)); err != nil {
						t.Fatal(err)
					}
				}
				if private {
					rig.makePrivate(t)
				}
				for _, surface := range []struct {
					base string
					put  int
				}{
					{"/api/v1/asks/" + ask, http.StatusNoContent},
					{"/api/v2/asks/" + ask, http.StatusOK},
					{"/api/v1/comments/" + root, http.StatusNoContent},
				} {
					for _, row := range []struct {
						session string
						taken   bool
					}{{ended, filled || !private}, {seenNever, !filled && !private}} {
						for _, writer := range followerReaders {
							status, code := http.StatusBadRequest, "FOLLOWER_INPUT"
							if row.taken && writer.kind == "full" {
								status, code = surface.put, ""
							}
							response := dispatchRequest(t, rig.handler, http.MethodPut, surface.base+"/followers/"+row.session, nil, writer.login)
							if response.Code != status || code != "" && responseCode(t, response) != code {
								t.Errorf("%s adds %s on %s: %d %s, want %d %s", writer.login, row.session, surface.base, response.Code, response.Body, status, code)
							}
						}
					}
				}
			})
		}
	}
}

func TestAFollowerIsASessionThatItsWriterSees(t *testing.T) {
	t.Parallel()
	for _, private := range []bool{false, true} {
		for _, writer := range followerReaders {
			t.Run(fmt.Sprintf("private=%t/%s", private, writer.login), func(t *testing.T) {
				t.Parallel()
				rig := newSeenSessionsRig(t, nil)
				if private {
					rig.makePrivate(t)
				}
				taken := []string{seenPlaced}
				if writer.kind == "full" {
					taken = append(taken, seenUnplaced, seenLiveOnly)
					if !private {
						taken = append(taken, seenHidden, seenHiddenLive)
					}
				}
				issue := rig.issue(t, brokerTestProject, "Followers that their writer sees", nil)
				ask := createdID(t, rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{"question": "Ship?"}))
				root := createdID(t, rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "A thread."}))
				for _, surface := range []struct {
					base, list string
					put        int
				}{
					{"/api/v1/asks/" + ask, "/api/v1/asks/" + ask + "/followers", http.StatusNoContent},
					{"/api/v2/asks/" + ask, "/api/v2/asks/" + ask + "?include=thread", http.StatusOK},
					{"/api/v1/comments/" + root, "/api/v2/comments/" + root + "/followers", http.StatusNoContent},
				} {
					var refusal string
					for _, session := range everySeenSession {
						path := surface.base + "/followers/" + session
						if slices.Contains(taken, session) {
							requireTaken(t, "PUT "+path, dispatchRequest(t, rig.handler, http.MethodPut, path, nil, writer.login), surface.put)
							continue
						}
						before := followerStoredState(t, rig, issue, ask, root)
						response := dispatchRequest(t, rig.handler, http.MethodPut, path, nil, writer.login)
						if response.Code != http.StatusBadRequest || responseCode(t, response) != "FOLLOWER_INPUT" {
							t.Errorf("PUT %s: %d %s, want 400 FOLLOWER_INPUT", path, response.Code, response.Body)
						}
						if refusal != "" && response.Body.String() != refusal {
							t.Errorf("PUT %s answers %s, and another unseen id %s", path, response.Body, refusal)
						}
						refusal = response.Body.String()
						if after := followerStoredState(t, rig, issue, ask, root); after != before {
							t.Errorf("the refused PUT %s changed follower rows, events, sessions, nodes or tuples", path)
						}
					}
					listed := dispatchRequest(t, rig.handler, http.MethodGet, surface.list, nil, brokerTestPerson)
					requireTaken(t, "list the followers", listed, http.StatusOK)
					for _, session := range everySeenSession {
						if follows := strings.Contains(listed.Body.String(), `"session_id":"`+session+`"`); follows != slices.Contains(taken, session) {
							t.Errorf("%s lists %s %t, want %t: %s", surface.list, session, follows, !follows, listed.Body)
						}
					}
				}
			})
		}
	}
}

func TestAKeyedFollowerWriteRefusesAHiddenAndAnUnknownSessionAlike(t *testing.T) {
	t.Parallel()
	for _, writer := range followerReaders {
		t.Run(writer.login, func(t *testing.T) {
			t.Parallel()
			rig := newFollowerRig(t, writer)
			issue := rig.issue(t, brokerTestProject, "Keyed follower writes", nil)
			ask := createdID(t, rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{"question": "Ship?"}))
			root := createdID(t, rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "A thread."}))
			rig.changeFollowers(t, brokerTestPerson, http.MethodPut, "/api/v1/asks/"+ask, hiddenFollower)
			before := followerStoredState(t, rig, issue, ask, root)
			alike := strings.NewReplacer(unknownFollower, hiddenFollower)
			for _, row := range []struct {
				method, code string
				status       int
			}{
				{http.MethodPut, "FOLLOWER_INPUT", http.StatusBadRequest},
				{http.MethodDelete, "FOLLOWER_NOT_FOUND", http.StatusNotFound},
			} {
				for _, repeat := range []bool{false, true} {
					send := func(session string) *httptest.ResponseRecorder {
						response := keyedRequest(t, rig.handler, row.method, "/api/v2/asks/"+ask+"/followers/"+session, nil,
							writer.login, "refused-"+row.method+"-"+session)
						if response.Code != row.status || responseCode(t, response) != row.code || replayed(response) != repeat {
							t.Errorf("%s %s, repeat=%t: %d, replayed=%t, %s; want %d %s", row.method, session, repeat,
								response.Code, replayed(response), response.Body, row.status, row.code)
						}
						return response
					}
					if differences := answerDifferences(send(hiddenFollower), send(unknownFollower), alike); len(differences) > 0 {
						t.Errorf("%s, repeat=%t: the hidden session's answer differs from the unknown one's: %s", row.method, repeat, strings.Join(differences, "; "))
					}
				}
			}
			if after := followerStoredState(t, rig, issue, ask, root); after != before {
				t.Error("a refused keyed write changed follower rows, events, nodes or tuples")
			}
			for _, row := range []struct {
				method string
				status int
			}{{http.MethodPut, http.StatusOK}, {http.MethodDelete, http.StatusNoContent}} {
				requireTaken(t, row.method+" a visible session", keyedRequest(t, rig.handler, row.method, "/api/v2/asks/"+ask+"/followers/"+shownFollower, nil,
					writer.login, "taken-"+row.method), row.status)
			}
		})
	}
}

// TestAKeyedFollowRepeatFollowsWhatItsCallerSeesNow: the kept answer of a follow names the followed session. So once that
// session is hidden from the writer, the repeat answers as a new follow of it does, and writes nothing.
func TestAKeyedFollowRepeatFollowsWhatItsCallerSeesNow(t *testing.T) {
	t.Parallel()
	for _, writer := range followerReaders {
		t.Run(writer.login, func(t *testing.T) {
			t.Parallel()
			rig := newFollowerRig(t, writer)
			issue := rig.issue(t, brokerTestProject, "Follows repeated under their keys", nil)
			ask := createdID(t, rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{"question": "Ship?"}))
			root := createdID(t, rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "A thread."}))
			follow := func(session, key string) *httptest.ResponseRecorder {
				return keyedRequest(t, rig.handler, http.MethodPut, "/api/v2/asks/"+ask+"/followers/"+session, nil, writer.login, key+session)
			}
			requireKept := func(when, session string, first map[string]any) {
				t.Helper()
				repeat := follow(session, "first-")
				requireTaken(t, when+", repeat the follow of "+session, repeat, http.StatusOK)
				if got := followOf(t, repeat); !replayed(repeat) || !reflect.DeepEqual(got, first) {
					t.Errorf("%s, the repeat answers %v, replayed=%t, want the kept %v", when, got, replayed(repeat), first)
				}
			}
			seedMember(t, rig.database, rig.deps, writer.login, writer.kind, privateTestProject)
			first := map[string]map[string]any{}
			for _, session := range []string{hiddenFollower, shownFollower} {
				response := follow(session, "first-")
				requireTaken(t, "follow "+session+" while it is visible", response, http.StatusOK)
				first[session] = followOf(t, response)
				requireKept("while it is visible", session, first[session])
			}

			accessWrite(t, rig.database, "take the writer off the private project", func(tx pgx.Tx) error {
				_, _, err := access.RemovePrincipal(t.Context(), tx, rig.deps.Events, privateTestProject,
					access.PrincipalPerson, writer.login, model.Actor{Kind: "user", ID: brokerTestPerson})
				return err
			})
			before := followerStoredState(t, rig, issue, ask, root)
			anew := follow(hiddenFollower, "anew-")
			if anew.Code != http.StatusBadRequest || responseCode(t, anew) != "FOLLOWER_INPUT" {
				t.Fatalf("a new follow of the hidden session: %d %s, want 400 FOLLOWER_INPUT", anew.Code, anew.Body)
			}
			if differences := answerDifferences(follow(hiddenFollower, "first-"), anew, strings.NewReplacer("anew-", "first-")); len(differences) > 0 {
				t.Errorf("the repeat for the hidden session differs from a new follow: %s", strings.Join(differences, "; "))
			}
			requireKept("while the other one is hidden", shownFollower, first[shownFollower])
			if after := followerStoredState(t, rig, issue, ask, root); after != before {
				t.Error("a repeat changed follower rows, events, sessions, nodes or tuples")
			}

			seedMember(t, rig.database, rig.deps, writer.login, writer.kind, privateTestProject)
			requireKept("once it is visible again", hiddenFollower, first[hiddenFollower])
		})
	}
}

func TestAFollowerAddWaitsForASilentListener(t *testing.T) {
	t.Parallel()
	var silent atomic.Bool
	silent.Store(true)
	rig := newSeenSessionsRig(t, nil, func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/v1/sessions" || !silent.Load() {
			return false
		}
		http.Error(w, "listener restarting", http.StatusServiceUnavailable)
		return true
	})
	rig.served.rosters.ttl, rig.served.rosters.silenceTTL = pastTheRun, pastTheRun
	rig.makePrivate(t)
	requireTaken(t, "store the listener's silence", dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/agents", nil, brokerTestPerson), http.StatusServiceUnavailable)
	issue := rig.issue(t, brokerTestProject, "A silent listener", nil)
	ask := createdID(t, rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{"question": "Ship?"}))
	root := createdID(t, rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "A thread."}))
	add := func(session string) *httptest.ResponseRecorder {
		return keyedRequest(t, rig.handler, http.MethodPut, "/api/v2/asks/"+ask+"/followers/"+session, nil, followerReaders[0].login, "silent-"+session)
	}
	before := followerStoredState(t, rig, issue, ask, root)
	var refusal string
	for _, session := range []string{seenLiveOnly, seenHiddenLive, seenNever} {
		response := add(session)
		if response.Code != http.StatusServiceUnavailable || responseCode(t, response) != "ENVOY_UNAVAILABLE" {
			t.Errorf("add %s while the listener is silent: %d %s, want 503 ENVOY_UNAVAILABLE", session, response.Code, response.Body)
		}
		if refusal != "" && response.Body.String() != refusal {
			t.Errorf("the silent listener's answer for %s is %s, and for another id %s", session, response.Body, refusal)
		}
		refusal = response.Body.String()
	}
	if after := followerStoredState(t, rig, issue, ask, root); after != before {
		t.Error("an add that could not be judged changed follower rows, events, nodes or tuples")
	}
	requireTaken(t, "add a stored session while the listener is silent", add(seenPlaced), http.StatusOK)
	silent.Store(false)
	expireStoredRoster(t, rig.served)
	requireTaken(t, "add the live session again under its key", add(seenLiveOnly), http.StatusOK)
	if rows := countRows(t, rig.database, `select count(*) from ask_followers where ask_id = $1::uuid and session_id = $2`, ask, seenLiveOnly); rows != 1 {
		t.Errorf("the follow that was sent again after the outage left %d rows, want 1", rows)
	}
	listed := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/asks/"+ask+"/followers", nil, followerReaders[0].login)
	requireTaken(t, "list the followers after the outage", listed, http.StatusOK)
	if !strings.Contains(listed.Body.String(), `"session_id":"`+seenLiveOnly+`"`) {
		t.Errorf("after the outage the reader's followers are %s, want the live session among them", listed.Body)
	}
	for _, session := range []string{seenHiddenLive, seenNever} {
		requireTaken(t, "add "+session+" again under its key", add(session), http.StatusBadRequest)
	}

	inside := func() *httptest.ResponseRecorder {
		return keyedRequest(t, rig.handler, http.MethodPut, "/api/v2/asks/"+ask+"/followers/"+seenLiveOnly, nil, brokerTestPerson, "silent-inside")
	}
	requireTaken(t, "add the live session as one who sees every project", inside(), http.StatusOK)
	silent.Store(true)
	expireStoredRoster(t, rig.served)
	if repeat := add(seenLiveOnly); repeat.Code != http.StatusServiceUnavailable || responseCode(t, repeat) != "ENVOY_UNAVAILABLE" {
		t.Errorf("the outsider's repeat while the listener is silent again: %d %s, want 503 ENVOY_UNAVAILABLE", repeat.Code, repeat.Body)
	}
	if repeat := inside(); repeat.Code != http.StatusOK || !replayed(repeat) {
		t.Errorf("the repeat of one who sees every project: %d %s, replayed=%t, want the kept 200", repeat.Code, repeat.Body, replayed(repeat))
	}
	silent.Store(false)
	expireStoredRoster(t, rig.served)
	if repeat := add(seenLiveOnly); repeat.Code != http.StatusOK || !replayed(repeat) {
		t.Errorf("the outsider's repeat once the listener answers: %d %s, replayed=%t, want the kept 200", repeat.Code, repeat.Body, replayed(repeat))
	}
}

// TestAReplyMakesItsAgentFollowOnlyForThoseWhoSeeIt: a reply in a question's thread makes its agent a follower, with no
// request that names it. A hidden agent that replied is in no answer of a reader outside its project, the answer to that
// reader's own reply included. The visible agent beside it is in each list.
func TestAReplyMakesItsAgentFollowOnlyForThoseWhoSeeIt(t *testing.T) {
	t.Parallel()
	for _, reader := range followerReaders {
		t.Run(reader.login, func(t *testing.T) {
			t.Parallel()
			rig := newFollowerRig(t, reader)
			for session, project := range map[string]string{hiddenFollower: privateTestProject, shownFollower: brokerTestProject} {
				answer := liveNamedToken(rig.caller.jkt)
				answer.Session, answer.Projects = session, []string{project}
				rig.broker.Says("a-token-of-"+session, answer)
			}
			issue := rig.issue(t, brokerTestProject, "A question that agents answer", nil)
			ask := createdID(t, rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{"question": "Which day do we ship?"}))
			at := "/api/v1/issues/" + issue + "/comments"
			for _, session := range []string{hiddenFollower, shownFollower} {
				requireTaken(t, "reply as "+session, rig.send(t, "a-token-of-"+session, http.MethodPost, at,
					map[string]any{"ask_id": ask, "body": "An agent's reply."}), http.StatusCreated)
			}
			own := dispatchRequest(t, rig.handler, http.MethodPost, at, map[string]any{"ask_id": ask, "body": "The reader's own reply."}, reader.login)
			requireTaken(t, "reply as the reader", own, http.StatusCreated)
			if strings.Contains(own.Body.String(), hiddenFollower) {
				t.Errorf("the answer to the reader's own reply names the hidden agent: %s", own.Body)
			}
			for _, path := range []string{
				"/api/v1/asks/" + ask, "/api/v1/asks/" + ask + "/followers", "/api/v2/asks/" + ask + "?include=thread",
				"/api/v1/references?kind=followed_by&from=dispatch://" + issue + "/ask/" + ask,
				"/api/v1/issues/" + issue + "/events", "/api/v2/issues/" + issue + "/events?limit=200",
			} {
				for _, login := range []string{reader.login, brokerTestPerson} {
					response := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, login)
					requireTaken(t, "GET "+path+" as "+login, response, http.StatusOK)
					body := response.Body.String()
					if named := strings.Contains(body, hiddenFollower); named != (login == brokerTestPerson) {
						t.Errorf("%s names the hidden agent to %s: %t, want %t: %s", path, login, named, !named, body)
					}
					if !strings.Contains(body, shownFollower) {
						t.Errorf("%s does not name the visible agent to %s: %s", path, login, body)
					}
				}
			}
		})
	}
}

func TestAFollowerWriteThatNeverTurnsOnTheSessionShowsNothingOfIt(t *testing.T) {
	t.Parallel()
	rig := newFollowerRig(t, followerReaders[0])
	issue := rig.issue(t, brokerTestProject, "Refusals ahead of the session", nil)
	ask := createdID(t, rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{"question": "Ship?"}))
	root := createdID(t, rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "A thread."}))
	reply := createdID(t, rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"ask_id": ask, "body": "A reply in the ask's thread."}))
	person := func(method, path string) *httptest.ResponseRecorder {
		return dispatchRequest(t, rig.handler, method, path, nil, followerReaders[0].login)
	}
	anotherSession := func(method, path string) *httptest.ResponseRecorder {
		return rig.send(t, scopedToken, method, path, map[string]any{})
	}
	for _, row := range []struct {
		name, base, code string
		status           int
		send             func(method, path string) *httptest.ResponseRecorder
	}{
		{"a comment in an ask's thread", "/api/v1/comments/" + reply, "ASK_THREAD", http.StatusConflict, person},
		{"a session acting for another on /api/v1's ask", "/api/v1/asks/" + ask, "FOLLOWER_FORBIDDEN", http.StatusForbidden, anotherSession},
		{"a session acting for another on /api/v2's ask", "/api/v2/asks/" + ask, "FOLLOWER_FORBIDDEN", http.StatusForbidden, anotherSession},
		{"a session acting for another on a thread", "/api/v1/comments/" + root, "FOLLOWER_FORBIDDEN", http.StatusForbidden, anotherSession},
	} {
		for _, method := range []string{http.MethodPut, http.MethodDelete} {
			var first *httptest.ResponseRecorder
			for _, session := range []string{shownFollower, hiddenFollower, unknownFollower} {
				response := row.send(method, row.base+"/followers/"+session)
				if response.Code != row.status || responseCode(t, response) != row.code {
					t.Errorf("%s, %s %s: %d %s, want %d %s", row.name, method, session, response.Code, response.Body, row.status, row.code)
				}
				if first == nil {
					first = response
				} else if differences := answerDifferences(response, first, strings.NewReplacer(shownFollower, session)); len(differences) > 0 {
					t.Errorf("%s, %s %s: the answer tells the session apart: %s", row.name, method, session, strings.Join(differences, "; "))
				}
			}
		}
	}
}

func TestFollowerMutationKeepsVisibleAndSelfCompatibility(t *testing.T) {
	t.Parallel()
	for _, private := range []bool{false, true} {
		t.Run(fmt.Sprintf("private=%t", private), func(t *testing.T) {
			t.Parallel()
			queries := &followerQueries{}
			rig := newPrivateProjectRig(t, testServerOptions{lifetime: t.Context(), tracer: queries})
			seedMember(t, rig.database, rig.deps, followerReaders[0].login, "full", "")
			seedExec(t, rig.database, "visible and self sessions", `insert into agent_sessions (id, project_key, placed_by_broker, person)
				values ($1, $2, true, $3), ($4, $5, true, $3)`, shownFollower, brokerTestProject, brokerTestPerson, hiddenFollower, privateTestProject)
			if private {
				rig.makePrivate(t)
			}
			issue := rig.issue(t, brokerTestProject, "Accepted follower writes", nil)
			ask := createdID(t, rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{"question": "Ship?"}))
			root := createdID(t, rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "A thread."}))
			targets := []string{shownFollower}
			if !private {
				targets = append(targets, hiddenFollower)
			}
			for _, surface := range []struct {
				base, list string
				put        int
			}{
				{"/api/v1/asks/" + ask, "/api/v1/asks/" + ask + "/followers", http.StatusNoContent},
				{"/api/v2/asks/" + ask, "/api/v2/asks/" + ask + "?include=thread", http.StatusOK},
				{"/api/v1/comments/" + root, "/api/v2/comments/" + root + "/followers", http.StatusNoContent},
			} {
				for _, session := range targets {
					path := surface.base + "/followers/" + session
					queries.take()
					first := dispatchRequest(t, rig.handler, http.MethodPut, path, nil, followerReaders[0].login)
					requireTaken(t, "add a visible follower", first, surface.put)
					before := followerStoredState(t, rig, issue, ask, root)
					again := dispatchRequest(t, rig.handler, http.MethodPut, path, nil, followerReaders[0].login)
					requireTaken(t, "repeat the follow", again, surface.put)
					if again.Code != first.Code || !reflect.DeepEqual(followOf(t, again), followOf(t, first)) {
						t.Errorf("repeat changed the follow, including since: %s versus %s", again.Body, first.Body)
					}
					if after := followerStoredState(t, rig, issue, ask, root); after != before {
						t.Error("repeat changed follower rows, events, nodes or tuples")
					}
					if reads := queries.take(); !private && reads != 0 {
						t.Errorf("an every-row writer read follower visibility %d times, want none", reads)
					}
				}
				listed := dispatchRequest(t, rig.handler, http.MethodGet, surface.list, nil, followerReaders[0].login)
				requireTaken(t, "read the accepted followers", listed, http.StatusOK)
				for _, session := range targets {
					if !strings.Contains(listed.Body.String(), `"session_id":"`+session+`"`) {
						t.Errorf("accepted follower %s missing: %s", session, listed.Body)
					}
					requireTaken(t, "remove the accepted follower", dispatchRequest(t, rig.handler, http.MethodDelete,
						surface.base+"/followers/"+session, nil, followerReaders[0].login), http.StatusNoContent)
				}
				const selfToken = "a-credential-proving-the-following-session"
				answer := liveNamedToken(rig.caller.jkt)
				answer.Session = hiddenFollower
				rig.broker.Says(selfToken, answer)
				self := surface.base + "/followers/" + hiddenFollower
				requireTaken(t, "the proven session follows itself", rig.send(t, selfToken, http.MethodPut, self, map[string]any{}), surface.put)
				requireTaken(t, "the proven session unfollows itself", rig.send(t, selfToken, http.MethodDelete, self, map[string]any{}), http.StatusNoContent)
				if strings.Contains(surface.base, "/comments/") {
					requireTaken(t, "the proven session leaves a thread it does not follow", rig.send(t, selfToken, http.MethodDelete, self, map[string]any{}), http.StatusNoContent)
				}
			}
		})
	}
}

// TestFollowerBodyActorDoesNotProveAnUnseenSession holds that a stored session which the caller may
// not see stays refused where the request's body claims it, whether or not it already follows.
func TestFollowerBodyActorDoesNotProveAnUnseenSession(t *testing.T) {
	t.Parallel()
	for _, member := range followerReaders {
		t.Run(member.login, func(t *testing.T) {
			t.Parallel()
			rig := newFollowerRig(t, member)
			seedStoredSessions(t, rig.database, seenUnplaced)
			refused := []string{hiddenFollower}
			var lists []string
			if member.kind == "restricted" {
				refused = append(refused, seenUnplaced)
				lists = []string{member.project}
			}
			token := mintPersonalToken(t, rig.handler, member.login, "body-named follower", nil, lists...).Token
			issue := rig.issue(t, brokerTestProject, "Body-only follower identity", nil)
			ask := createdID(t, rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{"question": "Ship?"}))
			root := createdID(t, rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "A thread."}))
			for _, follows := range []bool{false, true} {
				if follows {
					rig.changeFollowers(t, brokerTestPerson, http.MethodPut, "/api/v1/asks/"+ask, refused...)
					rig.changeFollowers(t, brokerTestPerson, http.MethodPut, "/api/v1/comments/"+root, refused...)
				}
				for _, surface := range []struct {
					base string
					put  int
				}{
					{"/api/v1/asks/" + ask, http.StatusNoContent},
					{"/api/v2/asks/" + ask, http.StatusOK},
					{"/api/v1/comments/" + root, http.StatusNoContent},
				} {
					for _, session := range refused {
						body := map[string]any{"actor": model.Actor{Kind: "session", ID: session}}
						for _, row := range []struct {
							method, code string
							status       int
						}{
							{http.MethodPut, "FOLLOWER_INPUT", http.StatusBadRequest},
							{http.MethodDelete, "FOLLOWER_NOT_FOUND", http.StatusNotFound},
						} {
							before := followerStoredState(t, rig, issue, ask, root)
							response := agentRequest(t, rig.handler, row.method, surface.base+"/followers/"+session, body, token)
							if response.Code != row.status || responseCode(t, response) != row.code {
								t.Errorf("follows=%t, %s %s as the body's %s: %d %s, want %d %s", follows, row.method, surface.base, session,
									response.Code, response.Body, row.status, row.code)
							}
							if after := followerStoredState(t, rig, issue, ask, root); after != before {
								t.Errorf("follows=%t, %s %s as the body's %s changed follower rows, events, sessions, nodes or tuples", follows, row.method, surface.base, session)
							}
						}
					}
					body := map[string]any{"actor": model.Actor{Kind: "session", ID: shownFollower}}
					requireTaken(t, "a visible session that the body names follows itself", agentRequest(t, rig.handler, http.MethodPut,
						surface.base+"/followers/"+shownFollower, body, token), surface.put)
					requireTaken(t, "a visible session that the body names unfollows itself", agentRequest(t, rig.handler, http.MethodDelete,
						surface.base+"/followers/"+shownFollower, body, token), http.StatusNoContent)
				}
			}
		})
	}
}

// TestANewAgentFollowsItself: an agent that only the request's body names, and that has no stored row, is taken for each
// kind of member and without the listener. A limited member's token that lists one project places the agent there, and one
// that lists more places it nowhere, so it stays the member's own only where its history is complete.
func TestANewAgentFollowsItself(t *testing.T) {
	t.Parallel()
	full, limited := followerReaders[0], followerReaders[1]
	one, more := []string{brokerTestProject}, []string{brokerTestProject, secondPrivateProject}
	for _, private := range []bool{false, true} {
		for _, row := range []struct {
			member   followerReader
			lists    []string
			complete bool
		}{{full, nil, false}, {limited, one, false}, {limited, more, false}, {limited, more, true}} {
			t.Run(fmt.Sprintf("private=%t/%s/lists=%d/complete=%t", private, row.member.login, len(row.lists), row.complete), func(t *testing.T) {
				t.Parallel()
				rig := newSeenSessionsRig(t, nil, func(w http.ResponseWriter, r *http.Request) bool {
					if r.URL.Path != "/v1/sessions" {
						return false
					}
					http.Error(w, "listener restarting", http.StatusServiceUnavailable)
					return true
				})
				seedMember(t, rig.database, rig.deps, limited.login, limited.kind, secondPrivateProject)
				if private {
					rig.makePrivate(t)
				}
				if row.complete {
					storetest.CompleteSessionHistory(t, rig.database)
				}
				token := mintPersonalToken(t, rig.handler, row.member.login, "new agent", nil, row.lists...).Token
				issue := rig.issue(t, brokerTestProject, "A new agent's follows", nil)
				ask := createdID(t, rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{"question": "Ship?"}))
				root := createdID(t, rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "A thread."}))
				for index, surface := range []struct {
					base, list string
					put        int
				}{
					{"/api/v1/asks/" + ask, "/api/v1/asks/" + ask + "/followers", http.StatusNoContent},
					{"/api/v2/asks/" + ask, "/api/v2/asks/" + ask + "?include=thread", http.StatusOK},
					{"/api/v1/comments/" + root, "/api/v2/comments/" + root + "/followers", http.StatusNoContent},
				} {
					agent := fmt.Sprintf("new-agent-%d", index)
					if rows := countRows(t, rig.database, `select count(*) from agent_sessions where id = $1`, agent); rows != 0 {
						t.Fatalf("%s has %d stored rows before its first request, want none", agent, rows)
					}
					body := map[string]any{"actor": model.Actor{Kind: "session", ID: agent}}
					unfollowed, followedAgain := http.StatusNoContent, surface.put
					if row.member.kind == "restricted" && len(row.lists) > 1 && !row.complete {
						unfollowed, followedAgain = http.StatusNotFound, http.StatusBadRequest
					}
					for _, step := range []struct {
						what, method string
						status       int
					}{
						{"the first follow", http.MethodPut, surface.put},
						{"the unfollow", http.MethodDelete, unfollowed},
						{"the next follow", http.MethodPut, followedAgain},
					} {
						requireTaken(t, step.what+" of "+agent+" on "+surface.base,
							agentRequest(t, rig.handler, step.method, surface.base+"/followers/"+agent, body, token), step.status)
					}
					listed := dispatchRequest(t, rig.handler, http.MethodGet, surface.list, nil, brokerTestPerson)
					requireTaken(t, "list the followers", listed, http.StatusOK)
					if !strings.Contains(listed.Body.String(), `"session_id":"`+agent+`"`) {
						t.Errorf("%s leaves out the new agent %s: %s", surface.list, agent, listed.Body)
					}
				}
			})
		}
	}
}

func TestAFollowerReadDropsTheReadersEarlierFollow(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{lifetime: t.Context(), envoyURL: liveFollowerListener(t)})
	seedMember(t, rig.database, rig.deps, followerReaders[0].login, "full", "")
	seedExec(t, rig.database, "the later-hidden follower", `insert into agent_sessions (id, project_key, placed_by_broker, person)
		values ($1, $2, true, $3)`, hiddenFollower, privateTestProject, brokerTestPerson)
	issue := rig.issue(t, brokerTestProject, "Earlier reader-added follows", nil)
	ask := createdID(t, rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{"question": "Ship?"}))
	root := createdID(t, rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "A thread."}))
	for _, base := range []string{"/api/v1/asks/" + ask, "/api/v1/comments/" + root} {
		rig.changeFollowers(t, followerReaders[0].login, http.MethodPut, base, hiddenFollower)
		rig.followUnknown(t, followerReaders[0].login, base)
		rig.changeFollowers(t, followerReaders[0].login, http.MethodPut, base, liveFollower)
	}
	refs := "/api/v1/references?kind=followed_by&from=dispatch://" + issue + "/ask/" + ask
	beforeRefs := dispatchRequest(t, rig.handler, http.MethodGet, refs, nil, followerReaders[0].login)
	requireTaken(t, "read reference metadata while visible", beforeRefs, http.StatusOK)
	beforeEdges := decodeBody[struct {
		Edges []model.GraphEdge `json:"edges"`
	}](t, beforeRefs).Edges
	cut := cutAfterSettling(t, rig.database, func() { safeHorizon(t, rig.served) })
	rig.makePrivate(t)
	for _, path := range []string{
		"/api/v1/asks/" + ask, "/api/v1/asks/" + ask + "/followers", "/api/v2/asks/" + ask + "?include=thread",
		withAsOf(t, "/api/v1/asks/"+ask, cut),
		"/api/v1/comments/" + root + "/followers", "/api/v2/comments/" + root + "/followers", refs,
	} {
		response := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, followerReaders[0].login)
		requireTaken(t, "read after the session becomes hidden", response, http.StatusOK)
		body := response.Body.String()
		if strings.Contains(body, hiddenFollower) || strings.Contains(body, unknownFollower) || !strings.Contains(body, liveFollower) {
			t.Errorf("%s shows a follower that the reader's own list lacks, or loses the live one: %s", path, body)
		}
	}
	afterRefs := dispatchRequest(t, rig.handler, http.MethodGet, refs, nil, followerReaders[0].login)
	afterEdges := decodeBody[struct {
		Edges []model.GraphEdge `json:"edges"`
	}](t, afterRefs).Edges
	liveEdge := func(edges []model.GraphEdge) *model.GraphEdge {
		index := slices.IndexFunc(edges, func(edge model.GraphEdge) bool { return edge.Node.ID == liveFollower })
		if index < 0 {
			return nil
		}
		return &edges[index]
	}
	if before, after := liveEdge(beforeEdges), liveEdge(afterEdges); before == nil || after == nil || !reflect.DeepEqual(before, after) {
		t.Errorf("the reference metadata of a live follower changed: before=%+v after=%+v", before, after)
	}
	for _, base := range []string{"/api/v1/asks/" + ask, "/api/v1/comments/" + root} {
		rig.changeFollowers(t, brokerTestPerson, http.MethodDelete, base, hiddenFollower)
	}
	for _, row := range []struct {
		subject, prefix string
	}{
		{ask, "ask"}, {root, "thread"},
	} {
		want := []string{row.prefix + ".follower_added -", row.prefix + ".follower_added -", row.prefix + ".follower_added " + liveFollower, row.prefix + ".follower_removed -"}
		if got := rig.followerEvents(t, issue, followerReaders[0].login, row.subject); !slices.Equal(got, want) {
			t.Errorf("an old addition or another actor's removal retained an id that the reader's list lacks: got=%q want=%q", got, want)
		}
	}
}

func TestAPageReadsItsFollowersSessionsOnce(t *testing.T) {
	t.Parallel()
	queries := &followerQueries{}
	f := accessFixture{}
	f.handler, f.database, f.deps = newTestServer(t, testServerOptions{lifetime: t.Context(), tracer: queries})
	for _, login := range []string{accessOwner, accessFull} {
		seedMember(t, f.database, f.deps, login, "full", "")
	}
	issue := f.project(t, "SHOWN")
	f.project(t, "HIDDEN")
	seedExec(t, f.database, "a session of the hidden project", `insert into agent_sessions (id, project_key, placed_by_broker, person)
		values ($1, 'HIDDEN', true, $2)`, hiddenFollower, accessOwner)
	seedStoredSessions(t, f.database, unknownFollower)
	for index := range 3 {
		ask := createdID(t, f.send(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{"question": fmt.Sprintf("Question %d?", index)}, accessOwner))
		for _, session := range []string{hiddenFollower, unknownFollower} {
			requireTaken(t, "follow the question", f.send(t, http.MethodPut, "/api/v1/asks/"+ask+"/followers/"+session, nil, accessOwner), http.StatusNoContent)
		}
		requireTaken(t, "reply in the thread", f.send(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
			map[string]any{"ask_id": ask, "body": "Readable reply."}, accessOwner), http.StatusCreated)
	}
	forgetStoredSession(t, f.database, unknownFollower)
	requireReads := func(when string, sessions int) {
		t.Helper()
		for _, path := range []string{"/api/v1/issues/" + issue + "/asks?thread=1", "/api/v1/issues/" + issue + "/events"} {
			queries.take()
			response := f.send(t, http.MethodGet, path, nil, accessFull)
			requireTaken(t, path, response, http.StatusOK)
			if shown := strings.Contains(response.Body.String(), hiddenFollower); shown != (sessions == 0) {
				t.Errorf("%s: %s names the session %t: %s", when, path, shown, response.Body)
			}
			if got := queries.take(); got != sessions {
				t.Errorf("%s: %s reads the sessions %d times, want %d", when, path, got, sessions)
			}
		}
	}
	requireReads("a reader of every row", 0)
	f.makePrivate(t, "HIDDEN")
	requireReads("a reader outside the hidden project", 1)
}

type followerQueries struct {
	mu       sync.Mutex
	sessions int
}

func (queries *followerQueries) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if data.SQL == access.RosterSessionsSQL {
		queries.mu.Lock()
		queries.sessions++
		queries.mu.Unlock()
	}
	return ctx
}

func (*followerQueries) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (queries *followerQueries) take() int {
	queries.mu.Lock()
	defer queries.mu.Unlock()
	sessions := queries.sessions
	queries.sessions = 0
	return sessions
}
