package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The tests in this file hold the task release of a done issue to the production check's design
// (docs/site/src/content/docs/legion/concepts.md, "The production check"): the checking session stays
// live and reachable between looks, including after the issue closes, and a message reaches it. A done
// issue's task reconcile releases its tasks (taskgraph.Decide), but the task whose launch the worker of
// an open production check holds stays, with its process, until that check closes. A stop still releases
// it, and every other task of the done issue is released as before.

const checkerTestAttempt = "2f34dbce-3f4c-4b14-a974-e223521affc0"

const checkerTestMerge = "e7a6bac7c4d1c5dda7be69c9117095c5bdb70222"

// checkerTestTask is one task of the checker rig's issue: its key, the attempt Dispatch granted, and the
// role and agent of its definition, which name the claim its launch runs.
type checkerTestTask struct {
	key, attempt string
	role         claim.Role
}

var (
	checkerTask = checkerTestTask{key: "test", attempt: custodyTestAttempt, role: claim.RoleTester}
	builderTask = checkerTestTask{key: "build", attempt: checkerTestAttempt, role: claim.RoleImplementer}
)

type checkerLaunch struct {
	launch  store.SavedTaskLaunch
	machine *supervise.Machine
	conn    *fake.Conn
	session string
}

type checkerRig struct {
	t        *testing.T
	st       *store.Store
	r        *issueRig
	client   *checkerReleaseClient
	w        *workflowRuntime
	logs     *syncBuffer
	snapshot dispatch.WorkflowSnapshot
	launched map[string]checkerLaunch
}

// newCheckerRig launches each task on LEGION-209, as the issue's work did before its merge, lets each
// launched worker register, takes each task's report and then shows the issue done, as Dispatch shows
// it once the issue closes. No production check is open yet.
func newCheckerRig(t *testing.T, tasks ...checkerTestTask) *checkerRig {
	t.Helper()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	logs := &syncBuffer{}
	rig := &checkerRig{t: t, st: st, r: r, logs: logs, launched: map[string]checkerLaunch{}}
	var team string
	attempts := map[string]bool{}
	for _, task := range tasks {
		take, err := st.ReserveTaskTake(ctx, custodyTestIssue, task.key, 5)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.RecordTaskTake(ctx, take, task.attempt); err != nil {
			t.Fatal(err)
		}
		if team != "" && take.TeamRun != team {
			t.Fatalf("task %s was taken by team %s, want the issue's team %s", task.key, take.TeamRun, team)
		}
		team = take.TeamRun
		attempts[task.attempt] = true
	}
	rig.client = &checkerReleaseClient{taskConfirmationTestClient: taskConfirmationTestClient{team: team, acceptedRevision: 6},
		attempts: attempts}
	rig.w = &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: rig.client, dispatchProject: "LEGION", projectID: "legion",
		outbox: &outbox{supervisor: r.sup}, log: jsonLogger(logs)}
	rig.snapshot = dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true, Labeled: true}
	for _, task := range tasks {
		rig.snapshot.Attempts = append(rig.snapshot.Attempts, dispatch.WorkflowAttempt{ID: task.attempt, TaskKey: task.key, TeamRun: team,
			Definition: dispatch.WorkflowTask{ID: task.key, Role: string(task.role), Agent: string(task.role)},
			Launches:   []dispatch.WorkflowLaunch{{Number: 1}}})
	}
	for i, task := range tasks {
		slot := dispatch.WorkflowTaskSlot{Key: task.key, TeamRun: team, Attempt: task.attempt, LaunchReady: true, ReadinessRevision: 6}
		if err := rig.w.launchSelectedTask(ctx, rig.snapshot, slot); err != nil {
			t.Fatalf("launch task %s: %v", task.key, err)
		}
		launch, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, task.key, task.attempt)
		if err != nil || !found || launch.ProcessGeneration == 0 || launch.ProcessLocator == nil {
			t.Fatalf("task %s's exact launch = %+v, found %t, %v", task.key, launch, found, err)
		}
		want, err := claim.AgentToken(r.project, custodyTestIssue, claim.Agent(task.role))
		if err != nil || launch.Claim != want {
			t.Fatalf("task %s launched claim %s, want its agent's claim %s (%v)", task.key, launch.Claim, want, err)
		}
		machine, unpin, found, err := r.sup.MachineOf(ctx, launch.Claim)
		if err != nil || !found {
			t.Fatalf("task %s's worker claim found %t, %v", task.key, found, err)
		}
		t.Cleanup(unpin)
		conn := fake.NewConn()
		r.conns.Register(launch.Claim, conn)
		r.sayReady(launch.Claim, machine)
		// The worker's task turn is over: it reported the task below and waits.
		if err := machine.DropTaskDelivery(ctx, launch.TaskLaunch); err != nil {
			t.Fatal(err)
		}
		session := machine.Claim().Session
		attempt := &rig.snapshot.Attempts[i]
		attempt.Current, attempt.PassStands = true, true
		attempt.Report = &report.Receipt{ID: "report-" + task.key, Issue: custodyTestIssue, Run: attempt.ID,
			Launch: launch.Launch, Session: session, Status: report.Accepted}
		rig.snapshot.Tasks = append(rig.snapshot.Tasks, slot)
		rig.launched[task.key] = checkerLaunch{launch: launch, machine: machine, conn: conn, session: session}
	}
	if _, err := st.Pool().Exec(ctx, `update issues set phase = 'done', status = 'done', linger_until = now() + interval '1 hour'
		where key = $1`, custodyTestIssue); err != nil {
		t.Fatal(err)
	}
	rig.snapshot.Status, rig.snapshot.Open = "done", false
	return rig
}

