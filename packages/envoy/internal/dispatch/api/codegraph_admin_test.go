package api

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func TestCodegraphOperatorRoutesRefuseUnauthorizedCallers(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{
		admins: []string{"alice"}, codegraphOwnerProject: brokerTestProject,
	})
	handler := rig.handler
	seedProject(t, rig, brokerTestProject, "CodeGraph fixture")
	seedProject(t, rig, "OTHER", "Unrelated fixture")
	if _, err := rig.database.Pool.Exec(t.Context(), `update projects set visibility = 'private' where key = $1`, brokerTestProject); err != nil {
		t.Fatal(err)
	}
	caller := newBrokerCaller(t)
	admin := signInApproveAnswer(caller.jkt)
	admin.Projects = []string{brokerTestProject}
	rig.broker.Says("fixture-owner-admin", admin)
	otherProject := admin
	otherProject.Projects = []string{"OTHER"}
	rig.broker.Says("fixture-other-admin", otherProject)
	nonAdmin := admin
	nonAdmin.Person, nonAdmin.Session = "bob", "ses_7c37eb42b12b"
	rig.broker.Says("fixture-non-admin", nonAdmin)
	const repo = "github.com/example/private-fixture"
	hash := strings.Repeat("a", 64)
	assertCodegraphStatus(t, dispatchRequest(t, handler, "POST", "/api/v2/codegraph-sources", map[string]any{
		"repo": repo, "branch": "main",
	}, "alice"), http.StatusNoContent)
	const path = "/api/v2/codegraph-sources"
	const requestKey = "fixture-codegraph-operator"
	input := map[string]any{"repo": repo, "branch": "test/pin", "test": true}
	send := func(method, target, token string, body any) *httptest.ResponseRecorder {
		request := caller.presenting(t, method, target, token, body)
		if method == http.MethodPost {
			request.Header.Set("Idempotency-Key", requestKey)
		}
		return rig.serve(request)
	}
	assertCodegraphStatus(t, send("POST", path, "fixture-owner-admin", input), http.StatusNoContent)
	replay := send("POST", path, "fixture-owner-admin", input)
	assertCodegraphStatus(t, replay, http.StatusNoContent)
	if replay.Header().Get("Idempotency-Replayed") != "?1" {
		t.Fatalf("the listed administrator did not replay their write: %v", replay.Header())
	}
	read := send("GET", path+"?test=true", "fixture-owner-admin", nil)
	assertCodegraphStatus(t, read, http.StatusOK)
	if !strings.Contains(read.Body.String(), repo) {
		t.Fatalf("the scoped administrator did not see the source they added: %s", read.Body)
	}
	for _, token := range []string{"fixture-other-admin", "fixture-non-admin"} {
		answer := send("POST", path, token, input)
		assertCodegraphStatus(t, answer, http.StatusForbidden)
		refusal := decodeBody[struct {
			Code string `json:"code"`
		}](t, answer)
		if refusal.Code != "ADMIN_REQUIRED" {
			t.Fatalf("%s got %q before the administrator check: %s", token, refusal.Code, answer.Body)
		}
		if answer.Header().Get("Idempotency-Replayed") != "" {
			t.Fatalf("%s reached another credential's response", token)
		}
	}
	const probes = "/api/v2/codegraph-fetch-probes"
	assertCodegraphStatus(t, dispatchRequest(t, handler, "POST", "/api/v2/codegraph-engines", codegraphTestEngine(true), "alice"), http.StatusNoContent)
	probe := dispatchRequest(t, handler, "POST", probes, codegraphProbeInput{Repo: repo, Worker: "fixture-worker", Test: true}, "alice")
	assertCodegraphStatus(t, probe, http.StatusAccepted)
	job := decodeBody[codegraphProbeReceipt](t, probe).Job
	if job == "" {
		t.Fatalf("scheduler request returned no Job name: %s", probe.Body)
	}
	statusPath := probes + "/" + job
	assertCodegraphStatus(t, send("GET", statusPath, "fixture-owner-admin", nil), http.StatusOK)
	for _, call := range []struct {
		method string
		path   string
		body   any
	}{
		{"GET", "/api/v2/codegraph-sources", nil},
		{"GET", "/api/v2/codegraph-engines", nil},
		{"GET", statusPath, nil},
		{"POST", "/api/v2/codegraph-sources", map[string]any{"repo": repo, "branch": "other"}},
		{"POST", "/api/v2/codegraph-source-removals", map[string]any{"repo": repo}},
		{"POST", "/api/v2/codegraph-source-faults", map[string]any{"repo": repo, "kind": "invariant"}},
		{"POST", "/api/v2/codegraph-withdrawals", map[string]any{"generation": "e264ab63-9a6f-4371-a0d5-890ba4d316f8"}},
		{"POST", "/api/v2/codegraph-engines", map[string]any{
			"hash": hash, "release": "v1.2.3-fork.1", "archive_sha256": hash,
			"engine": map[string]any{"cliVersion": "1.2.3-fork.1"}, "settings": map[string]string{},
		}},
		{"POST", "/api/v2/codegraph-engine-activations", map[string]any{"hash": hash}},
		{"POST", "/api/v2/codegraph-engine-retries", map[string]any{"hash": hash}},
		{"POST", "/api/v2/codegraph-engine-retirements", map[string]any{"hash": hash}},
		{"POST", probes, codegraphProbeInput{Repo: repo, Worker: "fixture-worker", Test: true}},
	} {
		t.Run(call.method+" "+call.path, func(t *testing.T) {
			for _, answer := range []*httptest.ResponseRecorder{
				dispatchRequest(t, handler, call.method, call.path, call.body, "bob"),
				agentRequest(t, handler, call.method, call.path, call.body, "agent-token"),
				rig.serve(caller.presenting(t, call.method, call.path, "fixture-other-admin", call.body)),
				rig.serve(caller.presenting(t, call.method, call.path, "fixture-non-admin", call.body)),
			} {
				assertCodegraphStatus(t, answer, http.StatusForbidden)
				if strings.Contains(answer.Body.String(), repo) || strings.Contains(answer.Body.String(), job) {
					t.Fatalf("refusal exposed the repository or probe receipt: %s", answer.Body)
				}
			}
		})
	}
}

