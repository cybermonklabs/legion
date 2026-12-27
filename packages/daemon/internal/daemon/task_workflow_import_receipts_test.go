package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/issuelock"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

func TestTaskImportAcknowledgesOnlyTheCurrentDecidedReceipt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name         string
		decision     string
		otherReceipt bool
		retired      bool
		wantApply    bool
		wantWait     bool
	}{
		{name: "canonical decision", decision: "pass", wantApply: true},
		{name: "standing report has no decision", wantWait: true},
		{name: "decision belongs to another receipt", decision: "pass", otherReceipt: true, wantWait: true},
		{name: "original launch has retired", decision: "pass", retired: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const project, issue = "LEGION", "LEGION-209"
			const run, binding = "747d183e-25bf-4752-8210-e39d433a1a1d", "6f674680-2844-4650-a19e-04099862c6b1"
			const session, id = "original-session", "dd0a9674-2a88-4ecc-a34e-04092bf6c542"
			ctx := t.Context()
			pool := isolatedOutboxPool(t)
			putOutboxIssue(t, pool, record.NewStore(), record.Issue{
				Key: issue, Project: project, Tree: issue, Title: "The retained implementation",
				Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "A", LastDispatchSeq: 1,
			})
			launch := record.ReportLaunch{Issue: issue, Run: run, Launch: 3, Session: session, BindingID: binding,
				Claim: "legion-legion-legion-209-implementer", Role: "implementer"}
			if _, err := pool.Exec(ctx, `insert into workflow_report_launches (issue, run, launch, claim, role, session, binding_id)
				values ($1, $2::uuid, $3, $4, $5, $6, $7::uuid)`, issue, run, launch.Launch, launch.Claim, launch.Role, session, binding); err != nil {
				t.Fatal(err)
			}
			receipt := report.Receipt{ID: id, Issue: issue, Run: run, Launch: 3, Session: session,
				Status: report.Accepted, Facts: report.Facts{Summary: "the original work", Commit: "original-head"}}
			saved := receipt
			if row.otherReceipt {
				saved.ID = "cba0fba5-e0f8-46f6-aff2-ca27346c1211"
			}
			var applications atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				switch req.Method + " " + req.URL.Path {
				case "GET /api/v2/issues/" + issue + "/workflow":
					_ = json.NewEncoder(w).Encode(dispatch.WorkflowSnapshot{
						Issue: issue, Project: project, Revision: 1, Open: true,
						Attempts: []dispatch.WorkflowAttempt{{ID: run, Current: true, Decision: row.decision, Report: &saved,
							Launches: []dispatch.WorkflowLaunch{{Session: session, Number: 3, Retired: row.retired}}}},
					})
				case "PUT /api/v2/issues/" + issue + "/runs/" + run + "/report-applications/" + id:
					applications.Add(1)
					w.WriteHeader(http.StatusOK)
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			t.Cleanup(server.Close)
			client := dispatch.New(server.URL, api.DaemonAPIVersion(), nil)
			workflow := &workflowRuntime{dispatch: client, pool: pool}
			acked, err := workflow.acknowledgeImportedReport(ctx, client, launch, receipt)
			if acked != row.wantApply || (err != nil) != row.wantWait || row.wantWait && !errors.Is(err, wait.ErrWaiting) {
				t.Fatalf("acknowledgement was %t with error %v, want application %t and wait %t", acked, err, row.wantApply, row.wantWait)
			}
			var retired bool
			if err := pool.QueryRow(ctx, `select retired from workflow_report_launches where run = $1::uuid and launch = 3`, run).Scan(&retired); err != nil {
				t.Fatal(err)
			}
			wantCount := int32(0)
			if row.wantApply {
				wantCount = 1
			}
			if count := applications.Load(); count != wantCount || retired != row.wantApply {
				t.Fatalf("Dispatch applications = %d and local retired = %t, want %d and %t", count, retired, wantCount, row.wantApply)
			}
		})
	}
}

