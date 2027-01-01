package daemon

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/core/taskgraph"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// The tests in this file hold the keep of a done issue's task whose worker also works an open retro after the
// close (taskgraph.Slot.RetroWorker). Each reconcile reads the flag again from the retros the record holds open
// (closedTaskCheckers: records.OpenRetrosOfIssue, then record.LingerRetroAgents), and nothing stores it, so
// each way workflow/retro.go ends a retro after the close ends the keep:
//   - the retro reports (outcome passed, cause report; Engine.reportRetro);
//   - the retro's agent's claim fails (outcome stopped, cause agent_gone; Engine.endRetroOfFailedClaim);
//   - the issue goes back to todo or starts a next change (outcome stopped, cause todo or next_change;
//     Engine.EndOpenRetro), after which the issue is open and its slot follows an open issue's rules, and the
//     ended retro keeps nothing when the issue closes again;
//   - the last retro of a member of a tree that still lingers reports: the tree's linger keeps nothing of the
//     member's once its retro ended.
//
// The open retros are those of both kinds the record holds: a retro after the close (a run_retros row) and a
// retro of a plan task (a task_retros row), as the retro_lifecycles view joins them. The keep is per claim and
// per current attempt, as the check keep is: it keeps only the task whose current attempt's launch ran the
// retro's agent.
//
// Dispatch has no closed state but done: a closed issue has status done and a closed_at, and the close's
// disposition (verified, ordinary or cancelled) is a field of its issue.closed event (envoy
// dispatch/workflowstore/task_snapshot.go:325-341). A close of a done issue answers already_closed and changes
// nothing (envoy dispatch/api/core/issue_close.go:224-225). So no move of a done issue to another closed state
// can end the keep; a move out of done is a reopen (the third way above), or a stop (a move to backlog, icebox
// or triage, or the label's removal: envoy dispatch/api/core/issue_stop_fanout.go:64-74), which releases every
// task. Beside the retro's end, a stop (a person's stop, or the removal of the root's legion label), a cancel of
// the task or a release under way frees the slot. A stop so ends the session the retro uses, where workflow's
// stopMembers spares the retro's agent (workflow/linger.go:937-955): a person's stop ends the issue's work, the
// checker's included, with no start again (the custody review's second condition).

// retroKeptWhy names the reconcile after the check closed while the retro after the close works the checker.
const retroKeptWhy = "the reconcile after the check closed while the retro after the close works the checker"

// newRetroWorkerRig is the checker rig after the checker's production check closed while a retro after the
// close that the checker's worker works is open, so that only the retro keeps the checker's task. setup, when
// not nil, changes the rig's issue before the check opens.
func newRetroWorkerRig(t *testing.T, setup func(*testing.T, *checkerRig)) *checkerRig {
	t.Helper()
	rig := newCheckerRig(t, checkerTask)
	if setup != nil {
		setup(t, rig)
	}
	check := rig.openCheck(checkerTask.role)
	rig.reconcile()
	rig.requireLive(checkerTask.key, "the done issue's reconcile with an open production check")
	openCheckerRetro(t, rig, rig.launched[checkerTask.key].launch.Claim)
	rig.closeCheck(check, record.CheckRecorded)
	rig.reconcile()
	rig.requireLive(checkerTask.key, retroKeptWhy)
	rig.requireReleaseLine(retroKeptWhy, nil, map[string]string{checkerTask.key: "works the retro after the close"})
	if t.Failed() {
		t.FailNow()
	}
	return rig
}

// endCheckerRetroAs ends the open retro after the close of the rig's issue as workflow's endRetro writes it,
// with outcome and cause.
func endCheckerRetroAs(t *testing.T, rig *checkerRig, outcome record.RetroOutcome, cause record.RetroEndCause) {
	t.Helper()
	issue := readIssue(t, rig.st.Pool(), custodyTestIssue)
	if err := store.Transact(t.Context(), rig.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		_, ended, err := record.NewStore().EndRetroAfterClose(ctx, tx, issue.Key, issue.Generation, time.Now().UTC().Truncate(time.Microsecond),
			outcome, cause)
		if err == nil && !ended {
			err = fmt.Errorf("no open retro after the close of %s run %d", issue.Key, issue.Generation)
		}
		return err
	}); err != nil {
		t.Fatalf("end the retro after the close (%s, %s): %v", outcome, cause, err)
	}
}

