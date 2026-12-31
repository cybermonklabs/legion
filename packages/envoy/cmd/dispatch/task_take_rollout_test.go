package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/cipheroauth"
	"github.com/cybermonklabs/legion/packages/envoy/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/ciphertoken/ciphertokentest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/routes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/peoplestore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const outsideTaskArchitectSessionSetting = "DISPATCH_REQUIRE_OUTSIDE_TASK_ARCHITECT_SESSION"

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	outsideTaskArchitectSessionSetting: func(t *testing.T) {
		refusedWith(t, map[string]string{outsideTaskArchitectSessionSetting: "yes"}, outsideTaskArchitectSessionSetting+`="yes"`)
	},
})

func TestOutsideTaskArchitectSessionRollout(t *testing.T) {
	t.Parallel()
	const origin = "http://dispatch.test"
	const architect = "session-current-architect"
	const login = "alice@example.test"
	const repo = "acme/source"
	const sourceProject, teamProject = "SOURCE", "TEAM"
	database := storetest.Open(t)
	people := peoplestore.NewPgPeopleStore(database.Pool, testSigningKey, nil)
	if err := people.Record(t.Context(), login); err != nil {
		t.Fatal(err)
	}
	broker := ciphertokentest.NewStubBroker(t)
	accountToken := writeFile(t, "outside-task-broker-account", "dispatch-account")
	mount := func(setting string) http.Handler {
		t.Helper()
		env := headerIdentityEnvironment(map[string]string{
			"DISPATCH_ADMINS":                           login,
			"DISPATCH_AGENT_SECRETS_URL":                broker.Server.URL,
			"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": accountToken,
		})
		if setting != "" {
			env[outsideTaskArchitectSessionSetting] = setting
		}
		boot, err := resolveBootConfig(envGetter(env))
		if err != nil {
			t.Fatal(err)
		}
		verifier, err := brokerTokenVerifier(boot, database, origin)
		if err != nil {
			t.Fatal(err)
		}
		return routerFor(t, boot, routes.AppContextOptions{ServerURL: origin, Store: database, People: people, BrokerTokens: verifier})
	}
	compat, enforce := mount(""), mount("on")
	daemon := func(project string) func(*http.Request) {
		caller := ciphertokentest.NewCaller(t)
		token := "test-daemon-" + project
		broker.Says(token, ciphertoken.Introspection{
			Active: true, Session: cipheroauth.LegionDaemonSessionPrefix + project, Person: login,
			ProjectScope: cipheroauth.ProjectScopeNamed, Projects: []string{project}, Scope: cipheroauth.ScopeLegionStatus,
			ExpiresAt: time.Now().Add(time.Hour).Unix(), ValidFor: new(int64(8)), ClientID: cipheroauth.ExchangeClientID,
			Thumbprint: caller.JKT(),
		})
		return func(r *http.Request) {
			signed := caller.Signed(t, r.Method, r.URL.String(), token)
			r.Header.Set("Authorization", signed.Header.Get("Authorization"))
			r.Header.Set("DPoP", signed.Header.Get("DPoP"))
		}
	}
	person := func(r *http.Request) { r.Header.Set("X-Dispatch-User", login) }
	sourceDaemon, teamDaemon := daemon(sourceProject), daemon(teamProject)
	call := func(handler http.Handler, who func(*http.Request), method, path, body string, status int) []byte {
		t.Helper()
		r := httptest.NewRequestWithContext(t.Context(), method, origin+path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		who(r)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, r)
		if response.Code != status {
			t.Fatalf("%s %s with %s: got HTTP %d %s, want %d", method, path, body, response.Code, response.Body.String(), status)
		}
		return response.Body.Bytes()
	}
	for _, project := range []string{sourceProject, teamProject} {
		call(enforce, person, http.MethodPost, "/api/v1/projects", fmt.Sprintf(`{"key":%q,"name":%q}`, project, project), http.StatusCreated)
	}
	issue := func(project, title string) string {
		t.Helper()
		body := fmt.Sprintf(`{"project":%q,"title":%q,"spec":"# Spec\n\nRollout fixture."}`, project, title)
		var created struct {
			Key string `json:"key"`
		}
		if err := json.Unmarshal(call(enforce, person, http.MethodPost, "/api/v1/issues", body, http.StatusCreated), &created); err != nil || created.Key == "" {
			t.Fatalf("create %s issue: key %q, error %v", project, created.Key, err)
		}
		return "/api/v2/issues/" + created.Key
	}
	source, team, unclaimed := issue(sourceProject, "Original work"), issue(teamProject, "Executing team"), issue(teamProject, "No native grant")
	call(enforce, person, http.MethodPut, "/api/v1/projects/"+sourceProject+"/default-repository", fmt.Sprintf(`{"repo":%q}`, repo), http.StatusOK)
	call(enforce, sourceDaemon, http.MethodPut, source+"/plans/"+uuid.NewString(),
		`{"source":"default","generation":1,"tasks":[{"id":"legacy","role":"implementer"},{"id":"compat-current","role":"implementer"},{"id":"strict-current","role":"implementer"}]}`, http.StatusOK)
	for _, path := range []string{team, unclaimed} {
		call(enforce, person, http.MethodPatch, path, `{"labels_add":["legion"],"status":"in_progress"}`, http.StatusOK)
		call(enforce, teamDaemon, http.MethodPut, path+"/role-holder-session-set",
			fmt.Sprintf(`{"holders":[{"role":"architect","session":%q}]}`, architect), http.StatusOK)
	}
	read := func(path string) workflowstore.TaskWorkflow {
		t.Helper()
		var state workflowstore.TaskWorkflow
		if err := json.Unmarshal(call(enforce, person, http.MethodGet, path+"/workflow", "", http.StatusOK), &state); err != nil || state.Issue == "" {
			t.Fatalf("read %s: issue %q, error %v", path, state.Issue, err)
		}
		return state
	}
	task := func(state workflowstore.TaskWorkflow, key string) workflowstore.TaskSlot {
		t.Helper()
		for _, slot := range state.Tasks {
			if slot.ID == key || slot.Key == key {
				return slot
			}
		}
		t.Fatalf("%s has no %s slot among %d current tasks", state.Issue, key, len(state.Tasks))
		return workflowstore.TaskSlot{}
	}
	teamRun := uuid.NewString()
	plan := read(team).PlanCustody
	if plan == nil || !plan.Ready || plan.Attempt != "" || plan.ReadinessRevision < 1 {
		t.Fatalf("executing team needs a ready native plan: %+v", plan)
	}
	call(enforce, teamDaemon, http.MethodPost, team+"/tasks/@plan/take",
		fmt.Sprintf(`{"team_run":%q,"request_id":%q,"readiness_revision":%d}`, teamRun, uuid.NewString(), plan.ReadinessRevision), http.StatusOK)
	testwait.Until(t, "the fixture's issue documents to settle", func() (int, bool) {
		var pending int
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from doc_settlements_pending`).Scan(&pending); err != nil {
			t.Fatal(err)
		}
		return pending, pending == 0
	})
	native, untaken := read(team), read(unclaimed)
	if native.PlanCustody == nil || native.PlanCustody.Attempt == "" || native.PlanCustody.TeamRun != teamRun ||
		untaken.PlanCustody == nil || untaken.PlanCustody.Attempt != "" || !untaken.PlanCustody.Ready {
		t.Fatalf("need one held and one unclaimed native plan: held %+v, unclaimed %+v", native.PlanCustody, untaken.PlanCustody)
	}
	before := read(source)
	legacy := task(before, "legacy")
	if len(before.Attempts) != 0 || !legacy.Ready || legacy.ReadinessRevision < 1 {
		t.Fatalf("need a ready source task with no attempts: %+v, attempts %d", legacy, len(before.Attempts))
	}
	projectedTake := func(executing, run string, rev int64) string {
		return fmt.Sprintf(`{"team_issue":%q,"team_run":%q,"request_id":%q,"readiness_revision":%d,"capability":{"repository":%q,"role":"implementer"}}`,
			executing, run, uuid.NewString(), rev, repo)
	}
	withSession := func(body, sessionJSON string) string {
		return strings.TrimSuffix(body, "}") + `,"architect_session":` + sessionJSON + "}"
	}
	legacyBody := projectedTake(native.Issue, teamRun, legacy.ReadinessRevision)
	legacyPath := source + "/tasks/legacy/take"
	for _, handler := range []http.Handler{enforce, compat} {
		call(handler, teamDaemon, http.MethodPost, legacyPath, withSession(legacyBody, `"session-stale-architect"`), http.StatusForbidden)
	}
	call(enforce, teamDaemon, http.MethodPost, legacyPath, legacyBody, http.StatusForbidden)
	call(compat, teamDaemon, http.MethodPost, legacyPath, withSession(legacyBody, `""`), http.StatusForbidden)
	call(compat, teamDaemon, http.MethodPost, legacyPath, withSession(legacyBody, `null`), http.StatusForbidden)
	call(compat, sourceDaemon, http.MethodPost, legacyPath, legacyBody, http.StatusForbidden)
	call(compat, teamDaemon, http.MethodPost, legacyPath, projectedTake(untaken.Issue, uuid.NewString(), legacy.ReadinessRevision), http.StatusForbidden)
	if after := read(unclaimed); after.Revision != untaken.Revision || len(after.Attempts) != 0 || after.PlanCustody.Attempt != "" {
		t.Fatalf("a request with no session acquired native authority: %+v", after.PlanCustody)
	}
	if after := read(source); after.Revision != before.Revision || len(after.Attempts) != 0 || task(after, legacy.Key).ReadinessRevision != legacy.ReadinessRevision {
		t.Fatalf("a refused request changed source custody: revision %d, attempts %d", after.Revision, len(after.Attempts))
	}
	assertGrant := func(handler http.Handler, key, body string) (workflowstore.TaskGrant, workflowstore.TaskWorkflow) {
		t.Helper()
		prior := read(source)
		path := source + "/tasks/" + url.PathEscape(key) + "/take"
		var grant workflowstore.TaskGrant
		if err := json.Unmarshal(call(handler, teamDaemon, http.MethodPost, path, body, http.StatusOK), &grant); err != nil || grant.Attempt == "" || grant.TeamRun != teamRun || grant.Task != key {
			t.Fatalf("take %s: grant %+v, error %v", key, grant, err)
		}
		current := read(source)
		slot := task(current, key)
		if current.Revision <= prior.Revision || len(current.Attempts) != len(prior.Attempts)+1 || slot.Attempt != grant.Attempt ||
			slot.ReadinessRevision != task(prior, key).ReadinessRevision+1 {
			t.Fatalf("take %s changed the wrong source state: revision %d -> %d, attempts %d -> %d, slot %+v",
				key, prior.Revision, current.Revision, len(prior.Attempts), len(current.Attempts), slot)
		}
		return grant, current
	}
	grant, afterLegacy := assertGrant(compat, legacy.Key, legacyBody)
	var replay workflowstore.TaskGrant
	if err := json.Unmarshal(call(compat, teamDaemon, http.MethodPost, legacyPath, legacyBody, http.StatusOK), &replay); err != nil || replay != grant {
		t.Fatalf("legacy retry returned %+v, want %+v (%v)", replay, grant, err)
	}
	call(enforce, teamDaemon, http.MethodPost, legacyPath, legacyBody, http.StatusForbidden)
	if after := read(source); after.Revision != afterLegacy.Revision || len(after.Attempts) != 1 || task(after, legacy.Key).Attempt != grant.Attempt {
		t.Fatalf("retry changed the legacy grant: revision %d, attempts %d", after.Revision, len(after.Attempts))
	}
	for _, each := range []struct {
		key     string
		handler http.Handler
	}{{"compat-current", compat}, {"strict-current", enforce}} {
		slot := task(read(source), each.key)
		assertGrant(each.handler, slot.Key, withSession(projectedTake(native.Issue, teamRun, slot.ReadinessRevision), fmt.Sprintf("%q", architect)))
	}
	if _, err := database.Pool.Exec(t.Context(), `delete from issue_role_session_holders where issue_key = $1 and role = 'architect'`, native.Issue); err != nil {
		t.Fatal(err)
	}
	finalSource := read(source)
	call(compat, teamDaemon, http.MethodPost, legacyPath, legacyBody, http.StatusForbidden)
	if after := read(source); after.Revision != finalSource.Revision || len(after.Attempts) != len(finalSource.Attempts) {
		t.Fatalf("an omitted session replay changed custody after the team lost its architect: revision %d, attempts %d", after.Revision, len(after.Attempts))
	}
	if after := read(team); after.PlanCustody == nil || after.PlanCustody.Attempt != native.PlanCustody.Attempt ||
		after.PlanCustody.ReadinessRevision != native.PlanCustody.ReadinessRevision || len(after.Attempts) != len(native.Attempts) {
		t.Fatalf("outside takes changed the native grant: %+v", after.PlanCustody)
	}
}
