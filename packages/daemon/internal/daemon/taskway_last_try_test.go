package daemon

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/launcherwire"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/taskway"
)

const lastTryPod = "pod-of-the-task-worker"

// lastTryRig is a worker that holds a task launch with a live process, whose agent program a launcher
// runs: the launcher's ends of turns reach the daemon at TurnEnded, as they do over its connection.
type lastTryRig struct {
	t         *testing.T
	st        *store.Store
	rig       *issueRig
	launch    store.SavedTaskLaunch
	runs      *taskwayRuns
	reconcile func(stage string)
}

func newLastTryRig(t *testing.T) *lastTryRig {
	t.Helper()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	clock := &heldClock{}
	r.rt.Now = clock.Now
	r.sup.store, r.sup.deps.Store = st, st
	r.sup.deps.Clock, r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = clock, st.HasTaskClaim, st.TaskProcessHeld
	r.sup.deps.Specs = &secondDeathSpecs{Specs: specs{project: r.project, stateDir: t.TempDir(), prompts: composer}}

	workspace := "worktree"
	placement := report.Placement{Workspace: workspace, PlaceKey: custodyTestIssue + "/" + secondDeathTask,
		Repository: secondDeathRepo, PullRequest: secondDeathPull, Revision: secondDeathHead}
	client := &secondDeathDispatch{store: st, placement: placement, confirmed: make(map[uint64]report.Binding)}
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, records: record.NewStore(), dispatch: client,
		dispatchProject: "LEGION", projectID: r.project, outbox: &outbox{supervisor: r.sup}}
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true,
		PullRequests: []dispatch.WorkflowPull{{Repository: secondDeathRepo, Number: secondDeathPull, Head: secondDeathHead}}}
	slot := dispatch.WorkflowTaskSlot{Key: secondDeathTask, Ready: true, ReadinessRevision: 5}
	reconcile := func(stage string) {
		t.Helper()
		if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
			t.Fatalf("%s: %v", stage, err)
		}
	}

	reconcile("take the selected task")
	snapshot.Attempts = []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: secondDeathTask, TeamRun: client.team, Current: true,
		Definition: dispatch.WorkflowTask{ID: secondDeathTask, Role: "implementer", Workspace: &workspace,
			Repository: secondDeathRepo, PullRequest: secondDeathPull}}}
	slot = dispatch.WorkflowTaskSlot{Key: secondDeathTask, TeamRun: client.team, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
	reconcile("start the task's process")
	launch, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, secondDeathTask, custodyTestAttempt)
	if err != nil || !found || launch.ProcessLocator == nil {
		t.Fatalf("the task's launch = %+v, found %t, err %v, want one with a process", launch, found, err)
	}
	m, unpin, found, err := r.sup.MachineOf(ctx, launch.Claim)
	if err != nil || !found {
		t.Fatalf("load the launch's machine: found=%t err=%v", found, err)
	}
	t.Cleanup(unpin)
	r.conns.Register(launch.Claim, fake.NewConn())
	r.sayReady(launch.Claim, m)
	launch.Session = m.Claim().Session
	if err := st.RecordTaskSession(ctx, launch, launch.Session); err != nil {
		t.Fatal(err)
	}
	snapshot.Attempts[0].Launches = []dispatch.WorkflowLaunch{{Number: 1, Placement: &placement}}
	reconcile("give the process its task")
	m.Wait()

	runs := newTaskwayRuns()
	registry := taskway.NewRegistry()
	registry.Ordered(launch.Claim, taskway.Run{Generation: launch.ProcessGeneration, PodUID: lastTryPod})
	runs.serve(taskway.NewAgents(), registry, r.sup.post, st, clock.Now, quietLogger())
	runs.decidesClaims(r.sup.decideNow)
	close(r.sup.restored)
	rig := &lastTryRig{t: t, st: st, rig: r, launch: launch, runs: runs, reconcile: reconcile}
	if c := rig.stored(); supervise.IsGone(c.State) || c.Role == claim.RoleArchitect {
		t.Fatalf("the worker is %s in the role %s before any end of a turn, want a live worker", c.State, c.Role)
	}
	return rig
}