// openCheck opens a production check of the issue's merge whose role is role, waiting between its looks
// as a checker that reported pending does. It confirms that the check's worker, as the linger and the grant
// route read it, is the claim the rig launched for that role, or that no launched task is of that role.
func (c *checkerRig) openCheck(role claim.Role) record.ProductionCheck {
	c.t.Helper()
	issue := readIssue(c.t, c.st.Pool(), custodyTestIssue)
	check := openCheck(*issue, checkerTestMerge)
	wake := time.Now().Add(time.Hour).UTC().Truncate(time.Microsecond)
	check.Role, check.LookOpen, check.WakeAt = role, false, &wake
	check.Generation, check.OpenedGeneration = issue.Generation, issue.Generation
	putProductionCheck(c.t, c.st.Pool(), record.NewStore(), check)
	worker, err := store.ReadOnly(c.t.Context(), c.st.Pool(), "read the check's worker", func(ctx context.Context, tx pgx.Tx) (claim.Token, error) {
		return record.CheckWorker(ctx, record.NewStore(), tx, issue.Key, issue.Project, check)
	})
	if err != nil {
		c.t.Fatal(err)
	}
	for key, launched := range c.launched {
		if task := c.task(key); (task.role == role) != (launched.launch.Claim == worker) {
			c.t.Fatalf("the open %s check's worker is %s, and task %s of role %s launched %s", role, worker, key, task.role, launched.launch.Claim)
		}
	}
	return check
}

func (c *checkerRig) closeCheck(check record.ProductionCheck, outcome record.CheckOutcome) {
	c.t.Helper()
	now := time.Now().UTC().Truncate(time.Microsecond)
	check.ClosedAt, check.Outcome, check.LookOpen, check.WakeAt = &now, outcome, false, nil
	putProductionCheck(c.t, c.st.Pool(), record.NewStore(), check)
}

func (c *checkerRig) task(key string) checkerTestTask {
	for _, task := range []checkerTestTask{checkerTask, builderTask} {
		if task.key == key {
			return task
		}
	}
	c.t.Fatalf("no checker rig task %s", key)
	return checkerTestTask{}
}

