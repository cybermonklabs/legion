package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"hash/crc32"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The tests below drive, through the real path, the ordinary close of an issue whose generated production task
// has not reported. Since SAMI-1 (daemon #17999, envoy #18000) Dispatch's generated production task runs a merge's
// after-merge checks, and the task needs its own report at the merge it checks, whatever the authored verdict of
// the Verification's check. The daemon adds no gate or step of its own. The daemon takes and launches the
// production task through its own task path (launchSelectedTask) on a scratch Dispatch built from this tree. A
// person records the after-merge check k1's pass at the merge, which is all an ordinary close needs past the
// Verification's checks on main (closeChecksRefusal, envoy issuekit/close_checks.go, read for a status write by
// readCloseChecksUnderSchema). Then a writer writes the status done with no close request: an ordinary close.
// The daemon's issue worker reconciles on each event Dispatch appended (taskIssueQueue.reconcile), with the hint
// intake builds for it (dispatchIssueEventHint, intake/task_issue.go). No production check and no close is written
// into the daemon database.

// TestAnAgentsOrdinaryCloseWaitsForTheProductionTasksReport is the red: an agent's token writes done while the
// production task's attempt has no report. Dispatch refuses it with a coded answer that names the task and the
// task's report at the merge, the one act that clears it, and the daemon keeps the task and its launch.
func TestAnAgentsOrdinaryCloseWaitsForTheProductionTasksReport(t *testing.T) {
	t.Parallel()
	rig := newHoldRig(t, holdAfterMergeVerification, true)
	before := rig.snapshot()
	if a, found := taskAttemptOf(before, rig.attempt); !found || !a.Current || a.Report != nil {
		t.Fatalf("setup: the production attempt %s is %+v (found %t), want it current with no report", rig.attempt, a, found)
	}
	rig.recordCheckPass()
	status, answer := rig.closeAs(asSession)
	closed := rig.snapshot()
	attempt, _ := taskAttemptOf(closed, rig.attempt)
	t.Logf("the agent's status write to done while the production attempt has no report answered %d %s; Dispatch shows the issue "+
		"open=%t status %q with the last close %q, and the production attempt current=%t with report %v", status, answer, closed.Open,
		closed.Status, rig.closeDisposition(), attempt.Current, attempt.Report)
	if status != http.StatusConflict || !strings.Contains(string(answer), "ISSUE_CHECKS_NOT_PASSING") ||
		!strings.Contains(string(answer), rig.key) || !strings.Contains(string(answer), "report at the merge") {
		t.Errorf("an agent's ordinary close of %s while the production task %s has no report answered %d %s; want 409 "+
			"ISSUE_CHECKS_NOT_PASSING that names the task and its report at the merge", rig.issue, rig.key, status, answer)
	}
	if !closed.Open || closed.Status == "done" {
		t.Errorf("Dispatch took an agent's ordinary close (%q) of %s while the production task %s's current attempt %s has no report "+
			"(PATCH status done answered %d); #18000 says the task needs its own report at the merge it checks",
			rig.closeDisposition(), rig.issue, rig.key, rig.attempt, status)
	}
	rig.requireProductionHeld(rig.reconcileAfter(before.Revision))
}

// TestAPersonsOrdinaryCloseKeepsItsAuthority is control (a): a person's ordinary close of the same issue passes,
// as on main. The refusal above is for a writer that is not a person.
func TestAPersonsOrdinaryCloseKeepsItsAuthority(t *testing.T) {
	t.Parallel()
	rig := newHoldRig(t, holdAfterMergeVerification, true)
	rig.recordCheckPass()
	status, answer := rig.closeAs(asPerson)
	closed := rig.snapshot()
	t.Logf("the person's status write to done while the production attempt has no report answered %d %s; Dispatch shows the issue "+
		"open=%t status %q with the last close %q", status, answer, closed.Open, closed.Status, rig.closeDisposition())
	if status != http.StatusOK || closed.Open || closed.Status != "done" || rig.closeDisposition() != "ordinary" {
		t.Errorf("a person's ordinary close of %s while the production task %s has no report answered %d %s, and Dispatch shows "+
			"open=%t status %q with the last close %q; want it closed done as an ordinary close", rig.issue, rig.key, status, answer,
			closed.Open, closed.Status, rig.closeDisposition())
	}
}

// TestAnAgentsOrdinaryClosePassesOnceTheProductionTaskReported is control (b): once the production task reported
// at the merge, an agent's ordinary close passes, whatever the report's verdict: the refusal holds only until
// that report exists.
func TestAnAgentsOrdinaryClosePassesOnceTheProductionTaskReported(t *testing.T) {
	t.Parallel()
	for _, verdict := range []string{"pass", "fail"} {
		t.Run(verdict, func(t *testing.T) {
			t.Parallel()
			rig := newHoldRig(t, holdAfterMergeVerification, true)
			rig.recordCheckPass()
			rig.reportProduction(verdict)
			reported := rig.snapshot()
			if a, found := taskAttemptOf(reported, rig.attempt); !found || a.Report == nil {
				t.Fatalf("setup: after its report the production attempt %s is %+v (found %t), want a report", rig.attempt, a, found)
			}
			status, answer := rig.closeAs(asSession)
			closed := rig.snapshot()
			t.Logf("the agent's status write to done after the production task's %s report answered %d %s; Dispatch shows the issue "+
				"open=%t status %q with the last close %q", verdict, status, answer, closed.Open, closed.Status, rig.closeDisposition())
			if status != http.StatusOK || closed.Open || closed.Status != "done" || rig.closeDisposition() != "ordinary" {
				t.Errorf("an agent's ordinary close of %s after the production task %s reported %s at the merge answered %d %s, and "+
					"Dispatch shows open=%t status %q; want it closed done", rig.issue, rig.key, verdict, status, answer, closed.Open, closed.Status)
			}
		})
	}
}

// TestAnAgentsOrdinaryCloseOfAnIssueWithNoPostMergeWorkCloses is control (c): the issue's Verification lists no
// check that runs after the merge, so its generated production task is not ready and holds no close
// (checkkit.ConfiguresPostMergeWork). An agent's ordinary close passes as on main.
func TestAnAgentsOrdinaryCloseOfAnIssueWithNoPostMergeWorkCloses(t *testing.T) {
	t.Parallel()
	rig := newHoldRig(t, holdNoPostMergeVerification, false)
	status, answer := rig.closeAs(asSession)
	closed := rig.snapshot()
	t.Logf("the agent's status write to done of an issue with no post-merge work answered %d %s; Dispatch shows the issue "+
		"open=%t status %q with the last close %q\n%s", status, answer, closed.Open, closed.Status, rig.closeDisposition(), holdShow(closed))
	if status != http.StatusOK || closed.Open || closed.Status != "done" || rig.closeDisposition() != "ordinary" {
		t.Errorf("an agent's ordinary close of %s, whose Verification configures no work after the merge, answered %d %s, and "+
			"Dispatch shows open=%t status %q; want it closed done", rig.issue, status, answer, closed.Open, closed.Status)
	}
}