// lingeringMember makes the rig's issue a member of the tree of a done root whose linger still runs, as a
// tree lingers after its root's close while a member's check or retro is open. The keep reads that root
// (closedTaskCheckers, record.LingerHolds); a done root's linger holds no member's worker.
func lingeringMember(t *testing.T, rig *checkerRig) {
	t.Helper()
	const root = "LEGION-208"
	pool := rig.st.Pool()
	if _, err := pool.Exec(t.Context(), `insert into issues (key, project, tree, title, phase, generation, status, rank, last_dispatch_seq)
		values ($1, 'LEGION', $1, 'The tree''s root', 'implementing', 1, 'done', 'B', 1)`, root); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `update issues set linger_until = now() + interval '1 hour' where key = $1`, root); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `update issues set tree = $2 where key = $1`, custodyTestIssue, root); err != nil {
		t.Fatal(err)
	}
}

// graphSlot reads the local facts the next reconcile decides on (readTaskIssueFacts) and answers the issue and
// the task's slot as taskgraph.Decide receives them (taskGraphInputs).
func (c *checkerRig) graphSlot(key string) (taskgraph.Issue, taskgraph.Slot) {
	c.t.Helper()
	team := c.snapshot.Tasks[0].TeamRun
	local, err := c.w.readTaskIssueFacts(c.t.Context(), c.snapshot, team)
	if err != nil {
		c.t.Fatalf("read the local facts of %s: %v", c.snapshot.Issue, err)
	}
	facts, _, _ := taskGraphInputs(c.snapshot, local, team, time.Now())
	for _, slot := range facts.Slots {
		if slot.Key == key {
			return facts, slot
		}
	}
	c.t.Fatalf("the facts of %s hold no slot %s: %+v", c.snapshot.Issue, key, facts.Slots)
	return facts, taskgraph.Slot{}
}

// TestEachEndOfTheRetroAfterTheCloseEndsItsWorkersKeep: each way workflow/retro.go ends a retro after the close
// ends the keep of the task whose worker works it. Where the issue stays done, the next reconcile releases the
// task in Dispatch and stops its process. Where the issue is open again, the facts of its next reconcile flag
// nothing, so the slot follows an open issue's rules; when the issue closes again with no retro open, the
// ended retro keeps nothing and the reconcile releases the task. The open-issue rule (an open issue keeps no
// checker) does not decide that last step: only the read of the open retros does.
func TestEachEndOfTheRetroAfterTheCloseEndsItsWorkersKeep(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		setup   func(*testing.T, *checkerRig)
		outcome record.RetroOutcome
		cause   record.RetroEndCause
		reopen  string
	}{
		{name: "the retro reports", outcome: record.RetroOutcomePassed, cause: record.RetroEndReport},
		{name: "the retro's agent's claim fails", outcome: record.RetroOutcomeStopped, cause: record.RetroEndAgentGone},
		{name: "the issue goes back to todo", outcome: record.RetroOutcomeStopped, cause: record.RetroEndTodo, reopen: "todo"},
		{name: "a next change of the issue starts", outcome: record.RetroOutcomeStopped, cause: record.RetroEndNextChange, reopen: "in_progress"},
		{name: "the last retro of a member of a tree that still lingers reports", setup: lingeringMember,
			outcome: record.RetroOutcomePassed, cause: record.RetroEndReport},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newRetroWorkerRig(t, tc.setup)
			endCheckerRetroAs(t, rig, tc.outcome, tc.cause)
			why := fmt.Sprintf("the reconcile after the retro after the close ended %s (%s)", tc.outcome, tc.cause)
			if tc.reopen == "" {
				rig.reconcile()
				rig.requireReleased(checkerTask.key, why)
				rig.requireReleaseLine(why, map[string]string{checkerTask.key: "done"}, nil)
				return
			}
			rig.snapshot.Open, rig.snapshot.Status = true, tc.reopen
			facts, slot := rig.graphSlot(checkerTask.key)
			if facts.Closed || slot.RetroWorker || slot.Checking {
				t.Errorf("%s, with the issue %s again: the next reconcile decides on closed=%t and the checker's slot %+v, "+
					"want an open issue's slot that no retro and no check keeps", why, tc.reopen, facts.Closed, slot)
			}
			rig.snapshot.Open, rig.snapshot.Status = false, record.DoneStatus
			again := why + ", after the issue was " + tc.reopen + " and closed again with no retro open"
			rig.reconcile()
			rig.requireReleased(checkerTask.key, again)
			rig.requireReleaseLine(again, map[string]string{checkerTask.key: "done"}, nil)
		})
	}
}