// reconcile runs the done issue's task reconcile, then shows Dispatch's close of each task the daemon
// released in the snapshot the next reconcile reads.
func (c *checkerRig) reconcile() {
	c.t.Helper()
	if err := c.w.applyTaskSnapshot(c.t.Context(), c.snapshot, nil, nil); err != nil {
		c.t.Fatalf("reconcile the done issue: %v", err)
	}
	for i, slot := range c.snapshot.Tasks {
		if at, closed := c.client.closedAt(slot.Key); closed && slot.ClosedAt == nil {
			c.snapshot.Tasks[i].ClosedAt, c.snapshot.Tasks[i].ReleaseID = &at, checkerReleaseID(slot.Key)
		}
	}
}

// requireLive fails unless the task's worker still runs the process it launched, in the session it
// registered, and Dispatch was not asked to close the task.
func (c *checkerRig) requireLive(key, why string) {
	c.t.Helper()
	launched := c.launched[key]
	if c.client.closes(key) != 0 {
		c.t.Errorf("%s: the daemon asked Dispatch to close task %s", why, key)
	}
	if stops := c.stopsOf(launched.launch.ProcessLocator); stops != 0 {
		c.t.Errorf("%s: the daemon made %d stops of task %s's process", why, stops, key)
	}
	if o, err := c.r.rt.Probe(c.t.Context(), *launched.launch.ProcessLocator); err != nil || o.Kind != runtime.Alive {
		c.t.Errorf("%s: task %s's process probes %v, %v; want alive", why, key, o.Kind, err)
	}
	held, found, err := c.st.ReadClaim(c.t.Context(), launched.launch.Claim)
	if err != nil || !found || !slices.Contains(supervise.LiveStates(), held.State) || !held.ProcessEndedAt().IsZero() ||
		held.Session != launched.session || held.Generation != launched.launch.ProcessGeneration {
		c.t.Errorf("%s: task %s's worker is %+v, found %t, %v; want live in session %s at launch generation %d",
			why, key, held, found, err, launched.session, launched.launch.ProcessGeneration)
	}
	saved, err := c.st.ReadTaskLaunch(c.t.Context(), launched.launch.TaskLaunch, launched.launch.TeamRun)
	if err != nil || saved.EndedAt != nil {
		c.t.Errorf("%s: task %s's launch is %+v, %v; want it not ended", why, key, saved, err)
	}
}

// requireReleased fails unless Dispatch was asked once to close the task and the worker's process the
// task launched was stopped and recorded as ended.
func (c *checkerRig) requireReleased(key, why string) {
	c.t.Helper()
	c.requireReleasedWith(key, why, 1)
}

// requireCancelReleased requires the release of a cancelled task: its process stopped and its end
// recorded, with no close sent to Dispatch. Main's releaseTaskGrant (task_launch.go, INFRA-10405, #18633)
// sends no close for a cancelled slot, as TestReleasingACancelledTaskSendsDispatchNoClose requires.
func (c *checkerRig) requireCancelReleased(key, why string) {
	c.t.Helper()
	c.requireReleasedWith(key, why, 0)
}

// requireReleasedWith requires the release of task key: wantCloses closes sent to Dispatch, one stop of the
// task's process, and the process's end recorded.
func (c *checkerRig) requireReleasedWith(key, why string, wantCloses int) {
	c.t.Helper()
	launched := c.launched[key]
	if closes := c.client.closes(key); closes != wantCloses {
		c.t.Errorf("%s: the daemon asked Dispatch %d times to close task %s, want %d", why, closes, key, wantCloses)
	}
	if stops := c.stopsOf(launched.launch.ProcessLocator); stops != 1 {
		c.t.Errorf("%s: the daemon made %d stops of task %s's process, want one", why, stops, key)
	}
	saved, err := c.st.ReadTaskLaunch(c.t.Context(), launched.launch.TaskLaunch, launched.launch.TeamRun)
	if err != nil || saved.EndedAt == nil {
		c.t.Errorf("%s: task %s's launch is %+v, %v; want its process end recorded", why, key, saved, err)
	}
}

func (c *checkerRig) stopsOf(locator *runtime.Locator) int {
	stops := 0
	for _, call := range c.r.rt.CallsOf("Stop") {
		if call.Locator.Claim == locator.Claim && call.Locator.Incarnation == locator.Incarnation {
			stops++
		}
	}
	return stops
}