// failedEnd is the end of a failed turn of the worker's run, as its launcher sends it.
func (r *lastTryRig) failedEnd(turn string, number uint64, next time.Time, last bool) shimwire.LauncherTurnEnded {
	r.t.Helper()
	ended := failedTurnEnd(r.t, r.launch.ProcessGeneration, turn, number, next, last)
	ended.Session = r.launch.Session
	return ended
}

func failedTurnEnd(t *testing.T, generation uint64, turn string, number uint64, next time.Time, last bool) shimwire.LauncherTurnEnded {
	t.Helper()
	retryable := true
	ended := shimwire.LauncherTurnEnded{ID: "end-" + turn, Generation: generation, Session: "ses-1",
		End: shimwire.LauncherTurnEnd{Turn: turn, Number: number, Reason: launcherwire.EndReasonFailed, At: time.Now().UTC(),
			Error:   &shimwire.LauncherTurnError{Code: "529", Message: "API Error: 529 Overloaded", Retryable: &retryable},
			NextTry: next, LastTry: last}}
	if err := ended.Validate(); err != nil {
		t.Fatalf("the end of turn %s is no frame a launcher sends: %v", turn, err)
	}
	return ended
}

func (r *lastTryRig) told(ended shimwire.LauncherTurnEnded, what string) {
	r.t.Helper()
	if err := r.runs.TurnEnded(r.t.Context(), r.launch.Claim, lastTryPod, ended); err != nil {
		r.t.Fatalf("%s = %v, want it saved and answered without an error", what, err)
	}
}

func (r *lastTryRig) stored() supervise.Claim {
	r.t.Helper()
	c, found, err := r.st.ReadClaim(r.t.Context(), r.launch.Claim)
	if err != nil || !found {
		r.t.Fatalf("read the worker's claim: found=%t err=%v", found, err)
	}
	return c
}

func (r *lastTryRig) stops() int { return len(r.rig.rt.CallsOf("Stop")) }

// workerDied gives the worker-died notices that the outbox holds for the task's issue, which its
// architect hears.
func (r *lastTryRig) workerDied() []record.Notice {
	r.t.Helper()
	rows, err := r.st.Pool().Query(r.t.Context(), `select payload from outbox where kind = $1 and issue = $2 order by id`,
		string(record.OutboxKindNotice), custodyTestIssue)
	if err != nil {
		r.t.Fatalf("read the issue's notices: %v", err)
	}
	defer rows.Close()
	var died []record.Notice
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			r.t.Fatal(err)
		}
		var notice record.Notice
		if err := json.Unmarshal(payload, &notice); err != nil {
			r.t.Fatalf("decode the notice %s: %v", payload, err)
		}
		if notice.Kind == "worker-died" {
			died = append(died, notice)
		}
	}
	if err := rows.Err(); err != nil {
		r.t.Fatal(err)
	}
	return died
}

