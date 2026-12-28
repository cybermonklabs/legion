package api

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/testcleanup"
)

// A Legion role's name gives the project it works for, so an agent that the reader sees is listed without its role for a
// project that the reader does not see, and a filter by that role finds nothing.
func TestAnAgentIsListedWithoutItsRoleForAHiddenProject(t *testing.T) {
	t.Parallel()
	const (
		session    = "session-of-SEEN-0001"
		ownRole    = "a-role-of-no-project"
		seenRole   = "legion-seen-tester"
		hiddenRole = "legion-hidden-tester"
		noProject  = "legion-nosuch-tester"
	)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[{"session_id":"` + session + `","title":"seen","machine_id":"example-listener","roles":["` +
			ownRole + `","` + hiddenRole + `","` + seenRole + `","` + noProject + `"],"last_seen":200}]`))
	}))
	testcleanup.Add(t, listener.Close)
	f := sightFixtureOn(t, newBrokerTokenRigOn(t, testServerOptions{envoyURL: listener.URL}), func(f *sightFixture) {
		seedExec(t, f.rig.database, "place the session in SEEN", `insert into session_projects (session_id, project_key) values ($1, $2)`, session, sightSeen)
	})
	type agent struct {
		SessionID string   `json:"session_id"`
		Roles     []string `json:"roles"`
	}
	read := func(t *testing.T, path, login string) []agent {
		t.Helper()
		response := dispatchRequest(t, f.rig.handler, http.MethodGet, path, nil, login)
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s as %s: %d %s", path, login, response.Code, response.Body)
		}
		if path == "/api/v1/agents" {
			return decodeBody[[]agent](t, response)
		}
		return decodeBody[page[agent]](t, response).Items
	}
	every := []string{ownRole, hiddenRole, seenRole, noProject}
	visible := []string{ownRole, seenRole, noProject}
	for _, version := range []string{"v1", "v2"} {
		for _, path := range []string{"/agents", "/agents/states?id=" + session, "/agents/states?role=" + seenRole} {
			for login, want := range map[string][]string{sightControl: every, sightOutsider: visible} {
				agents := read(t, "/api/"+version+path, login)
				if len(agents) != 1 || agents[0].SessionID != session || !slices.Equal(agents[0].Roles, want) {
					t.Errorf("GET /api/%s%s as %s lists %+v, want %s with the roles %q", version, path, login, agents, session, want)
				}
			}
		}
		byHidden := "/api/" + version + "/agents/states?role=" + hiddenRole
		if agents := read(t, byHidden, sightControl); len(agents) != 1 {
			t.Errorf("GET %s as %s lists %+v, want the agent that holds the role", byHidden, sightControl, agents)
		}
		if agents := read(t, byHidden, sightOutsider); len(agents) != 0 {
			t.Errorf("GET %s as %s lists %+v, want none, as for a role that nobody holds", byHidden, sightOutsider, agents)
		}
	}
}