// TestADaemonRestartCarriesNoRetroWorkerKeep: once no open retro remains, the first reconcile of a fresh workflow
// runtime, as a daemon restart builds over the same store, releases the task. The keep comes from the open
// retros the record holds, never from what an earlier reconcile decided.
func TestADaemonRestartCarriesNoRetroWorkerKeep(t *testing.T) {
	t.Parallel()
	rig := newRetroWorkerRig(t, nil)
	endCheckerRetroAs(t, rig, record.RetroOutcomePassed, record.RetroEndReport)
	rig.restart()
	why := "the first reconcile after a restart, with the retro after the close ended"
	rig.reconcile()
	rig.requireReleased(checkerTask.key, why)
	rig.requireReleaseLine(why, map[string]string{checkerTask.key: "done"}, nil)
}

// restart replaces the rig's workflow runtime with a fresh one over the same store and supervisor, as a daemon
// restart builds it, so that nothing an earlier reconcile decided carries over.
func (c *checkerRig) restart() {
	c.t.Helper()
	c.logs = &syncBuffer{}
	c.w = &workflowRuntime{pool: c.st.Pool(), bootStore: c.st, dispatch: c.client, dispatchProject: "LEGION", projectID: "legion",
		outbox: &outbox{supervisor: c.r.sup}, log: jsonLogger(c.logs)}
}

// TestNothingStartsTheRetroWorkersTaskAgain: while only an open retro after the close keeps the task, nothing
// starts it again: not after its worker's launch ended, and not after a daemon restart, also where Dispatch
// readies a new launch of the task's current, unreported attempt. Only an open production check starts its
// worker again (taskgraph.Slot.Checking); a retro after the close keeps its worker's process and starts nothing.
// Every start of a task whose launch ended first asks Dispatch to retire that launch (runSelectedTask,
// retireSelectedTaskLaunch), so the client counts that ask: a start shows there even where the daemon drops
// the refusal's error.
func TestNothingStartsTheRetroWorkersTaskAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		restart bool
	}{
		{name: "after its worker's launch ended"},
		{name: "after a daemon restart", restart: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newRetroWorkerRig(t, nil)
			rig.endLaunch(checkerTask.key)
			if tc.restart {
				rig.restart()
			}
			reports := &retireCountingClient{checkerReleaseClient: rig.client}
			rig.w.dispatch = reports
			rig.readyRelaunch(checkerTask.key)
			why := "the reconcile " + tc.name + ", while the retro after the close works the checker and Dispatch readies a new launch"
			if err := rig.w.applyTaskSnapshot(t.Context(), rig.snapshot, nil, nil); err != nil {
				t.Errorf("%s: the reconcile returned %v, want none: nothing may start the task again", why, err)
			}
			if retired, other := reports.asks(); len(retired) != 0 || len(other) != 0 {
				t.Errorf("%s: the daemon asked Dispatch to retire launches %v of the task, the first step of a start again, "+
					"and made the other run report calls %q; want none", why, retired, other)
			}
			if closes := rig.client.closes(checkerTask.key); closes != 0 {
				t.Errorf("%s: the daemon asked Dispatch %d times to close task %s, want none", why, closes, checkerTask.key)
			}
			rig.requireReleaseLine(why, nil, map[string]string{checkerTask.key: "works the retro after the close"})
		})
	}
}

// endLaunch records the end of the task's launch, as the daemon records the launch of a worker whose process
// ended (RecordTaskProcessExit).
func (c *checkerRig) endLaunch(key string) {
	c.t.Helper()
	launch := c.launched[key].launch
	if _, err := c.st.Pool().Exec(c.t.Context(), `update task_agent_launches set ended_at = now()
		where issue = $1 and task_key = $2 and attempt = $3::uuid and launch = $4`,
		launch.Issue, launch.Task, launch.Attempt, int64(launch.Launch)); err != nil {
		c.t.Fatalf("setup: end the launch of task %s: %v", key, err)
	}
}