// checkerReleaseLine is one info line in which the daemon names the tasks of a done issue it released and
// the tasks it kept, each with why.
type checkerReleaseLine struct {
	Level    string   `json:"level"`
	Msg      string   `json:"msg"`
	Issue    string   `json:"issue"`
	Released []string `json:"released"`
	Kept     []string `json:"kept"`
}

// releaseLines reads the daemon's lines that name the release decision of the done issue.
func (c *checkerRig) releaseLines() []checkerReleaseLine {
	c.t.Helper()
	var lines []checkerReleaseLine
	for raw := range strings.Lines(c.logs.String()) {
		var line checkerReleaseLine
		if err := json.Unmarshal([]byte(raw), &line); err != nil {
			c.t.Fatalf("the daemon wrote a log line that is not JSON: %q: %v", raw, err)
		}
		if line.Issue == custodyTestIssue && strings.HasPrefix(line.Msg, "task release:") {
			lines = append(lines, line)
		}
	}
	return lines
}

// requireReleaseLine fails unless the newest release line of the done issue is at info level and names
// exactly the released tasks and the kept tasks with the reasons that contain the given words.
func (c *checkerRig) requireReleaseLine(why string, released, kept map[string]string) {
	c.t.Helper()
	lines := c.releaseLines()
	if len(lines) == 0 {
		c.t.Errorf("%s: the daemon logged no release decision for the done issue %s; its log is:\n%s", why, custodyTestIssue, c.logs.String())
		return
	}
	line := lines[len(lines)-1]
	if line.Level != "INFO" {
		c.t.Errorf("%s: the release decision is logged at %s, want INFO: %+v", why, line.Level, line)
	}
	for _, side := range []struct {
		name  string
		got   []string
		wants map[string]string
	}{{"released", line.Released, released}, {"kept", line.Kept, kept}} {
		if len(side.got) != len(side.wants) {
			c.t.Errorf("%s: the release decision names %s tasks %q, want %d: %v", why, side.name, side.got, len(side.wants), side.wants)
			continue
		}
		for task, words := range side.wants {
			if !slices.ContainsFunc(side.got, func(entry string) bool {
				return strings.HasPrefix(entry, task+" ") && strings.Contains(entry, words)
			}) {
				c.t.Errorf("%s: the release decision names %s tasks %q, want %s with a reason that says %q", why, side.name, side.got, task, words)
			}
		}
	}
}

// requireMessageReaches fails unless a message sent to the task's worker now is prompted to the process
// that worker already runs, with no new process started for it.
func (c *checkerRig) requireMessageReaches(key, message string) {
	c.t.Helper()
	launched := c.launched[key]
	spawns := len(c.r.rt.CallsOf("Spawn"))
	if err := launched.machine.Handle(c.t.Context(), supervise.RequestDeliver{Claim: launched.launch.Claim, Task: message,
		ID: "outbox:message-" + key}); err != nil {
		c.t.Fatalf("send a message to task %s's worker: %v", key, err)
	}
	testwait.Returns(c.t, "the worker's machine's decisions in flight to end", launched.machine.Wait)
	if !slices.ContainsFunc(launched.conn.Prompts(), func(p fake.Prompt) bool { return strings.Contains(p.Message, message) }) {
		c.t.Errorf("the message %q to task %s's worker reached no live process; its prompts are %+v", message, key, launched.conn.Prompts())
	}
	if got := len(c.r.rt.CallsOf("Spawn")); got != spawns {
		c.t.Errorf("the message to task %s's worker started %d processes, want none", key, got-spawns)
	}
}

func TestADoneIssuesOpenProductionCheckKeepsItsCheckerLive(t *testing.T) {
	t.Parallel()
	rig := newCheckerRig(t, checkerTask, builderTask)
	rig.openCheck(checkerTask.role)
	rig.reconcile()
	rig.requireLive(checkerTask.key, "the done issue's reconcile with an open production check")
	rig.requireReleased(builderTask.key, "the done issue's reconcile")
	if t.Failed() {
		return
	}
	rig.reconcile()
	rig.requireLive(checkerTask.key, "a second reconcile of the done issue with an open production check")
	rig.requireMessageReaches(checkerTask.key, "a message to the waiting checker")
}

