package daemon

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/taskway"
)

// taskLaunchOf is the launch of the task withTask gives the claim.
func taskLaunchOf(c supervise.Claim) claim.TaskLaunch {
	return claim.TaskLaunch{Issue: podUpdateIssue, Task: "task-" + string(c.Role), Attempt: "1", Launch: 1}
}

// readEnds is the task reconcile's reading of the round's issue: the open launches given, each bound to
// its claim's process.
func readEnds(ends ...taskEnd) *taskEnds {
	return &taskEnds{issues: map[string][]taskEnd{podUpdateIssue: ends}}
}

func launchEnd(c supervise.Claim, launch claim.TaskLaunch, ended bool) taskEnd {
	return taskEnd{launch: launch, claim: c.Token, generation: c.Generation, session: c.Session, ended: ended}
}

func taskEndOf(c supervise.Claim, ended bool) taskEnd {
	return launchEnd(c, taskLaunchOf(c), ended)
}

// startedRun returns the launcher run of a claim whose agent has read its task from Dispatch.
func startedRun(c supervise.Claim) *taskwayRuns {
	runs := launcherRuns([]supervise.Claim{c})
	runs.taskPermitted(c.Token, c.Generation, c.Session, shimwire.LauncherTaskLaunch{TaskLaunch: taskLaunchOf(c)}, true)
	return runs
}

// askedForTask is the launcher's run of the claim, whose agent asked for a task and was let start none.
func askedForTask(c supervise.Claim) *taskwayRuns {
	runs := launcherRuns([]supervise.Claim{c})
	runs.agents.Took(c.Token, taskway.AgentState{Connection: 1, Generation: c.Generation, Session: c.Session, WantsTask: true})
	return runs
}

// stoppedByAsk is the claim as a person's or the controller's stop leaves it: its session ended and the
// stop's mark holds (supervise's askedStopEnd).
func stoppedByAsk(c supervise.Claim) supervise.Claim {
	c.State, c.StoppedStartRow = supervise.StateQueued, 41
	return c
}