func TestAnAcceptedRunReportReachesThePositionalCompleterOnlyForARunTheImportDidNotStage(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name         string
		staged       string
		imported     bool
		wantComplete bool
		wantWait     bool
	}{
		{name: "an issue with no staged import", wantComplete: true},
		{name: "a run started after its issue was staged", staged: "another run", wantComplete: true},
		{name: "a staged run before its import", staged: "this run", wantWait: true},
		{name: "a staged run after its import", staged: "this run", imported: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const issue = "LEGION-209"
			ctx := t.Context()
			pool, records, _, launch := reportLaunchFixture(t, supervise.Claim{Issue: issue, Role: claim.RoleImplementer,
				Token: mustClaimToken(t, issue, claim.RoleImplementer), Session: "ses-implementer", Generation: 1})
			if row.staged != "" {
				staged := launch.Run
				if row.staged == "another run" {
					staged = "0b6f1c56-62a4-4f0e-9a0e-55d3f4a7c2e1"
				}
				legacy := fmt.Sprintf(`{"runs":[{"task":"work","kind":"step","place":1,"starts":1,"generation":1,"run":"open","record":{"id":%q}}]}`, staged)
				if _, err := pool.Exec(ctx, `insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy)
					values ($1, 'LEGION', 'a14636ce-54a0-4696-a656-8022d6d9bc70', 1, '[]', $2::jsonb)`, issue, legacy); err != nil {
					t.Fatal(err)
				}
			}
			if row.imported {
				payload := fmt.Sprintf(`{"import_id":"a14636ce-54a0-4696-a656-8022d6d9bc70","attempts":[{"id":%q,"task":"work",
					"team_run":"3c4c93af-ed3a-4cb9-b80c-cd6cc4706fab","current":true,
					"launches":[{"number":%d,"session":%q,"retired":false,"binding_id":%q}]}]}`, launch.Run, launch.Launch, launch.Session, launch.BindingID)
				if _, err := pool.Exec(ctx, `update task_workflow_imports set payload = $2::jsonb, receipt = '{}'::jsonb, imported_at = now()
					where issue = $1`, issue, payload); err != nil {
					t.Fatal(err)
				}
			}
			receipt := report.Receipt{ID: "dd0a9674-2a88-4ecc-a34e-04092bf6c542", Issue: issue, Run: launch.Run, Launch: launch.Launch,
				Session: launch.Session, Status: report.Accepted, Facts: report.Facts{Summary: "implemented", Commit: "the-head"}}
			var applications atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				runPath := "/api/v2/issues/" + issue + "/runs/" + launch.Run
				switch req.Method + " " + req.URL.Path {
				case "GET " + runPath + "/reports/" + receipt.ID:
					_ = json.NewEncoder(w).Encode(receipt)
				case "PUT " + runPath + "/report-applications/" + receipt.ID:
					applications.Add(1)
					w.WriteHeader(http.StatusOK)
				case "GET /api/v2/issues/" + issue + "/workflow":
					_ = json.NewEncoder(w).Encode(dispatch.WorkflowSnapshot{Issue: issue, Project: "LEGION", Revision: 1, Open: true,
						Attempts: []dispatch.WorkflowAttempt{{ID: launch.Run, Current: true, Decision: "pass", Report: &receipt,
							Launches: []dispatch.WorkflowLaunch{{Number: launch.Launch, Session: launch.Session}}}}})
				default:
					t.Errorf("unexpected Dispatch request %s %s", req.Method, req.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			t.Cleanup(server.Close)
			var completed []string
			w := &workflowRuntime{pool: pool, records: records, dispatch: dispatch.New(server.URL, api.DaemonAPIVersion(), nil),
				dispatchProject: "LEGION", issueLocks: &issuelock.Locks{}, log: quietLogger(),
				completeReport: func(_ context.Context, got record.ReportLaunch, settled report.Receipt) (string, string, error) {
					completed = append(completed, got.Run+"/"+settled.ID)
					return report.Applied, "", nil
				}}
			err := w.readRunReport(ctx, issue, record.RunReportRead{Run: launch.Run, Launch: launch.Launch, Receipt: receipt.ID})
			if row.wantWait != errors.Is(err, wait.ErrWaiting) || !row.wantWait && err != nil {
				t.Fatalf("reading the accepted report = %v, want a wait for the import %t", err, row.wantWait)
			}
			var want []string
			if row.wantComplete {
				want = []string{launch.Run + "/" + receipt.ID}
			}
			if !slices.Equal(completed, want) {
				t.Fatalf("the positional completer took %v, want %v", completed, want)
			}
			var retired bool
			if err := pool.QueryRow(ctx, `select retired from workflow_report_launches where run = $1::uuid and launch = $2`,
				launch.Run, int64(launch.Launch)).Scan(&retired); err != nil {
				t.Fatal(err)
			}
			settled := !row.wantWait
			if applied := applications.Load() == 1; applied != settled || retired != settled {
				t.Fatalf("Dispatch applications %d and local retired %t, want the report applied and retired %t", applications.Load(), retired, settled)
			}
		})
	}
}