func TestTheChecksCloseReleasesItsChecker(t *testing.T) {
	t.Parallel()
	for _, outcome := range []record.CheckOutcome{record.CheckRecorded, record.CheckDefect, record.CheckNotRun} {
		t.Run(string(outcome), func(t *testing.T) {
			t.Parallel()
			rig := newCheckerRig(t, checkerTask)
			check := rig.openCheck(checkerTask.role)
			rig.reconcile()
			rig.requireLive(checkerTask.key, "the done issue's reconcile with an open production check")
			if t.Failed() {
				return
			}
			rig.closeCheck(check, outcome)
			rig.reconcile()
			rig.requireReleased(checkerTask.key, "the reconcile after the check closed as "+string(outcome))
		})
	}
}

// TestTheChecksCloseWakesTheReleaseOfItsCheckerTask follows the check's close to the daemon's own trigger of the
// release. The close queues issue_close for the check's worker (workflow.Engine.checkClosed), and nothing else wakes
// a done issue's task reconcile then: the roster reads no done issue, and the claim's end raises no task observation.
// So the outbox the daemon wires (workflowRuntime.newOutbox) wakes, with its issue_close, the task reconcile of the
// issue whose task the worker holds, and that reconcile releases the checker's task in Dispatch. The task queue here
// is the daemon's own; its reconcile names the issue it reads (prepare), then reads no workflow, and the test runs
// the release itself once that reconcile is woken.
func TestTheChecksCloseWakesTheReleaseOfItsCheckerTask(t *testing.T) {
	t.Parallel()
	rig := newCheckerRig(t, checkerTask)
	check := rig.openCheck(checkerTask.role)
	rig.reconcile()
	rig.requireLive(checkerTask.key, "the done issue's reconcile with an open production check")
	if t.Failed() {
		return
	}
	rig.closeCheck(check, record.CheckNotRun)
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
	worker := rig.launched[checkerTask.key].launch.Claim
	issue := readIssue(t, rig.st.Pool(), custodyTestIssue)
	row := mustOutboxRow(t, custodyTestIssue, record.SuperviseRequest{Op: "issue_close", Tree: issue.Tree, Role: checkerTask.role,
		Claim: worker, Generation: issue.Generation, Reason: custodyTestIssue + "'s production check closed as " + string(record.CheckNotRun)},
		time.Now())
	if err := runner.execute(t.Context(), row); err != nil {
		t.Fatalf("the outbox's issue_close of the check's worker: %v", err)
	}
	select {
	case got := <-woken:
		if got != custodyTestIssue {
			t.Fatalf("the issue_close of the check's worker %s woke the task reconcile of %s, want %s", worker, got, custodyTestIssue)
		}
	case <-time.After(30 * time.Second):
		t.Fatalf("the issue_close of the check's worker %s woke no task reconcile of %s within 30s: nothing else wakes a done "+
			"issue's reconcile once its check closes, so Dispatch keeps the checker's task held", worker, custodyTestIssue)
	}
	// The issue_close itself ended the worker's process, so the woken reconcile stops nothing; it closes the
	// checker's task in Dispatch and records the launch's end.
	rig.reconcile()
	launched := rig.launched[checkerTask.key]
	if closes := rig.client.closes(checkerTask.key); closes != 1 {
		t.Errorf("the reconcile the check's close woke asked Dispatch %d times to close task %s, want once", closes, checkerTask.key)
	}
	saved, err := rig.st.ReadTaskLaunch(t.Context(), launched.launch.TaskLaunch, launched.launch.TeamRun)
	if err != nil || saved.EndedAt == nil {
		t.Errorf("after the reconcile the check's close woke, task %s's launch is %+v, %v; want its end recorded", checkerTask.key, saved, err)
	}
	if o, err := rig.r.rt.Probe(t.Context(), *launched.launch.ProcessLocator); err == nil && o.Kind == runtime.Alive {
		t.Errorf("after the check's close, task %s's worker process still probes alive", checkerTask.key)
	}
}

