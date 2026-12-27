package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestTaskWorkflowImportCarriesCompletionWithoutAnEarlierRun(t *testing.T) {
	t.Parallel()
	const id = "3c4c93af-ed3a-4cb9-b80c-cd6cc4706fab"
	stage := store.TaskWorkflowImportStage{
		ID: id, Generation: 2,
		Tasks: json.RawMessage(`[
			{"id":"a","role":"implementer","generation":2,"legacy_task":"a","legacy_place":1},
			{"id":"x","role":"implementer","generation":2,"legacy_task":"x","legacy_place":1,"needs":["a"]}
		]`),
	}
	var source legacyTaskWorkflow
	if err := json.Unmarshal([]byte(`{
		"tasks":[
			{"task":"a","generation":2,"state":"done","ended_unmerged":true,"passed_head":""},
			{"task":"x","generation":2,"state":"waiting","ended_unmerged":false,"passed_head":""}
		],
		"runs":[{"task":"a","kind":"step","place":1,"starts":1,"generation":1,"run":"closed",
			"role":"implementer","record":{"id":"1816ef6e-6fec-404e-a875-0676e003dfb2"}}]
	}`), &source); err != nil {
		t.Fatal(err)
	}
	imported, err := convertTaskWorkflow("LEGION-209", stage, id, source, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(imported.Attempts) != 0 || imported.Plan == nil || len(imported.Plan.Tasks) != 2 ||
		!slices.Equal(imported.Plan.Tasks[1].Needs, []string{"a"}) {
		t.Fatalf("expected the carried dependency without an earlier attempt, got %+v", imported)
	}
	payload, err := json.Marshal(imported)
	if err != nil {
		t.Fatal(err)
	}
	var outcome struct {
		Completed []string `json:"completed_without_commit"`
	}
	if err := json.Unmarshal(payload, &outcome); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(outcome.Completed, []string{"a"}) {
		t.Fatalf("completed without a commit = %v, want just a", outcome.Completed)
	}
}

func TestTaskWorkflowImportCarriesARetainedPassWithItsOwnPullAndHead(t *testing.T) {
	t.Parallel()
	const (
		issue   = "LEGION-209"
		stageID = "7a8f2d4e-1c6b-4e9a-8d3f-5b2c7e1a9f04"
		team    = "3c4c93af-ed3a-4cb9-b80c-cd6cc4706fab"
		work    = "1816ef6e-6fec-404e-a875-0676e003dfb2"
		review  = "b9e7392a-2425-44a6-b64a-172f8e2ad45d"
		other   = "651c1741-84e5-4161-bdd2-e1b40c4835ef"
		repo    = "acme/widgets"
		pull    = 70
		base    = "a4ba76b44b4d357cb77483639d9f411355408968"
		head    = "0123456789abcdef0123456789abcdef01234567"
	)
	stage := store.TaskWorkflowImportStage{ID: stageID, Generation: 1, Tasks: json.RawMessage(`[
		{"id":"work","role":"implementer","type":"implementation","generation":1,"legacy_task":"work","legacy_place":1,"needs":[],"merges":true},
		{"id":"converted-review","role":"reviewer","type":"review","generation":1,"legacy_task":"work","legacy_place":2,"needs":["work"],"attests":["work"],"merges":false},
		{"id":"next","role":"implementer","type":"implementation","generation":1,"legacy_task":"next","legacy_place":1,"needs":["work"],"merges":true},
		{"id":"other","role":"implementer","type":"implementation","generation":1,"legacy_task":"other","legacy_place":1,"needs":[],"merges":true}
	]`)}
	var source legacyTaskWorkflow
	if err := json.Unmarshal(fmt.Appendf(nil, `{
		"issue":{"repo":%[1]q,"github_repo":%[1]q},
		"tasks":[
			{"task":"work","generation":1,"state":"passed","passed_head":%[3]q,"joined_head":%[3]q},
			{"task":"next","generation":1,"state":"waiting"},
			{"task":"other","generation":1,"state":"running"}
		],
		"claims":[{"token":"legion-legion-legion-209-other","role":"implementer","session":"session-other","generation":3,
			"serving_generation":1,"served_entry":6}],
		"runs":[
			{"task":"work","kind":"step","place":1,"starts":1,"generation":1,"entry":4,"run":"ended","role":"implementer",
			 "claim":"legion-legion-legion-209-implementer","branch":"legion/LEGION-209","started_at":"2026-12-01T10:00:00Z",
			 "start_commit":%[4]q,"end_commit":%[3]q,"pr_repo":%[1]q,"pr_number":%[2]d,
			 "record":{"id":%[5]q,"result":"passed","session":"session-work","endCommit":%[3]q}},
			{"task":"work","kind":"step","place":2,"starts":1,"generation":1,"entry":5,"run":"ended","role":"reviewer",
			 "claim":"legion-legion-legion-209-reviewer","branch":"legion/LEGION-209","started_at":"2026-12-01T11:00:00Z",
			 "start_commit":%[3]q,"end_commit":%[3]q,"pr_repo":%[1]q,"pr_number":%[2]d,
			 "record":{"id":%[6]q,"result":"passed","session":"session-review","endCommit":%[3]q}},
			{"task":"other","kind":"step","place":1,"starts":1,"generation":1,"entry":6,"run":"open","role":"implementer",
			 "claim":"legion-legion-legion-209-other","branch":"legion/LEGION-209-other","started_at":"2026-12-01T12:00:00Z",
			 "start_commit":%[4]q,"record":{"id":%[7]q}}
		],
		"attestations":[{"generation":1,"task":"work","attester":"work","position":2,"entry":5,"source_head":%[3]q}]
	}`, repo, pull, head, base, work, review, other), &source); err != nil {
		t.Fatal(err)
	}
	imported, err := convertTaskWorkflow(issue, stage, team, source, nil)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(imported)
	if err != nil {
		t.Fatal(err)
	}
	type pullRef struct {
		Repository string `json:"repository"`
		Number     int    `json:"number"`
	}
	type placement struct {
		Repository  string `json:"repository"`
		Revision    string `json:"revision"`
		PullRequest int    `json:"pull_request"`
	}
	type launch struct {
		Number    int       `json:"number"`
		Session   string    `json:"session"`
		Retired   bool      `json:"retired"`
		Placement placement `json:"placement"`
	}
	type receipt struct {
		Run         string   `json:"run"`
		Launch      int      `json:"launch"`
		Session     string   `json:"session"`
		Status      string   `json:"status"`
		Verdict     string   `json:"verdict"`
		Commit      string   `json:"commit"`
		PullRequest *pullRef `json:"pull_request"`
	}
	type input struct {
		Attempt string `json:"attempt"`
		Attests bool   `json:"attests"`
	}
	type attempt struct {
		ID       string   `json:"id"`
		Task     string   `json:"task"`
		Current  bool     `json:"current"`
		Decision string   `json:"decision"`
		Inputs   []input  `json:"inputs"`
		Launches []launch `json:"launches"`
		Report   *receipt `json:"report"`
	}
	var sent struct {
		Plan struct {
			Tasks []struct {
				ID     string   `json:"id"`
				Needs  []string `json:"needs"`
				Merges *bool    `json:"merges"`
			} `json:"tasks"`
		} `json:"plan"`
		Attempts  []attempt `json:"attempts"`
		Completed []string  `json:"completed_without_commit"`
		Stopped   []string  `json:"stopped_tasks"`
	}
	if err := json.Unmarshal(payload, &sent); err != nil {
		t.Fatal(err)
	}
	own := &pullRef{Repository: repo, Number: pull}
	want := []attempt{
		{ID: work, Task: "work", Current: true, Decision: "pass",
			Launches: []launch{{Number: 1, Session: "session-work", Retired: true, Placement: placement{Repository: repo, Revision: base, PullRequest: pull}}},
			Report:   &receipt{Run: work, Launch: 1, Session: "session-work", Status: "applied", Verdict: "pass", Commit: head, PullRequest: own}},
		{ID: review, Task: "converted-review", Current: true, Decision: "pass", Inputs: []input{{Attempt: work, Attests: true}},
			Launches: []launch{{Number: 1, Session: "session-review", Retired: true, Placement: placement{Repository: repo, Revision: head, PullRequest: pull}}},
			Report:   &receipt{Run: review, Launch: 1, Session: "session-review", Status: "applied", Verdict: "pass", Commit: head, PullRequest: own}},
		{ID: other, Task: "other", Current: true,
			Launches: []launch{{Number: 3, Session: "session-other", Placement: placement{Repository: repo, Revision: base}}}},
	}
	if !reflect.DeepEqual(sent.Attempts, want) {
		got, _ := json.Marshal(sent.Attempts)
		wanted, _ := json.Marshal(want)
		t.Fatalf("the import hands Dispatch attempts\n%s\nwant the passed work's own pull and head, its review, and the unrelated running work:\n%s", got, wanted)
	}
	merges := map[string]bool{}
	needs := map[string][]string{}
	for _, task := range sent.Plan.Tasks {
		merges[task.ID] = task.Merges != nil && *task.Merges
		needs[task.ID] = task.Needs
	}
	if !merges["work"] || !slices.Equal(needs["next"], []string{"work"}) || len(sent.Completed) != 0 || len(sent.Stopped) != 0 {
		t.Fatalf("the passed work lost its separate merge or its dependent, or the import finished or stopped a task: %s", payload)
	}
}

func TestTaskWorkflowImportKeepsOnlyTheExactLiveEarlierLaunch(t *testing.T) {
	t.Parallel()
	const (
		issue    = "LEGION-209"
		id       = "3c4c93af-ed3a-4cb9-b80c-cd6cc4706fab"
		runID    = "1816ef6e-6fec-404e-a875-0676e003dfb2"
		binding  = "b9e7392a-2425-44a6-b64a-172f8e2ad45d"
		worker   = "legion-legion-legion-209-implementer"
		session  = "session-0123456789abcdef"
		branch   = "legion/LEGION-209-work"
		revision = "a4ba76b44b4d357cb77483639d9f411355408968"
	)
	for _, test := range []struct {
		name         string
		runState     string
		ended        uint64
		boundSession string
		stopped      bool
		wantLive     bool
	}{
		{"live", "open", 0, session, false, true},
		{"ended run", "closed", 0, session, false, false},
		{"ended process", "open", 3, session, false, false},
		{"superseded launch", "open", 0, "session-replaced", false, false},
		{"stopped task", "open", 0, session, true, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			stage := store.TaskWorkflowImportStage{
				ID: id, Generation: 2,
				Tasks: json.RawMessage(fmt.Sprintf(`[
					{"id":"work","block_id":"work-id","role":"implementer","generation":2,
					 "legacy_task":"work","legacy_place":1,"stopped":%t}
				]`, test.stopped)),
			}
			var source legacyTaskWorkflow
			if err := json.Unmarshal([]byte(fmt.Sprintf(`{
				"tasks":[{"task":"work","generation":1,"block_id":"work-id","state":"running"}],
				"claims":[{"token":%q,"session":%q,"generation":3,"ended_generation":%d}],
				"deliveries":[{"claim_token":%q,"entry":7,"generation":1,"delivery_id":"queued-work"}],
				"runs":[{"task":"work","block_id":"work-id","kind":"step","place":1,"starts":1,"generation":1,"entry":7,
					"run":%q,"claim":%q,"role":"implementer","branch":%q,"start_commit":%q,
					"record":{"id":%q}}]
			}`, worker, session, test.ended, worker, test.runState, worker, branch, revision, runID)), &source); err != nil {
				t.Fatal(err)
			}
			imported, err := convertTaskWorkflow(issue, stage, id, source, []store.LegacyTaskBinding{
				{Run: runID, Number: 3, Claim: worker, Session: test.boundSession, ID: binding, Given: true},
			})
			if err != nil {
				t.Fatal(err)
			}
			processes := source.processes(issue, imported)
			if !test.wantLive {
				if len(imported.Attempts) != 0 || len(processes) != 0 {
					t.Fatalf("terminal or superseded work regained custody: attempts %+v, processes %+v", imported.Attempts, processes)
				}
				if test.stopped && !slices.Equal(imported.Stopped, []string{"work"}) {
					t.Fatalf("stopped task was not retained as stopped: %v", imported.Stopped)
				}
				return
			}
			if len(imported.Attempts) != 1 || imported.Attempts[0].ID != runID || len(processes) != 1 {
				t.Fatalf("the earlier live run lost its original attempt or process: attempts %+v, processes %+v", imported.Attempts, processes)
			}
			launches := imported.Attempts[0].Launches
			process := processes[0]
			if len(launches) != 1 || launches[0].Placement == nil || launches[0].Placement.PlaceKey != branch ||
				launches[0].Placement.Revision != revision || process.BindingID != binding || process.Session != session ||
				process.Attempt != runID || process.Launch != 3 || process.DeliveryID != "queued-work" {
				t.Fatalf("the retained launch lost its workspace, checkout or delivery: launches %+v, process %+v", launches, process)
			}
		})
	}
}

