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
	"sync"
	"testing"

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
