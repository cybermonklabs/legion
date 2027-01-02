package daemon

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/taskway"
)

func showsOwnJobWait(launch store.SavedTaskLaunch, taken *report.Receipt) dispatch.WorkflowSnapshot {
	ownJob, open := true, taken == nil
	wait := report.TaskWait{ID: "wait-1", Task: launch.Task, Attempt: launch.Attempt, Launch: launch.Launch, Session: launch.Session,
		WaitingOn: "the test job in this actor", DeclaredAt: rigStart, WakeAt: rigStart.Add(24 * time.Hour), OwnJob: &ownJob, Current: open}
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
		st.RecordTaskwayRun(ctx, store.TaskwayRun{Claim: c.Token, Generation: c.Generation}, rigStart)); err != nil {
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

func (r *supervisionRig) bootsLaunchersAgent(c supervise.Claim) *scopeEndRuntime {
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
			rig := newSupervisionRig(t, readyWorker(claim.RoleImplementer))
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
				t.Errorf("%s of an issue not read yet holds the actor: %t, want %t", tc.name, held, tc.open)
			}
			otherSession, nextProcess := agent, agent
			otherSession.Session = "ses_another"
			nextProcess.Generation++
			if ends.boundOpen(otherSession) || ends.boundOpen(nextProcess) {
				t.Errorf("%s holds the actor for another session or the next process of the agent", tc.name)
			}
		})
	}
}

func TestOnlyTheOpenWaitOfItsLaunchShowsThatAnIdleAgentBeganTheTask(t *testing.T) {
	t.Parallel()
	agent := supervise.Claim{Token: "the-agent", Issue: rigIssue, Session: "ses_agent", Generation: 3}
	launch := store.SavedTaskLaunch{TaskLaunch: claim.TaskLaunch{Issue: rigIssue, Task: "build", Attempt: custodyTestAttempt, Launch: 1},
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
			t.Errorf("%s holds the actor: %t, want %t", tc.name, held, tc.held)
		}
	}
}