func TestCodegraphOperatorRoutesKeepTestRowsSeparate(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{admins: []string{"alice"}, codegraphOwnerProject: "CGB"})
	createTestProject(t, handler, "CGB")
	const repo = "github.com/example/codegraph-fixture"
	const sources = "/api/v2/codegraph-sources"
	const engines = "/api/v2/codegraph-engines"
	const fault = "/api/v2/codegraph-source-faults"
	const probes = "/api/v2/codegraph-fetch-probes"
	call := func(method, path string, body any, status int) *httptest.ResponseRecorder {
		t.Helper()
		answer := dispatchRequest(t, handler, method, path, body, "alice")
		assertCodegraphStatus(t, answer, status)
		return answer
	}
	type listedSources struct {
		Revision int64 `json:"revision"`
		Sources  []struct {
			Repo   string `json:"repo"`
			Branch string `json:"default_branch"`
		} `json:"sources"`
	}
	read := func(path string) listedSources {
		return decodeBody[listedSources](t, call("GET", path, nil, http.StatusOK))
	}
	beforeProd, beforeTest := read(sources), read(sources+"?test=true")
	call("POST", sources, map[string]any{"repo": repo, "branch": "main"}, http.StatusNoContent)
	prod := read(sources)
	if prod.Revision != beforeProd.Revision+1 || len(prod.Sources) != 1 || prod.Sources[0].Repo != repo {
		t.Fatalf("production list after production add: %+v", prod)
	}
	if got := read(sources + "?test=true"); !reflect.DeepEqual(got, beforeTest) {
		t.Fatalf("production add changed test list: %+v", got)
	}
	call("POST", fault, map[string]any{"repo": repo, "kind": "invariant"}, http.StatusNotFound)
	if count := countRows(t, database, "select count(*) from codegraph_sources where repo = $1 and fault is not null", repo); count != 0 {
		t.Fatalf("refused fault changed the production-only source: %d faulted rows", count)
	}
	productionEngine := codegraphTestEngine(false)
	call("POST", engines, productionEngine, http.StatusNoContent)
	prodEngines := call("GET", engines, nil, http.StatusOK).Body.String()
	probeInput := codegraphProbeInput{Repo: repo, Worker: "fixture-worker", Test: true}
	call("POST", probes, probeInput, http.StatusNotFound)
	if count := countRows(t, database, "select count(*) from codegraph_runs where kind = 'fetch-probe'"); count != 0 {
		t.Fatalf("a production-only chain queued %d fetch probes", count)
	}

	body := map[string]any{"repo": repo, "branch": "feature/test-pin", "test": true}
	const requestKey = "e264ab63-9a6f-4371-a0d5-890ba4d316f8"
	for attempt := range 2 {
		request := newDispatchRequest(t, "POST", sources, body, "alice")
		request.Header.Set("Idempotency-Key", requestKey)
		answer := httptest.NewRecorder()
		handler.ServeHTTP(answer, request)
		assertCodegraphStatus(t, answer, http.StatusNoContent)
		if attempt == 1 && answer.Header().Get("Idempotency-Replayed") != "?1" {
			t.Fatalf("the second submission did not replay the request key: %v", answer.Header())
		}
	}
	if count := countRows(t, database, "select count(*) from request_keys where idempotency_key = $1 and committed_at is not null", requestKey); count != 1 {
		t.Fatalf("the write did not commit its request key: %d committed rows", count)
	}
	test := read(sources + "?test=true")
	if test.Revision != beforeTest.Revision+1 || len(test.Sources) != 1 || test.Sources[0].Repo != repo || test.Sources[0].Branch != "feature/test-pin" {
		t.Fatalf("test list after keyed addition and replay: %+v", test)
	}
	call("POST", fault, map[string]any{"repo": repo, "kind": "invariant"}, http.StatusNoContent)
	if count := countRows(t, database, "select count(*) from codegraph_sources where repo = $1 and not test and fault is not null", repo); count != 0 {
		t.Fatalf("fault on the test row also set the production row: %d faulted production rows", count)
	}
	if got := read(sources + "?test=true"); !reflect.DeepEqual(got, test) {
		t.Fatalf("fault changed the list revision or branch: %+v", got)
	}
	probeInput.Test = false
	call("POST", probes, probeInput, http.StatusBadRequest)
	probeInput.Test = true
	call("POST", probes, probeInput, http.StatusNotFound)
	testEngine := codegraphTestEngine(true)
	hash := testEngine.Hash
	testEngine.Hash = strings.Repeat("c", 64)
	call("POST", engines, testEngine, http.StatusBadRequest)
	testEngine.Hash = hash
	call("POST", engines, testEngine, http.StatusNoContent)
	probe := call("POST", probes, probeInput, http.StatusAccepted)
	job := decodeBody[codegraphProbeReceipt](t, probe).Job
	if job == "" {
		t.Fatalf("scheduler request returned no Job name: %s", probe.Body)
	}
	if count := countRows(t, database, "select count(*) from codegraph_runs where test and kind = 'fetch-probe'"); count != 1 {
		t.Fatalf("the authorized request queued %d test fetch probes, want 1", count)
	}
	call("GET", probes+"/cgb-absent", nil, http.StatusNotFound)
	status := decodeBody[struct {
		Job   string `json:"job"`
		State string `json:"state"`
	}](t, call("GET", probes+"/"+job, nil, http.StatusOK))
	if status.Job != job || status.State != "open" {
		t.Fatalf("probe status = %+v, want an open probe for %s", status, job)
	}
	if _, err := database.Pool.Exec(t.Context(), `
		with attempt as (
			update codegraph_attempts set finished_at = now(), outcome = 'ok', result = $2::jsonb
			where job_name = $1 returning run_id
		)
		update codegraph_runs set state = 'done', finished_at = now(), outcome = 'ok'
		where run_id in (select run_id from attempt)`,
		job, `{"cluster":"fixture-cluster","buckets":{}}`); err != nil {
		t.Fatal(err)
	}
	finished := decodeBody[struct {
		State   string `json:"state"`
		Outcome string `json:"outcome"`
		Result  struct {
			Cluster string `json:"cluster"`
		} `json:"result"`
	}](t, call("GET", probes+"/"+job, nil, http.StatusOK))
	if finished.State != "done" || finished.Outcome != "ok" || finished.Result.Cluster != "fixture-cluster" {
		t.Fatalf("probe GET did not return the stored completion: %+v", finished)
	}
	if got := call("GET", engines, nil, http.StatusOK).Body.String(); got != prodEngines {
		t.Fatalf("test engine registration changed production engines: %s", got)
	}
	if got := call("GET", engines+"?test=true", nil, http.StatusOK).Body.String(); !strings.Contains(got, hash) {
		t.Fatalf("test list did not contain test engine: %s", got)
	}
	if count := countRows(t, database, "select count(*) from codegraph_chains"); count != 2 {
		t.Fatalf("one repo and engine in each scope made %d chains, want 2", count)
	}
	call("POST", "/api/v2/codegraph-source-removals", map[string]any{"repo": repo, "test": true}, http.StatusNoContent)
	if got := read(sources + "?test=true"); got.Revision != test.Revision+1 || len(got.Sources) != 0 {
		t.Fatalf("test list after removal: %+v", got)
	}
	if got := read(sources); !reflect.DeepEqual(got, prod) {
		t.Fatalf("test operations changed production list: %+v", got)
	}
}

func codegraphTestEngine(test bool) codegraphEngineInput {
	engine := json.RawMessage(`{"cli":"1.2.3-fork.1","extraction":3,"schema":4,"search":1,"resolutionInputs":2,"overlay":1,"ambiguousNameCeiling":500,"settings":{"CODEGRAPH_PARSE_TIMEOUT_MS":20000,"CODEGRAPH_VALUE_REFS":true}}`)
	return codegraphEngineInput{
		Hash: fmt.Sprintf("%x", sha256.Sum256(engine)), Release: "v1.2.3-fork.1",
		ArchiveSHA256: strings.Repeat("b", 64), Engine: engine, Settings: map[string]string{}, Test: test,
	}
}

func assertCodegraphStatus(t *testing.T, answer *httptest.ResponseRecorder, want int) {
	t.Helper()
	if answer.Code != want {
		t.Fatalf("answered %d, want %d: %s", answer.Code, want, answer.Body)
	}
}
