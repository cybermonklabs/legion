package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// A stop under R36 closes an unfinished task, and the task reopens once the stop's launches end
// (spec R57, spec.md:455), while the issue is still stopped: the stopped team starts nothing until a
// person's todo resumes the issue (plan L8, plan.md:170). Reconciles of the stopped issue send
// Dispatch the stop's close, the close that reads the release's launch census, and one open; the
// resumed issue sends nothing more.
func TestAStoppedIssuesTaskClosesOnceUnderItsStopAndReopensOnceItsLaunchEnded(t *testing.T) {
	t.Parallel()
	checkStopReleaseReopens(t, false)
}

// The stop's release is named from durable facts, so a daemon restart between the stop and the todo
// opens nothing twice (spec R57, spec.md:455).
func TestAStoppedIssuesTaskReopensOnceAfterARestartBetweenItsStopAndItsTodo(t *testing.T) {
	t.Parallel()
	checkStopReleaseReopens(t, true)
}

func checkStopReleaseReopens(t *testing.T, restart bool) {
	t.Helper()
	g := newStopReopenRig(t)
	g.stop()
	for range 3 {
		if err := g.pass(); err != nil {
			t.Fatalf("reconcile the stopped issue: %v", err)
		}
	}
	stop := g.stopRelease()
	g.wantRequests("three reconciles of the stopped issue", []string{stop, stop}, 1)
	if launch := g.launch(); launch.EndedAt == nil {
		t.Fatalf("the stop left the task's launch unended: %+v", launch)
	}
	if slot := g.client.slot(); slot.ClosedAt != nil || slot.Attempt != "" {
		t.Fatalf("Dispatch's task after the reopen = closed at %v, attempt %q; want open with no attempt", slot.ClosedAt, slot.Attempt)
	}
	if restart {
		g.w = g.boot()
	}
	g.resume()
	if err := g.pass(); err != nil {
		t.Fatalf("reconcile the resumed issue before its admission: %v", err)
	}
	g.wantRequests("a reconcile of the resumed issue before its admission", []string{stop, stop}, 1)
	g.admit()
	for range 3 {
		if err := g.pass(); err != nil {
			t.Fatalf("reconcile the resumed, admitted issue: %v", err)
		}
	}
	g.wantRequests("three reconciles of the resumed, admitted issue", []string{stop, stop}, 1)
}

// The task stays closed while the stop's launch has no recorded end, also after the todo resumes the
// issue, and reopens on the reconcile that records that end (spec R57, spec.md:455).
func TestAResumedIssuesStoppedTaskReopensOnlyOnceItsLaunchEnded(t *testing.T) {
	t.Parallel()
	g := newStopReopenRig(t)
	g.r.rt.HoldProbe(func(runtime.Locator) { g.r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Uncertain}) })
	g.stop()
	if err := g.pass(); err == nil {
		t.Fatal("the stop's release returned no error while its launch's end was unknown")
	}
	stop := g.stopRelease()
	g.resume()
	g.admit()
	if err := g.pass(); err == nil {
		t.Fatal("the resumed issue's reconcile returned no error while the stopped launch's end was unknown")
	}
	if launch := g.launch(); launch.EndedAt != nil {
		t.Fatalf("an unknown process end was recorded as the launch's end: %+v", launch)
	}
	g.wantRequests("the reconciles before the stopped launch's end", []string{stop}, 0)
	g.r.rt.HoldProbe(nil)
	if err := g.pass(); err != nil {
		t.Fatalf("reconcile the resumed issue once its stopped launch is gone: %v", err)
	}
	g.wantRequests("the reconcile that records the stopped launch's end", []string{stop, stop}, 1)
}

