package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/taskway"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type taskNoticeRig struct {
	ctx       context.Context
	notices   *taskwayNotices
	agents    *taskway.Agents
	token     claim.Token
	sent      []notify.Message
	authority *startTaskAuthority
	at        time.Time
	told      []string
	early     int
}

func newTaskNoticeRig(t *testing.T, hold func(context.Context, string) (taskWorkHold, error),
	rows []store.SavedTaskLaunch,
) *taskNoticeRig {
	t.Helper()
	token := mustClaimToken(t, startTaskIssue, claim.RoleImplementer)
	registry := taskway.NewRegistry()
	registry.Ordered(token, taskway.Run{Generation: startTaskGeneration, PodUID: "pod-8"})
	rig := &taskNoticeRig{ctx: t.Context(), agents: taskway.NewAgents(), token: token, authority: &startTaskAuthority{eligible: true}, at: time.Now()}
	if rows == nil {
		rows = []store.SavedTaskLaunch{startTaskLaunchRow(token, startTaskSession, startTaskGeneration)}
	}
	rig.notices = newTaskwayNotices(registry, startTaskLaunches{rows: rows}, rig.authority, hold,
		func(_ context.Context, msg notify.Message) error {
			rig.sent = append(rig.sent, msg)
			return nil
		}, "S1", quietLogger())
	return rig
}

func newNoticeRigOf(t *testing.T) *taskNoticeRig {
	t.Helper()
	return newTaskNoticeRig(t, givesWork, nil)
}

func (r *taskNoticeRig) pass() { r.notices.pass(r.ctx) }

func (r *taskNoticeRig) wantsTask(wants bool) {
	r.agents.Took(r.token, taskway.AgentState{Connection: 1, Generation: startTaskGeneration, WantsTask: wants})
}

func (r *taskNoticeRig) observeFor(d time.Duration) {
	for until := r.at.Add(d); r.at.Before(until); r.at = r.at.Add(time.Minute) {
		r.pass()
	}
}

func (r *taskNoticeRig) run() context.CancelFunc {
	ctx, cancel := context.WithCancel(r.ctx)
	go r.notices.run(ctx)
	return cancel
}

func (r *taskNoticeRig) taskRuns() *taskwayRuns {
	runs := newTaskwayRuns()
	runs.serve(r.agents, r.notices.registry, func(claim.Token, supervise.Event) bool { return true }, &endRecorder{}, time.Now, quietLogger())
	runs.notices = r.notices
	return runs
}

func TestAnUnreadLaunchSendsOneNoticeWhileAnHourPasses(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		rig := newNoticeRigOf(t)
		defer rig.run()()
		synctest.Wait()
		if len(rig.sent) != 1 {
			t.Fatalf("notices just after startup = %d, want 1", len(rig.sent))
		}
		time.Sleep(time.Hour + time.Second)
		synctest.Wait()
		if len(rig.sent) != 1 || rig.authority.asked != 1 {
			t.Fatalf("after an hour without an event: %d notices and %d custody reads, want 1 of each", len(rig.sent), rig.authority.asked)
		}
		t.Log("after an hour without an event: 1 notice and 1 custody read")
	})
}

func TestATaskNoticeNamesTheBoundSessionAndLaunch(t *testing.T) {
	t.Parallel()
	rig := newNoticeRigOf(t)
	rig.pass()
	if len(rig.sent) != 1 {
		t.Fatalf("notices = %d, want one", len(rig.sent))
	}
	told := rig.sent[0]
	if told.Target != startTaskSession || !told.LiveOnly || !strings.Contains(told.Text, "`dispatch start-task`") {
		t.Fatalf("notice = %+v, want a direct notice to the bound session with the start command", told)
	}
	var payload taskWaitingNotice
	if err := json.Unmarshal([]byte(told.Payload), &payload); err != nil {
		t.Fatal(err)
	}
	if want := (taskWaitingNotice{Kind: "task-waiting", Issue: startTaskIssue, Task: "build", Attempt: startTaskAttempt, Launch: 1}); payload != want {
		t.Fatalf("notice payload = %+v, want %+v", payload, want)
	}
}