// TestAnAgentsOrdinaryCloseWithNoMergedHeadAttributedWaitsForTheProductionTasksReport is the red of the edge
// where the workflow holds the input task's delivered merge while no merged head is attributed to the issue
// (detachMergedHead). An ordinary close then reads no check of the Verification (envoy issuekit
// closeCheckInputsFor), but the production task still has no report at a merge that exists, and the verified
// close still waits for it. An agent's ordinary close is refused as in the red above, and the daemon keeps the
// task and its launch.
func TestAnAgentsOrdinaryCloseWithNoMergedHeadAttributedWaitsForTheProductionTasksReport(t *testing.T) {
	t.Parallel()
	rig := newHoldRig(t, holdAfterMergeVerification, true)
	rig.recordCheckPass()
	rig.detachMergedHead()
	before := rig.snapshot()
	if a, found := taskAttemptOf(before, rig.attempt); !found || !a.Current || a.Report != nil {
		t.Fatalf("setup: the production attempt %s is %+v (found %t), want it current with no report", rig.attempt, a, found)
	}
	record, err := rig.client.RequestClose(rig.ctx, rig.issue, dispatch.CloseRequest{RequestID: uuid.NewString(), ExpectedRevision: before.Revision})
	var refused *dispatch.Error
	t.Logf("with no merged head attributed, the daemon's verified close answered %+v, %v", record, err)
	if !errors.As(err, &refused) || refused.Code != "CLOSE_CHECK_PENDING" || !strings.Contains(refused.Error(), rig.key) {
		t.Fatalf("setup: with no merged head attributed to %s, its verified close answered %+v, %v; want CLOSE_CHECK_PENDING naming "+
			"the production task %s, which shows that the workflow still holds the delivered merge", rig.issue, record, err, rig.key)
	}
	status, answer := rig.closeAs(asSession)
	closed := rig.snapshot()
	attempt, _ := taskAttemptOf(closed, rig.attempt)
	t.Logf("with no merged head attributed, the agent's status write to done while the production attempt has no report answered %d %s; "+
		"Dispatch shows the issue open=%t status %q with the last close %q, and the production attempt current=%t with report %v",
		status, answer, closed.Open, closed.Status, rig.closeDisposition(), attempt.Current, attempt.Report)
	if status != http.StatusConflict || !strings.Contains(string(answer), "ISSUE_CHECKS_NOT_PASSING") ||
		!strings.Contains(string(answer), rig.key) || !strings.Contains(string(answer), "report at the merge") {
		t.Errorf("with no merged head attributed, an agent's ordinary close of %s while the production task %s has no report answered "+
			"%d %s; want 409 ISSUE_CHECKS_NOT_PASSING that names the task and its report at the merge", rig.issue, rig.key, status, answer)
	}
	if !closed.Open || closed.Status == "done" {
		t.Errorf("with no merged head attributed, Dispatch took an agent's ordinary close (%q) of %s while the production task %s's "+
			"current attempt %s has no report at the delivered merge (PATCH status done answered %d)",
			rig.closeDisposition(), rig.issue, rig.key, rig.attempt, status)
	}
	rig.requireProductionHeld(rig.reconcileAfter(before.Revision))
}

// TestAnAgentsOrdinaryCloseWithNoMergedHeadAttributedOfAnIssueWithNoPostMergeWorkCloses is control (c) with no
// merged head attributed (detachMergedHead): the Verification configures no work after the merge, so its
// generated production task holds no close, and an agent's ordinary close passes as on main. The production
// slot exists and has no report, so a refusal that does not read the Verification fails this control.
func TestAnAgentsOrdinaryCloseWithNoMergedHeadAttributedOfAnIssueWithNoPostMergeWorkCloses(t *testing.T) {
	t.Parallel()
	rig := newHoldRig(t, holdNoPostMergeVerification, false)
	rig.detachMergedHead()
	if _, found := holdProductionSlot(rig.snapshot(), rig.taskKey("input")); !found {
		t.Fatalf("setup: the merged input yielded no production slot:\n%s", holdShow(rig.snapshot()))
	}
	status, answer := rig.closeAs(asSession)
	closed := rig.snapshot()
	t.Logf("with no merged head attributed, the agent's status write to done of an issue with no post-merge work answered %d %s; "+
		"Dispatch shows the issue open=%t status %q with the last close %q", status, answer, closed.Open, closed.Status, rig.closeDisposition())
	if status != http.StatusOK || closed.Open || closed.Status != "done" || rig.closeDisposition() != "ordinary" {
		t.Errorf("with no merged head attributed, an agent's ordinary close of %s, whose Verification configures no work after the "+
			"merge, answered %d %s, and Dispatch shows open=%t status %q; want it closed done", rig.issue, status, answer, closed.Open, closed.Status)
	}
}

// TestAVerifiedCloseWaitsForTheProductionTasksPass is control (d): the daemon's verified close behaves as on
// main. It is refused CLOSE_CHECK_PENDING naming the production task while the task has no report, and it closes
// the issue verified once the task's pass at the merge stands.
func TestAVerifiedCloseWaitsForTheProductionTasksPass(t *testing.T) {
	t.Parallel()
	rig := newHoldRig(t, holdAfterMergeVerification, true)
	rig.recordCheckPass()
	held := rig.snapshot()
	record, err := rig.client.RequestClose(rig.ctx, rig.issue, dispatch.CloseRequest{RequestID: uuid.NewString(), ExpectedRevision: held.Revision})
	var refused *dispatch.Error
	t.Logf("the daemon's verified close before the production task reported answered %+v, %v", record, err)
	if !errors.As(err, &refused) || refused.Code != "CLOSE_CHECK_PENDING" || !strings.Contains(refused.Error(), rig.key) {
		t.Errorf("the verified close of %s before the production task %s reported answered %+v, %v; want CLOSE_CHECK_PENDING naming the task",
			rig.issue, rig.key, record, err)
	}
	if now := rig.snapshot(); !now.Open || now.Status == "done" {
		t.Fatalf("the refused verified close left %s open=%t status %q, want it open", rig.issue, now.Open, now.Status)
	}
	rig.reportProduction("pass")
	rig.quiet("before the verified close after the production task's pass")
	passed := rig.snapshot()
	if a, found := taskAttemptOf(passed, rig.attempt); !found || !a.PassStands {
		t.Fatalf("setup: after its pass the production attempt %s is %+v (found %t), want its pass standing\n%s", rig.attempt, a, found, holdShow(passed))
	}
	record, err = rig.client.RequestClose(rig.ctx, rig.issue, dispatch.CloseRequest{RequestID: uuid.NewString(), ExpectedRevision: passed.Revision})
	closed := rig.snapshot()
	t.Logf("the daemon's verified close after the production task's pass answered %+v, %v; Dispatch shows the issue open=%t status %q "+
		"with the last close %q", record, err, closed.Open, closed.Status, rig.closeDisposition())
	if err != nil || closed.Open || closed.Status != "done" || rig.closeDisposition() != "verified" {
		t.Errorf("the verified close of %s after the production task %s's pass answered %+v, %v, and Dispatch shows open=%t status %q "+
			"with the last close %q; want it closed verified", rig.issue, rig.key, record, err, closed.Open, closed.Status, rig.closeDisposition())
	}
}

