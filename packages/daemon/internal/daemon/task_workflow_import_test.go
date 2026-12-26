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
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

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
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			_ = json.NewEncoder(w).Encode(dispatch.TaskWorkflowImportReceipt{ID: importID, Plan: batch.Plan.ID})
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
	pending(issue)
	if err := boot(t.Context()); err == nil {
		t.Fatal("a lost import reply allowed reconciliation")
	}
	pending(issue)
	if err := boot(t.Context()); err == nil {
		t.Fatal("a lost report reply allowed reconciliation")
	}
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
	if len(imports) != 2 || !bytes.Equal(imports[0], imports[1]) || len(reports) != 2 || !bytes.Equal(reports[0], reports[1]) {
		t.Fatalf("recovery resubmitted different evidence or repeated settled work: %d imports and %d reports", len(imports), len(reports))
	}
}

func TestTaskWorkflowImportPinsTheReplacementReviewerProcessOnly(t *testing.T) {
	const issue = "LEGION-209"
	const attempt = "1816ef6e-6fec-404e-a875-0676e003dfb2"
	const worker = "legion-legion-legion-209-reviewer"
	const session = "session-0123456789abcdef"
	const original = "a4ba76b44b4d357cb77483639d9f411355408968"
	const replacement = "b4ba76b44b4d357cb77483639d9f411355408968"
	var source legacyTaskWorkflow
	if err := json.Unmarshal(fmt.Appendf(nil, `{"claims":[{"token":%q,"session":%q,"generation":3,"role":"reviewer","serving_generation":1,"served_entry":4,"review_launch_head":%q,"review_launch_generation":3}]}`,
		worker, session, replacement), &source); err != nil {
		t.Fatal(err)
	}
	run := store.LegacyTaskRun{Generation: 1, Task: "change", Kind: "step", Place: 2, Starts: 1, Entry: 4, Claim: worker,
		Role: "reviewer", State: "open", StartCommit: original, Branch: "legion/LEGION-209", PRRepo: "acme/widgets", PRNumber: 42}
	run.Record.ID = attempt
	source.Runs = []store.LegacyTaskRun{run}
	task := legacyTaskDefinition{WorkflowTask: dispatch.WorkflowTask{ID: "review", Role: "reviewer"}}
	prior := store.LegacyTaskBinding{Run: attempt, Number: 2, Claim: worker, Session: session,
		ID: "39aab19d-b71c-44cf-9066-44cf30e0538a", Given: true, Retired: true}
	replaced := store.LegacyTaskBinding{Run: attempt, Number: 3, Claim: worker, Session: session,
		ID: "39aab19d-b71c-44cf-9066-44cf30e0538b", Given: true}
	bindings := []store.LegacyTaskBinding{prior, replaced}
	live, err := source.LiveTaskLaunches(issue, run.Generation+1, bindings)
	if err != nil || live[attempt] != replaced {
		t.Fatalf("did not select the exact earlier-run serving binding: %+v, %v", live, err)
	}
	launches := source.launches(attempt, issue, task, run, bindings, live[attempt])
	if len(launches) != 2 || launches[0].Number != 2 || launches[0].BindingID != prior.ID || !launches[0].Retired ||
		launches[0].Placement == nil || launches[0].Placement.Revision != original || launches[1].Number != 3 ||
		launches[1].BindingID != replaced.ID || launches[1].Retired || launches[1].Session != session ||
		launches[1].Placement == nil || launches[1].Placement.Revision != replacement ||
		launches[1].Placement.Repository != "acme/widgets" || launches[1].Placement.PullRequest != 42 {
		t.Fatalf("retained launches = %+v, want the old placement unchanged and only the replacement process at %s", launches, replacement)
	}
}

