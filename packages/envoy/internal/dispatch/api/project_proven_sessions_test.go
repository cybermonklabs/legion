// project_proven_sessions_test.go holds the behavior tests of a project's proven-sessions setting
// (project_proven_sessions.go, R2 of INFRA-4764): a new project has it off, any credential that may
// write the project turns it on, only a person turns it off, and the project.updated event a
// gated-steps publication appends carries the setting as the row stores it. It also holds that the
// project.updated event of a proven-sessions PUT and of a gated-steps publication carries the
// project's default repository as the row holds it when the write commits.
package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type provenSessionsRow struct {
	Key            string `json:"key"`
	ProvenSessions *bool  `json:"proven_sessions"`
}

func answeredProvenSessions(t *testing.T, what string, status int, response *httptest.ResponseRecorder) bool {
	t.Helper()
	if response.Code != status {
		t.Fatalf("%s: status=%d body=%s, want %d", what, response.Code, response.Body.String(), status)
	}
	row := decodeBody[provenSessionsRow](t, response)
	if row.ProvenSessions == nil {
		t.Fatalf("%s answers no proven_sessions: %s", what, response.Body.String())
	}
	return *row.ProvenSessions
}

func listedProvenSessions(t *testing.T, handler http.Handler, project string) bool {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/projects", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("list projects: status=%d body=%s", response.Code, response.Body.String())
	}
	for _, row := range decodeBody[[]provenSessionsRow](t, response) {
		if row.Key != project {
			continue
		}
		if row.ProvenSessions == nil {
			t.Fatalf("GET /api/v1/projects lists %s with no proven_sessions: %s", project, response.Body.String())
		}
		return *row.ProvenSessions
	}
	t.Fatalf("project %s is not in the list: %s", project, response.Body.String())
	return false
}

type projectUpdate struct {
	actor          model.Actor
	gatedSteps     []string
	provenSessions *bool
	defaultRepo    *string
}

func latestProjectUpdate(t *testing.T, database *store.Store, project string) projectUpdate {
	t.Helper()
	var actor, payload []byte
	if err := database.Pool.QueryRow(context.Background(), `
		select actor, payload from events where project_key = $1 and type = 'project.updated'
		order by id desc limit 1
	`, project).Scan(&actor, &payload); err != nil {
		t.Fatalf("read the last project.updated event of %s: %v", project, err)
	}
	var update projectUpdate
	if err := json.Unmarshal(actor, &update.actor); err != nil {
		t.Fatalf("decode the actor %s of %s's project.updated event: %v", actor, project, err)
	}
	var row struct {
		GatedSteps     []string `json:"gated_steps"`
		ProvenSessions *bool    `json:"proven_sessions"`
		DefaultRepo    *string  `json:"default_repo"`
	}
	if err := json.Unmarshal(payload, &row); err != nil {
		t.Fatalf("decode the payload %s of %s's project.updated event: %v", payload, project, err)
	}
	update.gatedSteps, update.provenSessions, update.defaultRepo = row.GatedSteps, row.ProvenSessions, row.DefaultRepo
	return update
}