func TestTaskWorkflowImportDistinguishesServedAndQueuedEarlierRuns(t *testing.T) {
	t.Parallel()
	const (
		issue  = "LEGION-209"
		team   = "3c4c93af-ed3a-4cb9-b80c-cd6cc4706fab"
		live   = "1816ef6e-6fec-404e-a875-0676e003dfb2"
		queued = "b9e7392a-2425-44a6-b64a-172f8e2ad45d"
		worker = "legion-legion-legion-209-implementer"
	)
	stage := store.TaskWorkflowImportStage{ID: team, Generation: 2, Tasks: json.RawMessage(`[
		{"id":"renamed","block_id":"work-id","role":"implementer","generation":2,"legacy_task":"renamed","legacy_place":1},
		{"id":"next","block_id":"next-id","role":"reviewer","generation":2,"legacy_task":"next","legacy_place":2}
	]`)}
	var source legacyTaskWorkflow
	if err := json.Unmarshal([]byte(fmt.Sprintf(`{
		"tasks":[{"task":"work","generation":1,"block_id":"work-id","state":"running"},
			{"task":"next","generation":1,"block_id":"next-id","state":"waiting"}],
		"claims":[{"token":%q,"role":"implementer","session":"original-session","generation":3,"serving_generation":1,"served_entry":7}],
		"deliveries":[{"claim_token":%q,"generation":1,"entry":11,"role":"reviewer","plan_task":"next",
			"delivery_id":"next-message","queued_at":"2026-01-01T00:00:00Z"}],
		"runs":[{"task":"work","block_id":"work-id","kind":"step","place":1,"starts":1,"generation":1,
			"entry":7,"claim":%q,"role":"implementer","run":"open","record":{"id":%q}},
			{"task":"next","block_id":"next-id","kind":"step","place":2,"starts":1,"generation":1,
			"entry":11,"claim":%q,"role":"reviewer","run":"open","record":{"id":%q}}]
	}`, worker, worker, worker, live, worker, queued)), &source); err != nil {
		t.Fatal(err)
	}
	input, err := convertTaskWorkflow(issue, stage, team, source, nil)
	if err != nil {
		t.Fatal(err)
	}
	serving, waiting := findImportAttempt(input.Attempts, live), findImportAttempt(input.Attempts, queued)
	if serving == nil || serving.Task != "renamed" || !serving.Current || len(serving.Launches) != 1 || serving.Launches[0].Session != "original-session" {
		t.Fatalf("the serving session lost its original attempt under the renamed task: %+v", serving)
	}
	if waiting == nil || !waiting.Current || len(waiting.Launches) != 0 || waiting.Report != nil {
		t.Fatalf("the queued attempt must have no report authority: %+v", waiting)
	}
	processes := source.processes(issue, input)
	if len(processes) != 1 || processes[0].Attempt != live || processes[0].DeliveryID != "" {
		t.Fatalf("the older process acquired the queued delivery: %+v", processes)
	}

	source.Claims[0].ServingGeneration = 0
	source.Claims[0].ServedEntry = 0
	if _, err := convertTaskWorkflow(issue, stage, team, source, nil); !errors.Is(err, store.ErrRetainedTaskInput) {
		t.Fatalf("an earlier live run without saved authority must fail closed: %v", err)
	}
}