func TestTaskNoticeWaitsForAnEventAfterACustodyRefusal(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusForbidden, http.StatusConflict, http.StatusNotFound} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				rig := newNoticeRigOf(t)
				rig.authority.err = &dispatch.Error{Status: status}
				defer rig.run()()
				synctest.Wait()
				rig.authority.err = nil
				time.Sleep(time.Hour)
				synctest.Wait()
				if len(rig.sent) != 0 || rig.authority.asked != 1 {
					t.Fatalf("without a custody event: %d notices, %d custody reads, want 0 and 1", len(rig.sent), rig.authority.asked)
				}
				rig.notices.wake(rig.token)
				synctest.Wait()
				if len(rig.sent) != 1 {
					t.Fatalf("after the custody event: %d notices, want 1", len(rig.sent))
				}
			})
		})
	}
}

func TestATaskTheWorkerAlreadyReadIsSaidNoMore(t *testing.T) {
	t.Parallel()
	rig := newNoticeRigOf(t)
	rig.authority.textRead = true
	rig.pass()
	if len(rig.sent) != 0 {
		t.Fatalf("the daemon told the agent of a task it read: %+v", rig.sent)
	}
}

type answeringAuthority struct {
	*startTaskAuthority
	answered func()
}

func (a answeringAuthority) TaskLaunchText(ctx context.Context, launch claim.TaskLaunch, session string, proof claim.TaskLaunchProof) (dispatch.TaskLaunchWord, error) {
	defer a.answered()
	return a.startTaskAuthority.TaskLaunchText(ctx, launch, session, proof)
}

func TestAnAgentThatStartsItsTaskWhileTheDaemonAsksGetsNoMessage(t *testing.T) {
	t.Parallel()
	rig := newNoticeRigOf(t)
	rig.authority.textRead = true
	rig.wantsTask(true)
	rig.notices.authority = answeringAuthority{rig.authority, func() { rig.wantsTask(false) }}
	rig.pass()
	if len(rig.sent) != 0 {
		t.Fatalf("the agent has its task, and it was told that a task waits: %+v", rig.sent)
	}
}

func TestDispatchIsAskedNoMoreAboutALaunchThatIsOver(t *testing.T) {
	t.Parallel()
	for name, attempt := range map[string]dispatch.WorkflowAttempt{
		"its report counts": {ID: startTaskAttempt, Current: true, Report: &report.Receipt{ID: "report-1", Issue: startTaskIssue, Run: startTaskAttempt,
			Launch: 1, Session: startTaskSession, Status: report.Applied}},
		"another attempt took its place": {ID: startTaskAttempt},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newNoticeRigOf(t)
			row := startTaskLaunchRow(rig.token, startTaskSession, startTaskGeneration)
			w := &workflowRuntime{outbox: &outbox{supervisor: newIssueRig(t).sup}}
			rig.notices.refusals = &w.custodyRefusals
			settle := func(attempt dispatch.WorkflowAttempt) {
				t.Helper()
				if err := w.settleTaskDelivery(t.Context(), dispatch.WorkflowSnapshot{Issue: startTaskIssue,
					Attempts: []dispatch.WorkflowAttempt{attempt}}, row); err != nil {
					t.Fatal(err)
				}
			}
			rig.authority.err = &dispatch.Error{Status: http.StatusConflict, Code: "RUN_REPORT_CONFLICT"}
			rig.pass()
			if rig.authority.asked != 1 {
				t.Fatal("control: the daemon did not read the open launch")
			}
			settle(attempt)
			rig.observeFor(time.Hour)
			if rig.authority.asked != 1 {
				t.Fatalf("a settled launch was read %d more times", rig.authority.asked-1)
			}
			rig.authority.err = nil
			settle(dispatch.WorkflowAttempt{ID: startTaskAttempt, Current: true})
			rig.pass()
			if len(rig.sent) != 1 {
				t.Fatalf("the launch is current again, and its agent got %d notices, want one", len(rig.sent))
			}
		})
	}
}