// TestSpecWriteProvenSessionsSettingStartsOffAndEveryWriteNeedsSettings: a new project answers
// proven_sessions false on its create and on GET /api/v1/projects. Turning the setting on and
// turning it off are both writes of a setting, so each needs the settings scope: the shared token,
// a personal token holding person alone, and broker tokens scoped to the project or to another,
// none of which holds it, are 403 OAUTH_SCOPE_REQUIRED naming settings and change nothing. A
// personal token holding settings alone turns the setting on and its event names the session it
// acts as; a second PUT changes nothing and appends nothing. A personal token holding person and
// settings turns it off, and its event names the person.
func TestSpecWriteProvenSessionsSettingStartsOffAndEveryWriteNeedsSettings(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRig(t)
	const project, writer = "PROVEN", "ses-turns-proven-sessions-on"
	path := "/api/v1/projects/" + project + "/proven-sessions"
	created := rig.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": "Proven sessions"})
	if answeredProvenSessions(t, "a person's create of "+project, http.StatusCreated, created) {
		t.Errorf("the create of %s answers proven_sessions true, want false", project)
	}
	requireSetting := func(t *testing.T, what string, want bool, updates int) {
		t.Helper()
		if listed := listedProvenSessions(t, rig.handler, project); listed != want {
			t.Errorf("%s: GET /api/v1/projects lists %s with proven_sessions %t, want %t", what, project, listed, want)
		}
		if count := projectUpdates(t, rig.database, project); count != updates {
			t.Errorf("%s: %s holds %d project.updated events, want %d", what, project, count, updates)
		}
	}
	requireWriter := func(t *testing.T, what string, recorded model.Actor, want bool) {
		t.Helper()
		update := latestProjectUpdate(t, rig.database, project)
		if update.actor.Kind != recorded.Kind || update.actor.ID != recorded.ID || update.actor.Proven != recorded.Proven {
			t.Errorf("%s: the project.updated event records %s:%s proven=%t, want %s:%s proven=%t", what,
				update.actor.Kind, update.actor.ID, update.actor.Proven, recorded.Kind, recorded.ID, recorded.Proven)
		}
		if update.provenSessions == nil || *update.provenSessions != want {
			t.Errorf("%s: the project.updated event carries proven_sessions %v, want %t", what, update.provenSessions, want)
		}
	}
	requireRefused := func(t *testing.T, what string, response *httptest.ResponseRecorder) {
		t.Helper()
		if code, _ := refusalOf(t, response); response.Code != http.StatusForbidden || code != apicode.OAuthScopeRequired.V1Name() ||
			response.Header().Get("WWW-Authenticate") != insufficientScopeChallenge(model.ScopeSettings) {
			t.Errorf("%s: status=%d body=%s, want 403 %s naming settings", what, response.Code, response.Body.String(), apicode.OAuthScopeRequired.V1Name())
		}
	}
	requireSetting(t, "a new project", false, 0)

	caller := newBrokerCaller(t)
	const own, other = "a-token-scoped-to-the-project", "a-token-scoped-to-another-project"
	for token, scoped := range map[string]string{own: project, other: "OTHER"} {
		says := liveNamedToken(caller.jkt)
		says.Projects = []string{scoped}
		rig.broker.Says(token, says)
	}
	personOnly := mintPersonalToken(t, rig.handler, brokerTestPerson, "a person-scoped token", []string{model.ScopePerson}).Token
	actor := map[string]any{"actor": map[string]any{"kind": "session", "id": writer}}
	for what, send := range map[string]func(t *testing.T) *httptest.ResponseRecorder{
		"the shared token's PUT": func(t *testing.T) *httptest.ResponseRecorder {
			return rig.serve(brokerRequest(t, http.MethodPut, path, actor, "Bearer agent-token", ""))
		},
		"the person-scoped token's PUT": func(t *testing.T) *httptest.ResponseRecorder {
			return rig.serve(brokerRequest(t, http.MethodPut, path, nil, "Bearer "+personOnly, ""))
		},
		"the PUT of a broker token scoped to OTHER": func(t *testing.T) *httptest.ResponseRecorder {
			return rig.serve(caller.presenting(t, http.MethodPut, path, other, nil))
		},
		"the PUT of a broker token scoped to " + project: func(t *testing.T) *httptest.ResponseRecorder {
			return rig.serve(caller.presenting(t, http.MethodPut, path, own, nil))
		},
	} {
		requireRefused(t, what, send(t))
		requireSetting(t, "after "+what, false, 0)
	}

	settingsOnly := mintPersonalToken(t, rig.handler, brokerTestPerson, "a settings-scoped token", []string{model.ScopeSettings}).Token
	turnOn := func(t *testing.T) *httptest.ResponseRecorder {
		return rig.serve(brokerRequest(t, http.MethodPut, path, actor, "Bearer "+settingsOnly, ""))
	}
	if !answeredProvenSessions(t, "the settings-scoped token's PUT", http.StatusOK, turnOn(t)) {
		t.Errorf("the settings-scoped token's PUT answers proven_sessions false, want true")
	}
	requireSetting(t, "after the settings-scoped token's PUT", true, 1)
	requireWriter(t, "the settings-scoped token's PUT", model.Actor{Kind: "session", ID: writer}, true)
	if !answeredProvenSessions(t, "the settings-scoped token's second PUT", http.StatusOK, turnOn(t)) {
		t.Errorf("the settings-scoped token's second PUT answers proven_sessions false, want true")
	}
	requireSetting(t, "after the settings-scoped token's second PUT", true, 1)

	for what, send := range map[string]func(t *testing.T) *httptest.ResponseRecorder{
		"the shared token's DELETE": func(t *testing.T) *httptest.ResponseRecorder {
			return rig.serve(brokerRequest(t, http.MethodDelete, path, nil, "Bearer agent-token", ""))
		},
		"the person-scoped token's DELETE": func(t *testing.T) *httptest.ResponseRecorder {
			return rig.serve(brokerRequest(t, http.MethodDelete, path, nil, "Bearer "+personOnly, ""))
		},
		"the DELETE of a broker token scoped to " + project: func(t *testing.T) *httptest.ResponseRecorder {
			return rig.serve(caller.presenting(t, http.MethodDelete, path, own, nil))
		},
	} {
		requireRefused(t, what, send(t))
		requireSetting(t, "after "+what, true, 1)
	}

	personal := mintPersonalToken(t, rig.handler, brokerTestPerson, "a person's settings token", []string{model.ScopePerson, model.ScopeSettings}).Token
	turnOff := rig.serve(brokerRequest(t, http.MethodDelete, path, nil, "Bearer "+personal, ""))
	if answeredProvenSessions(t, "the person's settings token's DELETE", http.StatusOK, turnOff) {
		t.Errorf("the person's settings token's DELETE answers proven_sessions true, want false")
	}
	requireSetting(t, "after the person's settings token's DELETE", false, 2)
	requireWriter(t, "the person's settings token's DELETE", model.Actor{Kind: "user", ID: brokerTestPerson, Proven: true}, false)
}