// recordCheckPass has a person record the after-merge check k1's pass at the merge.
func (rig *holdRig) recordCheckPass() {
	rig.t.Helper()
	dispatchCallAs(rig.t, rig.board.base, http.MethodPost, "/api/v1/issues/"+rig.issue+"/results", map[string]any{
		"check": "k1", "verdict": "pass", "commit": holdMerge,
		"observed":         "Production answers at the merged commit.",
		"negative_control": "Stop production at the merged commit. The check must fail.",
	}, nil, asPerson)
}

// closeAs writes the issue's status done with no close request, an ordinary close, as the person or as an agent
// session with the deployment's agent token, and answers Dispatch's status and body.
func (rig *holdRig) closeAs(identity scratchIdentity) (int, []byte) {
	rig.t.Helper()
	body := map[string]any{"status": "done"}
	if identity == asSession {
		body = withSessionActor(rig.t, body)
	}
	return dispatchAnswerAs(rig.t, rig.board.base, http.MethodPatch, "/api/v1/issues/"+rig.issue, body, identity)
}

// reportProduction forwards the production task's report of launch 1 at the merge, as the daemon forwards a
// worker's report: for the worker session Dispatch holds for that launch (reportSubmitter in envoy's
// api/issues/workflow_reports.go). The rig's launch confirmed no session, since its worker was not ready then.
// Once the worker is ready the daemon confirms launch 1 again with the ready claim's session (selectedTaskLaunch:
// binding.Session = c.Session) and Dispatch adds it to the launch (TaskWorkflow.ConfirmTaskLaunch). The rig does
// not reach that pass, so it sends that confirm itself: launch 1's binding and placement, and the session sayReady
// registered for the tester ("ses-" + role). Scratch Dispatch reads no CI, so the report waits for check sets; its
// decision is recorded as TaskWorkflow.RecordTaskDecision records a final one, as the tester's pass is in newHoldRig.
func (rig *holdRig) reportProduction(verdict string) {
	rig.t.Helper()
	slot, _ := holdTaskSlot(rig.snapshot(), rig.key)
	launch := holdLaunchOf(rig.snapshot(), rig.attempt, 1)
	if launch == nil || launch.Placement == nil {
		rig.t.Fatalf("setup: Dispatch holds the production check's launch 1 as %+v; want it placed (daemon launch %+v)", launch, rig.launch)
	}
	worker := "ses-" + holdTester
	if _, err := rig.client.ConfirmTaskLaunch(rig.ctx, rig.issue, rig.attempt, 1, report.Binding{Session: worker, BindingID: rig.launch.BindingID,
		TeamRun: rig.launch.TeamRun, AgentKey: holdTester, Repository: launch.Placement.Repository, Revision: launch.Placement.Revision,
		PullRequest: launch.Placement.PullRequest, ReadinessRevision: slot.ReadinessRevision}); err != nil {
		rig.t.Fatalf("setup: confirm the ready worker's session %q for launch 1: %v", worker, err)
	}
	if launch = holdLaunchOf(rig.snapshot(), rig.attempt, 1); launch == nil || launch.Session != worker {
		rig.t.Fatalf("setup: after the confirm Dispatch holds the production check's launch 1 as %+v; want session %q", launch, worker)
	}
	rig.t.Logf("forward the production report for Dispatch's launch 1 session %q with binding %q", launch.Session, rig.launch.BindingID)
	reported := rig.submit(rig.attempt, rig.launch.BindingID, launch.Session,
		report.Facts{Summary: "Production checked at the merge", Body: "{}", Commit: holdMerge, Verdict: verdict})
	rig.dispatchExecOne("record the production task's final decision", `update workflow_run_reports set task_decision = $2, check_serial = null
		where id::text = $1`, reported.ID, verdict)
}

// reconcileAfter runs the daemon's issue worker on each event Dispatch appended to the issue after revision, with
// the hint intake builds for it, and answers how many events it ran on.
func (rig *holdRig) reconcileAfter(revision int64) int {
	rig.t.Helper()
	events, err := rig.client.EventsAfter(rig.ctx, rig.issue, revision)
	if err != nil {
		rig.t.Fatalf("read Dispatch's events of %s after revision %d: %v", rig.issue, revision, err)
	}
	for _, raw := range events {
		var event struct {
			ID   int64  `json:"id"`
			Seq  int64  `json:"seq"`
			Type string `json:"type"`
		}
		if err := json.Unmarshal(raw, &event); err != nil || event.ID == 0 || event.Seq == 0 {
			rig.t.Fatalf("read Dispatch's event %s of %s: %v", raw, rig.issue, err)
		}
		hint := intake.IssueHint{Issue: rig.issue, Revision: event.Seq, Event: event.ID, Kind: event.Type, Reload: holdReloads(event.Type)}
		if err := rig.queue.reconcile(rig.ctx, hint); err != nil {
			rig.t.Logf("the issue worker's reconcile on %s at revision %d returned: %v", event.Type, event.Seq, err)
		}
		testwait.Returns(rig.t, "the production launch's machine's decisions in flight to end", rig.machine.Wait)
	}
	return len(events)
}

// requireProductionHeld fails when Dispatch released the production slot or the daemon ended its launch 1.
func (rig *holdRig) requireProductionHeld(events int) {
	rig.t.Helper()
	after := rig.snapshot()
	slot, found := holdTaskSlot(after, rig.key)
	saved, readErr := rig.st.ReadTaskLaunch(rig.ctx, rig.launch.TaskLaunch, rig.team)
	if !found || slot.ClosedAt != nil || slot.Attempt != rig.attempt || readErr != nil || saved.EndedAt != nil {
		rig.t.Errorf("after the close the daemon's reconcile on Dispatch's %d events released the production task %s whose current attempt %s "+
			"has no report: Dispatch shows its slot %+v (found %t), and the daemon holds launch 1 as ended at %v (%v). taskgraph.Decide "+
			"releases every own slot of a closed issue but a retro's (decide.go:64)\n%s", events, rig.key, rig.attempt, slot, found,
			saved.EndedAt, readErr, holdShow(after))
	}
}