// readyRelaunch shows in the snapshot the next reconcile reads that Dispatch readies a new launch of the task's
// attempt: launch 1 ended, the attempt holds no report, and the slot's launch is ready at a new readiness
// revision. Dispatch readies such a launch only for its own production check while that check is open
// (envoy dispatch/workflowstore/task_generated_roles.go, HeldProductionCheck), so this is the strongest prompt
// the daemon can get to start the task again.
func (c *checkerRig) readyRelaunch(key string) {
	c.t.Helper()
	ended := time.Now().UTC()
	for i := range c.snapshot.Attempts {
		if attempt := &c.snapshot.Attempts[i]; attempt.TaskKey == key {
			attempt.Report, attempt.PassStands = nil, false
			attempt.Launches = []dispatch.WorkflowLaunch{{Number: 1, EndedAt: &ended}}
		}
	}
	for i := range c.snapshot.Tasks {
		if slot := &c.snapshot.Tasks[i]; slot.Key == key {
			slot.LaunchReady, slot.ReadinessRevision = true, slot.ReadinessRevision+1
		}
	}
}

// retireCountingClient is the rig's client with the run report calls (dispatch.RunReports). It records each
// launch the daemon asks it to retire and refuses the ask, and records and refuses each other run report call.
type retireCountingClient struct {
	*checkerReleaseClient
	reportsMu sync.Mutex
	retired   []uint64
	other     []string
}

func (c *retireCountingClient) asks() ([]uint64, []string) {
	c.reportsMu.Lock()
	defer c.reportsMu.Unlock()
	return append([]uint64(nil), c.retired...), append([]string(nil), c.other...)
}

func (c *retireCountingClient) refuse(call string) error {
	c.reportsMu.Lock()
	defer c.reportsMu.Unlock()
	c.other = append(c.other, call)
	return &dispatch.Error{Status: 409, Message: "the rig refuses the run report call " + call}
}

func (c *retireCountingClient) RetireReportLaunch(_ context.Context, _, _ string, number uint64) (report.Retirement, error) {
	c.reportsMu.Lock()
	defer c.reportsMu.Unlock()
	c.retired = append(c.retired, number)
	return report.Retirement{}, &dispatch.Error{Status: 409, Message: fmt.Sprintf("the rig refuses to retire launch %d", number)}
}

func (c *retireCountingClient) SealReportLaunch(context.Context, string, string, uint64) (report.Retirement, error) {
	return report.Retirement{}, c.refuse("SealReportLaunch")
}

func (c *retireCountingClient) BindReportLaunch(context.Context, string, string, uint64, report.Binding) error {
	return c.refuse("BindReportLaunch")
}

func (c *retireCountingClient) CancelReportLaunch(context.Context, string, string, uint64) error {
	return c.refuse("CancelReportLaunch")
}

func (c *retireCountingClient) RunReport(context.Context, string, string) (report.Receipt, error) {
	return report.Receipt{}, c.refuse("RunReport")
}

func (c *retireCountingClient) RunReportReceipt(context.Context, string, string, string) (report.Receipt, error) {
	return report.Receipt{}, c.refuse("RunReportReceipt")
}

func (c *retireCountingClient) SubmitRunReport(context.Context, string, string, report.Submission) (report.Receipt, error) {
	return report.Receipt{}, c.refuse("SubmitRunReport")
}

func (c *retireCountingClient) ApplyRunReport(context.Context, string, string, string) error {
	return c.refuse("ApplyRunReport")
}

func (c *retireCountingClient) ReturnRunReport(context.Context, string, string, string, string) error {
	return c.refuse("ReturnRunReport")
}

var _ dispatch.RunReports = (*retireCountingClient)(nil)

// TestAStopACancelOrAReleaseUnderWayFreesTheRetroWorkersTask: while an open retro after the close keeps the
// task, a stop of the issue (a person's stop, or the removal of the done root's legion label: R36), Dispatch's
// cancel of the task and a release already under way still release it, each with its reason in the release
// line. A label removal leaves no stop record on a closed issue, so its line gives the done issue's reason.
func TestAStopACancelOrAReleaseUnderWayFreesTheRetroWorkersTask(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, words string
		closes      int // a cancelled slot gets no close (main's releaseTaskGrant, INFRA-10405)
		change      func(*testing.T, *checkerRig)
	}{
		{"a stop", "stopped", 1, func(t *testing.T, rig *checkerRig) {
			if _, err := rig.st.Pool().Exec(t.Context(), `update issues set stopped_by = key where key = $1`, custodyTestIssue); err != nil {
				t.Fatal(err)
			}
		}},
		{"a cancel", "cancelled", 0, func(_ *testing.T, rig *checkerRig) {
			rig.changeSlot(checkerTask.key, func(s *dispatch.WorkflowTaskSlot) { s.Cancelled = true })
		}},
		{"a release under way", "under way", 1, func(_ *testing.T, rig *checkerRig) {
			rig.changeSlot(checkerTask.key, func(s *dispatch.WorkflowTaskSlot) { s.ReleaseRequired = true })
		}},
		{"a person's removal of the legion label", "the issue is done", 1, func(_ *testing.T, rig *checkerRig) {
			rig.snapshot.Labeled = false
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newRetroWorkerRig(t, nil)
			tc.change(t, rig)
			why := "the reconcile after " + tc.name + " while the retro after the close works the checker"
			rig.reconcile()
			rig.requireReleasedWith(checkerTask.key, why, tc.closes)
			rig.requireReleaseLine(why, map[string]string{checkerTask.key: tc.words}, nil)
		})
	}
}

