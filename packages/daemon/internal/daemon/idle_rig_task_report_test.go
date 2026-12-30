package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// renewTask has Dispatch give the issue's role task a new attempt with the text, as the move test's giveTaskWork
// does, and announce the change on the issue's history, so the daemon reads the workflow and delivers the new
// attempt's launch. It answers the new attempt.
func (r *idleWakeRig) renewTask(t *testing.T, issue idleRigIssue, text string) string {
	t.Helper()
	ctx := context.Background()
	st, err := testpg.OpenStore(ctx, r.cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	defer st.Close()
	attempt := r.tasks.renew(ctx, st, issue.key, issue.role, text)
	r.board.mu.Lock()
	held := r.board.issues[issue.key]
	held.listedSeq = r.board.lastSeq(issue.key) + 1
	r.board.issues[issue.key] = held
	seq := held.listedSeq
	r.board.mu.Unlock()
	r.publishDispatch("notifications.dispatch.issue."+issue.key+"."+report.TaskChangedEvent, map[string]any{
		"issue_key": issue.key, "artifact_id": nil, "project": r.cfg.Project, "seq": seq, "type": report.TaskChangedEvent,
		"actor": map[string]string{"kind": "system", "id": "task-workflow"}, "notify": true,
		"created_at": time.Now().UTC().Format(time.RFC3339Nano), "payload": report.TaskChanged{Task: string(issue.role)},
	})
	return attempt
}

// receiptOf is the report Dispatch accepted for the attempt, which its workflow shows on that attempt. w.mu is held.
func (w *idleRigTaskWork) receiptOf(issue, attempt string) *report.Receipt {
	receipt, reported := w.reports[issue+"/"+attempt]
	if !reported {
		return nil
	}
	return &receipt
}

// reportDone has the agent of the role's current attempt report its task finished, as an agent does once its
// work is done: Dispatch accepts the report for the attempt's last launch, which must be bound to a session, shows
// it on that attempt from then on, and keeps the receipt for a read of the run's report. It answers false while
// the attempt holds no launch bound to a session.
func (w *idleRigTaskWork) reportDone(issue string, role claim.Role) (report.Receipt, bool) {
	w.mu.Lock()
	var attempt string
	for _, given := range w.held[issue] {
		if given.key == string(role) {
			attempt = given.attempt
		}
	}
	rows := w.launches[issue+"/"+attempt]
	if attempt == "" || len(rows) == 0 || rows[len(rows)-1].Session == "" {
		w.mu.Unlock()
		return report.Receipt{}, false
	}
	last := rows[len(rows)-1]
	receipt := report.Receipt{ID: uuid.NewString(), Issue: issue, Run: attempt, Launch: last.Number, Session: last.Session,
		Status: report.Accepted, Facts: report.Facts{Summary: "The " + string(role) + " task of " + issue + " is done."}}
	w.reports[issue+"/"+attempt] = receipt
	w.mu.Unlock()
	board := w.rig.board
	board.mu.Lock()
	defer board.mu.Unlock()
	if board.runReports == nil {
		board.runReports = map[string]report.Receipt{}
	}
	board.runReports[issue+"/"+attempt] = receipt
	return receipt, true
}

// reportTask has the agent of the issue's role report its task finished once its launch is bound, and Dispatch
// announce the report on the issue's history. It then waits until the daemon settles the delivery of the task's
// launch, as it does once Dispatch's workflow shows the task's report (workflowRuntime.settleTaskDelivery). Until
// then the claim refuses every other delivery, an operator's or a production check's (supervise.Machine.queue).
func (r *idleWakeRig) reportTask(t *testing.T, issue idleRigIssue) {
	t.Helper()
	var receipt report.Receipt
	idleRigEventually(t, "the "+string(issue.role)+" task of "+issue.key+" launched and bound to a session, to report", func() bool {
		var reported bool
		receipt, reported = r.tasks.reportDone(issue.key, issue.role)
		return reported
	})
	r.board.mu.Lock()
	held := r.board.issues[issue.key]
	held.listedSeq = r.board.lastSeq(issue.key) + 1
	r.board.issues[issue.key] = held
	seq := held.listedSeq
	r.board.mu.Unlock()
	r.publishDispatch("notifications.dispatch.issue."+issue.key+"."+report.Event, map[string]any{
		"issue_key": issue.key, "artifact_id": nil, "project": r.cfg.Project, "seq": seq, "type": report.Event,
		"actor": map[string]string{"kind": "session", "id": receipt.Session}, "notify": true,
		"created_at": time.Now().UTC().Format(time.RFC3339Nano), "payload": report.Wake{Run: receipt.Run, Receipt: receipt.ID},
	})
	token := r.roleToken(issue, issue.role)
	idleRigEventually(t, "the report of "+string(token)+"'s task to settle the delivery of its launch", func() bool {
		return r.api.claim(token).Pending == nil
	})
}