func TestAnUnfinishedTaskHoldsTheRoundsPodWithNoTimeLimit(t *testing.T) {
	t.Parallel()
	// Long after any bound: no time ends the hold of an unfinished task.
	later := podUpdateStart.Add(72 * time.Hour)
	implementer := func(t *testing.T) supervise.Claim { return roundMember(t, claim.RoleImplementer, podUpdatePod) }
	tests := []struct {
		name  string
		claim func(t *testing.T) supervise.Claim
		runs  func(c supervise.Claim) *taskwayRuns
		ends  func(c supervise.Claim) *taskEnds
		held  bool
	}{
		{
			name:  "a plugin agent idle between turns, or in a declared wait, keeps its begun task's delivery and holds the pod",
			claim: func(t *testing.T) supervise.Claim { return withTask(implementer(t)) },
			ends:  func(c supervise.Claim) *taskEnds { return readEnds(taskEndOf(c, false)) },
			held:  true,
		},
		{
			name:  "a plugin agent's begun task holds the pod before the task reconcile reads the issue",
			claim: func(t *testing.T) supervise.Claim { return withTask(implementer(t)) },
			ends:  func(supervise.Claim) *taskEnds { return &taskEnds{} },
			held:  true,
		},
		{
			name:  "a plugin agent whose report Dispatch took holds nothing while idle, though its delivery is not yet dropped",
			claim: func(t *testing.T) supervise.Claim { return withTask(implementer(t)) },
			ends:  func(c supervise.Claim) *taskEnds { return readEnds(taskEndOf(c, true)) },
		},
		{
			name:  "a plugin agent whose task launch is no longer open holds nothing",
			claim: func(t *testing.T) supervise.Claim { return withTask(implementer(t)) },
			ends:  func(supervise.Claim) *taskEnds { return readEnds() },
		},
		{
			name:  "a plugin agent whose process exited holds nothing with its unfinished task",
			claim: func(t *testing.T) supervise.Claim { return stoppedProcess(withTask(implementer(t))) },
			ends:  func(c supervise.Claim) *taskEnds { return readEnds(taskEndOf(c, false)) },
		},
		{
			name:  "a stop that a person or the controller asked for ends a plugin agent's hold",
			claim: func(t *testing.T) supervise.Claim { return stoppedByAsk(withTask(implementer(t))) },
			ends:  func(c supervise.Claim) *taskEnds { return readEnds(taskEndOf(c, false)) },
		},
		{
			name:  "an agent the launcher runs, idle between turns, holds the pod while the task it began is unfinished",
			claim: implementer,
			runs:  startedRun,
			ends:  func(c supervise.Claim) *taskEnds { return readEnds(taskEndOf(c, false)) },
			held:  true,
		},
		{
			name:  "an agent the launcher runs holds the pod with the launch bound to its run, after the daemon's restart",
			claim: implementer,
			runs:  func(c supervise.Claim) *taskwayRuns { return launcherRuns([]supervise.Claim{c}) },
			ends:  func(c supervise.Claim) *taskEnds { return readEnds(taskEndOf(c, false)) },
			held:  true,
		},
		{
			name:  "an agent the launcher runs holds the pod after the daemon's restart, before the task reconcile reads the issue",
			claim: implementer,
			runs:  func(c supervise.Claim) *taskwayRuns { return launcherRuns([]supervise.Claim{c}) },
			ends:  func(supervise.Claim) *taskEnds { return &taskEnds{} },
			held:  true,
		},
		{
			name:  "an agent the launcher runs whose report Dispatch took holds nothing while idle",
			claim: implementer,
			runs:  startedRun,
			ends:  func(c supervise.Claim) *taskEnds { return readEnds(taskEndOf(c, true)) },
		},
		{
			name:  "a bound task whose launcher still has to ask holds the pod",
			claim: implementer,
			runs:  askedForTask,
			ends:  func(c supervise.Claim) *taskEnds { return readEnds(taskEndOf(c, false)) },
			held:  true,
		},
		{
			name:  "an agent the launcher runs holds nothing for a new launch after the task it began ended",
			claim: implementer,
			runs:  startedRun,
			ends: func(c supervise.Claim) *taskEnds {
				next := taskLaunchOf(c)
				next.Launch = 2
				return readEnds(taskEndOf(c, true), launchEnd(c, next, false))
			},
		},
		{
			name:  "a pending request for the bound next launch holds after the earlier task ends",
			claim: implementer,
			runs: func(c supervise.Claim) *taskwayRuns {
				runs := startedRun(c)
				runs.agents.Took(c.Token, taskway.AgentState{Connection: 1, Generation: c.Generation, Session: c.Session, WantsTask: true})
				return runs
			},
			ends: func(c supervise.Claim) *taskEnds {
				next := taskLaunchOf(c)
				next.Launch = 2
				return readEnds(taskEndOf(c, true), launchEnd(c, next, false))
			},
			held: true,
		},
		{
			name:  "a request with no bound next launch leaves the pod free to be replaced",
			claim: implementer,
			runs:  askedForTask,
			ends:  func(c supervise.Claim) *taskEnds { return readEnds(taskEndOf(c, true)) },
		},
		{
			name:  "an agent the launcher runs whose process exited holds nothing with its unfinished task",
			claim: func(t *testing.T) supervise.Claim { return stoppedProcess(implementer(t)) },
			runs:  startedRun,
			ends:  func(c supervise.Claim) *taskEnds { return readEnds(taskEndOf(c, false)) },
		},
		{
			name:  "a stop that a person or the controller asked for ends the hold of an agent the launcher runs",
			claim: func(t *testing.T) supervise.Claim { return stoppedByAsk(implementer(t)) },
			runs:  startedRun,
			ends:  func(c supervise.Claim) *taskEnds { return readEnds(taskEndOf(c, false)) },
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := tc.claim(t)
			group := []supervise.Claim{c, roundMember(t, claim.RoleTester, podUpdatePod)}
			clock := roundClock{now: later, tasks: tc.ends(c)}
			if tc.runs != nil {
				clock.runs = tc.runs(c)
			}
			s := &supervision{supervisor: &supervisor{}, log: quietLogger()}

			holds := s.readRoundHolds(group, podUpdateRound, clock)
			var want []string
			if tc.held {
				want = []string{holdName(t, claim.RoleImplementer)}
			}
			if !slices.Equal(holds.tasks, want) {
				t.Errorf("the round's holds name the unfinished tasks of %v, want %v", holds.tasks, want)
			}
			wait := s.readReplacement(group, podUpdateRound, clock).wait
			switch {
			case tc.held && wait != waitsForHolds:
				t.Errorf("72 hours on, the walk reads wait %d, want waitsForHolds: no bound ends an unfinished task's hold", wait)
			case !tc.held && wait == waitsForHolds:
				t.Errorf("the walk reads waitsForHolds with holds %+v, want the pod free", holds)
			}
			if tc.held {
				if got := holds.attributes(); len(got) < 2 || got[0] != "unfinishedTask" {
					t.Errorf("the hold line's attributes are %v, want unfinishedTask first", got)
				}
			}
		})
	}
}