func TestEachOpenLaunchOfARunIsToldOnItsOwn(t *testing.T) {
	t.Parallel()
	token := mustClaimToken(t, startTaskIssue, claim.RoleImplementer)
	first := startTaskLaunchRow(token, startTaskSession, startTaskGeneration)
	second := first
	second.Launch, second.BindingID = 2, "binding-2"
	rig := newTaskNoticeRig(t, givesWork, []store.SavedTaskLaunch{first, second})
	rig.authority.current = []store.SavedTaskLaunch{first, second}
	rig.pass()
	if len(rig.sent) != 2 {
		t.Fatalf("the daemon sent %d notices for two open launches, want one for each: %+v", len(rig.sent), rig.sent)
	}
	launches := map[uint64]bool{}
	for _, told := range rig.sent {
		var payload taskWaitingNotice
		if err := json.Unmarshal([]byte(told.Payload), &payload); err != nil {
			t.Fatal(err)
		}
		launches[payload.Launch] = true
	}
	if !launches[1] || !launches[2] || rig.sent[0].IdempotencyKey == rig.sent[1].IdempotencyKey {
		t.Fatalf("the two launches have no distinct notices: %+v", rig.sent)
	}
}

func TestAgentRegistrationCanWakeAnUnreadTask(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		rig := newNoticeRigOf(t)
		runs := rig.taskRuns()
		rig.authority.noText = true
		defer rig.run()()
		synctest.Wait()
		if len(rig.sent) != 0 {
			t.Fatal("a launch without text produced a notice")
		}
		rig.authority.noText = false
		c := workingClaim()
		c.Token, c.Session = rig.token, startTaskSession
		runs.registered(c)
		synctest.Wait()
		if len(rig.sent) != 1 {
			t.Fatalf("registration sent %d notices, want 1", len(rig.sent))
		}
	})
}

func TestPauseResumeCanWakeAnUnreadTask(t *testing.T) {
	t.Parallel()
	st := taskCustodyTestStore(t)
	w := &workflowRuntime{pool: st.Pool(), log: quietLogger()}
	p := &projectPause{project: "LEGION", workflow: w, log: w.log, supervisor: newIssueRig(t).sup}
	held := true
	seenHold := make(chan taskWorkHold, 2)
	rig := newTaskNoticeRig(t, func(context.Context, string) (taskWorkHold, error) {
		hold := taskWorkFree
		if held {
			hold = taskWorkPaused
		}
		seenHold <- hold
		return hold, nil
	}, nil)
	sent := make(chan notify.Message, 2)
	rig.notices.send = func(_ context.Context, message notify.Message) error { sent <- message; return nil }
	w.agentRuns = rig.taskRuns()
	defer rig.run()()
	if hold := testwait.Receive(t, "the boot to find the pause", seenHold); hold != taskWorkPaused {
		t.Fatalf("boot observed %q, want paused", hold)
	}
	held = false
	p.Resumed(t.Context(), store.Pause{ID: 1}, nil)
	msg := testwait.Receive(t, "the resumed project to notify the waiting session", sent)
	if msg.Target != startTaskSession {
		t.Fatalf("pause resume notified %q, want %q", msg.Target, startTaskSession)
	}
}

