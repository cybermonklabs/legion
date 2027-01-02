package daemon

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/taskway"
)

func showsOwnJobWait(launch store.SavedTaskLaunch, taken *report.Receipt) dispatch.WorkflowSnapshot {
	ownJob, open := true, taken == nil
	wait := report.TaskWait{ID: "wait-1", Task: launch.Task, Attempt: launch.Attempt, Launch: launch.Launch, Session: launch.Session,
		WaitingOn: "the test job in this pod", DeclaredAt: podUpdateStart, WakeAt: podUpdateStart.Add(24 * time.Hour), OwnJob: &ownJob, Current: open}
	return dispatch.WorkflowSnapshot{
		Issue:    launch.Issue,
		Attempts: []dispatch.WorkflowAttempt{{ID: launch.Attempt, TaskKey: launch.Task, Current: true, Report: taken}},
		People:   &dispatch.WorkflowPeople{Waits: []dispatch.WorkflowWait{{ID: wait.ID, Current: open, TaskWait: &wait}}},
	}
}

func recordsLaunchersTask(t *testing.T, st *store.Store, c supervise.Claim, issue string) store.SavedTaskLaunch {
	t.Helper()
	ctx := t.Context()
	var take store.SavedTaskTake
	var err error
	if issue == c.Issue {
		take, err = st.ReserveTaskTake(ctx, issue, "build", 1)
	} else {
		var team string
		if team, err = st.EnsureAdmittedTaskTeamRun(ctx, "LEGION", c.Issue); err == nil {
			take, err = st.ReserveOutsideTaskTake(ctx, c.Issue, team, issue, "build", 1, `{"basis":"test"}`)
		}
	}
	if err != nil {
		t.Fatalf("reserve the take of the task: %v", err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatalf("record the take of the task: %v", err)
	}
	launch, err := st.ReserveTaskLaunch(ctx, claim.TaskLaunch{Issue: issue, Task: "build", Attempt: custodyTestAttempt, Launch: 1}, take.TeamRun, c.Token)
	if err != nil {
		t.Fatalf("reserve the launch of the task: %v", err)
	}
	if err := errors.Join(st.BindTaskProcess(ctx, launch, c.Generation), st.RecordTaskSession(ctx, launch, c.Session),
		st.RecordTaskwayRun(ctx, store.TaskwayRun{Claim: c.Token, Generation: c.Generation}, podUpdateStart)); err != nil {
		t.Fatalf("record the process, the session and the launcher's run of the task: %v", err)
	}
	launches, err := st.ActiveTaskLaunches(ctx, issue)
	if err != nil || len(launches) != 1 {
		t.Fatalf("the store holds the open task launches %+v of %s (%v), want one", launches, issue, err)
	}
	return launches[0]
}

type scopeEndRuntime struct {
	*fake.Runtime
	ended atomic.Int32
}

func (r *scopeEndRuntime) StopTaskScope(context.Context, runtime.Locator, uint64) error {
	r.ended.Add(1)
	return nil
}

func (r *podUpdateRig) bootsLaunchersAgent(c supervise.Claim) *scopeEndRuntime {
	r.t.Helper()
	scopes := &scopeEndRuntime{Runtime: r.rt}
	r.s.runtime, r.s.plan.taskEnds = scopes, &taskEnds{}
	if err := prepareAgentRuns(r.ctx, config.Config{}, &r.s.plan, r.st, []supervise.Claim{c}, quietLogger()); err != nil {
		r.t.Fatalf("read the launcher's runs from the store: %v", err)
	}
	if r.s.plan.agentRuns == nil {
		r.t.Fatal("the boot read no run of the launcher from the store")
	}
	agents := taskway.NewAgents()
	agents.Took(c.Token, taskway.AgentState{Connection: 1, Generation: c.Generation})
	r.s.plan.agentRuns.agents, r.s.plan.agentRuns.runs = agents, r.s.plan.agentRegistry
	return scopes
}

func (r *podUpdateRig) readsOwnJobWait(launch store.SavedTaskLaunch) {
	r.s.plan.taskEnds.read(showsOwnJobWait(launch, nil), []store.SavedTaskLaunch{launch})
}

func (r *podUpdateRig) readsTakenReport(launch store.SavedTaskLaunch) {
	r.s.plan.taskEnds.read(showsOwnJobWait(launch, &report.Receipt{ID: "report-1", Issue: launch.Issue, Run: launch.Attempt,
		Launch: launch.Launch, Session: launch.Session, Status: report.Accepted}), []store.SavedTaskLaunch{launch})
}

func (r *podUpdateRig) readsIssueWithoutTask(issue string) {
	r.t.Helper()
	project, _, _ := strings.Cut(issue, "-")
	work := &workflowRuntime{pool: r.pool, bootStore: r.st, life: r.t.Context(), dispatchProject: "LEGION", projectID: podUpdateProject,
		taskEnds: r.s.plan.taskEnds, log: quietLogger(), now: r.clock.Now}
	queue, err := newTaskIssueQueue(work,
		missedCancellationSnapshots{snapshot: dispatch.WorkflowSnapshot{Issue: issue, Project: project, Open: true}},
		func(context.Context, dispatch.WorkflowSnapshot) error { return nil })
	if err != nil {
		r.t.Fatalf("open the queue of the issue reads: %v", err)
	}
	queue.trackOutsideIssue(issue, podUpdateIssue)
	if err := queue.reconcile(r.t.Context(), intake.IssueHint{Issue: issue, Reload: true}); err != nil {
		r.t.Fatalf("read %s: %v", issue, err)
	}
}

func (r *podUpdateRig) keepsThePod(scopes *scopeEndRuntime, when string) {
	r.t.Helper()
	r.sweepSettled()
	if n, ended := len(r.replacements()), scopes.ended.Load(); n != 0 || ended != 0 {
		r.t.Fatalf("%s: the pod was replaced %d times and %d task scopes in it were ended while its agent waited for a job of its own, want it kept",
			when, n, ended)
	}
}

func TestAPodUpdateWaitsForALaunchersAgentThatWaitsForItsOwnJob(t *testing.T) {
	t.Parallel()
	worker := claim.RoleImplementer
	rig := newPodUpdateRig(t, readyWorker(worker))
	agent := rig.claimOf(worker)
	launch := recordsLaunchersTask(t, rig.st, agent, agent.Issue)
	scopes := rig.bootsLaunchersAgent(agent)
	rig.s.plan.agentRuns.began(agent.Token, agent.Generation, launch.TaskLaunch)
	rig.readsOwnJobWait(launch)

	rig.drifts(podUpdateDrift)
	rig.tick()
	rig.awaitRound(worker, podUpdateRound)
	for _, after := range []time.Duration{time.Minute, podUpdateGrace + time.Minute, 23 * time.Hour} {
		rig.clockAt(podUpdateStart.Add(after))
		rig.keepsThePod(scopes, after.String()+" after the round was due")
	}
	held := loggedLines(t, rig.logs.String(), backgroundWaitLine)
	if len(held) == 0 {
		t.Fatal("the sweeps logged no hold of the pod, want each to name the agent's unfinished task")
	}
	wantField(t, held[len(held)-1], "unfinishedTask", worker)

	next := rig.restart()
	scopes = next.bootsLaunchersAgent(next.claimOf(worker))
	next.keepsThePod(scopes, "after the daemon's restart, before it read the issue")
	next.readsOwnJobWait(launch)
	next.keepsThePod(scopes, "after the restarted daemon read the issue")

	next.readsTakenReport(launch)
	next.sweepSettled()
	next.awaitReplacement(1, "once Dispatch had taken the report of the agent's task")
}

func TestARestartedDaemonKeepsThePodOfAnOwnJobWait(t *testing.T) {
	t.Parallel()
	const outside = "OTHER-7"
	for _, tc := range []struct {
		name     string
		issue    string
		leftTeam bool
	}{
		{name: "in a task of another issue, which it reads after the agent's own", issue: outside},
		{name: "in a task of another issue, until that issue holds no task of the team", issue: outside, leftTeam: true},
		{name: "in a task that no end of a turn has named to it yet", issue: podUpdateIssue},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			worker := claim.RoleImplementer
			rig := newPodUpdateRig(t, readyWorker(worker))
			agent := rig.claimOf(worker)
			launch := recordsLaunchersTask(t, rig.st, agent, tc.issue)
			scopes := rig.bootsLaunchersAgent(agent)
			rig.s.plan.agentRuns.began(agent.Token, agent.Generation, launch.TaskLaunch)
			rig.readsOwnJobWait(launch)
			rig.drifts(podUpdateDrift)
			rig.tick()
			rig.awaitRound(worker, podUpdateRound)
			rig.clockAt(podUpdateStart.Add(podUpdateGrace + time.Minute))
			rig.keepsThePod(scopes, "before the daemon's restart")

			next := rig.restart()
			scopes = next.bootsLaunchersAgent(next.claimOf(worker))
			next.keepsThePod(scopes, "after the daemon's restart, before it read an issue")
			if tc.issue != agent.Issue {
				next.s.plan.taskEnds.read(dispatch.WorkflowSnapshot{Issue: agent.Issue}, nil)
				next.keepsThePod(scopes, "after the restarted daemon read the agent's own issue and not the task's")
			}
			if tc.leftTeam {
				next.readsIssueWithoutTask(tc.issue)
				next.sweepSettled()
				next.awaitReplacement(1, "once the other issue held no task of the agent's team")
				return
			}
			next.readsOwnJobWait(launch)
			next.keepsThePod(scopes, "after the restarted daemon read the task's issue")
			next.readsTakenReport(launch)
			next.sweepSettled()
			next.awaitReplacement(1, "once Dispatch had taken the report of the agent's task")
		})
	}
}

