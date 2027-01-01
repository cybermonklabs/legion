package daemon

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/wait"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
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
