//go:build e2e

package daemon

// The idle rig's model of the report a task worker sends from its launch, which the live proofs in
// silent_worker_stopped_live_test.go and relaunch_plugin_contract_live_test.go send before each row. It builds only
// with those proofs: golangci lints this package with no build tags, where nothing else calls these helpers.

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// reportRefusal names why Dispatch would refuse a live report from the current attempt of the role's task of issue,
// or is empty when it would take one: the attempt's latest launch holds a session and a placement (envoy
// dispatch/api/issues/workflow_tasks.go:776-799), a binding (workflow_reports.go:904) and durable reports
// (workflow_reports.go:901-903), and is not retired, since Dispatch keeps a retired launch's report only as history
// (workflow_tasks.go:783); and the attempt holds no report yet.
func (w *idleRigTaskWork) reportRefusal(issue string, role claim.Role) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, _, refused := w.reportLaunchLocked(issue, role)
	return refused
}

func (w *idleRigTaskWork) reportLaunchLocked(issue string, role claim.Role) (int, dispatch.WorkflowLaunch, string) {
	at := slices.IndexFunc(w.held[issue], func(given idleRigTaskGiven) bool { return given.key == string(role) })
	if at < 0 || w.held[issue][at].attempt == "" {
		return 0, dispatch.WorkflowLaunch{}, "no current attempt of the rig holds it"
	}
	attempt := w.held[issue][at].attempt
	if _, reported := w.reports[issue+"/"+attempt]; reported {
		return 0, dispatch.WorkflowLaunch{}, "its attempt " + attempt + " already holds a report"
	}
	rows := w.launches[issue+"/"+attempt]
	if len(rows) == 0 {
		return 0, dispatch.WorkflowLaunch{}, "its attempt " + attempt + " holds no launch"
	}
	launch := rows[len(rows)-1]
	if launch.Retired || launch.Session == "" || launch.BindingID == "" || launch.Placement == nil {
		return 0, dispatch.WorkflowLaunch{}, fmt.Sprintf("the latest launch of its attempt %s holds no bound, placed launch with a session (%+v)", attempt, launch)
	}
	if launch.ReportWriteRoute != report.DurableWriteRoute {
		return 0, dispatch.WorkflowLaunch{}, fmt.Sprintf("the latest launch %d of its attempt %s names report write route %q, not %q: it holds no durable reports",
			launch.Number, attempt, launch.ReportWriteRoute, report.DurableWriteRoute)
	}
	return at, launch, ""
}

// report holds the report that the worker of the role's task of issue sends from its current launch, as Dispatch
// accepts a task report on an open issue (envoy dispatch/api/issues/workflow_tasks.go taskReportFor and
// workflow_reports.go):
//   - It binds to the current attempt's latest launch (reportRefusal).
//   - Its facts hold a summary (workflow_tasks.go:817-819), the handoff body an implementer's report must carry
//     (:820-829), and the exact commit of a task that produces work (TaskReportDecision, api/core/workflow_tasks.go:204-206):
//     the launch's placed revision, else head.
//   - Dispatch keeps the handoff and sets its ID and version on the receipt (workflow_reports.go:1012-1018), keeps the
//     receipt as accepted (:1020), where a read of the run's report and a retirement of the reported launch find it,
//     records the attempt's decision, which raises the readiness revision of the task's slot (RecordTaskDecision,
//     workflowstore/task_rounds.go:109-119; TaskReadinessChanged, task_plan.go:564-565), and queues a handoff.recorded
//     event (handoffs.go:137-141) and a workflow.report.accepted event that names the run and the receipt
//     (workflow_reports.go:1045).
//
// The rig keeps the receipt where the board's own report routes read it (liveDispatch.submitRunReport), stores both
// events at the issue's next two sequences, and publishes them as Dispatch's outbox does. A failure fails t, the test
// that asked for the report.
func (w *idleRigTaskWork) report(t testing.TB, issue string, role claim.Role, head string) report.Receipt {
	t.Helper()
	phase := report.HandoffPhase(string(role))
	if phase == "" {
		t.Fatalf("report the %s task of %s, a role whose report carries no handoff, which the rig does not model", role, issue)
	}
	w.mu.Lock()
	receipt, author, refused := w.keepReportLocked(issue, role, phase, head)
	w.mu.Unlock()
	if refused != "" {
		t.Fatalf("report the %s task of %s: %s", role, issue, refused)
	}
	for _, event := range []struct {
		kind    string
		payload map[string]any
	}{
		{"handoff.recorded", map[string]any{"handoff_id": receipt.HandoffID, "phase": phase, "version": receipt.HandoffVersion}},
		{report.Event, map[string]any{"run": receipt.Run, "receipt": receipt.ID}},
	} {
		_, stored, eventID := w.rig.board.storeNextOf(issue, func(seq int64) map[string]any {
			return map[string]any{"issue_key": issue, "project": w.project, "seq": seq, "type": event.kind, "actor": author,
				"notify": true, "created_at": time.Now().UTC().Format(time.RFC3339Nano), "payload": event.payload}
		})
		w.publishEvent(issue, event.kind, eventID, stored)
	}
	return receipt
}