func TestARestartedDaemonRemembersOnlyAnOpenLaunchOfTheLivingProcess(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, set string
		open      bool
	}{
		{"an open launch", "settled = false", true},
		{"an ended launch", "ended_at = now()", false},
		{"a settled launch", "settled = true", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
			agent := rig.claimOf(claim.RoleImplementer)
			launch := recordsLaunchersTask(t, rig.st, agent, "OTHER-7")
			if tag, err := rig.pool.Exec(t.Context(), "update task_agent_launches set "+tc.set+" where binding_id = $1::uuid",
				launch.BindingID); err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("make the launch %s: changed %d rows (%v), want one", tc.name, tag.RowsAffected(), err)
			}
			rig.bootsLaunchersAgent(agent)
			ends := rig.s.plan.taskEnds
			ends.read(dispatch.WorkflowSnapshot{Issue: agent.Issue}, nil)
			if held := ends.boundOpen(agent); held != tc.open {
				t.Errorf("%s of an issue not read yet holds the pod: %t, want %t", tc.name, held, tc.open)
			}
			otherSession, nextProcess := agent, agent
			otherSession.Session = "ses_another"
			nextProcess.Generation++
			if ends.boundOpen(otherSession) || ends.boundOpen(nextProcess) {
				t.Errorf("%s holds the pod for another session or the next process of the agent", tc.name)
			}
		})
	}
}