// checkerWakeClient answers the task queue's read of a woken issue as missing, so its reconcile ends at once.
type checkerWakeClient struct{ dispatch.TaskIssueClient }

func (checkerWakeClient) WorkflowSnapshot(context.Context, string) (dispatch.WorkflowSnapshot, error) {
	return dispatch.WorkflowSnapshot{}, &dispatch.Error{Status: http.StatusNotFound}
}

func TestAStopReleasesTheCheckerOfAnOpenProductionCheck(t *testing.T) {
	t.Parallel()
	rig := newCheckerRig(t, checkerTask)
	rig.openCheck(checkerTask.role)
	if _, err := rig.st.Pool().Exec(t.Context(), `update issues set stopped_by = key where key = $1`, custodyTestIssue); err != nil {
		t.Fatal(err)
	}
	rig.reconcile()
	rig.requireReleased(checkerTask.key, "the stopped done issue's reconcile with an open production check")
}

// TestALabelRemovalReleasesTheCheckerOfAnOpenProductionCheck: a person removed the legion label of the done
// root while its production check is open. The removal is a stop (R36), and no stop record carries it for a
// closed issue, so the reconcile reads the label: it releases the checker's task and stops its process.
func TestALabelRemovalReleasesTheCheckerOfAnOpenProductionCheck(t *testing.T) {
	t.Parallel()
	rig := newCheckerRig(t, checkerTask)
	rig.openCheck(checkerTask.role)
	rig.snapshot.Labeled = false
	rig.reconcile()
	rig.requireReleased(checkerTask.key, "the done issue's reconcile after a person removed its legion label")
}

func TestADoneIssueReleasesEachTaskNoOpenProductionCheckKeeps(t *testing.T) {
	t.Parallel()
	t.Run("no check", func(t *testing.T) {
		t.Parallel()
		rig := newCheckerRig(t, checkerTask)
		rig.reconcile()
		rig.requireReleased(checkerTask.key, "the done issue's reconcile with no production check")
	})
	t.Run("a check another role works", func(t *testing.T) {
		t.Parallel()
		rig := newCheckerRig(t, checkerTask)
		rig.openCheck(claim.RoleReviewer)
		rig.reconcile()
		rig.requireReleased(checkerTask.key, "the done issue's reconcile with an open check of another role")
	})
}

// An ended launch of an earlier attempt of another task keeps that task nothing, also when the check's worker
// ran it: only the launch of the slot's current attempt names the process a release of the slot ends. Here a
// plan revision moved build from the tester to the implementer, so build's earlier attempt ran under the
// checker's claim and its current attempt runs under the implementer's. The done issue keeps test, which the
// worker of the open check runs, and releases build.
func TestAnEarlierAttemptsLaunchByTheCheckerKeepsNoOtherTask(t *testing.T) {
	t.Parallel()
	rig := newCheckerRig(t, checkerTask, builderTask)
	rig.openCheck(checkerTask.role)
	checker := rig.launched[checkerTask.key].launch
	built := rig.launched[builderTask.key].launch
	if built.Claim == checker.Claim {
		t.Fatalf("premise: build's current launch runs the checker's claim %s", checker.Claim)
	}
	earlier := uuid.NewString()
	if _, err := rig.st.Pool().Exec(t.Context(), `insert into task_agent_launches (issue, task_key, attempt, launch, team_run, claim_token, ended_at)
		values ($1, $2, $3::uuid, 1, $4::uuid, $5, now())`, custodyTestIssue, builderTask.key, earlier, built.TeamRun, string(checker.Claim)); err != nil {
		t.Fatalf("record build's ended launch of an earlier attempt by the checker's claim: %v", err)
	}
	for _, slot := range rig.snapshot.Tasks {
		if slot.Key == builderTask.key && slot.Attempt != builderTask.attempt {
			t.Fatalf("premise: the build slot holds attempt %s, want its current attempt %s", slot.Attempt, builderTask.attempt)
		}
	}
	rig.reconcile()
	why := "the done issue's reconcile, where only an earlier attempt of build ran the checker's claim"
	rig.requireLive(checkerTask.key, why)
	rig.requireReleased(builderTask.key, why)
	rig.requireReleaseLine(why, map[string]string{builderTask.key: "done"}, map[string]string{checkerTask.key: "open production check"})
}