// holdReloads says which Dispatch events intake hands the issue worker as a reload (dispatchIssueEventHint,
// intake/task_issue.go).
func holdReloads(kind string) bool {
	switch kind {
	case report.TaskChangedEvent, report.TaskGitHubReadinessChangedEvent, "check.state_changed", "issue.pull_request_attribution_changed", "pull_request.finalized":
		return true
	}
	return false
}

const (
	holdRepo   = "acme/widgets"
	holdPull   = 70
	holdHead   = "0123456789abcdef0123456789abcdef01234567"
	holdRule   = 20 // envoy delivery.AttributionRuleVersion
	holdTester = "tester"
)

var (
	holdBase  = strings.Repeat("b", 40)
	holdMerge = strings.Repeat("a", 40)
)

// holdPullIDs are GitHub's ids of the repository and of its pull request as envoy's fixtures give them
// (apitest.TestPullIDs).
func holdPullIDs() (int64, int64) {
	repositoryID := int64(crc32.ChecksumIEEE([]byte(holdRepo))) + 1
	return repositoryID, repositoryID*1_000_000_000 + holdPull
}

type holdRig struct {
	t       *testing.T
	ctx     context.Context
	board   *scratchDispatch
	client  *dispatch.HTTPClient
	issue   string
	st      *store.Store
	r       *issueRig
	w       *workflowRuntime
	logs    *syncBuffer
	team    string
	key     string // the generated production task
	attempt string // the production attempt Dispatch granted the daemon
	launch  store.SavedTaskLaunch
	machine *supervise.Machine
	errs    []error
	// queue is the daemon's issue worker, which reconciles the issue on each Dispatch event of it.
	queue *taskIssueQueue
}