func TestTaskWorkflowImportRecoversBothLostReplies(t *testing.T) {
	t.Parallel()
	const (
		issue            = "LEGION-209"
		project          = "LEGION"
		attempt          = "1816ef6e-6fec-404e-a875-0676e003dfb2"
		importID         = "3c4c93af-ed3a-4cb9-b80c-cd6cc4706fab"
		worker           = "legion-legion-legion-209-implementer"
		session          = "session-0123456789abcdef"
		commit           = "a4ba76b44b4d357cb77483639d9f411355408968"
		receipt          = "39aab19d-b71c-44cf-9066-44cf30e0538a"
		originalText     = "Read the pinned input.\n\nInclude the exact revision."
		originalArtifact = "dc71e194-aeb3-45ee-991c-29a9859e8cc2"
	)
	pool := isolatedOutboxPool(t)
	st, err := store.Open(t.Context(), pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	st.Pool().UseProject(project)
	if _, err := st.Pool().Exec(t.Context(), `
		insert into issues (key, project, tree, title, phase, generation, status, rank, last_dispatch_seq)
		values ('LEGION-209', 'LEGION', 'LEGION-209', 'A live implementation', 'implementing', 2, 'in_progress', 'A', 1);
		insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy)
		values ('LEGION-209', 'LEGION', '3c4c93af-ed3a-4cb9-b80c-cd6cc4706fab', 2,
			'[{"id":"implementation","role":"implementer","type":"implementation","generation":2,"block_id":"same-block","legacy_task":"implementation","legacy_place":1,"needs":[],"merges":false,"body":"Read the pinned input.\n\nInclude the exact revision."}]',
			'{"plan_versions":[{"generation":2,"version":2,"source":"owner","artifact_id":"dc71e194-aeb3-45ee-991c-29a9859e8cc2"}],
			"claims":[{"token":"legion-legion-legion-209-implementer","role":"implementer","session":"session-0123456789abcdef","generation":3}],
			"tasks":[{"task":"implementation","generation":1,"state":"running","block_id":"same-block"}],
			"runs":[{"task":"implementation","kind":"step","place":1,"starts":7,"generation":1,"run":"open",
			"role":"implementer","branch":"legion/LEGION-209","claim":"legion-legion-legion-209-implementer",
			"record":{"id":"1816ef6e-6fec-404e-a875-0676e003dfb2"}},
			{"task":"unrelated","kind":"step","place":2,"starts":1,"generation":1,"run":"open",
			"role":"reviewer","claim":"legion-legion-legion-209-implementer",
			"record":{"id":"b9e7392a-2425-44a6-b64a-172f8e2ad45d"}}]}');
		insert into workflow_report_launches (issue, run, launch, claim, role, session, binding_id, given)
		values ('LEGION-209', '1816ef6e-6fec-404e-a875-0676e003dfb2', 3, 'legion-legion-legion-209-implementer',
			'implementer', 'session-0123456789abcdef', '651c1741-84e5-4161-bdd2-e1b40c4835ef', true);
	`); err != nil {
		t.Fatal(err)
	}
	facts := report.Facts{Summary: "The original process reported", Commit: commit, Body: "{}"}
	if matched, err := store.StageLegacyTaskWorkflowReport(t.Context(), st.Pool(), issue, worker, "another-session", 3, facts); err != nil || matched {
		t.Fatalf("a different session matched the original launch: matched %t, error %v", matched, err)
	}
	if matched, err := store.StageLegacyTaskWorkflowReport(t.Context(), st.Pool(), issue, worker, session, 3, facts); err != nil || !matched {
		t.Fatalf("save the live report before import: matched %t, error %v", matched, err)
	}
	changed := facts
	changed.Summary = "A different answer"
	if _, err := store.StageLegacyTaskWorkflowReport(t.Context(), st.Pool(), issue, worker, session, 3, changed); !errors.Is(err, store.ErrLegacyTaskReportChanged) {
		t.Fatalf("changed replay error = %v, want the first report retained", err)
	}
	var mu sync.Mutex
	var imports, reports [][]byte
	var held dispatch.WorkflowSnapshot
	var readbacks int
	var problem error
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		body, err := io.ReadAll(req.Body)
		if err != nil {
			problem = err
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch req.Method + " " + req.URL.Path {
		case "PUT /api/v2/issues/" + issue + "/workflow/import":
			var batch dispatch.TaskWorkflowImport
			if err := json.Unmarshal(body, &batch); err != nil || batch.ID != importID || batch.Plan == nil ||
				batch.Plan.ArtifactID == nil || *batch.Plan.ArtifactID != originalArtifact || batch.Plan.Version == nil || *batch.Plan.Version != 2 ||
				len(batch.Plan.Tasks) != 1 || batch.Plan.Tasks[0].ID != "implementation" || batch.Plan.Tasks[0].Text != originalText ||
				batch.Plan.ProductionCheckRole == nil || *batch.Plan.ProductionCheckRole != "" || len(batch.Attempts) != 1 ||
				batch.Attempts[0].ID != attempt || len(batch.Attempts[0].Launches) != 1 ||
				batch.Attempts[0].Launches[0].Session != session || batch.Attempts[0].Launches[0].Number != 3 {
				problem = fmt.Errorf("unexpected import body %s, decode error %v", body, err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			imports = append(imports, body)
			if len(imports) == 1 {
				held = importedWorkflowReadback(issue, project, batch)
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			_ = json.NewEncoder(w).Encode(dispatch.TaskWorkflowImportReceipt{ID: importID, Plan: batch.Plan.ID})
		case "GET /api/v2/issues/" + issue + "/workflow":
			readbacks++
			if held.Plan == nil {
				problem = errors.New("workflow readback preceded the import")
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(held)
		case "PUT /api/v2/issues/" + issue + "/runs/" + attempt + "/report":
			var submitted report.Submission
			if err := json.Unmarshal(body, &submitted); err != nil || submitted.Launch != 3 || submitted.Session != session || !submitted.Facts.SameAs(facts) {
				problem = fmt.Errorf("unexpected report body %s, decode error %v", body, err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			reports = append(reports, body)
			if len(reports) == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			_ = json.NewEncoder(w).Encode(report.Receipt{ID: receipt, Issue: issue, Run: attempt, Launch: 3,
				Session: session, Status: report.Accepted, Facts: facts})
		default:
			problem = fmt.Errorf("unexpected request %s %s", req.Method, req.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	t.Cleanup(server.Close)
	boot := func(ctx context.Context) error {
		w := workflowRuntime{pool: st.Pool(), dispatch: dispatch.New(server.URL, api.DaemonAPIVersion(), nil), engine: new(workflow.Engine)}
		return w.prepareTaskWorkflow(ctx, issue)
	}
	pending := func(want ...string) {
		t.Helper()
		got, err := st.PendingTaskWorkflowImports(t.Context(), project)
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("recovery issues = %v with %v, want %v", got, err, want)
		}
	}
	requests := func(wantImports, wantReadbacks, wantReports int) {
		t.Helper()
		mu.Lock()
		defer mu.Unlock()
		if problem != nil {
			t.Fatal(problem)
		}
		if len(imports) != wantImports || readbacks != wantReadbacks || len(reports) != wantReports {
			t.Fatalf("got %d import writes, %d workflow reads and %d report writes, want %d, %d and %d",
				len(imports), readbacks, len(reports), wantImports, wantReadbacks, wantReports)
		}
	}
	pending(issue)
	if err := boot(t.Context()); err == nil {
		t.Fatal("a lost import reply allowed reconciliation")
	}
	requests(1, 0, 0)
	pending(issue)
	if err := boot(t.Context()); err == nil {
		t.Fatal("a lost report reply allowed reconciliation")
	}
	requests(2, 1, 1)
	pending(issue)
	if err := boot(t.Context()); err != nil {
		t.Fatalf("reconcile after recovering both replies: %v", err)
	}
	pending()
	if matched, err := store.StageLegacyTaskWorkflowReport(t.Context(), st.Pool(), issue, worker, session, 3, facts); err != nil || !matched {
		t.Fatalf("retry the original report after import: matched %t, error %v", matched, err)
	}
	pending()
	if err := boot(t.Context()); err != nil {
		t.Fatalf("reconcile again using durable receipts: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if problem != nil {
		t.Fatal(problem)
	}
	if readbacks != 1 {
		t.Fatalf("recovery read the imported workflow %d times, want one read", readbacks)
	}
	if len(imports) != 2 || !bytes.Equal(imports[0], imports[1]) || len(reports) != 2 || !bytes.Equal(reports[0], reports[1]) {
		t.Fatalf("recovery resubmitted different evidence or repeated settled work: %d imports and %d reports", len(imports), len(reports))
	}
}

func importedWorkflowReadback(issue, project string, input dispatch.TaskWorkflowImport) dispatch.WorkflowSnapshot {
	plan := input.Plan.WorkflowPlan
	if input.Plan.ProductionCheckRole != nil {
		plan.ProductionCheckRole = *input.Plan.ProductionCheckRole
	}
	plan.Tasks = make([]dispatch.WorkflowTask, 0, len(input.Plan.Tasks))
	definitions := make(map[string]dispatch.WorkflowTask, len(input.Plan.Tasks))
	for _, task := range input.Plan.Tasks {
		definition := task.WorkflowTask
		definition.Text = task.Text
		definitions[task.ID] = definition
		plan.Tasks = append(plan.Tasks, definition)
	}
	snapshot := dispatch.WorkflowSnapshot{Issue: issue, Project: project, Revision: 1, Plan: &plan}
	for _, saved := range input.Attempts {
		attempt := dispatch.WorkflowAttempt{
			ID: saved.ID, Task: saved.Task, TeamRun: saved.TeamRun, PlanID: plan.ID,
			Definition: definitions[saved.Task], Current: saved.Current, Previous: saved.Previous, Inputs: saved.Inputs,
			PreparedPlacement: saved.PreparedPlacement, LegacyReviewID: saved.LegacyReviewID,
			Report: saved.Report, Decision: saved.Decision, CheckSerial: saved.CheckSerial,
		}
		for _, launch := range saved.Launches {
			attempt.Launches = append(attempt.Launches, launch.WorkflowLaunch)
		}
		snapshot.Attempts = append(snapshot.Attempts, attempt)
	}
	return snapshot
}

func TestTaskWorkflowImportReturnsTheExactUsedAttempt(t *testing.T) {
	t.Parallel()
	inputs := []dispatch.TaskImportAttempt{
		{ID: "new-id", Task: "new-implementation", LegacyTask: "change", LegacyPlace: 2},
		{ID: "old-id", Task: "original-implementation", LegacyTask: "change", LegacyPlace: 2},
		{ID: "unrelated-id", Task: "another-implementation", LegacyTask: "another", LegacyPlace: 2},
	}
	check := dispatch.TaskImportAttempt{ID: "check-id", Task: "review", LegacyTask: "change", LegacyPlace: 3,
		Inputs: []dispatch.WorkflowInput{{Attempt: "unrelated-id", Attests: true}, {Attempt: "old-id", Attests: true}}}
	original := report.Facts{Summary: "return implementation", Verdict: "fail", ReturnTo: new(2)}
	mapped, err := importedLegacyReportFacts(inputs, check, original)
	if err != nil || mapped.ReturnTo != nil || !slices.Equal(mapped.FailedTasks, []string{"original-implementation"}) {
		t.Fatalf("converted report = %+v, %v, want the earlier attempt that this review actually read", mapped, err)
	}
	check.Inputs[1].Attempt = "missing-id"
	if _, err := importedLegacyReportFacts(inputs, check, original); err == nil {
		t.Fatal("a different attempt at the same step replaced the missing source attempt")
	}
	check.Inputs[1].Attempt = "old-id"
	check.Inputs = append(check.Inputs, dispatch.WorkflowInput{Attempt: "new-id", Attests: true})
	if _, err := importedLegacyReportFacts(inputs, check, original); err == nil {
		t.Fatal("a return silently selected one of two matching source attempts")
	}
}

func TestTaskWorkflowImportRecoversAnExactPositionalReportReceipt(t *testing.T) {
	t.Parallel()
	original := report.Facts{Summary: "return implementation", Verdict: "fail", ReturnTo: new(2)}
	submitted := report.Facts{Summary: "return implementation", Verdict: "fail", FailedTasks: []string{"original-implementation"}}
	refusal := &dispatch.Error{Status: http.StatusConflict, Code: "RUN_REPORT_CONFLICT"}
	queued := store.StagedTaskWorkflowReport{Attempt: "original-run", Launch: 3, Session: "original-session", Facts: original}
	for _, row := range []struct {
		name    string
		facts   report.Facts
		session string
		accept  bool
	}{
		{"converted submission already committed", submitted, queued.Session, true},
		{"legacy submission already committed", original, queued.Session, true},
		{"different report on the same launch", report.Facts{Summary: "another report"}, queued.Session, false},
		{"different session submitted matching evidence", submitted, "another-session", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const issue, id = "LEGION-209", "original-receipt"
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.Method != http.MethodGet || req.URL.Path != "/api/v2/issues/LEGION-209/runs/original-run/report" {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(report.Receipt{ID: id, Issue: issue, Run: queued.Attempt,
					Session: row.session, Launch: queued.Launch, Facts: row.facts, Status: report.Accepted})
			}))
			t.Cleanup(server.Close)
			client := dispatch.New(server.URL, api.DaemonAPIVersion(), nil)
			kept, err := existingLegacyReport(t.Context(), client, issue, queued, submitted, refusal)
			if row.accept {
				if err != nil || kept.ID != id {
					t.Fatalf("receipt = %+v, error %v, want %s", kept, err, id)
				}
			} else if !errors.Is(err, refusal) {
				t.Fatalf("receipt = %+v, error %v, want the original conflict", kept, err)
			}
		})
	}
}