func TestAnAutomaticPermissionWithoutATurnDoesNotBeginTheTask(t *testing.T) {
	t.Parallel()
	token, err := claim.NewToken("s1", startTaskIssue, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	row := startTaskLaunchRow(token, startTaskSession, startTaskGeneration)
	rig := newStartTaskRig(t, workingClaim(), true, startTaskLaunches{rows: []store.SavedTaskLaunch{row}},
		&startTaskAuthority{eligible: true})
	c := supervise.Claim{Token: token, Issue: startTaskIssue, Role: claim.RoleImplementer, Generation: startTaskGeneration,
		Session: startTaskSession, State: supervise.StateIdle, Locator: podUpdateLocator(token, startTaskIssue, "pod-8")}
	ends := &taskEnds{}
	running := dispatch.WorkflowAttempt{ID: startTaskAttempt, TaskKey: "build", TeamRun: "team-1", Current: true}
	ends.read(dispatch.WorkflowSnapshot{Issue: startTaskIssue, Attempts: []dispatch.WorkflowAttempt{running}}, []store.SavedTaskLaunch{row})
	rig.runs.AgentStateTold(token, "pod-8", 1, shimwire.LauncherChild{Generation: startTaskGeneration,
		Agent: &shimwire.LauncherAgent{Session: c.Session, Conversation: c.Session}})
	if answer := rig.ask(t, startTaskGeneration, startTaskSession); answer.State != shimwire.StartTaskMayStart || answer.Launch == nil {
		t.Fatalf("the automatic question answered %+v, want may-start for its launch", answer)
	}
	recorded := rig.runs.started[token].launch != (claim.TaskLaunch{})
	held := unfinishedTask(c, rig.runs, ends)
	if recorded || held {
		t.Fatalf("permission with no turn or text read: begun=%t, pod held=%t, want false for both", recorded, held)
	}
	t.Log("permission alone recorded zero begun tasks and held no pod")
}

func TestASavedTurnBeginsOnlyTheLaunchItWasPermitted(t *testing.T) {
	t.Parallel()
	token, err := claim.NewToken("s1", startTaskIssue, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	row := startTaskLaunchRow(token, startTaskSession, startTaskGeneration)
	c := workingClaim()
	c.Session = startTaskSession
	rig := newStartTaskRig(t, c, true, startTaskLaunches{rows: []store.SavedTaskLaunch{row}}, &startTaskAuthority{eligible: true})
	answer := rig.ask(t, startTaskGeneration, startTaskSession)
	if answer.State != shimwire.StartTaskMayStart || answer.Launch == nil {
		t.Fatalf("the automatic question answered %+v, want may-start", answer)
	}
	wrong := *answer.Launch
	wrong.BindingID = "another-binding"
	for _, tc := range []struct {
		name       string
		generation uint64
		session    string
		launch     *shimwire.LauncherTaskLaunch
		began      bool
	}{
		{name: "the wake turn never asked for the task", generation: startTaskGeneration, session: startTaskSession},
		{name: "another launch binding", generation: startTaskGeneration, session: startTaskSession, launch: &wrong},
		{name: "a saved end from before replacement", generation: startTaskGeneration - 1, session: startTaskSession, launch: answer.Launch},
		{name: "the conversation was dropped", generation: startTaskGeneration, session: "earlier-session", launch: answer.Launch},
		{name: "the work turn had this launch", generation: startTaskGeneration, session: startTaskSession, launch: answer.Launch, began: true},
	} {
		ended := turnEnd(tc.generation, tc.session, tc.name, 1)
		ended.End.Launch = tc.launch
		if err := rig.runs.TurnEnded(t.Context(), token, "pod-8", ended); err != nil {
			t.Fatalf("%s: the saved end was refused: %v", tc.name, err)
		}
		if got := rig.runs.started[token].launch == row.TaskLaunch; got != tc.began {
			t.Errorf("%s: recorded the task as begun = %t, want %t", tc.name, got, tc.began)
		}
	}
	restarted := newStartTaskRig(t, c, true, startTaskLaunches{rows: []store.SavedTaskLaunch{row}}, rig.authority)
	ended := turnEnd(startTaskGeneration, startTaskSession, "saved-before-reconnect", 2)
	ended.End.Launch = answer.Launch
	if err := restarted.runs.TurnEnded(t.Context(), token, "pod-8", ended); err != nil {
		t.Fatal(err)
	}
	if got := restarted.runs.started[token].launch; got != row.TaskLaunch {
		t.Errorf("after restarting before the saved end arrived: began %+v, want %+v", got, row.TaskLaunch)
	}
	next := *answer.Launch
	next.Task = "review"
	next.BindingID = "next-binding"
	ended = turnEnd(startTaskGeneration, startTaskSession, "next-before-reconnect", 3)
	ended.End.Launch = &next
	if err := restarted.runs.TurnEnded(t.Context(), token, "pod-8", ended); err != nil {
		t.Fatal(err)
	}
	if got := restarted.runs.started[token].launch; got != next.TaskLaunch {
		t.Errorf("after the next saved end arrived: began %+v, want %+v", got, next.TaskLaunch)
	}
	ended = turnEnd(startTaskGeneration, startTaskSession, "late-before-reconnect", 1)
	ended.End.Launch = answer.Launch
	if err := restarted.runs.TurnEnded(t.Context(), token, "pod-8", ended); err != nil {
		t.Fatal(err)
	}
	if got := restarted.runs.started[token].launch; got != next.TaskLaunch {
		t.Errorf("after an older saved end arrived late: began %+v, want %+v", got, next.TaskLaunch)
	}
	if !t.Failed() {
		t.Log("saved work turns recorded both launches after restart, and a late end kept the newer launch")
	}
}

func TestAPendingLauncherRequestHoldsThePodAcrossDaemonRestart(t *testing.T) {
	t.Parallel()
	token, err := claim.NewToken("s1", startTaskIssue, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	row := startTaskLaunchRow(token, startTaskSession, startTaskGeneration)
	c := supervise.Claim{Token: token, Issue: startTaskIssue, Role: claim.RoleImplementer, Generation: startTaskGeneration,
		Session: startTaskSession, State: supervise.StateIdle, Locator: podUpdateLocator(token, startTaskIssue, "pod-8")}
	running := dispatch.WorkflowAttempt{ID: startTaskAttempt, TaskKey: "build", TeamRun: row.TeamRun, Current: true}
	snapshot := dispatch.WorkflowSnapshot{Issue: startTaskIssue, Attempts: []dispatch.WorkflowAttempt{running}}
	held := taskWorkPaused
	authority := &startTaskAuthority{eligible: true}
	boot := func() (*startTaskRig, *taskEnds) {
		rig := newStartTaskRigWith(t, c, true, startTaskLaunches{rows: []store.SavedTaskLaunch{row}},
			func(context.Context, string) (taskWorkHold, error) { return held, nil }, authority)
		ends := &taskEnds{}
		ends.read(snapshot, []store.SavedTaskLaunch{row})
		return rig, ends
	}
	rig, ends := boot()
	tell := func(runs *taskwayRuns, connection uint64, wants bool, turn string) {
		runs.AgentStateTold(token, "pod-8", connection, shimwire.LauncherChild{Generation: startTaskGeneration,
			Agent: &shimwire.LauncherAgent{Session: c.Session, Conversation: c.Session, WantsTask: wants, Turn: turn}})
	}
	podHeld := func() bool {
		s := &supervision{supervisor: &supervisor{}, log: quietLogger()}
		return s.readRoundHolds([]supervise.Claim{c}, supervise.PodRound("pod-8"),
			roundClock{runs: rig.runs, tasks: ends}).hold()
	}
	wantHeld := func(stage string) {
		t.Helper()
		if !podHeld() {
			t.Errorf("%s: the idle pod has no hold for the pending request", stage)
		}
	}
	tell(rig.runs, 1, true, "")
	if answer := rig.ask(t, startTaskGeneration, startTaskSession); answer.State != shimwire.StartTaskWait {
		t.Fatalf("the paused question answered %+v, want wait", answer)
	}
	wantHeld("before restart")
	rig, ends = boot()
	tell(rig.runs, 2, true, "")
	wantHeld("after restart and launcher reconnect")
	if _, recorded := rig.runs.started[token]; recorded {
		t.Fatal("an unanswered question was recorded as begun after restart")
	}

	held = taskWorkFree
	if answer := rig.ask(t, startTaskGeneration, startTaskSession); answer.State != shimwire.StartTaskMayStart {
		t.Fatalf("the launcher retry answered %+v, want may-start", answer)
	}
	if rig.runs.started[token].launch != (claim.TaskLaunch{}) || unfinishedTask(c, rig.runs, ends) {
		t.Error("the automatic permission was recorded as begun before the work turn")
	}
	wantHeld("after automatic permission, before turn admission")
	var starts int
	rig.runs.post = func(_ claim.Token, event supervise.Event) bool {
		if _, started := event.(supervise.StreamTurnStart); started {
			starts++
		}
		return true
	}
	tell(rig.runs, 2, false, "turn-work")
	wantHeld("after turn admission, before the claim records that it is working")
	answer := rig.ask(t, startTaskGeneration, startTaskSession)
	if answer.State != shimwire.StartTaskMayStart || answer.Launch == nil {
		t.Fatalf("the agent's own question answered %+v, want may-start", answer)
	}
	authority.textRead = true
	tell(rig.runs, 2, false, "turn-work")
	tell(rig.runs, 2, false, "turn-work")
	if answer := rig.ask(t, startTaskGeneration, startTaskSession); answer.State != shimwire.StartTaskMayStart {
		t.Fatalf("the question after Dispatch recorded the read answered %+v, want may-start", answer)
	}
	if got := rig.runs.started[token]; starts != 1 || got.launch != row.TaskLaunch || !unfinishedTask(c, rig.runs, ends) {
		t.Fatalf("starts=%d, begun=%+v, want one work turn and a hold for %+v", starts, got, row.TaskLaunch)
	}
	reported := running
	reported.Report = &report.Receipt{ID: "report-1", Issue: row.Issue, Run: row.Attempt, Launch: row.Launch, Session: row.Session,
		Status: report.Accepted}
	snapshot.Attempts = []dispatch.WorkflowAttempt{reported}
	ends.read(snapshot, []store.SavedTaskLaunch{row})
	tell(rig.runs, 2, false, "")
	ended := turnEnd(startTaskGeneration, startTaskSession, "turn-work", 1)
	ended.End.Launch = answer.Launch
	if err := rig.runs.TurnEnded(t.Context(), token, "pod-8", ended); err != nil {
		t.Fatal(err)
	}
	if podHeld() {
		t.Fatal("the reported task and saved turn end still hold the idle pod")
	}
	if !t.Failed() {
		t.Log("the pending request held the pod before and after reconnect, and the launcher reported one work turn")
	}
}

func TestTheTaskReconcileReadsWhetherEachOpenLaunchsTaskEnded(t *testing.T) {
	t.Parallel()
	launch := func(attempt, task string) store.SavedTaskLaunch {
		row := store.SavedTaskLaunch{Claim: "legion-legion-legion-208-implementer", Session: "ses-1", ProcessGeneration: 3}
		row.Issue, row.Task, row.Attempt, row.Launch, row.TeamRun = "LEGION-208", task, attempt, 1, "team-1"
		return row
	}
	receipt := func(row store.SavedTaskLaunch, status string) *report.Receipt {
		return &report.Receipt{ID: "report-" + row.Attempt, Issue: row.Issue, Run: row.Attempt, Launch: row.Launch, Session: row.Session, Status: status}
	}
	working, reported, returned, replaced, cancelled, unread :=
		launch("a-working", "build"), launch("a-reported", "test"), launch("a-returned", "review"),
		launch("a-replaced", "plan"), launch("a-cancelled", "docs"), launch("a-unread", "lint")
	snapshot := dispatch.WorkflowSnapshot{Issue: "LEGION-208",
		Tasks: []dispatch.WorkflowTaskSlot{{Key: "docs", TeamRun: "team-1", Cancelled: true}},
		Attempts: []dispatch.WorkflowAttempt{
			{ID: working.Attempt, Current: true},
			{ID: reported.Attempt, Current: true, Report: receipt(reported, report.Accepted)},
			{ID: returned.Attempt, Current: true, Report: receipt(returned, report.Returned)},
			{ID: replaced.Attempt},
			{ID: cancelled.Attempt, Current: true},
		}}
	ends := &taskEnds{}
	for _, row := range []store.SavedTaskLaunch{working, reported} {
		if ends.ended(row.TaskLaunch) {
			t.Fatalf("the launch of %s reads ended before the reconcile read its issue", row.Attempt)
		}
	}
	ends.read(snapshot, []store.SavedTaskLaunch{working, reported, returned, replaced, cancelled, unread})
	for _, tc := range []struct {
		row   store.SavedTaskLaunch
		ended bool
		why   string
	}{
		{row: working, why: "its attempt is current and Dispatch holds no report of it"},
		{row: reported, ended: true, why: "Dispatch took its report"},
		{row: returned, why: "Dispatch returned its report, so the task goes on"},
		{row: replaced, ended: true, why: "another attempt replaced its attempt"},
		{row: cancelled, ended: true, why: "its task left the plan"},
		{row: unread, why: "the snapshot holds no attempt of it"},
	} {
		if got := ends.ended(tc.row.TaskLaunch); got != tc.ended {
			t.Errorf("the launch of %s reads ended %t, want %t: %s", tc.row.Attempt, got, tc.ended, tc.why)
		}
	}
	ends.read(snapshot, []store.SavedTaskLaunch{reported})
	if !ends.ended(working.TaskLaunch) {
		t.Error("a launch the reconcile no longer reads as open, whose process ended, still reads as unfinished")
	}
}