// newHoldRig builds, on a scratch Dispatch, an issue with the Verification verification whose input task merged
// and whose tester's pass stands. With launchesProduction it has the daemon take and launch the generated
// production task through its own task path: the production task's launch 1 runs a process and its attempt has
// no report. The daemon database holds only the admitted issue's row, as main's task reconcile tests seed it
// (task_reconcile_test.go:776).
func newHoldRig(t *testing.T, verification string, launchesProduction bool) *holdRig {
	t.Helper()
	ctx := t.Context()
	// Scratch Dispatch reads GitHub to judge k1's pass at the merge (HasCommit, ListCommitPullRequests and
	// CommitOnBranch in envoy's githubapp, the reads envoy's recordPassAt answers), so its stand-in has main at
	// the merge.
	board := startScratchDispatchOn(t, scratchDispatchOptions{github: holdGitHub(t, "hold-app", holdMerge)})
	dispatchCall(t, board.base, http.MethodPost, "/api/v1/projects", map[string]string{"key": "LEGION", "name": "Scratch Legion"}, nil)
	dispatchCall(t, board.base, http.MethodPut, "/api/v1/projects/LEGION/default-repository", map[string]any{"repo": holdRepo}, nil)
	var created scratchIssue
	dispatchCall(t, board.base, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "LEGION", "title": "Check the delivered change in production", "labels": []string{"legion"},
	}, &created)
	if created.Key == "" {
		t.Fatal("setup: scratch Dispatch created the issue without a key")
	}
	setDispatchStatus(t, board.base, created.Key, "in_progress")

	st := openOutboxStore(t, isolatedOutboxPool(t))
	if _, err := st.Pool().Exec(ctx, `insert into issues (key, project, tree, title, phase, generation, status, rank, last_dispatch_seq)
		values ($1, 'LEGION', $1, 'Check the delivered change in production', 'implementing', 1, 'in_progress', 'A', 1)`, created.Key); err != nil {
		t.Fatal(err)
	}
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	// The task path owns a task claim's process end (supervise.Machine.taskProcessDied): the claim waits,
	// queued, for the daemon's task reconcile, and its machine starts nothing itself.
	r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
	logs := &syncBuffer{}
	client := dispatch.New(board.base, api.DaemonAPIVersion(), signedScratchDaemonTransport(t, "LEGION", nil))
	rig := &holdRig{t: t, ctx: ctx, board: board, client: client, issue: created.Key, st: st, r: r, logs: logs}
	rig.w = &workflowRuntime{pool: st.Pool(), bootStore: st, records: record.NewStore(), dispatch: client, dispatchProject: "LEGION",
		projectID: r.project, outbox: &outbox{supervisor: r.sup}, log: jsonLogger(logs)}
	queue, err := newTaskIssueQueue(rig.w, client, func(ctx context.Context, snapshot dispatch.WorkflowSnapshot) error {
		return rig.w.applyTaskSnapshot(ctx, snapshot, nil, nil)
	})
	if err != nil {
		t.Fatalf("setup: the daemon's issue worker: %v", err)
	}
	rig.queue = queue
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the daemon's log:\n%s", logs.String())
		}
	})

	// The issue's own team holds its plan task (@plan) and its architect selects the plan under it, as the
	// daemon's admission does: a closed issue's launch is the issue's own team's only while that plan grant
	// stands (envoy api/core/workflow_tasks.go RequireCurrentTaskLaunchTeam).
	const architect = "session-architect"
	if err := client.PutRoleHolders(ctx, rig.issue, []dispatch.RoleHolder{{Role: string(claim.RoleArchitect), Session: architect}}); err != nil {
		t.Fatalf("setup: publish the issue's architect: %v", err)
	}
	planAttempt := rig.take("@plan")
	role := holdTester
	if _, err := client.PutTaskPlan(ctx, rig.issue, workflow.PlanID(rig.issue, 1), dispatch.TaskPlanWrite{
		Generation: 1, Source: "default", Group: string(config.PlanGroupOwner), ProductionCheckRole: &role,
		PlanAttempt: planAttempt, ArchitectSession: architect,
		Tasks: []dispatch.WorkflowTask{
			{ID: "input", Role: "implementer", Type: "implementation", Agent: "implementer", Needs: []string{}, Merges: new(true)},
			{ID: "test", Role: holdTester, Type: "testing", Agent: holdTester, Needs: []string{"input"}, Attests: []string{"input"}},
		},
	}); err != nil {
		t.Fatalf("setup: select the task plan with production verification by %s: %v", role, err)
	}
	// A Verification that configures work after the merge has Dispatch offer the production duty at the merge
	// (envoy c7840af0, SAMI-1), as envoy's TestGeneratedProductionChecksTheVerifiedProtectedDelivery uploads it.
	dispatchCallAs(t, board.base, http.MethodPost, "/api/v1/issues/"+rig.issue+"/artifacts",
		map[string]string{"name": "verification.md", "content": verification}, nil, asPerson)
	rig.seedOpenPull()

	inputKey, testKey := rig.taskKey("input"), rig.taskKey("test")
	inputAttempt := rig.take(inputKey)
	repositoryID, pullID := holdPullIDs()
	inputBinding := rig.confirm(inputKey, inputAttempt, "ses-input-worker", "implementer", report.Binding{Repository: holdRepo})
	rig.submit(inputAttempt, inputBinding, "ses-input-worker", report.Facts{Summary: "Work published", Body: "{}", Commit: holdHead,
		PullRequest: &report.ResultPullRequest{Repository: holdRepo, Number: holdPull, RepositoryID: repositoryID, PullID: pullID}})
	merged := false
	if slot, _ := holdTaskSlot(rig.snapshot(), testKey); !slot.Ready {
		rig.seedMerge()
		merged = true
	}
	testAttempt := rig.take(testKey)
	testBinding := rig.confirm(testKey, testAttempt, "ses-test-worker", holdTester, report.Binding{Repository: holdRepo, Revision: holdHead})
	tested := rig.submit(testAttempt, testBinding, "ses-test-worker",
		report.Facts{Summary: "Test passed", Body: "{}", Commit: holdHead, Verdict: "pass"})
	// Scratch Dispatch reads no CI, so the tester's report waits for check sets; the pass is recorded as
	// TaskWorkflow.RecordTaskDecision records a final one (envoy workflowstore/task_rounds.go:105).
	rig.dispatchExecOne("record the tester's final pass", `update workflow_run_reports set task_decision = 'pass', check_serial = null
		where id::text = $1`, tested.ID)
	if !merged {
		rig.seedMerge()
	}
	if a, found := taskAttemptOf(rig.snapshot(), testAttempt); !found || !a.PassStands || !slices.Contains(a.Independent, inputKey) {
		t.Fatalf("setup: the tester's pass does not stand independent of the merged input: %+v, found %t\n%s", a, found, holdShow(rig.snapshot()))
	}

	if !launchesProduction {
		return rig
	}
	production, found := holdProductionSlot(rig.snapshot(), inputKey)
	if !found {
		t.Fatalf("setup: the merged input yielded no production check:\n%s", holdShow(rig.snapshot()))
	}
	rig.key = production.Key
	rig.attempt = rig.take(rig.key)
	rig.quiet("setup: before the daemon's launch of the production check")
	snapshot := rig.snapshot()
	slot, _ := holdTaskSlot(snapshot, rig.key)
	if !slot.LaunchReady {
		t.Fatalf("setup: Dispatch does not ready the taken production check's launch:\n%s", holdShow(snapshot))
	}
	// The rig sends the production check's first launch itself, with the daemon's launch call, and not through a
	// reconcile of the open issue. It reads once Dispatch's check-state settler owes the issue nothing (quiet); when
	// Dispatch still moved the production slot after this read and refused the confirm (movedSlotEvents), the rig
	// makes its own launch call again on a new read, as take and confirm do, for at most holdSettle.
	deadline := time.Now().Add(testwait.Bounded(t, holdSettle, testwait.Margin()))
	for {
		if err := rig.w.launchSelectedTask(ctx, snapshot, slot); err != nil {
			t.Fatalf("setup: the daemon's launch of the production check: %v", err)
		}
		launched, found, err := st.LatestTaskLaunch(ctx, rig.issue, rig.key, rig.attempt)
		if err != nil || !found || launched.ProcessGeneration != 0 || time.Now().After(deadline) {
			break
		}
		now := rig.snapshot()
		if _, moved := rig.movedSlotEvents("setup: the daemon's launch of the production check", snapshot, now); !moved {
			break
		}
		snapshot = now
		slot, _ = holdTaskSlot(now, rig.key)
	}
	launch, found, err := st.LatestTaskLaunch(ctx, rig.issue, rig.key, rig.attempt)
	worker, tokenErr := claim.AgentToken(r.project, rig.issue, holdTester)
	if err != nil || tokenErr != nil || !found || launch.Launch != 1 || launch.ProcessGeneration == 0 || launch.ProcessLocator == nil || launch.Claim != worker {
		t.Fatalf("setup: the daemon's production launch is %+v, found %t, %v, %v; want launch 1 of %s bound to its process", launch, found, err, tokenErr, worker)
	}
	if dispatched := holdLaunchOf(rig.snapshot(), rig.attempt, 1); dispatched == nil || dispatched.Retired || dispatched.Placement == nil ||
		dispatched.Placement.Revision != holdMerge || dispatched.Placement.PullRequest != holdPull {
		t.Fatalf("setup: Dispatch holds the production check's launch 1 as %+v, want it confirmed at the merge %s of #%d", dispatched, holdMerge, holdPull)
	}
	machine, unpin, found, err := r.sup.MachineOf(ctx, launch.Claim)
	if err != nil || !found {
		t.Fatalf("setup: the production launch's claim found %t, %v", found, err)
	}
	t.Cleanup(unpin)
	r.conns.Register(launch.Claim, fake.NewConn())
	r.sayReady(launch.Claim, machine)
	// The production task's first look is over: its session waits, live.
	if err := machine.DropTaskDelivery(ctx, launch.TaskLaunch); err != nil {
		t.Fatal(err)
	}
	rig.launch, rig.machine = launch, machine
	return rig
}

func (rig *holdRig) snapshot() dispatch.WorkflowSnapshot {
	rig.t.Helper()
	snapshot, err := rig.client.WorkflowSnapshot(rig.ctx, rig.issue)
	if err != nil {
		rig.t.Fatalf("read %s's workflow from Dispatch: %v", rig.issue, err)
	}
	return snapshot
}

// taskKey answers the key of the slot Dispatch made for the plan task id. Dispatch keys a plan task's slot by
// workflowstore's PlanTask.TaskKey, "default/" and the id for a task outside a block (envoy
// workflowstore/task_plan.go:43-51, 343), and names the task by that key: the daemon takes the slot by it, an
// attempt's independent_for holds it (task_snapshot.go:1772-1775), and a generated slot serves it
// (task_generated_roles.go:56, 140).
func (rig *holdRig) taskKey(id string) string {
	rig.t.Helper()
	snapshot := rig.snapshot()
	for _, slot := range snapshot.Tasks {
		if slot.ID == id && slot.Key != "" {
			return slot.Key
		}
	}
	rig.t.Fatalf("setup: Dispatch holds no slot of the plan task %s:\n%s", id, holdShow(snapshot))
	return ""
}

// Dispatch settles a write in the background and then moves the readiness revision of the slots the write
// touched, so a slot the rig read at one revision can stand at the next when the rig's take or confirm
// arrives. Dispatch refuses that take or confirm as stale, and the daemon reads the slot again on its next
// reconcile. So the rig takes and confirms again from a new read while the slot's revision moves, for at most
// holdSettle.
const (
	holdSettle = 30 * time.Second
	holdPoll   = 50 * time.Millisecond
)