func TestAConvertedWorkerGetsOneReminderThenItsArchitectHears(t *testing.T) {
	t.Parallel()
	r := newLastTryRig(t)
	ctx := t.Context()
	token, worker := r.launch.Claim, r.stored()
	agents, registry, _ := r.runs.held()
	run, ordered := registry.AgentRun(token)
	if !ordered {
		t.Fatal("the worker has no ordered converted run")
	}
	authority := &startTaskAuthority{eligible: true, current: []store.SavedTaskLaunch{r.launch}}
	at := time.Now()
	var sent []notify.Message
	notices := newTaskwayNotices(registry, agents, r.st, authority, givesWork, func(_ context.Context, message notify.Message) error {
		sent = append(sent, message)
		return nil
	}, "LEGION", func() time.Time { return at }, quietLogger())
	r.runs.tellAgain(notices.shorten)
	r.runs.refusals.tell = noticeKeeper(r.st)
	if err := notices.tell(ctx, token, run); err != nil || len(sent) != 1 || sent[0].Target != worker.Session {
		t.Fatalf("the unread assignment sent %+v to the converted worker %s (%v), want one notice", sent, worker.Session, err)
	}
	authority.textRead = true
	r.runs.decide(r.st, r.rig.sup.claimView, givesWork, authority)
	start := r.runs.StartTask(ctx, token, lastTryPod, shimwire.LauncherStartTask{
		ID: "start", Generation: run.Generation, Session: worker.Session,
	})
	if start.State != shimwire.StartTaskMayStart || start.Launch == nil || start.Launch.BindingID != r.launch.BindingID {
		t.Fatalf("the worker could not take its converted assignment: %+v", start)
	}
	noticeCount := func() int {
		t.Helper()
		var count int
		if err := r.st.Pool().QueryRow(ctx, `select count(*) from outbox where kind = $1 and issue = $2`,
			string(record.OutboxKindNotice), custodyTestIssue).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	beforePrompts, beforeNotices := len(sent), noticeCount()
	launch := &shimwire.LauncherTaskLaunch{TaskLaunch: r.launch.TaskLaunch, BindingID: r.launch.BindingID}
	for _, turn := range []struct {
		id      string
		number  int
		notices int
	}{
		{id: "first", number: 1},
		{id: "second", number: 2, notices: 1},
	} {
		ended := turnEnd(r.launch.ProcessGeneration, worker.Session, turn.id, turn.number)
		ended.End.At, ended.End.Launch = time.Now().UTC(), launch
		if err := ended.Validate(); err != nil {
			t.Fatalf("the launcher would not send turn %s: %v", turn.id, err)
		}
		r.told(ended, "the end of the "+turn.id+" reportless turn")
		r.told(ended, "the replay of the "+turn.id+" turn end")
		at = at.Add(taskNoticeFirstRepeat)
		if err := notices.tell(ctx, token, run); err != nil {
			t.Fatal(err)
		}
		var saved int
		if err := r.st.Pool().QueryRow(ctx, `select count(*) from taskway_turn_ends
			where claim_token = $1 and session = $2 and record->'launch'->>'bindingId' = $3
			and record->>'reason' = 'completed' and not (record ? 'saved')`,
			r.launch.Claim, ended.Session, launch.BindingID).Scan(&saved); err != nil || saved != turn.number {
			t.Fatalf("after %s, saved %d completed ends without a report or wait, want %d (%v)", turn.id, saved, turn.number, err)
		}
		if got := len(sent) - beforePrompts; got != 1 {
			t.Errorf("after %s, the worker got %d extra prompts, want one reminder in total", turn.id, got)
		}
		if got := noticeCount() - beforeNotices; got != turn.notices {
			t.Errorf("after %s, the owning issue has %d extra notices, want %d", turn.id, got, turn.notices)
		}
	}
}

func TestAWorkerAtTheLastTryOfItsLauncherEndsExhaustedAndItsArchitectHearsOnce(t *testing.T) {
	t.Parallel()
	r := newLastTryRig(t)
	worker := r.stored()
	last := r.failedEnd("turn-7", 7, time.Time{}, true)
	for _, sent := range []string{"the end of the last try", "the same end sent again"} {
		r.told(last, sent)
		r.reconcile("look at the task after " + sent)
	}

	c := r.stored()
	if c.State != supervise.StateExhausted || c.FailureCause != supervise.CauseProviderError {
		t.Fatalf("the worker is %s with the cause %q after the last try of its launcher, want %s with %q",
			c.State, c.FailureCause, supervise.StateExhausted, supervise.CauseProviderError)
	}
	if r.stops() == 0 {
		t.Fatal("the worker's process was not stopped when its claim ended")
	}
	died := r.workerDied()
	if len(died) != 1 {
		t.Fatalf("the architect has %d worker-died notices for the worker, want exactly 1: %+v", len(died), died)
	}
	if n := died[0]; n.Role != worker.Role || n.Failure == nil || n.Failure.Cause != string(supervise.CauseProviderError) ||
		!strings.Contains(n.Failure.Detail, "new tries after a model error ran out: API Error: 529 Overloaded") {
		t.Fatalf("the notice = %+v, want one of the %s with the cause %q and the launcher's error", n, worker.Role, supervise.CauseProviderError)
	}
}

func TestAFailedTryOfALauncherThatIsNotItsLastEndsNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		next time.Duration
	}{
		{name: "a failed try that names a next try", next: time.Minute},
		{name: "a failed try that names neither, as a failed compaction does"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newLastTryRig(t)
			before, stops := r.stored(), r.stops()
			var next time.Time
			if tc.next != 0 {
				next = time.Now().Add(tc.next).UTC()
			}
			ended := r.failedEnd("turn-3", 3, next, false)
			r.told(ended, tc.name)
			r.told(ended, tc.name+", sent again")
			r.reconcile("look at the task after " + tc.name)

			if c := r.stored(); c.State != before.State || c.FailureCause != "" || c.Generation != before.Generation {
				t.Fatalf("the worker went from %s to %s with the cause %q after %s, want it as it was",
					before.State, c.State, c.FailureCause, tc.name)
			}
			if got := r.stops(); got != stops {
				t.Fatalf("the runtime got %d stops after %s, want none", got-stops, tc.name)
			}
			if died := r.workerDied(); len(died) != 0 {
				t.Fatalf("the architect heard %+v after %s, want nothing", died, tc.name)
			}
		})
	}
}