// Only the release a stop or the close of the issue makes of a held task carries a release name, and a
// daemon that starts afresh names it the same; a release Dispatch requires leaves the name to Dispatch,
// and nothing reopens it (spec R57, spec.md:455).
func TestATaskReleaseNamesTheStopOnlyForAHeldTaskOfAStoppedOrClosedIssue(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "build", 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	held := dispatch.WorkflowTaskSlot{ID: "build", Key: "build", TeamRun: take.TeamRun, Attempt: custodyTestAttempt}
	for _, tc := range []struct {
		name, stoppedBy, status string
		open                    bool
		slot                    func(dispatch.WorkflowTaskSlot) dispatch.WorkflowTaskSlot
		stop                    bool
	}{
		{name: "stopped open issue", stoppedBy: custodyTestIssue, status: "backlog", open: true, stop: true},
		{name: "closed issue", status: "done", stop: true},
		{name: "required release of a stopped issue's task", stoppedBy: custodyTestIssue, status: "backlog", open: true,
			slot: func(s dispatch.WorkflowTaskSlot) dispatch.WorkflowTaskSlot { s.ReleaseRequired = true; return s }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := st.Pool().Exec(ctx, `update issues set stopped_by = $2, status = $3 where key = $1`,
				custodyTestIssue, tc.stoppedBy, tc.status); err != nil {
				t.Fatal(err)
			}
			slot := held
			if tc.slot != nil {
				slot = tc.slot(slot)
			}
			var names []string
			for range 2 {
				client := &stopReleaseClient{taskConfirmationTestClient: taskConfirmationTestClient{team: take.TeamRun}, store: st, attempt: custodyTestAttempt}
				w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: "legion"}
				snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: tc.open, Status: tc.status, Labeled: true,
					Tasks: []dispatch.WorkflowTaskSlot{slot}}
				if err := w.releaseSelectedTask(ctx, snapshot, slot); err != nil {
					t.Fatalf("release the task: %v", err)
				}
				if len(client.closes) != 1 {
					t.Fatalf("the release sent Dispatch %d closes, want 1", len(client.closes))
				}
				names = append(names, client.closes[0])
			}
			if names[0] != names[1] || tc.stop != (names[0] != "") {
				t.Fatalf("two daemons' releases named %q, want one name both times, which is not empty only for a stop's release", names)
			}
		})
	}
}

func TestAForcedGeneratedMergerReleaseCanReopenAfterTheConflictEnds(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	const key = "generated/merger/1/build"
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, key, 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	slot := dispatch.WorkflowTaskSlot{
		ID: key, Key: key, Role: "merger", Serves: new("build"), TeamRun: take.TeamRun,
		Attempt: custodyTestAttempt, ReleaseRequired: true,
	}
	client := &stopReleaseClient{taskConfirmationTestClient: taskConfirmationTestClient{team: take.TeamRun}, store: st, attempt: custodyTestAttempt, unlaunchedTask: key}
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true, Status: "in_progress",
		Labeled: true, Tasks: []dispatch.WorkflowTaskSlot{slot}}
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: "legion"}
	if err := w.releaseSelectedTask(ctx, snapshot, slot); err != nil {
		t.Fatal(err)
	}
	if len(client.closes) != 1 || client.closes[0] == "" {
		t.Fatalf("the required release did not record one replayable release: %v", client.closes)
	}
	snapshot.Tasks[0].ReleaseID, snapshot.Tasks[0].ClosedAt = client.closes[0], new(time.Now())
	if err := w.reopenStoppedTasks(ctx, snapshot, take.TeamRun); err != nil {
		t.Fatal(err)
	}
	if client.opens != 0 {
		t.Fatal("the generated merger reopened while the conflict still required its release")
	}
	snapshot.Tasks[0].ReleaseRequired = false
	restarted := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: "legion"}
	if err := restarted.reopenStoppedTasks(ctx, snapshot, take.TeamRun); err != nil {
		t.Fatal(err)
	}
	if client.opens != 1 {
		t.Fatalf("the restarted daemon reopened the eligible merger %d times, want once", client.opens)
	}
}

