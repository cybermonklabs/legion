//go:build e2e

package daemon

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/ciphertest"
)

const engineRuntimeService = "system:serviceaccount:legion:legion-runtime"

func init() {
	registerEngineContractCase("tokens", testEngineContractTokens)
	registerEngineContractCase("runtime-token", testEngineRuntimeToken)
}

func (r *engineContractRig) token(role, project string) func(*http.Request) {
	t := r.t
	t.Helper()
	grant, ok := r.grants.EngineCredentials[role]
	if !ok {
		t.Fatalf("rig grants name no engine credential for %s", role)
	}
	if role == "person" {
		var minted struct {
			Token string `json:"token"`
		}
		dispatchCall(t, r.dispatch.base, http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{
			"name": "engine contract", "scopes": []string{grant.Scope},
		}, &minted)
		if minted.Token == "" {
			t.Fatal("Dispatch returned an empty personal token")
		}
		return bearing(minted.Token)
	}
	if strings.HasSuffix(grant.Session, ":") {
		grant.Session += project
	}
	credentials := rankCredentials{t: t}
	answer := ciphertest.Introspection{
		Session: grant.Session, Scope: grant.Scope, ProjectScope: "named", Projects: []string{project},
	}
	if role == "runtime" {
		answer.Service = engineRuntimeService
	} else {
		answer.Person = "smoke@example.test"
	}
	_, present := credentials.mint(answer)
	return present
}

type engineCaller struct {
	Kind    string   `json:"kind"`
	Person  string   `json:"person"`
	Service string   `json:"service"`
	Session string   `json:"session"`
	Project string   `json:"project"`
	Scopes  []string `json:"scopes"`
}

func (r *engineContractRig) caller(credential func(*http.Request)) engineCaller {
	r.t.Helper()
	status, body := dispatchAnswerWith(r.t, r.dispatch.base, http.MethodGet, "/api/v2/me", nil, credential)
	var actor engineCaller
	if status != http.StatusOK {
		r.t.Fatalf("read engine caller: HTTP %d", status)
	}
	if err := json.Unmarshal(body, &actor); err != nil {
		r.t.Fatalf("decode engine caller: %v", err)
	}
	return actor
}

func testEngineContractTokens(t *testing.T) {
	r := startEngineContract(t)
	d := r.startDispatch()
	createScratchDispatchIssue(t, d.base)
	request := func(r *http.Request) { r.Header.Set("Authorization", "Bearer invalid-rig-token") }
	if status, _ := dispatchAnswerWith(t, d.base, http.MethodGet, "/api/v2/me", nil, request); status != http.StatusUnauthorized {
		t.Fatalf("token control: invalid token got HTTP %d, want 401", status)
	}
	person := r.caller(r.token("person", "LEGION"))
	if person.Kind != "agent" || person.Person == "" || !slices.Contains(person.Scopes, "person") || slices.Contains(person.Scopes, "legion-status") {
		t.Fatalf("personal token was not recognized as the person: %+v", person)
	}
	daemon := r.caller(r.token("daemon", "LEGION"))
	if daemon.Kind != "agent" || daemon.Session != "legion-daemon:LEGION" || daemon.Project != "LEGION" || !slices.Contains(daemon.Scopes, "legion-status") {
		t.Fatalf("daemon token was not recognized as the project's daemon: %+v", daemon)
	}
	owners := map[string]string{}
	for _, role := range []string{"architect", "worker"} {
		caller := r.caller(r.token(role, "LEGION"))
		if caller.Kind != "agent" || caller.Session == "" || caller.Session == daemon.Session || caller.Project != "LEGION" || slices.Contains(caller.Scopes, "legion-status") {
			t.Fatalf("%s token was not recognized as a scoped session: %+v", role, caller)
		}
		if previous := owners[caller.Session]; previous != "" {
			t.Fatalf("%s and %s tokens were recognized as the same session", role, previous)
		}
		owners[caller.Session] = role
	}
	t.Log("tokens: Dispatch recognized separate person, daemon, architect-session and worker-session credentials")
}

func testEngineRuntimeToken(t *testing.T) {
	r := startEngineContract(t)
	d := r.startDispatch()
	issue := createScratchDispatchIssue(t, d.base)
	path := "/api/v2/issues/" + issue + "/work-record"
	status, answer := dispatchAnswerAs(t, d.base, http.MethodGet, path, nil, asPerson)
	var refusal struct {
		Code string `json:"code"`
	}
	if status == http.StatusNotFound && json.Unmarshal(answer, &refusal) == nil && refusal.Code == "NO_ROUTE" {
		t.Skip("runtime-token: this Dispatch build has no work-record route or legion-runtime credential yet")
	}
	if status != http.StatusOK {
		t.Fatalf("person could not read %s: HTTP %d: %s", path, status, answer)
	}
	runtime := r.token("runtime", "LEGION")
	caller := r.caller(runtime)
	if caller.Kind != "agent" || caller.Session != "legion-runtime:LEGION" || caller.Project != "LEGION" ||
		caller.Person != "" || caller.Service != engineRuntimeService || !slices.Contains(caller.Scopes, "legion-runtime") {
		t.Fatalf("runtime token was not recognized as the project's runtime service with no person: %+v", caller)
	}
	if status, _ := dispatchAnswerWith(t, d.base, http.MethodGet, path, nil, runtime); status != http.StatusOK {
		t.Fatalf("runtime could not read %s: HTTP %d", path, status)
	}
	t.Log("runtime-token: Dispatch recognized the project's runtime credential and allowed it to read the work record")
}