// A retro after the close that the check's worker also works keeps that worker's task, and the process its
// launch runs, after the check closes: workflow's checkClosed queues no issue_close for that claim while the
// retro still uses its session (retroHoldsCheck, workflow/retro.go:407-417). The retro's end releases the task.
// Nothing starts the task again while only the retro keeps it.
func TestARetroAfterTheCloseKeepsTheCheckersTaskAfterTheCheckCloses(t *testing.T) {
	t.Parallel()
	rig := newCheckerRig(t, checkerTask)
	check := rig.openCheck(checkerTask.role)
	rig.reconcile()
	rig.requireLive(checkerTask.key, "the done issue's reconcile with an open production check")
	if t.Failed() {
		return
	}
	worker := rig.launched[checkerTask.key].launch.Claim
	openCheckerRetro(t, rig, worker)
	rig.closeCheck(check, record.CheckRecorded)
	spawns := len(rig.r.rt.CallsOf("Spawn"))
	rig.reconcile()
	why := "the reconcile after the check closed while the retro after the close works the checker"
	rig.requireLive(checkerTask.key, why)
	rig.requireReleaseLine(why, nil, map[string]string{checkerTask.key: "works the retro after the close"})
	if got := len(rig.r.rt.CallsOf("Spawn")) - spawns; got != 0 {
		t.Errorf("%s: the daemon spawned %d processes, want none", why, got)
	}
	if t.Failed() {
		return
	}
	endCheckerRetro(t, rig)
	rig.reconcile()
	rig.requireReleased(checkerTask.key, "the reconcile after the retro after the close ended")
	rig.requireReleaseLine("the reconcile after the retro after the close ended", map[string]string{checkerTask.key: "done"}, nil)
}

// openCheckerRetro opens the retro after the close of the rig's issue, worked by agent, as workflow's
// openRetroOn records it (OpenRetroAfterClose).
func openCheckerRetro(t *testing.T, rig *checkerRig, agent claim.Token) {
	t.Helper()
	issue := readIssue(t, rig.st.Pool(), custodyTestIssue)
	records := record.NewStore()
	started := time.Now().Add(-time.Minute).UTC().Truncate(time.Microsecond)
	if err := store.Transact(t.Context(), rig.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := records.MarkRunStarted(ctx, tx, issue.Key, issue.Generation, issue.Tree, started.Add(-24*time.Hour), false); err != nil {
			return err
		}
		if err := records.MarkRetroStarted(ctx, tx, issue.Key, issue.Generation, started); err != nil {
			return err
		}
		return records.OpenRetroAfterClose(ctx, tx, issue.Key, issue.Generation, issue.Tree, started, agent, 0)
	}); err != nil {
		t.Fatalf("open the retro after the close of %s: %v", issue.Key, err)
	}
	open, err := store.ReadOnly(t.Context(), rig.st.Pool(), "read the open retros", func(ctx context.Context, tx pgx.Tx) ([]record.RunRetro, error) {
		return records.OpenRetrosOfIssue(ctx, tx, issue.Key)
	})
	if err != nil || !slices.ContainsFunc(open, func(r record.RunRetro) bool { return r.Agent == agent }) {
		t.Fatalf("premise: the open retros of %s are %+v (%v), want one worked by %s", issue.Key, open, err, agent)
	}
}

// endCheckerRetro ends the retro after the close of the rig's issue with its report.
func endCheckerRetro(t *testing.T, rig *checkerRig) {
	t.Helper()
	endCheckerRetroAs(t, rig, record.RetroOutcomePassed, record.RetroEndReport)
}

