package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	"github.com/sjawhar/legion/daemon/internal/core/taskgraph"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The tests in this file hold the keep of a done issue's task whose worker also works an open retro after the
// close (taskgraph.Slot.RetroWorker). A done issue's task reconcile releases its tasks (taskgraph.Decide), but a
// retro after the close still uses its agent's session, as workflow's close spares the agent of each open retro
// (keptRetroAgents), so the task whose current launch ran that agent stays, with its process, until the retro
// ends. Each reconcile reads the flag again from the retros the record holds open (closedTaskRetroWorkers:
// records.OpenRetrosOfIssue, then record.LingerRetroAgents), and nothing stores it, so each way workflow/retro.go
// ends a retro after the close ends the keep:
//   - the retro reports (outcome passed, cause report; Engine.retroReported);
//   - the issue goes back to todo or starts a next change (outcome stopped, cause todo or next_change;
//     Engine.EndOpenRetro), after which the issue is open and its slot follows an open issue's rules, and the
//     ended retro keeps nothing when the issue closes again;
//   - the last retro of a member of a tree that still lingers reports: the tree's linger keeps nothing of the
//     member's once its retro ended.
//
// The failure of the retro's agent's claim ends the retro, but for a retro that opened after the failure while a
// start of its agent is queued: a claim that holds a task launch and works an open retro of its issue applies a
// ClaimFailed fact marked RetroOnly (claimDurableState, failsAnOpenRetro), and Engine.endRetroOfFailedClaim ends
// the retro (endRetrosOfGoneAgent). The keep does not wait for that end: it keeps no claim that failed or ran out of
// tries (TestTheFailureOfTheRetroAgentsClaimReleasesItsTask).
//
// The open retros are those of both kinds the record holds: a retro after the close (a run_retros row) and a
// retro of a plan task (a task_retros row), as the retro_lifecycles view joins them. The keep is per claim and
// per current attempt: it keeps only the task whose current attempt's launch ran the retro's agent.
//
// Dispatch has no closed state but done: a closed issue has status done and a closed_at, and the close's
// disposition (verified, ordinary or cancelled) is a field of its issue.closed event (envoy
// dispatch/workflowstore/task_snapshot.go:312-318). A close of a done issue answers already_closed and changes
// nothing (envoy dispatch/api/issues/issuekit/issue_close.go:57-58). So no move of a done issue to another closed
// state can end the keep; a move out of done is a reopen (the third way above), or a stop (a move to backlog,
// icebox or triage, or the label's removal: envoy dispatch/api/issues/issuekit/issue_stop_fanout.go:62-79), which
// releases every task. Beside the retro's end, a stop (a person's stop, or the removal of the root's legion
// label), a cancel of the task or a release under way frees the slot. A stop so ends the session the retro uses,
// where workflow's stopMembers spares the retro's agent (workflow/linger.go:877-880, 891): a person's stop ends the
// issue's work, with no start again.

const retroWorkerTestAttempt = "2f34dbce-3f4c-4b14-a974-e223521affc0"

// retroWorkerTestTask is one task of the done issue rig's issue: its key, the attempt Dispatch granted, and
// the role and agent of its definition, which name the claim its launch runs.
type retroWorkerTestTask struct {
	key, attempt string
	role         claim.Role
}

var (
	workerTask  = retroWorkerTestTask{key: "test", attempt: custodyTestAttempt, role: claim.RoleTester}
	builderTask = retroWorkerTestTask{key: "build", attempt: retroWorkerTestAttempt, role: claim.RoleImplementer}
)

type retroWorkerLaunch struct {
	launch  store.SavedTaskLaunch
	machine *supervise.Machine
	conn    *fake.Conn
	session string
}

type retroWorkerRig struct {
	t        *testing.T
	st       *store.Store
	r        *issueRig
	client   *retroWorkerReleaseClient
	w        *workflowRuntime
	logs     *syncBuffer
	snapshot dispatch.WorkflowSnapshot
	launched map[string]retroWorkerLaunch
}

// newDoneIssueRig launches each task on LEGION-209, as the issue's work did before its merge, lets each
// launched worker register, takes each task's report and then shows the issue done, as Dispatch shows
// it once the issue closes. No retro after the close is open yet.
func newDoneIssueRig(t *testing.T, tasks ...retroWorkerTestTask) *retroWorkerRig {
	t.Helper()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	// The supervisor reads whether the task custody holds a claim (deps.TaskClaim), as the daemon's does
	// (daemon_supervision.go, which also wires other task reads), so the death of a worker's process takes the task
	// process's path (supervise's taskProcessDied), not a relaunch.
	r.sup.store, r.sup.deps.Store, r.sup.deps.TaskClaim = st, st, st.HasTaskClaim
	logs := &syncBuffer{}
	rig := &retroWorkerRig{t: t, st: st, r: r, logs: logs, launched: map[string]retroWorkerLaunch{}}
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
	rig.client = &retroWorkerReleaseClient{taskConfirmationTestClient: taskConfirmationTestClient{team: team, acceptedRevision: 6},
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
		rig.launched[task.key] = retroWorkerLaunch{launch: launch, machine: machine, conn: conn, session: session}
	}
	if _, err := st.Pool().Exec(ctx, `update issues set phase = 'done', status = 'done', linger_until = now() + interval '1 hour'
		where key = $1`, custodyTestIssue); err != nil {
		t.Fatal(err)
	}
	rig.snapshot.Status, rig.snapshot.Open = "done", false
	return rig
}