func TestCustodyReconcileCanWakeAnUnreadTask(t *testing.T) {
	t.Parallel()
	st := taskCustodyTestStore(t)
	rig := newNoticeRigOf(t)
	rig.notices.registry.Forget(rig.token)
	rig.token = mustClaimToken(t, custodyTestIssue, claim.RoleImplementer)
	rig.notices.registry.Ordered(rig.token, taskway.Run{Generation: startTaskGeneration, PodUID: "pod-8"})
	ctx := t.Context()
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "build", 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	row, err := st.ReserveTaskLaunch(ctx, claim.TaskLaunch{Issue: custodyTestIssue, Task: "build", Attempt: custodyTestAttempt, Launch: 1}, take.TeamRun, rig.token)
	if err != nil {
		t.Fatal(err)
	}
	row.Session = startTaskSession
	if err := st.RecordTaskSession(ctx, row, row.Session); err != nil {
		t.Fatal(err)
	}
	rig.notices.launches = startTaskLaunches{rows: []store.SavedTaskLaunch{row}}
	rig.authority.current = []store.SavedTaskLaunch{row}
	rig.authority.err = &dispatch.Error{Status: http.StatusConflict}
	sent := make(chan notify.Message, 1)
	rig.notices.send = func(_ context.Context, message notify.Message) error { sent <- message; return nil }
	read := make(chan struct{}, 1)
	rig.notices.authority = answeringAuthority{rig.authority, func() { read <- struct{}{} }}
	defer rig.run()()
	testwait.Receive(t, "boot to see Dispatch refuse custody", read)
	rig.authority.err = nil
	w := &workflowRuntime{bootStore: st, agentRuns: rig.taskRuns()}
	if err := w.settleTaskDeliveries(ctx, dispatch.WorkflowSnapshot{Issue: custodyTestIssue,
		Attempts: []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, Current: true}}}); err != nil {
		t.Fatal(err)
	}
	if msg := testwait.Receive(t, "the custody reconcile to notify the waiting session", sent); msg.Target != row.Session {
		t.Fatalf("the custody reconcile notified %q, want %q", msg.Target, row.Session)
	}
}

func TestReleaseEndCanWakeAnUnreadTask(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		held := taskWorkReleased
		rig := newTaskNoticeRig(t, func(context.Context, string) (taskWorkHold, error) { return held, nil }, nil)
		w := &workflowRuntime{agentRuns: rig.taskRuns()}
		defer rig.run()()
		synctest.Wait()
		if len(rig.sent) != 0 {
			t.Fatal("a held launch produced a notice")
		}
		held = taskWorkFree
		w.releaseEnded(t.Context(), true)
		synctest.Wait()
		if len(rig.sent) != 1 {
			t.Fatalf("release end sent %d notices, want 1", len(rig.sent))
		}
	})
}

func TestAnEarlierTaskEndingWakesTheOtherEligibleTask(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		token := mustClaimToken(t, startTaskIssue, claim.RoleImplementer)
		first := startTaskLaunchRow(token, startTaskSession, startTaskGeneration)
		next := first
		next.Task, next.Attempt, next.BindingID = "test", "attempt-2", "binding-2"
		rig := newTaskNoticeRig(t, givesWork, []store.SavedTaskLaunch{first, next})
		runs := rig.taskRuns()
		rig.authority.current = []store.SavedTaskLaunch{first}
		defer rig.run()()
		synctest.Wait()
		if len(rig.sent) != 1 || !strings.Contains(rig.sent[0].Text, ": build,") {
			t.Fatalf("the first task's notice = %+v", rig.sent)
		}
		rig.authority.current = []store.SavedTaskLaunch{next}
		rig.notices.refusals.settle(first.TaskLaunch, true, false)
		if err := runs.TurnEnded(t.Context(), token, "pod-8", turnEnd(startTaskGeneration, startTaskSession, "first-task", 1)); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		time.Sleep(time.Hour)
		synctest.Wait()
		if len(rig.sent) != 2 || !strings.Contains(rig.sent[1].Text, ": test,") {
			t.Fatalf("after the first task ended, notices = %+v, want one for each task", rig.sent)
		}
		t.Log("the first task's end sent one notice for the other eligible task")
	})
}

func TestAnEndedTurnDoesNotSendAnotherNoticeForAReadTask(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		rig := newNoticeRigOf(t)
		runs := rig.taskRuns()
		defer rig.run()()
		synctest.Wait()
		if len(rig.sent) != 1 {
			t.Fatalf("initial notices = %d, want 1", len(rig.sent))
		}
		rig.authority.textRead = true
		rig.wantsTask(true)
		if err := runs.TurnEnded(t.Context(), rig.token, "pod-8", turnEnd(startTaskGeneration, startTaskSession, "waiting-turn", 1)); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		time.Sleep(time.Hour)
		synctest.Wait()
		if len(rig.sent) != 1 {
			t.Fatalf("after the turn ended: %d notices including the binding notice, want 1", len(rig.sent))
		}
		t.Log("the binding delivered once and the later turn end delivered no further notice")
	})
}