// take has the daemon take the ready task through its own take path (launchSelectedTask) and answers the
// attempt Dispatch granted.
func (rig *holdRig) take(key string) string {
	rig.t.Helper()
	deadline := time.Now().Add(testwait.Bounded(rig.t, holdSettle, testwait.Margin()))
	for {
		snapshot := rig.snapshot()
		slot, found := holdTaskSlot(snapshot, key)
		if !found || !slot.Ready {
			rig.t.Fatalf("setup: task %s is not ready to take:\n%s", key, holdShow(snapshot))
		}
		if err := rig.w.launchSelectedTask(rig.ctx, snapshot, slot); err != nil {
			rig.t.Fatalf("setup: the daemon's take of task %s: %v", key, err)
		}
		team, err := rig.st.TaskTeamRun(rig.ctx, rig.issue)
		if err != nil {
			rig.t.Fatal(err)
		}
		held, _ := holdTaskSlot(rig.snapshot(), key)
		if held.Attempt != "" && team != "" && held.TeamRun == team {
			rig.team = team
			return held.Attempt
		}
		if held.Attempt != "" || held.ReadinessRevision == slot.ReadinessRevision || time.Now().After(deadline) {
			rig.t.Fatalf("setup: after the daemon's take at readiness revision %d, task %s is %+v in Dispatch and the daemon's team is %q",
				slot.ReadinessRevision, key, held, team)
		}
		time.Sleep(holdPoll)
	}
}

// confirm confirms launch 1 of a task the daemon took, for the worker session that runs it, as the daemon does.
func (rig *holdRig) confirm(key, attempt, session, agent string, binding report.Binding) string {
	rig.t.Helper()
	binding.TeamRun, binding.Session, binding.AgentKey = rig.team, session, agent
	deadline := time.Now().Add(testwait.Bounded(rig.t, holdSettle, testwait.Margin()))
	for {
		slot, _ := holdTaskSlot(rig.snapshot(), key)
		binding.BindingID, binding.ReadinessRevision = uuid.NewString(), slot.ReadinessRevision
		_, err := rig.client.ConfirmTaskLaunch(rig.ctx, rig.issue, attempt, 1, binding)
		if err == nil {
			return binding.BindingID
		}
		now := rig.snapshot()
		after, _ := holdTaskSlot(now, key)
		var refused *dispatch.Error
		if !errors.As(err, &refused) || refused.Code != "RUN_REPORT_CONFLICT" || after.ReadinessRevision == slot.ReadinessRevision ||
			time.Now().After(deadline) {
			rig.t.Fatalf("setup: confirm launch 1 of task %s at readiness revision %d (the slot now %+v): %v\n%s",
				key, slot.ReadinessRevision, after, err, holdShow(now))
		}
		time.Sleep(holdPoll)
	}
}

// submit forwards the worker session's report of launch 1, as the daemon forwards a worker's report.
func (rig *holdRig) submit(attempt, binding, session string, facts report.Facts) report.Receipt {
	rig.t.Helper()
	receipt, err := rig.client.SubmitRunReport(rig.ctx, rig.issue, attempt, report.Submission{Launch: 1, BindingID: binding, Session: session, Facts: facts})
	if err != nil || receipt.Status != report.Accepted {
		rig.t.Fatalf("setup: report %q of attempt %s = %+v, %v; want accepted", facts.Summary, attempt, receipt, err)
	}
	return receipt
}