func TestRenamedImportedReviewRequiresItsExactEarlierInput(t *testing.T) {
	t.Parallel()
	const (
		issue   = "LEGION-209"
		team    = "3c4c93af-ed3a-4cb9-b80c-cd6cc4706fab"
		review  = "1816ef6e-6fec-404e-a875-0676e003dfb2"
		work    = "e790adc4-ccae-4197-b13a-db7fe138f269"
		other   = "e790adc4-ccae-4197-b13a-db7fe138f268"
		head    = "a4ba76b44b4d357cb77483639d9f411355408968"
		worker  = "legion-legion-legion-209-reviewer"
		session = "session-0123456789abcdef"
	)
	stage := store.TaskWorkflowImportStage{ID: team, Generation: 2, Tasks: json.RawMessage(`[
		{"id":"implementation","block_id":"work-id","role":"implementer","type":"implementation","generation":2,"legacy_task":"renamed","legacy_place":1},
		{"id":"review","role":"reviewer","type":"review","generation":2,"legacy_task":"renamed","legacy_place":2,"attests":["implementation"]}
	]`)}
	var source legacyTaskWorkflow
	if err := json.Unmarshal(fmt.Appendf(nil, `{
		"tasks":[{"task":"change","generation":1,"block_id":"work-id","state":"running"},
			{"task":"other","generation":1,"block_id":"other-id","state":"done"}],
		"claims":[{"token":%q,"role":"reviewer","session":%q,"generation":3,"serving_generation":1,
			"served_entry":4,"review_launch_head":%q,"review_launch_generation":3}],
		"attestations":[{"task":"change","attester":"change","generation":1,"position":2,"entry":4,"source_head":%q}],
		"runs":[{"task":"change","kind":"step","place":1,"starts":1,"generation":1,"role":"implementer",
			"run":"ended","started_at":"2026-01-01T00:00:00Z","end_commit":%q,"record":{"id":%q,"result":"passed"}},
			{"task":"other","kind":"step","place":1,"starts":1,"generation":1,"role":"implementer",
			"run":"ended","started_at":"2026-01-01T00:00:00Z","end_commit":%q,"record":{"id":%q,"result":"passed"}},
			{"task":"change","kind":"step","place":2,"starts":1,"generation":1,"entry":4,"claim":%q,
			"role":"reviewer","run":"open","started_at":"2026-01-01T00:00:01Z","start_commit":%q,"record":{"id":%q}}]
	}`, worker, session, head, head, head, work, head, other, worker, head, review), &source); err != nil {
		t.Fatal(err)
	}
	input, err := convertTaskWorkflow(issue, stage, team, source, nil)
	if err != nil {
		t.Fatal(err)
	}
	kept := findImportAttempt(input.Attempts, review)
	if kept == nil || !kept.Current || kept.Task != "review" || kept.Report != nil || len(kept.Launches) != 1 || len(kept.Inputs) != 0 {
		t.Fatalf("the renamed plan did not retain its exact serving review without importable input evidence: %+v", kept)
	}
	launch := kept.Launches[0]
	if launch.Session != session || launch.Number != 3 || launch.Placement == nil || launch.Placement.Revision != head ||
		!launch.Retired || importedLaunchResult(t, launch) != report.CheckoutMismatch {
		t.Fatalf("the retained review accepted a checkout without its required input: %+v", launch)
	}
	run := source.Runs[2]
	kept.Inputs = []dispatch.WorkflowInput{{Attempt: work, Attests: true}}
	if err := verifyImportedReviewInputs(issue, source.LegacyTaskSource, stage.Tasks, run, *kept, head); err != nil {
		t.Fatalf("the same renamed review lost its exact earlier attestation: %v", err)
	}
	kept.Inputs[0].Attempt = other
	if err := verifyImportedReviewInputs(issue, source.LegacyTaskSource, stage.Tasks, run, *kept, head); err == nil {
		t.Fatal("a different producer at the same head was accepted as the attested input")
	}
}

func TestTaskWorkflowImportForwardsTheOwnedLinkedReview(t *testing.T) {
	t.Parallel()
	t.Run("matching input head", func(t *testing.T) { checkOwnedLinkedReview(t, true, false) })
	t.Run("verified positional join", func(t *testing.T) { checkOwnedLinkedReview(t, false, true) })
	t.Run("uncovered positional input", func(t *testing.T) { checkOwnedLinkedReview(t, false, false) })
}