// TestSpecWriteAGatedStepsEventCarriesTheStoredSetting: the project.updated event a gated-steps
// publication appends carries the project's proven_sessions as the row stores it: false before the
// setting is turned on, and true after it.
func TestSpecWriteAGatedStepsEventCarriesTheStoredSetting(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	const project = "PROVEN"
	createAdviceProject(t, handler, project)
	publishGatedSteps(t, handler, project, []string{model.GatedStepSpec})
	if update := latestProjectUpdate(t, database, project); update.provenSessions == nil || *update.provenSessions {
		t.Errorf("with the setting off, the gated-steps event carries proven_sessions %v, want false", update.provenSessions)
	}
	if on := dispatchRequest(t, handler, http.MethodPut, "/api/v1/projects/"+project+"/proven-sessions", nil, "alice"); on.Code != http.StatusOK {
		t.Fatalf("turn %s's setting on: status=%d body=%s", project, on.Code, on.Body.String())
	}
	steps := []string{model.GatedStepCriteria, model.GatedStepSpec}
	publishGatedSteps(t, handler, project, steps)
	update := latestProjectUpdate(t, database, project)
	if !slices.Equal(update.gatedSteps, steps) {
		t.Fatalf("the last project.updated event carries the gated steps %v, want the %v just published", update.gatedSteps, steps)
	}
	if update.provenSessions == nil || !*update.provenSessions {
		t.Errorf("with the setting on, the gated-steps event carries proven_sessions %v, want true", update.provenSessions)
	}
}

// TestAProjectUpdateCarriesTheDefaultRepositoryItsWriteLeft: the project.updated event of a
// proven-sessions PUT and of a gated-steps publication carries the project's default_repo as the
// row holds it when the write commits: the write reads the row under the project's owner lock,
// which every writer of the row takes first. Each write here waits on that lock, which the test
// holds while it sets the default repository; once the lock is released, the write's event names
// the repository set while it waited. The write runs on a connection of its own, so the wait
// watches its backend alone (storetest.WaitForQueuedBehind), and no other backend queued on the
// project's owner lock is taken for it.
func TestAProjectUpdateCarriesTheDefaultRepositoryItsWriteLeft(t *testing.T) {
	t.Parallel()
	for _, write := range []struct {
		name string
		body map[string]any
		path string
	}{
		{"a proven-sessions PUT", map[string]any{"actor": sessionActor()}, "/proven-sessions"},
		{"a gated-steps publication", map[string]any{"steps": []string{model.GatedStepSpec}, "actor": sessionActor()}, "/gated-steps"},
	} {
		t.Run(write.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			handler, database, deps := newTestServer(t, testServerOptions{})
			writer := personalTokenHolding(t, database, model.ScopeSettings)
			const project = "REPO"
			createAdviceProject(t, handler, project)

			holder, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the holder: %v", err)
			}
			defer func() { _ = holder.Rollback(ctx) }()
			if err := store.LockOwner(ctx, holder, store.ProjectOwner(project)); err != nil {
				t.Fatalf("hold %s's owner lock: %v", project, err)
			}
			writeHandler, writePID := oneConnectionHandler(t, deps)
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				answered <- agentRequest(t, writeHandler, http.MethodPut, "/api/v1/projects/"+project+write.path, write.body, writer)
			}()
			if early, answeredEarly := storetest.WaitForQueuedBehind(t, holder, writePID, answered); answeredEarly {
				t.Fatalf("%s answered %d %s while this test held %s's owner lock", write.name, early.Code, early.Body.String(), project)
			}
			if _, err := holder.Exec(ctx, `update projects set default_repo = 'acme/widgets' where key = $1`, project); err != nil {
				t.Fatalf("set %s's default repository: %v", project, err)
			}
			if err := holder.Commit(ctx); err != nil {
				t.Fatalf("release %s's owner lock: %v", project, err)
			}
			response := testwait.Receive(t, write.name+"'s answer once the owner lock was released", answered)
			if response.Code != http.StatusOK {
				t.Fatalf("%s: status=%d body=%s", write.name, response.Code, response.Body.String())
			}
			if update := latestProjectUpdate(t, database, project); update.defaultRepo == nil || *update.defaultRepo != "acme/widgets" {
				t.Errorf("%s's project.updated event carries default_repo %q, want acme/widgets, which the row held when it committed",
					write.name, deref(update.defaultRepo))
			}
		})
	}
}