func (c *checkerRig) changeSlot(key string, change func(*dispatch.WorkflowTaskSlot)) {
	for i := range c.snapshot.Tasks {
		if c.snapshot.Tasks[i].Key == key {
			change(&c.snapshot.Tasks[i])
		}
	}
}

// TestTheRetrosEndWakesTheReleaseOfItsWorkersTask follows the retro's end to the daemon's own trigger of the
// release. When the last open retro of a claim on a done issue ends, workflow's stopIssueAfterRetro queues an
// issue_close that names the claim by its role alone (workflow/retro.go:672-678), and nothing else reads the
// done issue then. The outbox the daemon wires (workflowRuntime.newOutbox) wakes, with that issue_close, the
// task reconcile of the issue, and that reconcile releases the task in Dispatch.
func TestTheRetrosEndWakesTheReleaseOfItsWorkersTask(t *testing.T) {
	t.Parallel()
	rig := newRetroWorkerRig(t, nil)
	endCheckerRetroAs(t, rig, record.RetroOutcomePassed, record.RetroEndReport)
	woken := make(chan string, 16)
	queue, err := newTaskIssueQueue(rig.w, checkerWakeClient{}, func(context.Context, dispatch.WorkflowSnapshot) error {
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	queue.prepare = func(_ context.Context, issue string) error {
		woken <- issue
		return nil
	}
	queue.life = t.Context()
	rig.w.taskIssues, rig.w.life = queue, t.Context()
	runner := rig.w.newOutbox(&outboxPublisher{}, rig.r.sup, rig.st, nil, false)
	runner.records, runner.tokens, runner.stateDir = record.NewStore(), outboxTokens{}, t.TempDir()
	runner.owedDelivered, runner.corePoint = tellCoreNothing, refuseCorePoint
	issue := readIssue(t, rig.st.Pool(), custodyTestIssue)
	row := mustOutboxRow(t, custodyTestIssue, record.SuperviseRequest{Op: "issue_close", Tree: issue.Tree, Role: checkerTask.role,
		Generation: issue.Generation, Reason: fmt.Sprintf("the retro after %s's close ended %s", custodyTestIssue, record.RetroOutcomePassed)},
		time.Now())
	if err := runner.execute(t.Context(), row); err != nil {
		t.Fatalf("the outbox's issue_close after the retro ended: %v", err)
	}
	select {
	case got := <-woken:
		if got != custodyTestIssue {
			t.Fatalf("the retro's issue_close woke the task reconcile of %s, want %s", got, custodyTestIssue)
		}
	case <-time.After(30 * time.Second):
		t.Fatalf("the retro's issue_close woke no task reconcile of %s within 30s: nothing else wakes a done issue's reconcile "+
			"once its last retro after the close ends, so Dispatch keeps the retro worker's task held", custodyTestIssue)
	}
	// The issue_close itself ended the worker's process, so the woken reconcile stops nothing; it closes the
	// task in Dispatch and records the launch's end.
	rig.reconcile()
	launched := rig.launched[checkerTask.key]
	if closes := rig.client.closes(checkerTask.key); closes != 1 {
		t.Errorf("the reconcile the retro's end woke asked Dispatch %d times to close task %s, want once", closes, checkerTask.key)
	}
	saved, err := rig.st.ReadTaskLaunch(t.Context(), launched.launch.TaskLaunch, launched.launch.TeamRun)
	if err != nil || saved.EndedAt == nil {
		t.Errorf("after the reconcile the retro's end woke, task %s's launch is %+v, %v; want its end recorded", checkerTask.key, saved, err)
	}
	if o, err := rig.r.rt.Probe(t.Context(), *launched.launch.ProcessLocator); err == nil && o.Kind == runtime.Alive {
		t.Errorf("after the retro's end, task %s's worker process still probes alive", checkerTask.key)
	}
}

// TestAnOpenRetroAfterTheCloseKeepsOnlyItsAgentsCurrentLaunch: the retro keep is per claim and per current
// attempt, as the check keep is (closedTaskCheckers). While the checker's worker works an open retro after the
// close, the done issue keeps only the task whose current attempt's launch ran that claim. It releases a task
// that another claim runs, also where the retro's agent ran an ended launch of that task's earlier attempt.
func TestAnOpenRetroAfterTheCloseKeepsOnlyItsAgentsCurrentLaunch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		earlier bool
	}{
		{name: "a task another claim runs"},
		{name: "a task whose earlier attempt the retro's agent ran", earlier: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newCheckerRig(t, checkerTask, builderTask)
			check := rig.openCheck(checkerTask.role)
			worker := rig.launched[checkerTask.key].launch.Claim
			built := rig.launched[builderTask.key].launch
			if built.Claim == worker {
				t.Fatalf("premise: build's current launch runs the checker's claim %s", worker)
			}
			if tc.earlier {
				if _, err := rig.st.Pool().Exec(t.Context(), `insert into task_agent_launches (issue, task_key, attempt, launch, team_run, claim_token, ended_at)
					values ($1, $2, $3::uuid, 1, $4::uuid, $5, now())`, custodyTestIssue, builderTask.key, uuid.NewString(), built.TeamRun, string(worker)); err != nil {
					t.Fatalf("record build's ended launch of an earlier attempt by the retro's agent: %v", err)
				}
			}
			openCheckerRetro(t, rig, worker)
			rig.closeCheck(check, record.CheckRecorded)
			why := retroKeptWhy + ", beside " + tc.name
			rig.reconcile()
			rig.requireLive(checkerTask.key, why)
			rig.requireReleased(builderTask.key, why)
			rig.requireReleaseLine(why, map[string]string{builderTask.key: "done"},
				map[string]string{checkerTask.key: "works the retro after the close"})
		})
	}
}