func checkOwnedLinkedReview(t *testing.T, matching, joined bool) {
	t.Helper()
	const issue, repo = "LEGION-209", "acme/widgets"
	const attempt, importID = "1816ef6e-6fec-404e-a875-0676e003dfb2", "3c4c93af-ed3a-4cb9-b80c-cd6cc4706fab"
	const implementation = "e790adc4-ccae-4197-b13a-db7fe138f269"
	const worker, session = "legion-legion-legion-209-reviewer", "session-0123456789abcdef"
	const oldHead, reviewedHead = "a4ba76b44b4d357cb77483639d9f411355408968", "b4ba76b44b4d357cb77483639d9f411355408968"
	pool := isolatedOutboxPool(t)
	st, err := store.Open(t.Context(), pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	st.Pool().UseProject("LEGION")
	ctx := t.Context()
	if _, err := st.Pool().Exec(ctx, `insert into issues (key, project, tree, title, phase, generation, status, rank, last_dispatch_seq)
		values ($1, 'LEGION', $1, 'A retained linked review', 'implementing', 1, 'in_progress', 'A', 1)`, issue); err != nil {
		t.Fatal(err)
	}
	inputHead := oldHead
	if matching {
		inputHead = reviewedHead
	}
	joinedHead := ""
	if joined {
		joinedHead = reviewedHead
	}
	now := time.Now().UTC()
	at := now.Format(time.RFC3339Nano)
	earlier := now.Add(-time.Second).Format(time.RFC3339Nano)
	launchHead := oldHead
	if !matching && !joined {
		launchHead = reviewedHead
	}
	legacy := fmt.Appendf(nil, `{"issue":{"repo":%q},"claims":[{"token":%q,"session":%q,"generation":3,
		"role":"reviewer","serving_generation":1,"served_entry":4,"review_launch_head":%q,"review_launch_generation":3}],
		"tasks":[{"generation":1,"task":"change","joined_head":%q,"joined_inputs":{"change":%q}}],
		"attestations":[{"generation":1,"task":"change","attester":"change","position":2,"entry":4,"source_head":%q}],
		"runs":[{"generation":1,"task":"change","kind":"step","place":1,"starts":1,"role":"implementer",
		  "run":"ended","started_at":%q,"end_commit":%q,"record":{"id":%q,"session":"implementation-session","result":"passed"}},
		 {"generation":1,"task":"change","kind":"step","place":2,"starts":1,"entry":4,"claim":%q,"role":"reviewer",
		  "run":"open","started_at":%q,"start_commit":%q,"pr_repo":%q,"pr_number":42,"record":{"id":%q}}]}`,
		repo, worker, session, launchHead, joinedHead, inputHead, inputHead, earlier, inputHead, implementation, worker, at, oldHead, repo, attempt)
	if _, err := st.Pool().Exec(ctx, `insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy)
		values ($1, 'LEGION', $2::uuid, 1,
		'[{"id":"implementation","role":"implementer","type":"implementation","generation":1,"legacy_task":"change","legacy_place":1},
		  {"id":"review","role":"reviewer","type":"review","generation":1,"legacy_task":"change","legacy_place":2,"attests":["implementation"]}]', $3::jsonb)`,
		issue, importID, legacy); err != nil {
		t.Fatal(err)
	}
	receipt := fmt.Appendf(nil, `{"request":%q,"issue":%q,"repo":%q,"number":77,"head":%q,"event":"approve","claim":%q,
		"session":%q,"entry":4,"process_generation":3,"review_id":4201,"submitted_at":%q,"recorded_at":%q}`,
		fmt.Sprintf("%064x", 1), issue, repo, reviewedHead, worker, session, at, at)
	if _, err := st.Pool().Exec(ctx, `insert into submitted_reviews select * from jsonb_populate_record(null::submitted_reviews, $1::jsonb)`,
		receipt); err != nil {
		t.Fatal(err)
	}
	facts := report.Facts{Summary: "Linked pull request approved", Verdict: "pass", Commit: reviewedHead,
		Body: fmt.Sprintf(`{"head":%q,"review":{"verdict":"approve","reviewId":4201,"pullRequest":"https://github.com/acme/widgets/pull/77"}}`, reviewedHead)}
	before, err := store.ReadTaskWorkflowImport(ctx, st.Pool(), issue)
	if err != nil {
		t.Fatal(err)
	}
	matched, err := store.StageLegacyTaskWorkflowReport(ctx, st.Pool(), issue, worker, session, 3, facts)
	if !matching && !joined {
		var refusal *store.InvalidLegacyTaskReport
		if !matched || !errors.As(err, &refusal) || refusal.Refusal.Code != "HANDOFF_REVIEW_INPUT_UNCOVERED" {
			t.Fatalf("review of a different head staged against the old input: matched %t, error %v", matched, err)
		}
		after, err := store.ReadTaskWorkflowImport(ctx, st.Pool(), issue)
		if err != nil || !bytes.Equal(after.Legacy, before.Legacy) || !bytes.Equal(after.Tasks, before.Tasks) || after.Payload != nil {
			t.Fatalf("the refused review changed the retained graph or checkout: %+v, %v", after, err)
		}
		pending, err := store.ReadTaskWorkflowReports(ctx, st.Pool(), issue)
		if err != nil || len(pending) != 0 {
			t.Fatalf("the refused review queued a report: %+v, %v", pending, err)
		}
		var savedHead string
		if err := st.Pool().QueryRow(ctx, `select head from submitted_reviews where issue = $1 and review_id = 4201`, issue).Scan(&savedHead); err != nil || savedHead != reviewedHead {
			t.Fatalf("the original GitHub review was lost: %q, %v", savedHead, err)
		}
		checkLinkedReviewRollback(t, before, issue, attempt, implementation, inputHead, facts, false)
		var source legacyTaskWorkflow
		if err := json.Unmarshal(before.Legacy, &source); err != nil {
			t.Fatal(err)
		}
		input, err := convertTaskWorkflow(issue, before, "dc71e194-aeb3-4c57-9066-44cf30e0538a", source, nil)
		if err != nil {
			t.Fatal(err)
		}
		review := findImportAttempt(input.Attempts, attempt)
		if review == nil || !review.Current || review.Report != nil || len(review.Launches) != 1 ||
			!slices.Equal(review.Inputs, []dispatch.WorkflowInput{{Attempt: implementation, Attests: true}}) {
			t.Fatalf("conversion changed the owed review or its input: %+v", review)
		}
		launch := review.Launches[0]
		result := importedLaunchResult(t, launch)
		if launch.Number != 3 || launch.Session != session || launch.Placement == nil || launch.Placement.Revision != reviewedHead ||
			!launch.Retired || result != report.CheckoutMismatch {
			t.Fatalf("conversion did not retain and fence the actual B checkout: %+v at %+v, wire result %q", launch, launch.Placement, result)
		}
		return
	}
	if err != nil || !matched {
		t.Fatalf("stage the linked review of the original launch: matched %t, %v", matched, err)
	}
	staged, err := store.ReadTaskWorkflowImport(ctx, st.Pool(), issue)
	if err != nil {
		t.Fatal(err)
	}
	checkLinkedReviewRollback(t, staged, issue, attempt, implementation, inputHead, facts, true)

	var mu sync.Mutex
	var binding string
	var submitted bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "PUT /api/v2/issues/" + issue + "/workflow/import":
			var input dispatch.TaskWorkflowImport
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil || input.ID != importID || input.Plan == nil {
				t.Errorf("could not read the exact task import: %+v, %v", input, err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			review := findImportAttempt(input.Attempts, attempt)
			producer := findImportAttempt(input.Attempts, implementation)
			if len(input.Attempts) != 2 || review == nil || producer == nil || producer.Report == nil || producer.Report.Commit != inputHead ||
				!slices.Equal(review.Inputs, []dispatch.WorkflowInput{{Attempt: implementation, Attests: true}}) || len(review.Launches) != 1 {
				t.Errorf("import did not retain the attesting review and its exact completed input: %+v", input.Attempts)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			launch := review.Launches[0]
			if launch.Number != 3 || launch.Session != session || launch.BindingID == "" || launch.Placement == nil ||
				launch.Placement.Revision != reviewedHead || launch.Placement.Repository != repo || launch.Placement.PullRequest != 77 {
				t.Errorf("import launch = %+v at %+v, want the original launch bound to linked pull request #77 at %s", launch, launch.Placement, reviewedHead)
				w.WriteHeader(http.StatusConflict)
				return
			}
			binding = launch.BindingID
			_ = json.NewEncoder(w).Encode(dispatch.TaskWorkflowImportReceipt{ID: importID, Plan: input.Plan.ID})
		case "PUT /api/v2/issues/" + issue + "/runs/" + attempt + "/report":
			var result report.Submission
			if err := json.NewDecoder(r.Body).Decode(&result); err != nil || binding == "" || result.BindingID != binding ||
				result.Launch != 3 || result.Session != session || !result.Facts.SameAs(facts) {
				t.Errorf("forwarded report did not match the imported launch and review: %+v, %v", result, err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			submitted = true
			_ = json.NewEncoder(w).Encode(report.Receipt{ID: "39aab19d-b71c-44cf-9066-44cf30e0538a", Issue: issue,
				Run: attempt, Launch: 3, Session: session, Status: report.Accepted, Facts: result.Facts})
		default:
			t.Errorf("unexpected import request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	w := workflowRuntime{pool: st.Pool(), dispatch: dispatch.New(server.URL, api.DaemonAPIVersion(), nil), engine: new(workflow.Engine)}
	if err := w.prepareTaskWorkflow(ctx, issue); err != nil {
		t.Fatalf("forward the owned linked review: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !submitted {
		t.Fatal("Dispatch did not receive the review on its imported launch")
	}
}

func importedLaunchResult(t *testing.T, launch dispatch.TaskImportLaunch) string {
	t.Helper()
	raw, err := json.Marshal(launch)
	if err != nil {
		t.Fatal(err)
	}
	var wire struct {
		Result string `json:"result"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatal(err)
	}
	return wire.Result
}

func checkLinkedReviewRollback(t *testing.T, stage store.TaskWorkflowImportStage, issue, reviewID, inputID, inputHead string, facts report.Facts, want bool) {
	t.Helper()
	var source legacyTaskWorkflow
	if err := json.Unmarshal(stage.Legacy, &source); err != nil {
		t.Fatal(err)
	}
	imported, err := convertTaskWorkflow(issue, stage, "dc71e194-aeb3-4c57-9066-44cf30e0538a", source, nil)
	if err != nil {
		t.Fatal(err)
	}
	review := findImportAttempt(imported.Attempts, reviewID)
	input := findImportAttempt(imported.Attempts, inputID)
	if review == nil || input == nil || len(review.Launches) != 1 || input.Report == nil || input.Report.Commit != inputHead ||
		!slices.Equal(review.Inputs, []dispatch.WorkflowInput{{Attempt: inputID, Attests: true}}) {
		t.Fatalf("the rollback fixture lost the original attesting edge: %+v", imported.Attempts)
	}
	stage.Imported = true
	stage.Payload, err = json.Marshal(imported)
	if err != nil {
		t.Fatal(err)
	}
	plan := imported.Plan.WorkflowPlan
	for _, task := range imported.Plan.Tasks {
		plan.Tasks = append(plan.Tasks, task.WorkflowTask)
	}
	launch := review.Launches[0].WorkflowLaunch
	receipt := report.Receipt{ID: "review-receipt", Issue: issue, Run: reviewID, Launch: launch.Number, Session: launch.Session,
		Status: report.Applied, Facts: facts}
	snapshot := dispatch.WorkflowSnapshot{Issue: issue, Open: true, Plan: &plan, Attempts: []dispatch.WorkflowAttempt{
		{ID: inputID, Task: input.Task, TeamRun: input.TeamRun, Decision: "pass", Report: input.Report},
		{ID: reviewID, Task: review.Task, TeamRun: review.TeamRun, Launches: []dispatch.WorkflowLaunch{launch}, Decision: "pass", Report: &receipt},
	}}
	rows, err := retainedReportsForRollback(snapshot, stage)
	if !want {
		if err == nil || !strings.Contains(err.Error(), "has no verified coverage") || len(rows) != 0 {
			t.Fatalf("rollback projected a review that did not cover its original input: %+v, %v", rows, err)
		}
		return
	}
	if err != nil || len(rows) != 1 || rows[0].receipt.ID != receipt.ID || !rows[0].receipt.Facts.SameAs(facts) ||
		rows[0].launch.Run != reviewID || rows[0].launch.Session != launch.Session {
		t.Fatalf("rollback lost the authorized review and original launch: %+v, %v", rows, err)
	}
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
