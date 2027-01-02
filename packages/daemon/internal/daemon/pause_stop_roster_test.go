package daemon

import (
	"context"
	"errors"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/pause"
	"github.com/cybermonklabs/legion/packages/daemon/internal/prompts"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testlog"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

type cutShortRosterDispatch struct {
	*secondDeathDispatch
}

func (d cutShortRosterDispatch) RetireReportLaunch(ctx context.Context, issue, attempt string, number uint64) (report.Retirement, error) {
	key := claim.TaskLaunch{Issue: issue, Task: secondDeathTask, Attempt: attempt, Launch: number}
	l, err := d.store.ReadTaskLaunch(ctx, key, d.team)
	if err == nil && l.EndedAt != nil && l.ProcessGeneration == 0 && l.ProcessLocator == nil {
		d.retired = append(d.retired, number)
		return report.Retirement{}, nil
	}
	return d.secondDeathDispatch.RetireReportLaunch(ctx, issue, attempt, number)
}

// An earlier daemon's stop cut a task worker's start short, and the stop's end initially failed.
// Resume reads the roster while the task worker is still launching.
// The claim's own retry must ask for another roster read after it queues the worker, and that pass must start the worker once.
func TestATaskWorkerWhoseCutShortStartItsOwnRetryEndedAfterTheResumeIsStartedOnceByTheRosterPass(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	clock := &heldClock{}
	r.rt.Now = clock.Now
	r.sup.deps.Runtime = cutShortTmuxRuntime{r.rt}
	r.sup.store, r.sup.deps.Store = st, st
	r.sup.deps.Clock, r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = clock, st.HasTaskClaim, st.TaskProcessHeld
	r.sup.deps.Specs = &secondDeathSpecs{Specs: specs{project: r.project, stateDir: t.TempDir(), prompts: composer}}

	logs := &testlog.Buffer{}
	log := slog.New(slog.NewJSONHandler(logs, nil))
	tasks := &taskIssueQueue{roster: make(chan struct{}, 1)}
	pz := &projectPause{store: st, project: "LEGION", now: time.Now, log: log, supervisor: r.sup,
		workflow: &workflowRuntime{pool: st.Pool(), log: log, taskIssues: tasks}}
	if pz.service, err = pause.New(pause.Options{Store: st, Records: record.NewStore(), Project: "LEGION", Effects: pz, Log: log}); err != nil {
		t.Fatal(err)
	}
	r.sup.deps.Paused, r.sup.deps.PausedController = pz.service.Paused, pz.service.ControllerPaused
	planted := errors.New("planted: the store did not answer whether the pause stands")
	var failStands atomic.Bool
	r.sup.deps.PauseStands = func(ctx context.Context, id int64) error {
		if failStands.CompareAndSwap(true, false) {
			return planted
		}
		return pz.pauseStands(ctx, id)
	}
	r.sup.deps.PauseLaunchOwed = pz.launchOwed

	workspace := "worktree"
	placement := report.Placement{Workspace: workspace, PlaceKey: custodyTestIssue + "/" + secondDeathTask,
		Repository: secondDeathRepo, PullRequest: secondDeathPull, Revision: secondDeathHead}
	client := cutShortRosterDispatch{secondDeathDispatch: &secondDeathDispatch{store: st, placement: placement, confirmed: make(map[uint64]report.Binding)}}
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: r.project,
		outbox: &outbox{supervisor: r.sup}}
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true,
		PullRequests: []dispatch.WorkflowPull{{Repository: secondDeathRepo, Number: secondDeathPull, Head: secondDeathHead}}}
	slot := dispatch.WorkflowTaskSlot{Key: secondDeathTask, Ready: true, ReadinessRevision: 5}
	if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
		t.Fatalf("take the selected task: %v", err)
	}
	team, err := st.TaskTeamRun(ctx, custodyTestIssue)
	if err != nil || team == "" {
		t.Fatalf("the selected task's team = %q, %v", team, err)
	}
	snapshot.Attempts = []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: secondDeathTask, TeamRun: team, Current: true,
		Definition: dispatch.WorkflowTask{ID: secondDeathTask, Role: "implementer", Workspace: &workspace,
			Repository: secondDeathRepo, PullRequest: secondDeathPull}}}
	slot = dispatch.WorkflowTaskSlot{Key: secondDeathTask, TeamRun: team, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}

	cutOnce := holdTheFirstStart(r.rt)
	starts := func() int { return len(r.rt.CallsOf("Spawn")) + len(r.rt.CallsOf("Resume")) }
	first := make(chan error, 1)
	go func() { first <- w.launchSelectedTask(ctx, snapshot, slot) }()
	testwait.Receive(t, "the roster pass's start reaching the runtime", cutOnce.entered)
	launch, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, secondDeathTask, custodyTestAttempt)
	if err != nil || !found {
		t.Fatalf("read the task's launch: found=%t err=%v", found, err)
	}
	m, unpin, found, err := r.sup.MachineOf(ctx, launch.Claim)
	if err != nil || !found {
		t.Fatalf("load the task worker's machine: found=%t err=%v", found, err)
	}
	defer unpin()

	held, asked, err := st.Pause(ctx, store.PauseRequest{Project: "LEGION", By: pauseOperator, Reason: "the model provider is down",
		At: time.Now(), StopRow: pause.StopRow})
	if err != nil || len(asked) != 1 || asked[0].Claim != launch.Claim {
		t.Fatalf("seed the earlier pause's stop of %s: stops %+v, error %v", launch.Claim, asked, err)
	}
	if err := pz.service.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	row := record.OutboxRow{Kind: record.OutboxKindSupervise}
	if err := st.Pool().QueryRow(ctx, `select id, issue, payload from outbox where kind = 'supervise'
		and payload->>'op' = 'pause_stop'`).Scan(&row.ID, &row.Issue, &row.Payload); err != nil {
		t.Fatalf("the premise: read the stop row pause %d wrote for the task worker: %v", held.ID, err)
	}
	runner := &outbox{pool: st.Pool(), records: record.NewStore(), supervisor: r.sup, trees: st, project: r.project,
		dispatchProject: "LEGION", log: log, now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	failStands.Store(true)
	stopped := make(chan error, 1)
	go func() { stopped <- m.Handle(ctx, legacyPauseEnd(held, launch.Claim)) }()
	testwait.Receive(t, "the stop cutting the start short", cutOnce.cut)
	close(cutOnce.release)
	firstErr := testwait.Receive(t, "the cut-short roster pass's answer", first)
	if err := testwait.Receive(t, "the earlier stop's first end", stopped); !errors.Is(err, planted) {
		t.Fatalf("the premise: the stop's end answered %v (the roster pass answered %v), want the planted failure", err, firstErr)
	}
	if c := m.Claim(); c.State != supervise.StateLaunching || c.Locator != nil {
		t.Fatalf("the premise: after the failed end the task worker is %s with process %+v, want it launching over no process", c.State, c.Locator)
	}
	if _, _, err := pz.service.Resume(ctx, pauseOperator); err != nil {
		t.Fatalf("resume LEGION: %v", err)
	}
	if err := runner.execute(ctx, row); err != nil {
		t.Fatalf("the stop row tried again after the resume answered %v, want it done without acting", err)
	}
	if c := m.Claim(); c.State != supervise.StateLaunching {
		t.Fatalf("the premise: after the resume and the stop row's second try the task worker is %s, want it still launching for its own retry to end", c.State)
	}
	select {
	case <-tasks.roster:
	default:
	}
	retried := make(chan int, 1)
	go func() { retried <- clock.fireKind(supervise.TimerPause) }()
	if n := testwait.Receive(t, "the claim's own retry of the end", retried); n != 1 {
		t.Fatalf("retries of the end fired = %d, want one", n)
	}
	if c := m.Claim(); c.State != supervise.StateQueued || c.Locator != nil {
		t.Fatalf("the claim's own retry left the task worker %s with process %+v, want it queued", c.State, c.Locator)
	}
	testwait.ReceiveWithin(t, pauseWakeWait, "a new task roster read after the end the claim's own retry made", pauseWakeWaitWhy+
		"; without one no roster pass runs, and nothing starts the queued task worker", tasks.roster)

	before := starts()
	for pass := range 2 {
		if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
			t.Fatalf("roster pass %d after the retry's end: %v", pass+1, err)
		}
		testwait.Returns(t, "the task worker's decisions in flight to end", m.Wait)
	}
	if got, c := starts()-before, m.Claim(); got != 1 || c.Locator == nil {
		t.Fatalf("after the retry's end two roster passes made %d runtime starts and left the task worker %s with process %+v; want exactly one start of a live process",
			got, c.State, c.Locator)
	}
}