type stopReopenRig struct {
	t        *testing.T
	st       *store.Store
	r        *issueRig
	client   *stopReleaseClient
	w        *workflowRuntime
	snapshot dispatch.WorkflowSnapshot
}

func newStopReopenRig(t *testing.T) *stopReopenRig {
	t.Helper()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	g := &stopReopenRig{t: t, st: st, r: r}
	g.admit()
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "build", 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	g.client = &stopReleaseClient{taskConfirmationTestClient: taskConfirmationTestClient{team: take.TeamRun, acceptedRevision: 6},
		store: st, attempt: custodyTestAttempt}
	g.w = g.boot()
	g.client.snapshot = &g.snapshot
	g.snapshot = dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true,
		Attempts: []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: "build", TeamRun: take.TeamRun,
			Definition: dispatch.WorkflowTask{ID: "build", Role: string(claim.RoleImplementer)},
			Launches:   []dispatch.WorkflowLaunch{{Number: 1}}}}}
	launching := g.client.slot()
	launching.LaunchReady, launching.ReadinessRevision = true, 6
	if err := g.w.launchSelectedTask(ctx, g.snapshot, launching); err != nil {
		t.Fatal(err)
	}
	launch := g.launch()
	if launch.ProcessGeneration == 0 || launch.ProcessLocator == nil {
		t.Fatalf("the task's launch started no process: %+v", launch)
	}
	machine, unpin, found, err := r.sup.MachineOf(ctx, launch.Claim)
	if err != nil || !found {
		t.Fatalf("the launched worker's claim found %t, %v", found, err)
	}
	t.Cleanup(unpin)
	r.conns.Register(launch.Claim, fake.NewConn())
	r.sayReady(launch.Claim, machine)
	g.snapshot.Labeled = true
	return g
}

func (g *stopReopenRig) boot() *workflowRuntime {
	return &workflowRuntime{pool: g.st.Pool(), bootStore: g.st, dispatch: g.client, dispatchProject: "LEGION", projectID: "legion",
		outbox: &outbox{supervisor: g.r.sup}}
}

func (g *stopReopenRig) exec(what, sql string) {
	g.t.Helper()
	if _, err := g.st.Pool().Exec(g.t.Context(), sql, custodyTestIssue); err != nil {
		g.t.Fatalf("%s: %v", what, err)
	}
}

func (g *stopReopenRig) stop() {
	g.t.Helper()
	g.exec("stop the issue", `update issues set stopped_by = $1, status = 'backlog', phase = 'done' where key = $1`)
	g.exec("release its admission slot", `delete from slots where issue = $1`)
	g.snapshot.Status = "backlog"
}

func (g *stopReopenRig) resume() {
	g.t.Helper()
	g.exec("resume the issue on its todo", `update issues set stopped_by = '', status = 'todo', phase = 'implementing' where key = $1`)
	g.snapshot.Status = "todo"
}

func (g *stopReopenRig) admit() {
	g.t.Helper()
	g.exec("admit the issue", `insert into slots (issue, index, admitted_at) values ($1, 0, now())`)
}

func (g *stopReopenRig) pass() error {
	g.snapshot.Tasks = []dispatch.WorkflowTaskSlot{g.client.slot()}
	return g.w.applyTaskSnapshot(g.t.Context(), g.snapshot, nil, nil)
}

func (g *stopReopenRig) launch() store.SavedTaskLaunch {
	g.t.Helper()
	launch, found, err := g.st.LatestTaskLaunch(g.t.Context(), custodyTestIssue, "build", custodyTestAttempt)
	if err != nil || !found {
		g.t.Fatalf("the task's launch found %t, %v", found, err)
	}
	return launch
}

func (g *stopReopenRig) stopRelease() string {
	g.t.Helper()
	if len(g.client.closes) == 0 || g.client.closes[0] == "" {
		g.t.Fatalf("the stop's release sent Dispatch the closes %q, want a first close that names its release", g.client.closes)
	}
	return g.client.closes[0]
}