// keepReportLocked keeps the receipt of report, with its handoff's ID and version, in the rig and on the board, while
// w.mu is held. It takes the board's lock after w.mu, as taskChangedLocked does.
func (w *idleRigTaskWork) keepReportLocked(issue string, role claim.Role, phase, head string) (report.Receipt, map[string]any, string) {
	at, launch, refused := w.reportLaunchLocked(issue, role)
	if refused != "" {
		return report.Receipt{}, nil, refused
	}
	attempt := w.held[issue][at].attempt
	commit := launch.Placement.Revision
	if !commitid.Valid(commit) {
		commit = head
	}
	summary := "The " + string(role) + " task of " + issue + " is done."
	body, err := json.Marshal(map[string]string{"summary": summary, "commit": commit})
	if err != nil {
		return report.Receipt{}, nil, "encode its handoff: " + err.Error()
	}
	receipt := report.Receipt{ID: fmt.Sprintf("00000000-0000-4000-8002-%012d", len(w.reports)+1), Issue: issue, Run: attempt,
		Launch: launch.Number, Session: launch.Session, Status: report.Accepted,
		Facts: report.Facts{Summary: summary, Commit: commit, Body: string(body)}}
	author := map[string]any{"kind": "session", "id": launch.Session,
		"act": map[string]any{"session": dispatch.DaemonSession(issue), "session_proven": true}}
	// The handoff takes the next version of its phase on the board, the count the board's own report path keeps, and
	// the receipt stands as the run's report there, as submitRunReport keeps one.
	receipt.HandoffID = fmt.Sprintf("00000000-0000-4000-8003-%012d", len(w.reports)+1)
	w.rig.board.mu.Lock()
	w.rig.board.handoffVersions[issue+"/"+phase]++
	receipt.HandoffVersion = w.rig.board.handoffVersions[issue+"/"+phase]
	w.rig.board.reportReceipts[receipt.ID] = receipt
	w.rig.board.latestReports["/api/v2/issues/"+issue+"/runs/"+attempt] = receipt.ID
	w.rig.board.mu.Unlock()
	w.reports[issue+"/"+attempt] = receipt
	w.held[issue][at].revision++
	return receipt, author, ""
}

// reportTask stands the role of issue as done with its task: the worker reports it from the launch it took, Dispatch
// holds that report (idleRigTaskWork.report), and the daemon drops the task's delivery. Only that report lets another
// delivery reach the worker: the claim keeps the delivery of its task launch, and refuses every other delivery while
// it does (supervise/delivery.go:398-400), until a workflow read shows the attempt's report for that launch
// (task_launch_delivery.go:27-58; supervise/delivery.go:1049-1055). So the report waits until the claim is idle with
// that delivery, and the wait after it reads the drop itself: the claim holds no delivery.
//
// The caller's own pieces do the reads and the waits, so a failure counts against the caller, under its own name and
// bound: client reads the claim and fails t, the caller's test, when a read fails or the daemon holds no such claim;
// wait(what, done) returns once done holds, and fails the caller's test, with the text what() gives then, when its
// bound runs out first. The first wait's text ends with what its last read found unmet.
func (r *idleWakeRig) reportTask(t *testing.T, client *daemon, issue idleRigIssue, wait func(what func() string, done func() bool)) {
	t.Helper()
	token := r.token(issue)
	holdsLaunchDelivery := func() bool {
		var held bool
		if err := r.pool.QueryRow(context.Background(), `select exists(select 1 from pending_task_deliveries where claim_token = $1 and task_launch is not null)`,
			string(token)).Scan(&held); err != nil {
			t.Fatalf("read whether %s holds the delivery of a task launch: %v", token, err)
		}
		return held
	}
	unmet := "no read yet"
	wait(func() string {
		return fmt.Sprintf("the %s of %s idle with the delivery of the task launch it took, to report the task (last read: %s)", issue.role, issue.key, unmet)
	}, func() bool {
		c := client.claim(token)
		switch {
		case c.Pending == nil:
			unmet = "the claim holds no delivery"
		case !holdsLaunchDelivery():
			unmet = "the claim holds delivery " + c.Pending.ID + ", and the store holds no task launch's delivery for the claim"
		case !claimHeldIn(c, supervise.StateIdle, nil):
			unmet = fmt.Sprintf("the daemon serves the claim as %s, in turn %t", c.State, c.InTurn)
		default:
			if stored := client.stored(token)(); stored != supervise.StateIdle {
				unmet = fmt.Sprintf("the store holds the claim %s, not %s", stored, supervise.StateIdle)
				break
			}
			if unmet = r.tasks.reportRefusal(issue.key, issue.role); unmet == "" {
				return true
			}
			unmet = "Dispatch would refuse the report: " + unmet
		}
		return false
	})
	receipt := r.tasks.report(t, issue.key, issue.role, idleRigHead(issue.key))
	wait(func() string {
		return fmt.Sprintf("the daemon dropping the delivery of the %s task of %s, whose report %s Dispatch holds", issue.role, issue.key, receipt.ID)
	}, func() bool {
		return client.claim(token).Pending == nil
	})
}