// TestARetroOfAPlanTaskKeepsItsAgentsTaskUntilItEnds: an open retro of a plan task (a task_retros row, as
// workflow's openRetroOn records it with record.OpenTaskRetro) that the checker's worker works keeps the
// checker's task after the check closes, as a retro after the close does: the open retros read both kinds
// (record.OpenRetrosOfIssue over the retro_lifecycles view). Its end (record.EndTaskRetro) releases the task.
func TestARetroOfAPlanTaskKeepsItsAgentsTaskUntilItEnds(t *testing.T) {
	t.Parallel()
	rig := newCheckerRig(t, checkerTask)
	check := rig.openCheck(checkerTask.role)
	worker := rig.launched[checkerTask.key].launch.Claim
	issue := readIssue(t, rig.st.Pool(), custodyTestIssue)
	key := record.TaskRetroKey{Issue: issue.Key, Generation: issue.Generation, Task: builderTask.key}
	records := record.NewStore()
	started := time.Now().Add(-time.Minute).UTC().Truncate(time.Microsecond)
	if err := store.Transact(t.Context(), rig.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := records.MarkRunStarted(ctx, tx, issue.Key, issue.Generation, issue.Tree, started.Add(-24*time.Hour), false); err != nil {
			return err
		}
		return records.OpenTaskRetro(ctx, tx, key, issue.Tree, started, started, worker, 0)
	}); err != nil {
		t.Fatalf("open the retro of task %s of %s: %v", key.Task, issue.Key, err)
	}
	rig.closeCheck(check, record.CheckRecorded)
	why := "the reconcile after the check closed while the retro of task build works the checker"
	rig.reconcile()
	rig.requireLive(checkerTask.key, why)
	rig.requireReleaseLine(why, nil, map[string]string{checkerTask.key: "works the retro after the close"})
	if t.Failed() {
		return
	}
	if err := store.Transact(t.Context(), rig.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		_, ended, err := records.EndTaskRetro(ctx, tx, key, time.Now().UTC().Truncate(time.Microsecond), record.RetroOutcomePassed, record.RetroEndReport)
		if err == nil && !ended {
			err = fmt.Errorf("no open retro of task %s", key.Task)
		}
		return err
	}); err != nil {
		t.Fatalf("end the retro of task %s of %s: %v", key.Task, issue.Key, err)
	}
	ended := "the reconcile after the retro of task build ended"
	rig.reconcile()
	rig.requireReleased(checkerTask.key, ended)
	rig.requireReleaseLine(ended, map[string]string{checkerTask.key: "done"}, nil)
}