func TestTheDoneReleaseLogsWhatItReleasedAndWhatItKept(t *testing.T) {
	t.Parallel()
	rig := newCheckerRig(t, checkerTask, builderTask)
	check := rig.openCheck(checkerTask.role)
	worker := string(rig.launched[checkerTask.key].launch.Claim)
	rig.reconcile()
	rig.requireReleaseLine("the done issue's reconcile with an open production check",
		map[string]string{builderTask.key: "done"}, map[string]string{checkerTask.key: worker})
	rig.requireReleaseLine("the done issue's reconcile with an open production check",
		map[string]string{builderTask.key: "done"}, map[string]string{checkerTask.key: "open production check"})
	before := len(rig.releaseLines())
	rig.reconcile()
	if after := len(rig.releaseLines()); after != before {
		t.Errorf("a reconcile that decided the same again logged %d more release lines, want none", after-before)
	}
	rig.closeCheck(check, record.CheckRecorded)
	rig.reconcile()
	rig.requireReleaseLine("the reconcile after the check closed",
		map[string]string{checkerTask.key: "done", builderTask.key: "done"}, nil)

	stopped := newCheckerRig(t, checkerTask)
	stopped.openCheck(checkerTask.role)
	if _, err := stopped.st.Pool().Exec(t.Context(), `update issues set stopped_by = key where key = $1`, custodyTestIssue); err != nil {
		t.Fatal(err)
	}
	stopped.reconcile()
	stopped.requireReleaseLine("the stopped done issue's reconcile with an open production check",
		map[string]string{checkerTask.key: "stopped"}, nil)
}

// checkerReleaseClient answers the task writes of the checker rig: the confirmation of each granted
// attempt's first launch, and the close of a task's custody, which it counts.
type checkerReleaseClient struct {
	taskConfirmationTestClient
	attempts map[string]bool
	mu       sync.Mutex
	closed   map[string]time.Time
	asked    map[string]int
}

func checkerReleaseID(task string) string {
	return taskReleaseID("checker-test", 0, custodyTestIssue, custodyTestIssue, dispatch.WorkflowTaskSlot{Key: task})
}

func (c *checkerReleaseClient) ConfirmTaskLaunch(_ context.Context, issue, attempt string, number uint64, binding report.Binding) (report.Confirmation, error) {
	if issue != custodyTestIssue || !c.attempts[attempt] || number != 1 || binding.TeamRun != c.team ||
		binding.BindingID == "" || binding.ReadinessRevision != c.acceptedRevision {
		return report.Confirmation{}, &dispatch.Error{Status: 409}
	}
	c.mu.Lock()
	c.confirmations++
	c.mu.Unlock()
	return report.Confirmation{ReportWriteRoute: "reports",
		Placement: &report.Placement{Workspace: "issue", PlaceKey: custodyTestIssue,
			Repository: binding.Repository, PullRequest: binding.PullRequest, Revision: binding.Revision}}, nil
}

func (c *checkerReleaseClient) CloseTaskRelease(_ context.Context, issue, task string, input dispatch.TaskReleaseClose) (dispatch.TaskRelease, error) {
	if issue != custodyTestIssue || input.TeamRun != c.team || !c.attempts[input.Attempt] {
		return dispatch.TaskRelease{}, errors.New("wrong custody requested for release")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed == nil {
		c.closed, c.asked = map[string]time.Time{}, map[string]int{}
	}
	c.asked[task]++
	at, found := c.closed[task]
	if !found {
		at = time.Now()
		c.closed[task] = at
	}
	return dispatch.TaskRelease{Task: task, ReleaseID: checkerReleaseID(task), ClosedAt: &at,
		Launches: []dispatch.TaskLaunchEnd{{Attempt: input.Attempt, Number: 1}}}, nil
}

func (c *checkerReleaseClient) closes(task string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.asked[task]
}

func (c *checkerReleaseClient) closedAt(task string) (time.Time, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	at, found := c.closed[task]
	return at, found
}