// reconcile runs the done issue's task reconcile, then shows Dispatch's close of each task the daemon
// released in the snapshot the next reconcile reads.
func (c *retroWorkerRig) reconcile() {
	c.t.Helper()
	if err := c.w.applyTaskSnapshot(c.t.Context(), c.snapshot, nil, nil); err != nil {
		c.t.Fatalf("reconcile the done issue: %v", err)
	}
	for i, slot := range c.snapshot.Tasks {
		if at, closed := c.client.closedAt(slot.Key); closed && slot.ClosedAt == nil {
			c.snapshot.Tasks[i].ClosedAt, c.snapshot.Tasks[i].ReleaseID = &at, retroWorkerReleaseID(slot.Key)
		}
	}
}

// requireLive fails unless the task's worker still runs the process it launched, in the session it
// registered, and Dispatch was not asked to close the task.
func (c *retroWorkerRig) requireLive(key, why string) {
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
func (c *retroWorkerRig) requireReleased(key, why string) {
	c.t.Helper()
	c.requireReleasedWith(key, why, 1)
}

// requireReleasedWith requires the release of task key: wantCloses closes sent to Dispatch, one stop of the
// task's process, and the process's end recorded.
func (c *retroWorkerRig) requireReleasedWith(key, why string, wantCloses int) {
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

func (c *retroWorkerRig) stopsOf(locator *runtime.Locator) int {
	stops := 0
	for _, call := range c.r.rt.CallsOf("Stop") {
		if call.Locator.Claim == locator.Claim && call.Locator.Incarnation == locator.Incarnation {
			stops++
		}
	}
	return stops
}

// retroWorkerReleaseLine is one info line in which the daemon names the tasks of a done issue it released and
// the tasks it kept, each with why.
type retroWorkerReleaseLine struct {
	Level    string   `json:"level"`
	Msg      string   `json:"msg"`
	Issue    string   `json:"issue"`
	Released []string `json:"released"`
	Kept     []string `json:"kept"`
}

// releaseLines reads the daemon's lines that name the release decision of the done issue.
func (c *retroWorkerRig) releaseLines() []retroWorkerReleaseLine {
	c.t.Helper()
	var lines []retroWorkerReleaseLine
	for raw := range strings.Lines(c.logs.String()) {
		var line retroWorkerReleaseLine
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
func (c *retroWorkerRig) requireReleaseLine(why string, released, kept map[string]string) {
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

// retroWorkerReleaseClient answers the task writes of the done issue rig: the confirmation of each granted
// attempt's first launch, and the close of a task's custody, which it counts.
type retroWorkerReleaseClient struct {
	taskConfirmationTestClient
	attempts map[string]bool
	mu       sync.Mutex
	closed   map[string]time.Time
	asked    map[string]int
}

func retroWorkerReleaseID(task string) string {
	return taskReleaseID("retro-worker-test", 0, custodyTestIssue, custodyTestIssue, dispatch.WorkflowTaskSlot{Key: task})
}

func (c *retroWorkerReleaseClient) ConfirmTaskLaunch(_ context.Context, issue, attempt string, number uint64, binding report.Binding) (report.Confirmation, error) {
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

func (c *retroWorkerReleaseClient) CloseTaskRelease(_ context.Context, issue, task string, input dispatch.TaskReleaseClose) (dispatch.TaskRelease, error) {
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
	return dispatch.TaskRelease{Task: task, ReleaseID: retroWorkerReleaseID(task), ClosedAt: &at,
		Launches: []dispatch.TaskLaunchEnd{{Attempt: input.Attempt, Number: 1}}}, nil
}

func (c *retroWorkerReleaseClient) closes(task string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.asked[task]
}

func (c *retroWorkerReleaseClient) closedAt(task string) (time.Time, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	at, found := c.closed[task]
	return at, found
}

// retroWorkerWakeClient answers the task queue's read of a woken issue as missing, so its reconcile ends at once.
type retroWorkerWakeClient struct{ dispatch.TaskIssueClient }

func (retroWorkerWakeClient) WorkflowSnapshot(context.Context, string) (dispatch.WorkflowSnapshot, error) {
	return dispatch.WorkflowSnapshot{}, &dispatch.Error{Status: http.StatusNotFound}
}

// openWorkerRetro opens the retro after the close of the rig's issue, worked by agent, as workflow's
// openRetroOn records it (OpenRetroAfterClose).
func openWorkerRetro(t *testing.T, rig *retroWorkerRig, agent claim.Token) {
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

// retroKeptWhy names the reconcile while the retro after the close works the task's worker.
const retroKeptWhy = "the done issue's reconcile while the retro after the close works the task's worker"

// newRetroWorkerRig is the done issue rig with a retro after the close open that the worker of its one task
// works, after the reconcile that kept that task. setup, when not nil, changes the rig's issue before the retro
// opens.
func newRetroWorkerRig(t *testing.T, setup func(*testing.T, *retroWorkerRig)) *retroWorkerRig {
	t.Helper()
	rig := newDoneIssueRig(t, workerTask)
	if setup != nil {
		setup(t, rig)
	}
	openWorkerRetro(t, rig, rig.launched[workerTask.key].launch.Claim)
	rig.reconcile()
	rig.requireLive(workerTask.key, retroKeptWhy)
	rig.requireReleaseLine(retroKeptWhy, nil, map[string]string{workerTask.key: "works the retro after the close"})
	if t.Failed() {
		t.FailNow()
	}
	return rig
}

// endWorkerRetroAs ends the open retro after the close of the rig's issue as workflow's endRetro writes it,
// with outcome and cause.
func endWorkerRetroAs(t *testing.T, rig *retroWorkerRig, outcome record.RetroOutcome, cause record.RetroEndCause) {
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
// tree lingers after its root's close while a member's retro is open. The keep reads only the open retros of
// the issue (closedTaskRetroWorkers), so the tree's linger keeps nothing of the member's.
func lingeringMember(t *testing.T, rig *retroWorkerRig) {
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
func (c *retroWorkerRig) graphSlot(key string) (taskgraph.Issue, taskgraph.Slot) {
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
// task for a retro) does not decide that last step: only the read of the open retros does.
func TestEachEndOfTheRetroAfterTheCloseEndsItsWorkersKeep(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		setup   func(*testing.T, *retroWorkerRig)
		outcome record.RetroOutcome
		cause   record.RetroEndCause
		reopen  string
	}{
		{name: "the retro reports", outcome: record.RetroOutcomePassed, cause: record.RetroEndReport},
		{name: "the issue goes back to todo", outcome: record.RetroOutcomeStopped, cause: record.RetroEndTodo, reopen: "todo"},
		{name: "a next change of the issue starts", outcome: record.RetroOutcomeStopped, cause: record.RetroEndNextChange, reopen: "in_progress"},
		{name: "the last retro of a member of a tree that still lingers reports", setup: lingeringMember,
			outcome: record.RetroOutcomePassed, cause: record.RetroEndReport},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newRetroWorkerRig(t, tc.setup)
			endWorkerRetroAs(t, rig, tc.outcome, tc.cause)
			why := fmt.Sprintf("the reconcile after the retro after the close ended %s (%s)", tc.outcome, tc.cause)
			if tc.reopen == "" {
				rig.reconcile()
				rig.requireReleased(workerTask.key, why)
				rig.requireReleaseLine(why, map[string]string{workerTask.key: "done"}, nil)
				return
			}
			rig.snapshot.Open, rig.snapshot.Status = true, tc.reopen
			facts, slot := rig.graphSlot(workerTask.key)
			if facts.Closed || slot.RetroWorker {
				t.Errorf("%s, with the issue %s again: the next reconcile decides on closed=%t and the worker's slot %+v, "+
					"want an open issue's slot that no retro keeps", why, tc.reopen, facts.Closed, slot)
			}
			rig.snapshot.Open, rig.snapshot.Status = false, record.DoneStatus
			again := why + ", after the issue was " + tc.reopen + " and closed again with no retro open"
			rig.reconcile()
			rig.requireReleased(workerTask.key, again)
			rig.requireReleaseLine(again, map[string]string{workerTask.key: "done"}, nil)
		})
	}
}

// TestTheFailureOfTheRetroAgentsClaimReleasesItsTask: the claim of the retro's agent fails through its machine,
// by a provider error that cannot clear in a turn the agent ran with no prompt of the daemon's (supervise's
// unpromptedTurnEnded, providerErrorTurnEnded, then fail). The rig wires no workflow engine, so the retro after the
// close stays open here. In production the claim's failure reaches the workflow only to end that retro, as a
// ClaimFailed marked RetroOnly (claimDurableState, failsAnOpenRetro): its task observation handles the rest. The
// test hands the failed claim to claimDurableState, as the supervisor does after the durable write, and requires
// the task observation to wake the done issue's task reconcile: without it the task waits for the roster's next
// pass, which reads each issue with a task launch on record (HeldTaskIssues), a done one too, and which the next
// controller tick asks for at the latest. The keep ends anyway, since it keeps no claim that failed or ran out of
// tries: that reconcile releases the task in Dispatch and records its launch's end.
func TestTheFailureOfTheRetroAgentsClaimReleasesItsTask(t *testing.T) {
	t.Parallel()
	rig := newRetroWorkerRig(t, nil)
	launched := rig.launched[workerTask.key]
	worker := launched.machine.Claim()
	answer, err := launched.machine.HandleTurnOutcome(t.Context(), supervise.RequestTurnOutcome{Claim: worker.Token,
		Generation: worker.Generation, Sequence: 1, Refused: true, HTTPStatus: http.StatusBadRequest, Unprompted: true,
		Message: "the provider refused the turn for good"})
	if err != nil || !answer.Failed {
		t.Fatalf("setup: the unprompted turn's permanent provider error answered %+v, %v; want the claim failed", answer, err)
	}
	failed, found, err := rig.st.ReadClaim(t.Context(), worker.Token)
	if err != nil || !found || !supervise.IsGone(failed.State) {
		t.Fatalf("setup: the worker's claim is %s (found %t, %v); want it failed", failed.State, found, err)
	}
	open, err := store.ReadOnly(t.Context(), rig.st.Pool(), "read the open retros", func(ctx context.Context, tx pgx.Tx) ([]record.RunRetro, error) {
		return record.NewStore().OpenRetrosOfIssue(ctx, tx, custodyTestIssue)
	})
	if err != nil || !slices.ContainsFunc(open, func(r record.RunRetro) bool { return r.Agent == worker.Token }) {
		t.Fatalf("premise: the open retros of %s are %+v (%v), want the one the failed claim works still open", custodyTestIssue, open, err)
	}
	woken := make(chan string, 16)
	queue, err := newTaskIssueQueue(rig.w, retroWorkerWakeClient{}, func(context.Context, dispatch.WorkflowSnapshot) error {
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
	rig.w.claimDurableState(failed, failed.State)
	select {
	case got := <-woken:
		if got != custodyTestIssue {
			t.Fatalf("the failure of the retro's agent's claim woke the task reconcile of %s, want %s", got, custodyTestIssue)
		}
	case <-time.After(30 * time.Second):
		t.Fatalf("the failure of the retro's agent's claim woke no task reconcile of %s within 30s: Dispatch keeps "+
			"the failed worker's task held until the roster's next pass, which reads an issue with a task launch on "+
			"record (HeldTaskIssues) and which the next controller tick asks for at the latest", custodyTestIssue)
	}
	why := "the reconcile the failure of the retro's agent's claim woke, with the retro after the close still open"
	rig.reconcile()
	if closes := rig.client.closes(workerTask.key); closes != 1 {
		t.Errorf("%s: the daemon asked Dispatch %d times to close task %s, want once", why, closes, workerTask.key)
	}
	saved, err := rig.st.ReadTaskLaunch(t.Context(), launched.launch.TaskLaunch, launched.launch.TeamRun)
	if err != nil || saved.EndedAt == nil {
		t.Errorf("%s: task %s's launch is %+v, %v; want its end recorded", why, workerTask.key, saved, err)
	}
	rig.requireReleaseLine(why, map[string]string{workerTask.key: "done"}, nil)
}

// TestAStopOfTheRetroAgentReleasesItsTask: the controller stops the retro's agent while the retro after the close is
// still open. The stop ends the agent's process and leaves its claim queued, and the store marks a queued claim of a
// done issue over (supervise.ClaimOver), not failed (supervise.IsGone). An over claim runs no process for the retro
// to use, as a failed one does not, so the keep ends: the stop's durable state wakes the done issue's task reconcile,
// which releases the task in Dispatch, records its launch's end and logs the task as released.
func TestAStopOfTheRetroAgentReleasesItsTask(t *testing.T) {
	t.Parallel()
	requireRetroWorkerEndReleasesItsTask(t, "the controller's stop of the retro's agent", func(_ *retroWorkerRig, launched retroWorkerLaunch) supervise.Event {
		return supervise.RequestStop{Claim: launched.launch.Claim, By: supervise.AskedByController, Asked: true}
	})
}

// TestTheRetroAgentsOwnExitReleasesItsTask: the retro's agent reports its own exit while the retro after the close is
// still open. The exit leaves the claim queued and over with no stop mark, and the task is released as after a stop.
func TestTheRetroAgentsOwnExitReleasesItsTask(t *testing.T) {
	t.Parallel()
	requireRetroWorkerEndReleasesItsTask(t, "the retro's agent's own exit", func(_ *retroWorkerRig, launched retroWorkerLaunch) supervise.Event {
		worker := launched.machine.Claim()
		return supervise.RequestExit{Claim: worker.Token, Generation: worker.Generation, Session: worker.Session, Reason: "the agent is done"}
	})
}

// TestTheDeathOfTheRetroAgentsProcessReleasesItsTask: the process of the retro's agent dies while the retro after the
// close is still open. The death leaves the claim queued with the end of its process recorded, and over on the done
// issue, and the task is released as after a stop.
func TestTheDeathOfTheRetroAgentsProcessReleasesItsTask(t *testing.T) {
	t.Parallel()
	requireRetroWorkerEndReleasesItsTask(t, "the death of the retro agent's process", func(rig *retroWorkerRig, launched retroWorkerLaunch) supervise.Event {
		rig.r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
		return supervise.RuntimeObservation{Observation: runtime.Observation{Locator: *launched.launch.ProcessLocator,
			Kind: runtime.Gone, At: time.Now()}}
	})
}

// TestTheDaemonsEndOfTheRetroAgentsSessionReleasesItsTask: the daemon ends the session of the retro's agent in its
// turn while the retro after the close is still open. The end leaves the claim queued and over, and the task is
// released as after a stop.
func TestTheDaemonsEndOfTheRetroAgentsSessionReleasesItsTask(t *testing.T) {
	t.Parallel()
	requireRetroWorkerEndReleasesItsTask(t, "the daemon's end of the retro agent's session", func(_ *retroWorkerRig, launched retroWorkerLaunch) supervise.Event {
		return supervise.RequestEnd{Claim: launched.launch.Claim, Reason: "the test ends the agent's session"}
	})
}

// TestAnOpenProductionCheckKeepsTheStoppedRetroAgentsTask: the retro agent's role holds an open production check of
// the done issue when the controller stops the agent. The stop leaves the claim queued, and a queued claim whose role
// holds an open production check is not over: the check may still start it again, so the reconcile keeps the task.
// Once that check closes, the same claim is over, and the next reconcile releases the task, though a check of another
// role is still open: only a check of the claim's own role keeps it.
func TestAnOpenProductionCheckKeepsTheStoppedRetroAgentsTask(t *testing.T) {
	t.Parallel()
	rig := newRetroWorkerRig(t, nil)
	launched := rig.launched[workerTask.key]
	worker := launched.machine.Claim()
	issue := readIssue(t, rig.st.Pool(), custodyTestIssue)
	opened := time.Now().UTC().Truncate(time.Microsecond)
	check := record.ProductionCheck{Issue: issue.Key, Project: issue.Project, Tree: issue.Tree, Repo: "sjawhar/legion", Number: 1209,
		MergeSHA: checkWakeMerge, Role: worker.Role, OpenedAt: opened, BoundAt: opened, Looks: 1}
	putRetroWorkerCheck(t, rig, check)
	other := check
	other.Role, other.Number, other.OpenedAt, other.BoundAt = builderTask.role, 1210, opened.Add(time.Second), opened.Add(time.Second)
	putRetroWorkerCheck(t, rig, other)
	if err := launched.machine.Handle(t.Context(), supervise.RequestStop{Claim: worker.Token, By: supervise.AskedByController, Asked: true}); err != nil {
		t.Fatalf("setup: the controller's stop of the retro's agent: %v", err)
	}
	held, found, err := rig.st.ReadClaim(t.Context(), worker.Token)
	if err != nil || !found || held.State != supervise.StateQueued || held.Over {
		t.Fatalf("setup: after the stop the worker's claim is %s, over %t (found %t, %v); want it queued and not over while "+
			"its role holds an open production check", held.State, held.Over, found, err)
	}
	why := "the reconcile after the stop of the retro's agent, whose role holds an open production check"
	rig.reconcile()
	if closes := rig.client.closes(workerTask.key); closes != 0 {
		t.Errorf("%s: the daemon asked Dispatch %d times to close task %s, want it kept", why, closes, workerTask.key)
	}
	closed := time.Now().UTC().Truncate(time.Microsecond)
	check.ClosedAt, check.Outcome = &closed, record.CheckNotRun
	putRetroWorkerCheck(t, rig, check)
	why = "the reconcile after the production check of the stopped retro agent's role closed, with a check of another role open"
	rig.reconcile()
	if closes := rig.client.closes(workerTask.key); closes != 1 {
		t.Errorf("%s: the daemon asked Dispatch %d times to close task %s, want once", why, closes, workerTask.key)
	}
	rig.requireReleaseLine(why, map[string]string{workerTask.key: "done"}, nil)
}

// putRetroWorkerCheck writes a production check of the rig's issue as workflow writes one (PutProductionCheck).
func putRetroWorkerCheck(t *testing.T, rig *retroWorkerRig, check record.ProductionCheck) {
	t.Helper()
	if err := store.Transact(t.Context(), rig.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutProductionCheck(ctx, tx, check)
	}); err != nil {
		t.Fatalf("write the production check of %s: %v", check.Issue, err)
	}
}

// requireRetroWorkerEndReleasesItsTask ends the retro worker's claim by the event end makes. The worker's machine
// reports its durable states to the daemon's claimDurableState, as the supervisor wires each machine it holds
// (supervisor.add). It requires that the end leaves the claim queued and over, that the end's own report wakes the
// done issue's task reconcile, and that the reconcile releases the task.
func requireRetroWorkerEndReleasesItsTask(t *testing.T, what string, end func(*retroWorkerRig, retroWorkerLaunch) supervise.Event) {
	t.Helper()
	rig := newRetroWorkerRig(t, nil)
	launched := rig.launched[workerTask.key]
	worker := launched.machine.Claim()
	woken := make(chan string, 16)
	queue, err := newTaskIssueQueue(rig.w, retroWorkerWakeClient{}, func(context.Context, dispatch.WorkflowSnapshot) error {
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
	launched.machine.OnDurableState(rig.w.claimDurableState)
	if err := launched.machine.Handle(t.Context(), end(rig, launched)); err != nil {
		t.Fatalf("setup: %s: %v", what, err)
	}
	ended, found, err := rig.st.ReadClaim(t.Context(), worker.Token)
	if err != nil || !found || ended.State != supervise.StateQueued || !ended.Over {
		t.Fatalf("setup: after %s the worker's claim is %s, over %t (found %t, %v); want it queued and over",
			what, ended.State, ended.Over, found, err)
	}
	open, err := store.ReadOnly(t.Context(), rig.st.Pool(), "read the open retros", func(ctx context.Context, tx pgx.Tx) ([]record.RunRetro, error) {
		return record.NewStore().OpenRetrosOfIssue(ctx, tx, custodyTestIssue)
	})
	if err != nil || !slices.ContainsFunc(open, func(r record.RunRetro) bool { return r.Agent == worker.Token }) {
		t.Fatalf("premise: the open retros of %s are %+v (%v), want the one the ended claim works still open", custodyTestIssue, open, err)
	}
	select {
	case got := <-woken:
		if got != custodyTestIssue {
			t.Fatalf("%s woke the task reconcile of %s, want %s", what, got, custodyTestIssue)
		}
	case <-time.After(30 * time.Second):
		t.Fatalf("%s woke no task reconcile of %s within 30s: Dispatch keeps the ended worker's task held until the "+
			"roster's next pass, which reads an issue with a task launch on record (HeldTaskIssues) and which the next "+
			"controller tick asks for at the latest", what, custodyTestIssue)
	}
	why := "the reconcile after " + what + ", with the retro after the close still open"
	rig.reconcile()
	if closes := rig.client.closes(workerTask.key); closes != 1 {
		t.Errorf("%s: the daemon asked Dispatch %d times to close task %s, want once", why, closes, workerTask.key)
	}
	saved, err := rig.st.ReadTaskLaunch(t.Context(), launched.launch.TaskLaunch, launched.launch.TeamRun)
	if err != nil || saved.EndedAt == nil {
		t.Errorf("%s: task %s's launch is %+v, %v; want its end recorded", why, workerTask.key, saved, err)
	}
	rig.requireReleaseLine(why, map[string]string{workerTask.key: "done"}, nil)
}

// TestADaemonRestartCarriesNoRetroWorkerKeep: once no open retro remains, the first reconcile of a fresh workflow
// runtime, as a daemon restart builds over the same store, releases the task. The keep comes from the open
// retros the record holds, never from what an earlier reconcile decided.
func TestADaemonRestartCarriesNoRetroWorkerKeep(t *testing.T) {
	t.Parallel()
	rig := newRetroWorkerRig(t, nil)
	endWorkerRetroAs(t, rig, record.RetroOutcomePassed, record.RetroEndReport)
	rig.restart()
	why := "the first reconcile after a restart, with the retro after the close ended"
	rig.reconcile()
	rig.requireReleased(workerTask.key, why)
	rig.requireReleaseLine(why, map[string]string{workerTask.key: "done"}, nil)
}

// restart replaces the rig's workflow runtime with a fresh one over the same store and supervisor, as a daemon
// restart builds it, so that nothing an earlier reconcile decided carries over.
func (c *retroWorkerRig) restart() {
	c.t.Helper()
	c.logs = &syncBuffer{}
	c.w = &workflowRuntime{pool: c.st.Pool(), bootStore: c.st, dispatch: c.client, dispatchProject: "LEGION", projectID: "legion",
		outbox: &outbox{supervisor: c.r.sup}, log: jsonLogger(c.logs)}
}

// TestNothingStartsTheRetroWorkersTaskAgain: while only an open retro after the close keeps the task, nothing
// starts it again: not after its worker's launch ended, and not after a daemon restart, also where Dispatch
// readies a new launch of the task's current, unreported attempt. A retro after the close keeps its worker's
// process and starts nothing.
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
			rig.endLaunch(workerTask.key)
			if tc.restart {
				rig.restart()
			}
			reports := &retireCountingClient{retroWorkerReleaseClient: rig.client}
			rig.w.dispatch = reports
			rig.readyRelaunch(workerTask.key)
			why := "the reconcile " + tc.name + ", while the retro after the close works the task's worker and Dispatch readies a new launch"
			if err := rig.w.applyTaskSnapshot(t.Context(), rig.snapshot, nil, nil); err != nil {
				t.Errorf("%s: the reconcile returned %v, want none: nothing may start the task again", why, err)
			}
			if retired, other := reports.asks(); len(retired) != 0 || len(other) != 0 {
				t.Errorf("%s: the daemon asked Dispatch to retire launches %v of the task, the first step of a start again, "+
					"and made the other run report calls %q; want none", why, retired, other)
			}
			if closes := rig.client.closes(workerTask.key); closes != 0 {
				t.Errorf("%s: the daemon asked Dispatch %d times to close task %s, want none", why, closes, workerTask.key)
			}
			rig.requireReleaseLine(why, nil, map[string]string{workerTask.key: "works the retro after the close"})
		})
	}
}

// endLaunch records the end of the task's launch, as the daemon records the launch of a worker whose process
// ended (RecordTaskProcessExit).
func (c *retroWorkerRig) endLaunch(key string) {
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
// revision. Dispatch readies no launch of a closed issue's task but a retro's or one an outside team retains
// (envoy dispatch/workflowstore/task_custody.go, launchAllowed), so this is a stronger prompt to start the task
// again than the daemon gets.
func (c *retroWorkerRig) readyRelaunch(key string) {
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
	*retroWorkerReleaseClient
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
		change      func(*testing.T, *retroWorkerRig)
	}{
		{"a stop", "stopped", 1, func(t *testing.T, rig *retroWorkerRig) {
			if _, err := rig.st.Pool().Exec(t.Context(), `update issues set stopped_by = key where key = $1`, custodyTestIssue); err != nil {
				t.Fatal(err)
			}
		}},
		{"a cancel", "cancelled", 0, func(_ *testing.T, rig *retroWorkerRig) {
			rig.changeSlot(workerTask.key, func(s *dispatch.WorkflowTaskSlot) { s.Cancelled = true })
		}},
		{"a release under way", "under way", 1, func(_ *testing.T, rig *retroWorkerRig) {
			rig.changeSlot(workerTask.key, func(s *dispatch.WorkflowTaskSlot) { s.ReleaseRequired = true })
		}},
		{"a person's removal of the legion label", "the issue is done", 1, func(_ *testing.T, rig *retroWorkerRig) {
			rig.snapshot.Labeled = false
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newRetroWorkerRig(t, nil)
			tc.change(t, rig)
			why := "the reconcile after " + tc.name + " while the retro after the close works the task's worker"
			rig.reconcile()
			rig.requireReleasedWith(workerTask.key, why, tc.closes)
			rig.requireReleaseLine(why, map[string]string{workerTask.key: tc.words}, nil)
		})
	}
}

func (c *retroWorkerRig) changeSlot(key string, change func(*dispatch.WorkflowTaskSlot)) {
	for i := range c.snapshot.Tasks {
		if c.snapshot.Tasks[i].Key == key {
			change(&c.snapshot.Tasks[i])
		}
	}
}

// TestTheRetrosEndWakesTheReleaseOfItsWorkersTask follows the retro's end to the daemon's own trigger of the
// release. When the last open retro of a claim on a done issue ends, workflow's stopIssueAfterRetro queues an
// issue_close that names the claim by its role alone (workflow/retro.go:660-666), and that end raises no task
// observation, so the done issue is read again only at the roster's next pass (HeldTaskIssues), at the latest at
// the next controller tick. The outbox the daemon wires (workflowRuntime.newOutbox) wakes, with that issue_close, the
// task reconcile of the issue, and that reconcile releases the task in Dispatch.
func TestTheRetrosEndWakesTheReleaseOfItsWorkersTask(t *testing.T) {
	t.Parallel()
	rig := newRetroWorkerRig(t, nil)
	endWorkerRetroAs(t, rig, record.RetroOutcomePassed, record.RetroEndReport)
	woken := make(chan string, 16)
	queue, err := newTaskIssueQueue(rig.w, retroWorkerWakeClient{}, func(context.Context, dispatch.WorkflowSnapshot) error {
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
	row := mustOutboxRow(t, custodyTestIssue, record.SuperviseRequest{Op: "issue_close", Tree: issue.Tree, Role: workerTask.role,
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
		t.Fatalf("the retro's issue_close woke no task reconcile of %s within 30s: without that wake Dispatch keeps the "+
			"retro worker's task held until the roster's next pass, which reads an issue with a task launch on record "+
			"(HeldTaskIssues) and which the next controller tick asks for at the latest", custodyTestIssue)
	}
	// The issue_close itself ended the worker's process, so the woken reconcile stops nothing; it closes the
	// task in Dispatch and records the launch's end.
	rig.reconcile()
	launched := rig.launched[workerTask.key]
	if closes := rig.client.closes(workerTask.key); closes != 1 {
		t.Errorf("the reconcile the retro's end woke asked Dispatch %d times to close task %s, want once", closes, workerTask.key)
	}
	saved, err := rig.st.ReadTaskLaunch(t.Context(), launched.launch.TaskLaunch, launched.launch.TeamRun)
	if err != nil || saved.EndedAt == nil {
		t.Errorf("after the reconcile the retro's end woke, task %s's launch is %+v, %v; want its end recorded", workerTask.key, saved, err)
	}
	if o, err := rig.r.rt.Probe(t.Context(), *launched.launch.ProcessLocator); err == nil && o.Kind == runtime.Alive {
		t.Errorf("after the retro's end, task %s's worker process still probes alive", workerTask.key)
	}
}

// TestAnOpenRetroAfterTheCloseKeepsOnlyItsAgentsCurrentLaunch: the retro keep is per claim and per current
// attempt (closedTaskRetroWorkers). While the tester works an open retro after the close, the done issue keeps
// only the task whose current attempt's launch ran that claim. It releases a task that another claim runs, also
// where the retro's agent ran an ended launch of that task's earlier attempt.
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
			rig := newDoneIssueRig(t, workerTask, builderTask)
			worker := rig.launched[workerTask.key].launch.Claim
			built := rig.launched[builderTask.key].launch
			if built.Claim == worker {
				t.Fatalf("premise: build's current launch runs the retro's agent's claim %s", worker)
			}
			if tc.earlier {
				if _, err := rig.st.Pool().Exec(t.Context(), `insert into task_agent_launches (issue, task_key, attempt, launch, team_run, claim_token, ended_at)
					values ($1, $2, $3::uuid, 1, $4::uuid, $5, now())`, custodyTestIssue, builderTask.key, uuid.NewString(), built.TeamRun, string(worker)); err != nil {
					t.Fatalf("record build's ended launch of an earlier attempt by the retro's agent: %v", err)
				}
			}
			openWorkerRetro(t, rig, worker)
			why := retroKeptWhy + ", beside " + tc.name
			rig.reconcile()
			rig.requireLive(workerTask.key, why)
			rig.requireReleased(builderTask.key, why)
			rig.requireReleaseLine(why, map[string]string{builderTask.key: "done"},
				map[string]string{workerTask.key: "works the retro after the close"})
		})
	}
}

// TestARetroOfAPlanTaskKeepsItsAgentsTaskUntilItEnds: an open retro of a plan task (a task_retros row, as
// workflow's openRetroOn records it with record.OpenTaskRetro) that the tester works keeps the tester's task
// after the close, as a retro after the close does: the open retros read both kinds (record.OpenRetrosOfIssue
// over the retro_lifecycles view). Its end (record.EndTaskRetro) releases the task.
func TestARetroOfAPlanTaskKeepsItsAgentsTaskUntilItEnds(t *testing.T) {
	t.Parallel()
	rig := newDoneIssueRig(t, workerTask)
	worker := rig.launched[workerTask.key].launch.Claim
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
	why := "the done issue's reconcile while the retro of task build works the tester"
	rig.reconcile()
	rig.requireLive(workerTask.key, why)
	rig.requireReleaseLine(why, nil, map[string]string{workerTask.key: "works the retro after the close"})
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
	rig.requireReleased(workerTask.key, ended)
	rig.requireReleaseLine(ended, map[string]string{workerTask.key: "done"}, nil)
}

// TestTheDoneReleaseLogsWhatItReleasedAndWhatItKept: the done issue's reconcile logs at info level the tasks it
// released and the tasks it kept, each with why; a reconcile that decides the same again logs nothing more.
func TestTheDoneReleaseLogsWhatItReleasedAndWhatItKept(t *testing.T) {
	t.Parallel()
	rig := newDoneIssueRig(t, workerTask, builderTask)
	worker := rig.launched[workerTask.key].launch.Claim
	openWorkerRetro(t, rig, worker)
	rig.reconcile()
	rig.requireReleaseLine("the done issue's reconcile with an open retro after the close",
		map[string]string{builderTask.key: "done"}, map[string]string{workerTask.key: string(worker)})
	rig.requireReleaseLine("the done issue's reconcile with an open retro after the close",
		map[string]string{builderTask.key: "done"}, map[string]string{workerTask.key: "works the retro after the close"})
	before := len(rig.releaseLines())
	rig.reconcile()
	if after := len(rig.releaseLines()); after != before {
		t.Errorf("a reconcile that decided the same again logged %d more release lines, want none", after-before)
	}
	endWorkerRetroAs(t, rig, record.RetroOutcomePassed, record.RetroEndReport)
	rig.reconcile()
	rig.requireReleaseLine("the reconcile after the retro after the close ended",
		map[string]string{workerTask.key: "done", builderTask.key: "done"}, nil)

	stopped := newDoneIssueRig(t, workerTask)
	openWorkerRetro(t, stopped, stopped.launched[workerTask.key].launch.Claim)
	if _, err := stopped.st.Pool().Exec(t.Context(), `update issues set stopped_by = key where key = $1`, custodyTestIssue); err != nil {
		t.Fatal(err)
	}
	stopped.reconcile()
	stopped.requireReleaseLine("the stopped done issue's reconcile with an open retro after the close",
		map[string]string{workerTask.key: "stopped"}, nil)
}

// TestTheDoneReleaseLineNamesAProductionCheckThatContinues: a done issue keeps a production check whose current
// attempt continues after the close (taskgraph.Slot.ContinueAfterClose), and the release line names it among the
// tasks it kept, with why. A cancel of that check still releases it, and the line gives the cancel as why. So does
// the line of a cancelled task the close releases in any case, as the task of a retro worker whose claim is over. A
// check whose claim is also the worker of an open retro after the close is kept for both, and the line names both.
func TestTheDoneReleaseLineNamesAProductionCheckThatContinues(t *testing.T) {
	t.Parallel()
	const team, continuing, cancelled = "team-1", "generated/production/1/default/continuing", "generated/production/1/default/cancelled"
	const cancelledTest = "cancelled-test"
	const retroWorker, worker = "generated/production/1/default/retro-worker", claim.Token("TEST-1:retro-worker-agent")
	facts := taskgraph.Issue{Closed: true, TeamRun: team, Slots: []taskgraph.Slot{
		{Key: continuing, Attempt: "attempt-1", TeamRun: team, Role: "production", ContinueAfterClose: true},
		{Key: cancelled, Attempt: "attempt-2", TeamRun: team, Role: "production", ContinueAfterClose: true, Cancelled: true},
		{Key: builderTask.key, Attempt: "attempt-3", TeamRun: team, Role: "implementer"},
		{Key: retroWorker, Attempt: "attempt-4", TeamRun: team, Role: "production", ContinueAfterClose: true, RetroWorker: true},
		{Key: cancelledTest, Attempt: "attempt-5", TeamRun: team, Role: "tester", Cancelled: true},
	}}
	released, kept := closedTaskDecision(facts, taskgraph.Decide(facts), map[string]claim.Token{retroWorker: worker})
	wantReleased := []string{cancelled + " (Dispatch cancelled the task)", builderTask.key + " (the issue is done)",
		cancelledTest + " (Dispatch cancelled the task)"}
	if !slices.Equal(released, wantReleased) {
		t.Errorf("released %q, want %q", released, wantReleased)
	}
	wantKept := []string{
		continuing + " (its production check continues after the close)",
		retroWorker + " (its worker " + string(worker) + " works the retro after the close, and its production check continues after the close)",
	}
	if !slices.Equal(kept, wantKept) {
		t.Errorf("kept %q, want %q", kept, wantKept)
	}
}

// TestAFailedReadOfTheOpenRetrosReleasesNoRetroWorker: a done issue's reconcile that cannot read its open
// retros returns the error and does not release the retro's worker; the next reconcile decides as usual.
func TestAFailedReadOfTheOpenRetrosReleasesNoRetroWorker(t *testing.T) {
	t.Parallel()
	rig := newDoneIssueRig(t, workerTask, builderTask)
	openWorkerRetro(t, rig, rig.launched[workerTask.key].launch.Claim)
	if _, err := rig.st.Pool().Exec(t.Context(), `alter view retro_lifecycles rename to retro_lifecycles_hidden`); err != nil {
		t.Fatal(err)
	}
	err := rig.w.applyTaskSnapshot(t.Context(), rig.snapshot, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "open retros") {
		t.Fatalf("the reconcile whose read of the open retros failed returned %v, want that read's error", err)
	}
	rig.requireLive(workerTask.key, "the done issue's reconcile whose read of the open retros failed")
	t.Logf("the failed reconcile asked Dispatch %d times to close the builder's task", rig.client.closes(builderTask.key))
	if _, err := rig.st.Pool().Exec(t.Context(), `alter view retro_lifecycles_hidden rename to retro_lifecycles`); err != nil {
		t.Fatal(err)
	}
	rig.reconcile()
	rig.requireLive(workerTask.key, "the reconcile after the read of the open retros recovered")
	rig.requireReleased(builderTask.key, "the reconcile after the read of the open retros recovered")
}
