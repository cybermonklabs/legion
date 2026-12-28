package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// TestAQuestionForARewriteIsReadByThoseWhoReadItsAskAndItsSession: Dispatch's question to the writer of an ask repeats
// the ask's words in the writer's conversation. While both projects are public every full member reads it, and once
// either one is private only its readers do.
func TestAQuestionForARewriteIsReadByThoseWhoReadItsAskAndItsSession(t *testing.T) {
	t.Parallel()
	const askProject, sessionProject = "RWD", "TALK"
	for _, test := range []struct {
		name, private, public string
		storedBefore          bool
	}{
		{name: "the ask is private", private: askProject, public: sessionProject},
		{name: "the session is private", private: sessionProject, public: askProject},
		{name: "the ask of a question from before this release is private", private: askProject, public: sessionProject, storedBefore: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			rig := newRewriteRig(t, []string{"btw"})
			for _, person := range []string{"alice", "bob"} {
				seedMember(t, rig.database, rig.served.deps, person, "full", "")
			}
			requireTaken(t, "create the session's project", dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/projects",
				map[string]any{"key": sessionProject, "name": sessionProject}, "alice"), http.StatusCreated)
			seedExec(t, rig.database, "the writer's session", `insert into agent_sessions (id, project_key, placed_by_broker) values ($1, $2, true)`,
				askWriter, sessionProject)
			since := eventHead(t, rig.database)
			ask := rig.ask("Does the heliotrope build ship before its test passes?")
			rig.rewrite(ask)
			question := rig.sideQuestionOf(ask)
			if test.storedBefore {
				storetest.AsReleased(t, rig.database)
				storetest.AsFilled(t, rig.database)
			}

			requireReaders := func(when string, readers map[string]bool) {
				t.Helper()
				createdIssue(t, "file the issue that ends the replay", dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues",
					map[string]any{"project": test.public, "title": "Filed " + when, "force": true}, "alice"))
				last := countRows(t, rig.database, `select max(id) from events where type = 'issue.created'`)
				for login, reads := range readers {
					requireSideQuestionRead(t, rig, login, question, since, last, reads)
				}
			}
			requireReaders("while both projects are public", map[string]bool{"alice": true, "bob": true})
			accessWrite(t, rig.database, "make "+test.private+" private", func(tx pgx.Tx) error {
				by := model.BrowserActor("alice")
				if _, _, err := access.SetOwner(t.Context(), tx, rig.served.deps.Events, test.private, "alice", by); err != nil {
					return err
				}
				_, _, err := access.SetVisibility(t.Context(), tx, rig.served.deps.Events, test.private, model.ProjectPrivate, by)
				return err
			})
			requireReaders("once "+test.private+" is private", map[string]bool{"alice": true, "bob": false})
		})
	}
}

// requireSideQuestionRead looks for the message on every surface that gives its words or its events to login.
func requireSideQuestionRead(t *testing.T, rig *rewriteRig, login, question string, since, last int64, reads bool) {
	t.Helper()
	get := func(path string) *httptest.ResponseRecorder {
		return dispatchRequest(t, rig.handler, http.MethodGet, path, nil, login)
	}
	for _, version := range []string{"/api/v1", "/api/v2"} {
		answer, missing := get(version+"/messages/"+question), get(version+"/messages/"+missingComment)
		if reads {
			if answer.Code != http.StatusOK || !strings.Contains(answer.Body.String(), "heliotrope") {
				t.Errorf("%s: GET %s/messages answers %d %s, want the question", login, version, answer.Code, answer.Body)
			}
		} else if want := strings.ReplaceAll(missing.Body.String(), missingComment, question); answer.Code != missing.Code || answer.Body.String() != want {
			t.Errorf("%s: GET %s/messages answers %d %s, want the answer for a message that does not exist, %d %s",
				login, version, answer.Code, answer.Body, missing.Code, want)
		}
	}
	for _, path := range []string{"/api/v1/agents/" + askWriter + "/messages", "/api/v2/agents/" + askWriter + "/messages"} {
		if answer := get(path); strings.Contains(answer.Body.String(), question) != reads {
			t.Errorf("%s: GET %s answers %d %s, want the question in it: %t", login, path, answer.Code, answer.Body, reads)
		}
	}
	if naming := replayedNaming(t, rig, login, question, since, last); (len(naming) != 0) != reads {
		t.Errorf("%s is replayed the events %s of the question, want any: %t", login, naming, reads)
	}
}

// replayedNaming is the events after since, up to last, that the live socket replays to login and that name the message.
func replayedNaming(t *testing.T, rig *rewriteRig, login, question string, since, last int64) []string {
	t.Helper()
	server := httptest.NewServer(rig.handler)
	testcleanup.Add(t, server.Close)
	client := openLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/live?web_build=rewrite-question-test", asUser(login)).
		servedBy(rig.database).read()
	if start := subscribeEventsStart(t, client, "events", &since); !start.ReplayComplete {
		t.Fatalf("the replay to %s left out events: %+v", login, start)
	}
	var naming []string
	for {
		arrived := horizontest.WaitInProcess(t, "an event of the feed", client.arrival(), rig.database)
		if arrived.ended {
			t.Fatalf("the socket ended before event %d: %v", last, arrived.err)
		}
		sent, ok := decodeSocketFrame(t, arrived.data).(LiveEventFrame)
		if !ok {
			t.Fatalf("the feed sent %s, want an event", arrived.data)
		}
		if strings.Contains(string(sent.Event), question) {
			naming = append(naming, string(sent.Event))
		}
		var event feedEvent
		if err := json.Unmarshal(sent.Event, &event); err != nil {
			t.Fatal(err)
		}
		if event.ID >= last {
			return naming
		}
	}
}