func (g *stopReopenRig) wantRequests(after string, closes []string, opens int) {
	g.t.Helper()
	if !slices.Equal(g.client.closes, closes) || g.client.opens != opens {
		g.t.Fatalf("after %s Dispatch had the closes %q and %d opens, want the closes %q and %d opens",
			after, g.client.closes, g.client.opens, closes, opens)
	}
}

type stopReleaseClient struct {
	taskConfirmationTestClient
	store          *store.Store
	attempt        string
	release        string
	closedAt       *time.Time
	closes         []string
	opens          int
	snapshot       *dispatch.WorkflowSnapshot
	unlaunchedTask string
}

func (c *stopReleaseClient) slot() dispatch.WorkflowTaskSlot {
	return dispatch.WorkflowTaskSlot{ID: "build", Key: "build", Role: string(claim.RoleImplementer), TeamRun: c.team,
		Attempt: c.attempt, ReleaseID: c.release, ClosedAt: c.closedAt}
}

func (c *stopReleaseClient) WorkflowSnapshot(ctx context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	if c.snapshot == nil || issue != c.snapshot.Issue {
		return c.taskConfirmationTestClient.WorkflowSnapshot(ctx, issue)
	}
	snapshot := *c.snapshot
	snapshot.Tasks = []dispatch.WorkflowTaskSlot{c.slot()}
	return snapshot, nil
}

func (c *stopReleaseClient) CloseTaskRelease(_ context.Context, issue, task string, input dispatch.TaskReleaseClose) (dispatch.TaskRelease, error) {
	if issue != custodyTestIssue || task != cmp.Or(c.unlaunchedTask, "build") || input.TeamRun != c.team || input.Attempt != c.attempt {
		return dispatch.TaskRelease{}, fmt.Errorf("close of %s/%s %+v names no held attempt", issue, task, input)
	}
	c.closes = append(c.closes, input.ReleaseID)
	if c.closedAt == nil {
		at := time.Now()
		c.closedAt, c.release = &at, cmp.Or(input.ReleaseID, uuid.NewString())
	}
	receipt := dispatch.TaskRelease{Task: task, ReleaseID: c.release, ClosedAt: c.closedAt, Launches: []dispatch.TaskLaunchEnd{}}
	if c.unlaunchedTask == "" {
		receipt.Launches = []dispatch.TaskLaunchEnd{{Attempt: custodyTestAttempt, Number: 1}}
	}
	return receipt, nil
}

func (c *stopReleaseClient) OpenTaskRelease(ctx context.Context, issue, task string, input dispatch.TaskReleaseOpen) (dispatch.TaskRelease, error) {
	if issue != custodyTestIssue || task != cmp.Or(c.unlaunchedTask, "build") || input.TeamRun != c.team || c.closedAt == nil || input.ReleaseID != c.release {
		return dispatch.TaskRelease{}, fmt.Errorf("open of %s/%s %+v names no closed release %q", issue, task, input, c.release)
	}
	if c.unlaunchedTask == "" {
		launch, found, err := c.store.LatestTaskLaunch(ctx, issue, task, custodyTestAttempt)
		if err != nil || !found || launch.EndedAt == nil {
			return dispatch.TaskRelease{}, errors.Join(err, errors.New("the daemon opened the task before its launch's end was durable"))
		}
		if want := []dispatch.TaskLaunchEnd{{Attempt: custodyTestAttempt, Number: 1, BindingID: launch.BindingID}}; !slices.Equal(input.Ended, want) {
			return dispatch.TaskRelease{}, fmt.Errorf("the open proved the ends %+v, want %+v", input.Ended, want)
		}
	} else if len(input.Ended) != 0 {
		return dispatch.TaskRelease{}, fmt.Errorf("the unlaunched task had launch end proofs: %+v", input.Ended)
	}
	c.opens++
	c.closedAt, c.attempt = nil, ""
	return dispatch.TaskRelease{Task: task, ReleaseID: c.release}, nil
}
