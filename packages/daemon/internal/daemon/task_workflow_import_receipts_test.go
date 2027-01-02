package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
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
		otherBinding bool
		otherProject bool
		wantApply    bool
		wantWait     bool
	}{
		{name: "canonical decision", decision: "pass", wantApply: true},
		{name: "standing report has no decision", wantWait: true},
		{name: "decision belongs to another receipt", decision: "pass", otherReceipt: true, wantWait: true},
		{name: "decision belongs to another launch binding", decision: "pass", otherBinding: true, wantWait: true},
		{name: "original launch has retired", decision: "pass", retired: true},
		{name: "workflow belongs to another project", decision: "pass", otherProject: true},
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
			var givenBinding string
			if row.otherBinding {
				givenBinding = "97aeca2b-34e0-4be5-a56f-0f12d5bdcef9"
			}
			var applications atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				switch req.Method + " " + req.URL.Path {
				case "GET /api/internal/issues/" + issue + "/workflow":
					snapshotProject := project
					if row.otherProject {
						snapshotProject = "OSSV"
					}
					_ = json.NewEncoder(w).Encode(dispatch.WorkflowSnapshot{
						Issue: issue, Project: snapshotProject, Revision: 1, Open: true,
						Attempts: []dispatch.WorkflowAttempt{{ID: run, Current: true, Decision: row.decision, Report: &saved,
							Launches: []dispatch.WorkflowLaunch{{Session: session, Number: 3, BindingID: givenBinding, Retired: row.retired}}}},
					})
				case "POST /api/internal/issues/" + issue + "/runs/" + run + "/reports/" + id + "/settle":
					var settled report.Settlement
					if err := json.NewDecoder(req.Body).Decode(&settled); err != nil || settled != (report.Settlement{State: report.Applied}) {
						t.Errorf("settled the imported report as %+v (%v), want it applied", settled, err)
					}
					applications.Add(1)
					_ = json.NewEncoder(w).Encode(receipt)
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			t.Cleanup(server.Close)
			client := dispatch.New(server.URL, api.DaemonAPIVersion(), nil)
			workflow := &workflowRuntime{dispatch: client, pool: pool}
			acked, err := workflow.acknowledgeImportedReport(ctx, client, launch, receipt)
			if acked != row.wantApply || (err != nil) != (row.wantWait || row.otherProject) ||
				row.wantWait != errors.Is(err, wait.ErrWaiting) {
				t.Fatalf("acknowledgement was %t with error %v, want application %t, wait %t and refusal %t", acked, err, row.wantApply, row.wantWait, row.otherProject)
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

func TestAReportOutsideTheImportSnapshotFollowsTheNativeTaskDecision(t *testing.T) {
	t.Parallel()
	const issue, project = "LEGION-209", "LEGION"
	const importID = "fbaf19ff-748f-42a5-984a-4c16356d5032"
	const receiptID = "4e74923a-97a7-4402-bc06-1723da3a7f6c"
	ctx := t.Context()
	pool, records, _, launch := reportLaunchFixture(t, supervise.Claim{
		Issue: issue, Role: claim.RoleImplementer, Token: mustClaimToken(t, issue, claim.RoleImplementer),
		Generation: 1, Session: "ses-implementer",
	})
	payload, err := json.Marshal(dispatch.TaskWorkflowImport{ID: importID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into task_workflow_imports
		(issue, project, import_id, generation, tasks, legacy, payload, receipt, imported_at)
		values ($1, $2, $3::uuid, 0, '[]', '{}', $4::jsonb, jsonb_build_object('id', $3::uuid), now())`,
		issue, project, importID, payload); err != nil {
		t.Fatal(err)
	}
	receipt := report.Receipt{ID: receiptID, Issue: issue, Run: launch.Run, Launch: launch.Launch, Session: launch.Session,
		Status: report.Accepted, Facts: report.Facts{Summary: "implementation complete"}}
	var applications atomic.Int32
	var decided, settles atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.Method + " " + req.URL.Path {
		case "GET /api/internal/issues/" + issue + "/runs/" + launch.Run + "/reports/" + receiptID:
			_ = json.NewEncoder(w).Encode(receipt)
		case "GET /api/internal/issues/" + issue + "/workflow":
			snapshot := dispatch.WorkflowSnapshot{Issue: issue, Project: project, Revision: 1, Open: true}
			snapshot.Attempts = []dispatch.WorkflowAttempt{{ID: launch.Run, Current: true, Report: &receipt,
				Launches: []dispatch.WorkflowLaunch{{Session: launch.Session, Number: launch.Launch}}}}
			if decided.Load() {
				snapshot.Attempts[0].Decision = "pass"
			}
			_ = json.NewEncoder(w).Encode(snapshot)
		case "POST /api/internal/issues/" + issue + "/runs/" + launch.Run + "/reports/" + receiptID + "/settle":
			if !settles.Load() {
				answerNoRoute(w, req)
				return
			}
			var settled report.Settlement
			if err := json.NewDecoder(req.Body).Decode(&settled); err != nil || settled != (report.Settlement{State: report.Applied}) {
				t.Errorf("settled the report as %+v (%v), want it applied", settled, err)
			}
			applications.Add(1)
			_ = json.NewEncoder(w).Encode(receipt)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	workflow := &workflowRuntime{
		dispatch: dispatch.New(server.URL, api.DaemonAPIVersion(), nil),
		pool:     pool, records: records, issueLocks: &issuelock.Locks{}, log: quietLogger(),
		completeReport: func(context.Context, record.ReportLaunch, report.Receipt) (string, string, error) {
			return "", "", errors.New("the accepted report entered positional completion")
		},
	}
	read := record.RunReportRead{Run: launch.Run, Launch: launch.Launch, Receipt: receiptID}
	if err := workflow.readRunReport(ctx, issue, read); !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("before the native task decision, reading the report returned %v, want it to wait", err)
	}
	if count := applications.Load(); count != 0 {
		t.Fatalf("applied %d reports before the native decision, want none", count)
	}

	bindingRetired := func() (retired bool) {
		t.Helper()
		if err := pool.QueryRow(ctx, `select retired from workflow_report_launches where run = $1::uuid and launch = $2`,
			launch.Run, launch.Launch).Scan(&retired); err != nil {
			t.Fatal(err)
		}
		return retired
	}
	decided.Store(true)
	for range 2 {
		if err := workflow.readRunReport(ctx, issue, read); !dispatch.NoRoute(err) || bindingRetired() {
			t.Fatalf("read the report at a Dispatch that settles none: %v, with the binding retired = %t; want its NO_ROUTE and a binding that stays", err, bindingRetired())
		}
	}
	settles.Store(true)
	for range 2 {
		if err := workflow.readRunReport(ctx, issue, read); err != nil {
			t.Fatalf("read the report after the native task decision: %v", err)
		}
	}
	if count, retired := applications.Load(), bindingRetired(); count != 1 || !retired {
		t.Fatalf("Dispatch applications = %d and positional report binding retired = %t, want one application and a retired binding", count, retired)
	}
}
