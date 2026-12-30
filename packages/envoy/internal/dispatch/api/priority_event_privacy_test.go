package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func sessionWaitsFor(t *testing.T, database *store.Store, session string) string {
	t.Helper()
	var cause string
	if err := database.Pool.QueryRow(t.Context(), `select coalesce(public.session_use_waits($1, 'uses', clock_timestamp()), '')`, session).Scan(&cause); err != nil {
		t.Fatal(err)
	}
	return cause
}

// walkOldEntries decides the stored entries anew for project, as the change of project to private does.
func walkOldEntries(t *testing.T, database *store.Store, project string) {
	t.Helper()
	var revision int64
	if err := database.Pool.QueryRow(t.Context(), `insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at)
		select $1, coalesce(max(revision), 0) + 1, 'preparing', 'alice', now() from project_privacy_preparations where project_key = $1
		returning revision`, project).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	since := time.Now()
	for progressed := true; progressed; {
		if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
			step, err := store.StepSessionUseWork(t.Context(), tx, project, revision, since, true)
			progressed = step.Progressed
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
}

// TestAPriorityByAnAgentReachesEveryFullMemberAtOnce: a priority belongs to the deployment, so neither the row nor its
// event waits for the uses of the agent that wrote it, or ever takes the private project that the agent worked for. The
// event leaves out the name of an agent that its reader may not see, and of no other.
func TestAPriorityByAnAgentReachesEveryFullMemberAtOnce(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{lifetime: t.Context()})
	const full, limited = "dave", "bob"
	seedMember(t, rig.database, rig.deps, full, "full", "")
	seedMember(t, rig.database, rig.deps, limited, "restricted", brokerTestProject)
	rig.makePrivate(t)
	endSessionUseTakeover(t, rig.database)

	agents := []struct {
		name, session string
		first         []string
		named         bool
	}{
		{"hidden", "0f000000-0000-4000-8000-000000000201", []string{privateTestProject}, false},
		{"shown", "0f000000-0000-4000-8000-000000000202", nil, true},
	}
	for _, agent := range agents {
		own := personScopedTokenAnswer(rig.caller.jkt)
		own.Session = agent.session
		rig.broker.Says("a-token-of-no-project-of-"+agent.name, own)
		first := own
		if agent.first != nil {
			first = liveNamedToken(rig.caller.jkt)
			first.Session, first.Projects = agent.session, agent.first
		}
		rig.broker.Says("the-first-token-of-"+agent.name, first)
		requireTaken(t, "the first use of the "+agent.name+" agent", rig.send(t, "the-first-token-of-"+agent.name, http.MethodGet, "/api/v1/whoami", nil), http.StatusOK)
	}

	server := httptest.NewServer(rig.handler)
	testcleanup.Add(t, server.Close)
	watching := map[string]*socketClient{}
	var before int64
	for _, person := range []string{full, limited} {
		watching[person] = dialEvents(t, server, rig.database, asUser(person))
		before = subscribeEvents(t, watching[person], "events", nil)
	}
	posted := 0
	for _, version := range []string{"v1", "v2"} {
		path := "/api/" + version + "/priorities"
		for _, agent := range agents {
			for credential, send := range map[string]func(body map[string]any) *httptest.ResponseRecorder{
				"shared": func(body map[string]any) *httptest.ResponseRecorder {
					return agentRequest(t, rig.handler, http.MethodPost, path, body, "agent-token")
				},
				"own": func(body map[string]any) *httptest.ResponseRecorder {
					return rig.send(t, "a-token-of-no-project-of-"+agent.name, http.MethodPost, path, body)
				},
			} {
				id := strings.Join([]string{agent.name, credential, version}, "-")
				if cause := sessionWaitsFor(t, rig.database, agent.session); cause == "" {
					t.Fatalf("the %s agent is judged before it posts", agent.name)
				}
				requireTaken(t, "the priority "+id, send(map[string]any{
					"id": id, "title": "Goal " + id, "actor": model.Actor{Kind: "session", ID: agent.session},
				}), http.StatusCreated)
				posted++
				read := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, full)
				requireTaken(t, "another full member reads the priorities at "+version, read, http.StatusOK)
				if body := read.Body.String(); !strings.Contains(body, `"`+id+`"`) || !agent.named && strings.Contains(body, agent.session) {
					t.Errorf("another full member reads %s, want the priority %s without an agent they may not see", body, id)
				}
				frame, _ := eventOfType(t, watching[full], "events", "priority.updated")
				var written struct {
					Payload model.PriorityEventPayload `json:"payload"`
				}
				if err := json.Unmarshal(frame.Event, &written); err != nil {
					t.Fatal(err)
				}
				if named := strings.Contains(string(frame.Event), agent.session); written.Payload.ID != id || named != agent.named {
					t.Errorf("another full member gets %s, want the event of %s, and the agent named: %t", frame.Event, id, agent.named)
				}
				if body := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, limited).Body.String(); strings.Contains(body, id) {
					t.Errorf("a limited member reads the priority %s at %s: %s", id, version, body)
				}
			}
		}
		refused := dispatchRequest(t, rig.handler, http.MethodPost, path, map[string]any{"id": "limited-" + version, "title": "A limited member's goal"}, limited)
		if refused.Code != http.StatusForbidden || responseCode(t, refused) != "RESTRICTED_MEMBER" {
			t.Errorf("a limited member writes a priority at %s: %d %s, want 403 RESTRICTED_MEMBER", version, refused.Code, refused.Body)
		}
	}
	if stored := countRows(t, rig.database, `select count(*) from priority_nodes where id like 'limited-%'`); stored != 0 {
		t.Errorf("the refused writes of a limited member stored %d priorities", stored)
	}
	marker := rig.issue(t, brokerTestProject, "The end of the priorities", nil)
	for _, event := range eventsUntilIssue(t, watching[limited], marker) {
		if strings.Contains(string(event), "priority.updated") {
			t.Errorf("a limited member gets the event of a priority: %s", event)
		}
	}

	hidden, shown := agents[0].session, agents[1].session
	requireStillOpen := func(moment string) {
		t.Helper()
		last := rig.issue(t, brokerTestProject, moment, nil)
		for person, want := range map[string]int{full: posted, limited: 0} {
			require := func(where, text string) {
				t.Helper()
				if found := strings.Count(text, `"type":"priority.updated"`); found != want || strings.Contains(text, hidden) || strings.Contains(text, shown) != (want != 0) {
					t.Errorf("%s, %s answers %s %d events of a priority, want %d that name the one agent alone that they may see: %s", moment, where, person, found, want, text)
				}
			}
			for _, path := range []string{"/api/v1/events/log", "/api/v2/events"} {
				read := dispatchRequest(t, rig.handler, http.MethodGet, fmt.Sprintf("%s?after=%d", path, before), nil, person)
				requireTaken(t, person+" reads the event log", read, http.StatusOK)
				require(path, read.Body.String())
			}
			resumed := dialEvents(t, server, rig.database, asUser(person))
			subscribeEvents(t, resumed, "events", &before)
			require("a socket that resumes", fmt.Sprintf("%s", eventsUntilIssue(t, resumed, last)))
		}
		for _, version := range []string{"v1", "v2"} {
			read := dispatchRequest(t, rig.handler, http.MethodGet, "/api/"+version+"/priorities", nil, full)
			requireTaken(t, "another full member reads the priorities at "+version, read, http.StatusOK)
			if body := read.Body.String(); strings.Count(body, `"title":"Goal `) != posted || strings.Contains(body, hidden) {
				t.Errorf("%s, another full member reads %s at %s, want %d priorities without the hidden agent", moment, body, version, posted)
			}
		}
	}
	sealSessionUses(t, rig.database, hidden, false)
	if cause := sessionWaitsFor(t, rig.database, hidden); cause != "" {
		t.Fatalf("the sealed agent still waits for %q", cause)
	}
	decideWaitingEntries(t, rig.database)
	walkOldEntries(t, rig.database, privateTestProject)
	requireStillOpen("Once the agent is judged")
	closeSessionUses(t, rig.database, hidden)
	decideWaitingEntries(t, rig.database)
	walkOldEntries(t, rig.database, privateTestProject)
	requireStillOpen("Once a restore closed the agent")
}
