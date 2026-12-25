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
		values ('LEGION-209', 'LEGION', 'LEGION-209', 'A live implementation', 'implementing', 1, 'in_progress', 'A', 1);
		insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy)
		values ('LEGION-209', 'LEGION', '3c4c93af-ed3a-4cb9-b80c-cd6cc4706fab', 1,
			'[{"id":"implementation","role":"implementer","type":"implementation","generation":1,"legacy_task":"implementation","legacy_place":1,"needs":[],"merges":false,"body":"Read the pinned input.\n\nInclude the exact revision."}]',
			'{"plan_versions":[{"generation":1,"version":2,"source":"owner","artifact_id":"dc71e194-aeb3-45ee-991c-29a9859e8cc2"}],
			"claims":[{"token":"legion-legion-legion-209-implementer","session":"session-0123456789abcdef","generation":3}],
			"runs":[{"task":"implementation","kind":"step","place":1,"starts":7,"generation":1,"run":"open",
			"role":"implementer","branch":"legion/LEGION-209","claim":"legion-legion-legion-209-implementer",
			"record":{"id":"1816ef6e-6fec-404e-a875-0676e003dfb2"}}]}');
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
	if err := json.Unmarshal(fmt.Appendf(nil, `{"claims":[{"token":%q,"session":%q,"generation":3,"review_launch_head":%q,"review_launch_generation":3}]}`,
		worker, session, replacement), &source); err != nil {
		t.Fatal(err)
	}
	run := store.LegacyTaskRun{Generation: 1, Task: "change", Kind: "step", Place: 2, Starts: 1, Claim: worker,
		Role: "reviewer", State: "open", StartCommit: original, Branch: "legion/LEGION-209", PRRepo: "acme/widgets", PRNumber: 42}
	task := legacyTaskDefinition{WorkflowTask: dispatch.WorkflowTask{ID: "review", Role: "reviewer"}}
	prior := store.LegacyTaskBinding{Run: attempt, Number: 2, Session: session, ID: "39aab19d-b71c-44cf-9066-44cf30e0538a", Retired: true}
	launches := source.launches(attempt, issue, task, run, []store.LegacyTaskBinding{prior})
	if len(launches) != 2 || launches[0].Number != 2 || launches[0].BindingID != prior.ID || launches[0].Placement == nil ||
		launches[0].Placement.Revision != original || launches[1].Number != 3 || launches[1].Session != session ||
		launches[1].Placement == nil || launches[1].Placement.Revision != replacement ||
		launches[1].Placement.Repository != "acme/widgets" || launches[1].Placement.PullRequest != 42 {
		t.Fatalf("retained launches = %+v, want the old placement unchanged and only the replacement process at %s", launches, replacement)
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
	legacy := fmt.Appendf(nil, `{"issue":{"repo":%q},"claims":[{"token":%q,"session":%q,"generation":3,"review_launch_head":%q,"review_launch_generation":3}],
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
