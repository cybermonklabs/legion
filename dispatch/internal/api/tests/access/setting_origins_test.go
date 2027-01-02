//go:build testhooks

package access_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/access"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/routedrives"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/internal/contracts"
)

const settingsAgent = `{"kind":"session","id":"` + apitest.SightHiddenSession + `","project":"` + apitest.SightHidden + `","origin":{"session_title":"At work in HIDDEN"}}`

func TestASettingNamesAHiddenAgentWithoutItsOrigin(t *testing.T) {
	options := testserver.ArchitectureAppOptions(t, apitest.SpecSourceFake("acme/seen"))
	options.TestHooks = true
	rig := testserver.NewBrokerTokenRigOn(t, options)
	f := routedrives.SightFixtureOn(t, rig, func(*routedrives.SightFixture) {
		apitest.SeedExec(t, rig.Database, "SEEN's architecture source", `insert into architecture_sources (project_key, repo, branch, installation_id, created_by) values ($1, 'acme/seen', 'main', 7, $2)`, apitest.SightSeen, settingsAgent)
		apitest.SeedExec(t, rig.Database, "SEEN's Legion daemon", `insert into legion_settings (project, state_url, created_by) values ($1, 'https://daemon.example.com', $2)`, apitest.SightSeen, settingsAgent)
		apitest.SeedExec(t, rig.Database, "the delivery settings", `
			insert into delivery_settings (deploy_repo, deploy_workflow_path, production_job_names, pr_checks_workflow_path, population_authors, updated_by)
			values ('acme/seen', '.github/workflows/deploy.yaml', array['deploy'], '.github/workflows/ci.yaml', array['alice'], $1)`, settingsAgent)
	})
	hide := func() {
		apitest.AccessWrite(t, rig.Database, "make HIDDEN private again", func(tx pgx.Tx) error {
			_, _, err := access.SetVisibility(t.Context(), tx, rig.Deps.Events, apitest.SightHidden, model.ProjectPrivate, model.Actor{Kind: "user", ID: apitest.SightControl})
			return err
		})
	}
	save := func(login string) *httptest.ResponseRecorder {
		request := apitest.NewDispatchRequest(t, http.MethodPut, "/api/v2/projects/"+apitest.SightSeen+"/architecture-sources/acme/seen", map[string]string{"branch": "main"}, login)
		request.Header.Set(contracts.IdempotencyKeyHeader, "a-save-to-repeat")
		response := httptest.NewRecorder()
		rig.Handler.ServeHTTP(response, request)
		return response
	}
	read := func(target string) func(string) *httptest.ResponseRecorder {
		return func(login string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, target, nil, login)
		}
	}
	require := func(when, what, login string, send func(string) *httptest.ResponseRecorder, named, replayed bool) {
		t.Helper()
		response := send(login)
		answer := response.Body.String()
		if response.Code != http.StatusOK {
			t.Errorf("%s, %s as %s: %d %s", when, what, login, response.Code, answer)
			return
		}
		if got := response.Header().Get(contracts.IdempotencyReplayedHeader) != ""; got != replayed {
			t.Errorf("%s, %s as %s: replayed %t, want %t", when, what, login, got, replayed)
		}
		if !strings.Contains(answer, apitest.SightHiddenSession) {
			t.Errorf("%s, %s as %s leaves the agent's id out: %s", when, what, login, answer)
		}
		for _, part := range []string{"At work in HIDDEN", `"project":"` + apitest.SightHidden + `"`} {
			if got := strings.Contains(answer, part); got != named {
				t.Errorf("%s, %s as %s holds %s: %t, want %t: %s", when, what, login, part, got, named, answer)
			}
		}
	}
	reads := map[string]string{
		"the Legion setting of v1": "/api/v1/projects/" + apitest.SightSeen + "/legion/daemon",
		"the Legion setting of v2": "/api/v2/projects/" + apitest.SightSeen + "/legion/daemon",
		"the delivery settings v1": "/api/v1/settings/delivery",
		"the delivery settings v2": "/api/v2/settings/delivery",
	}
	for what, target := range reads {
		require("while HIDDEN is private", what, apitest.SightControl, read(target), true, false)
		require("while HIDDEN is private", what, apitest.SightOutsider, read(target), false, false)
	}
	f.HiddenNoLonger(t)
	require("while HIDDEN is public", "the first save", apitest.SightOutsider, save, true, false)
	require("while HIDDEN is public", "the repeated save", apitest.SightOutsider, save, true, true)
	hide()
	require("after HIDDEN is private again", "the repeated save", apitest.SightOutsider, save, false, true)
}