func TestOnlyTheOpenWaitOfItsLaunchShowsThatAnIdleAgentBeganTheTask(t *testing.T) {
	t.Parallel()
	agent := supervise.Claim{Token: "the-agent", Issue: podUpdateIssue, Session: "ses_agent", Generation: 3}
	launch := store.SavedTaskLaunch{TaskLaunch: claim.TaskLaunch{Issue: podUpdateIssue, Task: "build", Attempt: custodyTestAttempt, Launch: 1},
		Claim: agent.Token, Session: agent.Session, ProcessGeneration: agent.Generation}
	for _, tc := range []struct {
		name   string
		change func(*report.TaskWait)
		held   bool
	}{
		{"its own open wait", func(*report.TaskWait) {}, true},
		{"a wait that is over", func(w *report.TaskWait) { w.Current = false }, false},
		{"a wait of another attempt", func(w *report.TaskWait) { w.Attempt = "another-attempt" }, false},
		{"a wait of another launch", func(w *report.TaskWait) { w.Launch++ }, false},
		{"a wait of another session", func(w *report.TaskWait) { w.Session = "ses_another" }, false},
	} {
		snapshot := showsOwnJobWait(launch, nil)
		tc.change(snapshot.People.Waits[0].TaskWait)
		ends := &taskEnds{}
		ends.read(snapshot, []store.SavedTaskLaunch{launch})
		if held := ends.boundWaiting(agent); held != tc.held {
			t.Errorf("%s holds the pod: %t, want %t", tc.name, held, tc.held)
		}
	}
}

func TestAPodStaysAwakeWhileItsAgentWaitsForItsOwnJob(t *testing.T) {
	t.Parallel()
	rig := newLeftPodRig(t, false)
	agent := rig.machine.Claim()
	rig.rt.ScriptAgentAdmission(agent.Token, shimwire.LauncherAdmissionStatus{})
	launch := recordsLaunchersTask(t, rig.st, agent, agent.Issue)
	snapshot := showsOwnJobWait(launch, nil)
	restarted := &workflowRuntime{pool: rig.pool, projectID: rig.w.projectID, dispatchProject: rig.w.dispatchProject, log: quietLogger(),
		idleStore: outboxTreeStore(t, rig.pool), idleRuntime: rig.rt}
	for _, daemon := range []struct {
		when string
		w    *workflowRuntime
	}{{"before the daemon's restart", rig.w}, {"after the daemon's restart", restarted}} {
		daemon.w.dispatch = &mergerWaitDispatch{snapshot: snapshot, launch: launch}
		daemon.w.agentRuns, daemon.w.taskEnds = launcherRuns([]supervise.Claim{agent}), &taskEnds{}
		daemon.w.taskEnds.read(snapshot, []store.SavedTaskLaunch{launch})
		if queued := rig.queuedBy(t, func() {
			for range 3 {
				daemon.w.idlePass(t.Context())
			}
		}); len(queued) != 0 {
			t.Fatalf("%s the idle passes queued %v while the agent waited for a job of its own, want the pod left awake", daemon.when, queued)
		}
	}
	if asked := len(rig.rt.CallsOf("AgentAdmission")); asked != 0 {
		t.Fatalf("the idle passes asked the launcher %d times about an agent of an issue at work, want none", asked)
	}

	left := rig.issue
	left.Phase, left.Status, left.DispatchStatus = phase.Done, "backlog", "backlog"
	putOutboxIssue(t, rig.pool, rig.issues, left)
	queued := rig.queuedBy(t, func() { restarted.idlePass(t.Context()) })
	if want := []string{"supervise:end_session", "issue_suspend"}; !slices.Equal(queued, want) {
		t.Fatalf("once the issue had left the workflow the idle pass queued %v, want %v", queued, want)
	}
	if asked := len(rig.rt.CallsOf("AgentAdmission")); asked != 1 {
		t.Fatalf("the pass that closed the pod asked the launcher %d times, want once", asked)
	}
}