func TestAnArchitectAtTheLastTryOfItsLauncherKeepsItsProcessAndTakesItsNextTry(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	token := mustClaimToken(t, issue, claim.RoleArchitect)
	m, _, err := createPinnedForTest(t, sup, t.Context(), supervise.Claim{
		Token: token, Project: "legion", Tree: issue, Issue: issue, Role: claim.RoleArchitect,
		Session: "ses-1", Generation: 7, State: supervise.StateReady, Locator: agentPodLocator(token, 7),
	})
	if err != nil {
		t.Fatal(err)
	}
	pod := "pod-uid-" + string(token)
	runs := newTaskwayRuns()
	registry := taskway.NewRegistry()
	registry.Ordered(token, taskway.Run{Generation: 7, PodUID: pod})
	runs.serve(taskway.NewAgents(), registry, sup.post, recordsRuns{}, time.Now, quietLogger())
	runs.decidesClaims(sup.decideNow)
	close(sup.restored)

	last := failedTurnEnd(t, 7, "turn-7", 7, time.Time{}, true)
	for _, sent := range []string{"the end of the last try", "the same end sent again"} {
		if err := runs.TurnEnded(t.Context(), token, pod, last); err != nil {
			t.Fatalf("%s of the architect = %v, want it saved and answered without an error", sent, err)
		}
	}
	if c := m.Claim(); c.State != supervise.StateReady || c.FailureCause != "" || c.Locator == nil || c.Generation != 7 {
		t.Fatalf("the architect is %s with the cause %q, locator %v and generation %d after the last try of its launcher, want it ready on its process of generation 7",
			c.State, c.FailureCause, c.Locator, c.Generation)
	}
	if stops := rt.CallsOf("Stop"); len(stops) != 0 {
		t.Fatalf("the runtime stopped %v, want the architect's process kept", stops)
	}

	runs.AgentStateTold(token, pod, 3, agentChild(7, "turn-8"))
	wantMachineState(t, sup, m, supervise.StateWorking, "the architect's next try, which its next message starts")
}