// seedOpenPull writes GitHub's facts of the input's open pull request into scratch Dispatch's database with
// the statements envoy's fixtures write them with (apitest.WriteHead, apitest.VerifyFixturePullRepository,
// and the project's repository id that mergewindowtest records), as the protected-delivery test does
// (envoy api/tests/legion/workflow_production_delivery_test.go:46-70).
func (rig *holdRig) seedOpenPull() {
	rig.t.Helper()
	repositoryID, _ := holdPullIDs()
	rig.dispatchExec("read the default branch", `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, holdRepo, holdBase)
	rig.dispatchExec("record the project's repository id", `insert into project_repository_ids (project, repo, repository_id)
		select n.project, lower($1), nullif($2::bigint, 0) from (select key from projects where lower(default_repo) = lower($1)
			union select project_key from issues where lower(repo) = lower($1)) n(project)
		on conflict (project, repo) do update set repository_id = excluded.repository_id
		where project_repository_ids.repository_id is null and excluded.repository_id is not null`, holdRepo, repositoryID)
	var recorded int64
	if err := rig.dispatchQuery(`select coalesce(repository_id, 0) from project_repository_ids where project = 'LEGION' and repo = lower($1)`,
		[]any{holdRepo}, &recorded); err != nil || recorded != repositoryID {
		rig.t.Fatalf("setup: LEGION records repository id %d for %s (%v), want %d", recorded, holdRepo, err, repositoryID)
	}
	rig.writeHead("open", nil, 0)
	rig.verifyPull()
	rig.dispatchExecOne("complete the pull's attribution", `update pull_request_heads set attribution_complete = true
		where repo = $1 and number = $2`, holdRepo, holdPull)
}

// seedMerge records the input's pull request merged into the protected default branch at holdMerge, as
// apitest.WriteKnownMergeOnBase does, and GitHub's read of its repository again.
func (rig *holdRig) seedMerge() {
	rig.t.Helper()
	mergedAt := time.Date(2026, time.November, 1, 0, 0, holdPull, 0, time.UTC)
	rig.writeHead("merged", &mergedAt, holdRule)
	rig.dispatchExecOne("fill the merge", `update pull_request_heads set merge_commit_sha = $3, merged_at = $4,
		attribution_rule = $5, checked_at = clock_timestamp() where repo = $1 and number = $2`,
		holdRepo, holdPull, holdMerge, time.Date(2026, time.November, 20, 12, 0, 0, 0, time.UTC), holdRule)
	rig.verifyPull()
}

// detachMergedHead takes the issue off its merged pull's head row, as a provider read that shows another pull
// request than the one the row credits to the issue does (envoy delivery.RecordObservedTaskPullHead). The
// workflow still reads the pull that the input task reported by its repository and number (envoy workflowstore
// taskPullEvidenceQuery), so it keeps the delivered merge, while no head is attributed to the issue.
func (rig *holdRig) detachMergedHead() {
	rig.t.Helper()
	rig.dispatchExecOne("take the issue off the merged head", `update pull_request_heads set issue_key = null
		where repo = $1 and number = $2`, holdRepo, holdPull)
	var attributed int
	if err := rig.dispatchQuery(`select count(*) from pull_request_heads where issue_key = $1`, []any{rig.issue}, &attributed); err != nil || attributed != 0 {
		rig.t.Fatalf("setup: %d heads stay attributed to %s (%v), want none", attributed, rig.issue, err)
	}
}

func (rig *holdRig) writeHead(state string, mergedAt *time.Time, rule int) {
	rig.t.Helper()
	repositoryID, pullID := holdPullIDs()
	rig.dispatchExec("store the pull's head", `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, event_at, checked_at,
			merged_at, attribution_rule, pull_repository_id, pull_request_id)
		values ($1, $2, $3, 'legion/work', 'main', $4, $5, now(), now(), $6, $7, $8, $9)
		on conflict (repo, number) do update set head_sha = excluded.head_sha, base_ref = excluded.base_ref,
			state = excluded.state, issue_key = excluded.issue_key, merged_at = excluded.merged_at,
			pull_repository_id = excluded.pull_repository_id, pull_request_id = excluded.pull_request_id,
			attribution_rule = case when excluded.state = 'merged'
				then excluded.attribution_rule else pull_request_heads.attribution_rule end`,
		holdRepo, holdPull, holdHead, state, rig.issue, mergedAt, rule, repositoryID, pullID)
}

func (rig *holdRig) verifyPull() {
	rig.t.Helper()
	rig.dispatchExecOne("verify the pull's repository", `update pull_request_heads
		set event_at = observed.at, verified_head_repository = repo,
			verified_repository_head_sha = head_sha, verified_repository_event_at = observed.at
		from (select clock_timestamp() as at) observed
		where repo = $1 and number = $2`, holdRepo, holdPull)
}

func (rig *holdRig) dispatchConn() *pgx.Conn {
	rig.t.Helper()
	conn, err := pgx.Connect(rig.ctx, rig.board.database)
	if err != nil {
		rig.t.Fatalf("open scratch Dispatch's database: %v", err)
	}
	return conn
}

func (rig *holdRig) dispatchExec(what, statement string, args ...any) int64 {
	rig.t.Helper()
	conn := rig.dispatchConn()
	defer conn.Close(rig.ctx)
	tag, err := conn.Exec(rig.ctx, statement, args...)
	if err != nil {
		rig.t.Fatalf("setup: %s in scratch Dispatch's database: %v", what, err)
	}
	return tag.RowsAffected()
}

func (rig *holdRig) dispatchExecOne(what, statement string, args ...any) {
	rig.t.Helper()
	if rows := rig.dispatchExec(what, statement, args...); rows != 1 {
		rig.t.Fatalf("setup: %s changed %d rows of scratch Dispatch's database, want one", what, rows)
	}
}

func (rig *holdRig) dispatchQuery(statement string, args []any, into ...any) error {
	rig.t.Helper()
	conn := rig.dispatchConn()
	defer conn.Close(rig.ctx)
	return conn.QueryRow(rig.ctx, statement, args...).Scan(into...)
}

// closeDisposition reads how Dispatch recorded the issue's last close (envoy model.IssueCloseMark), or "" when
// Dispatch recorded no close of it.
func (rig *holdRig) closeDisposition() string {
	rig.t.Helper()
	var disposition string
	if err := rig.dispatchQuery(`select coalesce(payload->'close'->>'disposition', '') from events
		where issue_key = $1 and type = 'issue.closed' order by seq desc limit 1`, []any{rig.issue}, &disposition); err != nil &&
		!errors.Is(err, pgx.ErrNoRows) {
		rig.t.Fatalf("setup: read %s's close: %v", rig.issue, err)
	}
	return disposition
}

// quiet waits, for at most holdSettle, until scratch Dispatch's check-state settler owes the issue nothing,
// by the reads its pass picks issues by (checkStatesSettler.owedIssues, envoy api/delivery/check_states.go:319-354).
// A read taken then holds each readiness move that the settler owed before it.
func (rig *holdRig) quiet(why string) {
	rig.t.Helper()
	var owed string
	settled := func() bool {
		if err := rig.dispatchQuery(`select coalesce(string_agg(owed, ', '), '') from (
			select 'a due mark' as owed where exists (select 1 from check_states_owed where issue_key = $1 and due_at <= now())
			union all select 'a check state to publish' where exists (select 1 from check_states where issue_key = $1 and event_seq = 0)
			union all select 'a check set to publish' where exists (select 1 from check_state_sets where issue_key = $1
				and (event_seq = 0 or verification_serial is null or pull_checks->>'event_seq' is distinct from event_seq::text))
			union all select 'a scope mark' where exists (select 1 from check_state_pull_scope_owed where issue_key = $1)
			union all select 'a basis to restamp' where exists (select 1 from check_state_serials where issue_key = $1
				and (basis_owed is not null or verification_serial <> serial or parent_verification_owed is not null))
			union all select 'a review read' where exists (select 1 from workflow_review_checks_owed where issue_key = $1)
			union all select 'a GitHub readiness read' where exists (select 1 from workflow_task_github_readiness_owed
				where issue_key = $1 and pending)
		) o`, []any{rig.issue}, &owed); err != nil {
			rig.t.Fatalf("%s: read what scratch Dispatch's check-state settler owes %s: %v", why, rig.issue, err)
		}
		return owed == ""
	}
	if !testwait.Holds(testwait.Bounded(rig.t, holdSettle, testwait.Margin()), holdPoll, settled) {
		rig.t.Fatalf("%s: scratch Dispatch's check-state settler still owes %s %s after %s", why, rig.issue, owed, holdSettle)
	}
}

// movedSlotEvents answers whether Dispatch moved the production slot past the readiness revision of the read
// applied, which a daemon pass applied and whose work is not done, and then Dispatch's events of the issue after
// that read. Dispatch moves a slot's readiness revision in the writes it settles after another write
// (TaskReadinessChanged), and refuses a launch confirmed at the revision of an older read as stale. The daemon
// then finds the launch not owed at that revision and leaves it to its next reconcile (settleRefusedLaunch,
// task_launch.go:237-247), which its issue worker runs on each event Dispatch publishes for the issue (intake
// handoffIssue, intake/task_issue.go:1043-1080). It fails when Dispatch moved the slot and appended no event, so
// nothing in the daemon would run the work. A slot that did not move leaves the work missing for another reason,
// which the caller's own checks name.
func (rig *holdRig) movedSlotEvents(why string, applied, now dispatch.WorkflowSnapshot) ([]json.RawMessage, bool) {
	rig.t.Helper()
	read, _ := holdTaskSlot(applied, rig.key)
	moved, _ := holdTaskSlot(now, rig.key)
	if moved.ReadinessRevision == read.ReadinessRevision {
		rig.t.Logf("%s: the pass over the read at issue revision %d did not do its work, and the production slot still stands at "+
			"that read's readiness revision %d", why, applied.Revision, read.ReadinessRevision)
		return nil, false
	}
	events, err := rig.client.EventsAfter(rig.ctx, rig.issue, applied.Revision)
	if err != nil {
		rig.t.Fatalf("%s: read Dispatch's events of %s after revision %d: %v", why, rig.issue, applied.Revision, err)
	}
	if len(events) == 0 {
		rig.t.Fatalf("%s: Dispatch moved the production slot from readiness revision %d to %d after the read at issue revision %d and "+
			"appended no event of %s, so nothing runs the daemon's next reconcile: the work is lost", why, read.ReadinessRevision,
			moved.ReadinessRevision, applied.Revision, rig.issue)
	}
	for _, raw := range events {
		rig.t.Logf("%s: Dispatch moved the production slot from readiness revision %d to %d after the read at issue revision %d, "+
			"with the event %s", why, read.ReadinessRevision, moved.ReadinessRevision, applied.Revision, raw)
	}
	return events, true
}

func holdTaskSlot(snapshot dispatch.WorkflowSnapshot, key string) (dispatch.WorkflowTaskSlot, bool) {
	for _, slot := range taskSlots(snapshot) {
		if slot.Key == key {
			return slot, true
		}
	}
	return dispatch.WorkflowTaskSlot{}, false
}

// holdProductionSlot answers the generated production check that serves the task whose slot key is serves.
func holdProductionSlot(snapshot dispatch.WorkflowSnapshot, serves string) (dispatch.WorkflowTaskSlot, bool) {
	for _, slot := range snapshot.Tasks {
		if strings.HasPrefix(slot.Key, "generated/production/") && slot.Serves != nil && *slot.Serves == serves {
			return slot, true
		}
	}
	return dispatch.WorkflowTaskSlot{}, false
}

func holdLaunchOf(snapshot dispatch.WorkflowSnapshot, attempt string, number uint64) *dispatch.WorkflowLaunch {
	a, found := taskAttemptOf(snapshot, attempt)
	if !found {
		return nil
	}
	for i := range a.Launches {
		if a.Launches[i].Number == number {
			return &a.Launches[i]
		}
	}
	return nil
}

func holdShow(snapshot dispatch.WorkflowSnapshot) string {
	shown, err := json.Marshal(struct {
		Open     bool                        `json:"open"`
		Status   string                      `json:"status"`
		PlanTask *dispatch.WorkflowTaskSlot  `json:"plan_task"`
		Tasks    []dispatch.WorkflowTaskSlot `json:"tasks"`
		Attempts []dispatch.WorkflowAttempt  `json:"attempts"`
		Pulls    []dispatch.WorkflowPull     `json:"pull_requests"`
	}{snapshot.Open, snapshot.Status, snapshot.PlanTask, snapshot.Tasks, snapshot.Attempts, snapshot.PullRequests})
	if err != nil {
		return err.Error()
	}
	return string(shown)
}

// holdAfterMergeVerification is envoy's ownCheckAfterMerge (workflow_production_own_checks_test.go): a
// Verification check that runs after the merge.
const holdAfterMergeVerification = ":::check{#k1 when=\"after_merge\"}\nProduction answers at the merged commit.\n:::\n"

// holdNoPostMergeVerification is a Verification that lists no check, so it configures no work after the merge.
const holdNoPostMergeVerification = "# Verification\n\nNo check runs after the merge.\n"

// holdGitHub is a GitHub stand-in for scratch Dispatch whose repositories have main at head. It answers the
// app and installation reads, each repository, main's branch, ref and tree, a ref write, and the commit,
// commit-pulls and compare reads of head.
func holdGitHub(t *testing.T, app, head string) string {
	t.Helper()
	return githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/app/installations/1":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 1, "account": map[string]string{"login": "acme"}, "permissions": parentWaitReads})
			return
		case "/app":
			_, _ = io.WriteString(w, `{"id":1,"slug":"`+app+`"}`)
			return
		case "/app/hook/deliveries":
			_, _ = io.WriteString(w, `[]`)
			return
		case "/app/installations":
			_, _ = io.WriteString(w, `[{"id":1,"account":{"login":"acme"}}]`)
			return
		case "/installation/repositories":
			_, _ = io.WriteString(w, `{"total_count":1,"repositories":[{"full_name":"`+liveRepo+`"}]}`)
			return
		case "/app/installations/1/access_tokens":
			w.WriteHeader(http.StatusCreated)
			mintedToken(w, app+"-token", parentWaitReads)
			return
		}
		rest, isRepository := strings.CutPrefix(r.URL.Path, "/repos/")
		parts := strings.SplitN(rest, "/", 3)
		if !isRepository || len(parts) < 2 {
			t.Logf("the GitHub stand-in answered 404 to %s %s", r.Method, r.URL.Path)
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
			return
		}
		owner, name := parts[0], parts[1]
		tail := ""
		if len(parts) == 3 {
			tail = parts[2]
		}
		switch {
		case r.Method == http.MethodGet && tail == "installation":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 1, "account": map[string]string{"login": owner}, "permissions": parentWaitReads})
		case r.Method == http.MethodGet && tail == "branches/main":
			_, _ = io.WriteString(w, `{"name":"main","commit":{"sha":"`+head+`"}}`)
		case r.Method == http.MethodGet && tail == "":
			_, _ = io.WriteString(w, `{"full_name":"`+owner+"/"+name+`","default_branch":"main"}`)
		case r.Method == http.MethodGet && tail == "git/ref/heads/main":
			_, _ = io.WriteString(w, `{"ref":"refs/heads/main","object":{"sha":"`+head+`","type":"commit"}}`)
		case r.Method == http.MethodGet && tail == "git/trees/"+head:
			_, _ = io.WriteString(w, `{"sha":"`+head+`","tree":[],"truncated":false}`)
		case r.Method == http.MethodPost && tail == "git/refs":
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"ref":"refs/heads/legion","object":{"sha":"`+head+`"}}`)
		case r.Method == http.MethodGet && (tail == "commits/"+head || tail == "commits/main"):
			if r.Header.Get("Accept") == "application/vnd.github.sha" {
				_, _ = io.WriteString(w, head)
				return
			}
			_, _ = io.WriteString(w, `{"sha":"`+head+`"}`)
		case r.Method == http.MethodGet && tail == "commits/"+head+"/pulls":
			_, _ = io.WriteString(w, `[]`)
		case r.Method == http.MethodGet && strings.HasPrefix(tail, "compare/"):
			_, _ = io.WriteString(w, `{"status":"identical","ahead_by":0,"behind_by":0,"total_commits":0,"commits":[],`+
				`"base_commit":{"sha":"`+head+`"},"merge_base_commit":{"sha":"`+head+`"}}`)
		default:
			t.Logf("the GitHub stand-in answered 404 to %s %s", r.Method, r.URL.Path)
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
		}
	}})
}
