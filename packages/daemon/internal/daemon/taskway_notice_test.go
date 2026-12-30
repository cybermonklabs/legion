package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/taskway"
)

type taskNoticeRig struct {
	notices   *taskwayNotices
	token     claim.Token
	sent      []notify.Message
	authority *startTaskAuthority
	at        time.Time
}

func newTaskNoticeRig(t *testing.T, hold func(context.Context, string) (taskWorkHold, error),
	rows []store.SavedTaskLaunch,
) *taskNoticeRig {
	t.Helper()
	token, err := claim.NewToken("s1", startTaskIssue, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	registry := taskway.NewRegistry()
	registry.Ordered(token, taskway.Run{Generation: startTaskGeneration, PodUID: "pod-8"})
	rig := &taskNoticeRig{token: token, authority: &startTaskAuthority{eligible: true},
		at: time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)}
	if rows == nil {
		rows = []store.SavedTaskLaunch{startTaskLaunchRow(token, startTaskSession, startTaskGeneration)}
	}
	rig.notices = newTaskwayNotices(registry, startTaskLaunches{rows: rows}, rig.authority, hold,
		func(_ context.Context, msg notify.Message) error {
			rig.sent = append(rig.sent, msg)
			return nil
		}, "S1", func() time.Time { return rig.at }, quietLogger())
	return rig
}

func newNoticeRigOf(t *testing.T) *taskNoticeRig {
	t.Helper()
	return newTaskNoticeRig(t, givesWork, nil)
}

func (r *taskNoticeRig) pass() { r.notices.pass(context.Background()) }

func (r *taskNoticeRig) passes(d time.Duration) {
	for until := r.at.Add(d); r.at.Before(until); r.at = r.at.Add(taskNoticePace) {
		r.pass()
	}
}

func TestAnAgentIsToldOnceThatATaskWaitsAndAgainOnlyAfterTheGap(t *testing.T) {
	t.Parallel()
	rig := newNoticeRigOf(t)
	rig.pass()
	rig.pass()
	if len(rig.sent) != 1 {
		t.Fatalf("the daemon sent %d notices, want one: %+v", len(rig.sent), rig.sent)
	}
	told := rig.sent[0]
	if told.Target != startTaskSession || told.Payload == "" || !told.LiveOnly {
		t.Fatalf("the notice = %+v, want the agent's own session, a payload and no handoff", told)
	}
	if !strings.Contains(told.Text, "`dispatch start-task`") {
		t.Fatalf("the notice gives no command to read its task: %q", told.Text)
	}
	var payload taskWaitingNotice
	if err := json.Unmarshal([]byte(told.Payload), &payload); err != nil {
		t.Fatalf("the payload does not read as JSON: %v", err)
	}
	if payload.Kind != "task-waiting" || payload.Issue != startTaskIssue || payload.Attempt != startTaskAttempt ||
		payload.Launch != 1 || payload.Task != "build" {
		t.Fatalf("the payload = %+v, want the waiting task of this launch", payload)
	}

	rig.at = rig.at.Add(taskNoticeFirstRepeat - time.Second)
	rig.pass()
	if len(rig.sent) != 1 {
		t.Fatalf("the daemon said it again after %s, before the first repeat", taskNoticeFirstRepeat-time.Second)
	}
	rig.at = rig.at.Add(2 * time.Second)
	rig.pass()
	if len(rig.sent) != 2 {
		t.Fatalf("the daemon sent %d notices after the first repeat, want two", len(rig.sent))
	}
	if rig.sent[0].IdempotencyKey == rig.sent[1].IdempotencyKey {
		t.Fatalf("both notices carry the key %s, and a repeat needs a key of its own", rig.sent[0].IdempotencyKey)
	}
	rig.at = rig.at.Add(taskNoticeFirstRepeat + time.Second)
	rig.pass()
	if len(rig.sent) != 2 {
		t.Fatalf("the daemon sent %d notices, want two: the gap doubles after the first repeat", len(rig.sent))
	}
	rig.at = rig.at.Add(taskNoticeFirstRepeat)
	rig.pass()
	if len(rig.sent) != 3 {
		t.Fatalf("the daemon sent %d notices after twice the gap, want three", len(rig.sent))
	}
}

func TestAPassAsksDispatchNothingAboutALaunchWhoseNoticeIsNotDue(t *testing.T) {
	t.Parallel()
	rig := newNoticeRigOf(t)
	rig.pass()
	if rig.authority.asked != 1 || len(rig.sent) != 1 {
		t.Fatalf("the first pass asked Dispatch %d times and sent %d notices, want one of each", rig.authority.asked, len(rig.sent))
	}
	for range 5 {
		rig.at = rig.at.Add(taskNoticePace)
		rig.pass()
	}
	if rig.authority.asked != 1 {
		t.Fatalf("Dispatch was asked %d times while the next notice was still minutes away, want once", rig.authority.asked)
	}
	rig.at = rig.at.Add(taskNoticeFirstRepeat)
	rig.pass()
	if rig.authority.asked != 2 {
		t.Fatalf("Dispatch was asked %d times after the gap passed, want twice", rig.authority.asked)
	}
}

func TestDispatchIsAskedLessOftenAboutALaunchThatItRefused(t *testing.T) {
	t.Parallel()
	const passes = 120
	for name, tc := range map[string]struct {
		err         error
		least, most int
	}{
		"another session holds it": {&dispatch.Error{Status: http.StatusForbidden, Code: "RUN_REPORT_FORBIDDEN"}, 10, passes / 4},
		"its inputs are not ready": {&dispatch.Error{Status: http.StatusConflict, Code: "RUN_REPORT_STALE"}, 10, passes / 4},
		"it does not exist yet":    {&dispatch.Error{Status: http.StatusNotFound, Code: "RUN_NOT_FOUND"}, 10, passes / 4},
		"Dispatch does not answer": {errors.New("connection refused"), passes, passes},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newNoticeRigOf(t)
			rig.authority.err = tc.err
			for range passes {
				rig.pass()
				rig.at = rig.at.Add(taskNoticePace)
			}
			if asked := rig.authority.asked; asked < tc.least || asked > tc.most {
				t.Fatalf("Dispatch was asked %d times in %d passes, want %d to %d", asked, passes, tc.least, tc.most)
			}
			rig.authority.err = nil
			rig.at = rig.at.Add(30 * time.Second)
			rig.pass()
			if len(rig.sent) != 1 {
				t.Fatalf("the agent got %d notices half a minute after Dispatch took its launch, want one", len(rig.sent))
			}
		})
	}
}

func TestTurnsThatEndSoonAfterEachOtherDoNotHoldTheFirstNoticeBack(t *testing.T) {
	t.Parallel()
	rig := newNoticeRigOf(t)
	rig.authority.err = &dispatch.Error{Status: http.StatusConflict, Code: "RUN_REPORT_STALE"}
	rig.pass()
	rig.authority.err = nil
	for range 3 {
		rig.at = rig.at.Add(20 * time.Second)
		rig.notices.shorten(rig.token)
		rig.pass()
	}
	if len(rig.sent) != 1 {
		t.Fatalf("a turn ended every 20 seconds, and the agent got %d notices of its task in a minute, want one", len(rig.sent))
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
	rig.authority.textRead = false
	rig.notices.shorten(rig.token)
	rig.at = rig.at.Add(10 * time.Minute)
	rig.pass()
	if len(rig.sent) != 0 || rig.authority.asked != 1 {
		t.Fatalf("after Dispatch said the text was read the daemon asked %d times and sent %+v, want one ask and nothing sent",
			rig.authority.asked, rig.sent)
	}
}

func TestAnAgentThatReadItsTaskGetsTheMessageThatARefusalPromised(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		failures, lost, again, want int
		asks                        bool
	}{
		"at once":                      {want: 1},
		"after a send that failed":     {want: 1, failures: 1},
		"once when an answer got lost": {want: 1, lost: 1},
		"again when it was refused again before the send had its answer": {want: 2, again: 1},
		"not when it asked again by itself":                              {asks: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newNoticeRigOf(t)
			row := startTaskLaunchRow(rig.token, startTaskSession, startTaskGeneration)
			agent := newStartTaskRig(t, workingClaim(), true, startTaskLaunches{rows: []store.SavedTaskLaunch{row}}, rig.authority)
			rig.notices.refusals = agent.runs.refusals
			refuses := func() {
				rig.authority.err = &dispatch.Error{Status: http.StatusForbidden, Code: "RUN_REPORT_FORBIDDEN"}
				if answer := agent.ask(t, startTaskGeneration, startTaskSession); answer.State != shimwire.StartTaskWait {
					t.Fatalf("got the answer %+v, want wait", answer)
				}
			}
			delivered := map[string]bool{}
			rig.notices.send = func(_ context.Context, message notify.Message) error {
				if tc.failures--; tc.failures >= 0 {
					return errors.New("the session is not live")
				}
				delivered[message.IdempotencyKey] = true
				if tc.again--; tc.again >= 0 {
					refuses()
					rig.authority.err = nil
				}
				if tc.lost--; tc.lost >= 0 {
					return errors.New("the connection broke before the answer")
				}
				return nil
			}
			rig.authority.textRead = true
			rig.passes(time.Minute)
			refuses()
			rig.passes(10 * time.Minute)
			if len(delivered) != 0 {
				t.Fatalf("Dispatch still refuses the launch, and the agent was told %d times that its task waits", len(delivered))
			}
			rig.authority.err = nil
			if tc.asks {
				if answer := agent.ask(t, startTaskGeneration, startTaskSession); answer.State != shimwire.StartTaskMayStart {
					t.Fatalf("got the answer %+v, want may-start", answer)
				}
			}
			rig.passes(30 * time.Minute)
			if len(delivered) != tc.want {
				t.Fatalf("Dispatch takes the launch again, and the agent got %d messages, want %d", len(delivered), tc.want)
			}
		})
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
	row := startTaskLaunchRow(rig.token, startTaskSession, startTaskGeneration)
	agent := newStartTaskRig(t, workingClaim(), true, startTaskLaunches{rows: []store.SavedTaskLaunch{row}}, rig.authority)
	rig.notices.refusals = agent.runs.refusals
	rig.authority.textRead = true
	rig.authority.err = &dispatch.Error{Status: http.StatusForbidden, Code: "RUN_REPORT_FORBIDDEN"}
	agent.ask(t, startTaskGeneration, startTaskSession)
	rig.authority.err = nil
	rig.notices.authority = answeringAuthority{rig.authority, func() {
		if answer := agent.ask(t, startTaskGeneration, startTaskSession); answer.State != shimwire.StartTaskMayStart {
			t.Errorf("got the answer %+v, want may-start", answer)
		}
	}}
	rig.passes(10 * time.Minute)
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
		for seen, passed := range map[string]time.Duration{"the daemon saw that it was read": time.Minute, "it was read a moment ago": 0} {
			t.Run(name+", and "+seen, func(t *testing.T) {
				t.Parallel()
				rig := newNoticeRigOf(t)
				row := startTaskLaunchRow(rig.token, startTaskSession, startTaskGeneration)
				agent := newStartTaskRig(t, workingClaim(), true, startTaskLaunches{rows: []store.SavedTaskLaunch{row}}, rig.authority)
				w := &workflowRuntime{outbox: &outbox{supervisor: newIssueRig(t).sup}}
				agent.runs.refusals, rig.notices.refusals = &w.custodyRefusals, &w.custodyRefusals
				settle := func(attempt dispatch.WorkflowAttempt) {
					if err := w.settleTaskDelivery(t.Context(), dispatch.WorkflowSnapshot{Issue: startTaskIssue,
						Attempts: []dispatch.WorkflowAttempt{attempt}}, row); err != nil {
						t.Fatal(err)
					}
				}
				rig.pass()
				rig.authority.textRead = true
				rig.passes(passed)
				rig.authority.err = &dispatch.Error{Status: http.StatusForbidden, Code: "RUN_REPORT_FORBIDDEN"}
				agent.ask(t, startTaskGeneration, startTaskSession)
				rig.authority.err = &dispatch.Error{Status: http.StatusConflict, Code: "RUN_REPORT_CONFLICT"}
				asked, told := rig.authority.asked, len(rig.sent)
				rig.passes(10 * time.Minute)
				if rig.authority.asked == asked {
					t.Fatal("Dispatch may take the launch again, and the daemon asked no more")
				}
				settle(attempt)
				asked = rig.authority.asked
				rig.passes(time.Hour)
				if again := rig.authority.asked - asked; again != 0 {
					t.Fatalf("the launch is over, and Dispatch was asked %d times about it in an hour", again)
				}
				rig.authority.err = nil
				settle(dispatch.WorkflowAttempt{ID: startTaskAttempt, Current: true})
				rig.passes(time.Minute)
				if got := len(rig.sent) - told; got != 1 {
					t.Fatalf("the launch is current again, and the agent got %d of the messages that it was promised, want one", got)
				}
			})
		}
	}
}

func TestEachOpenLaunchOfARunIsToldOnItsOwn(t *testing.T) {
	t.Parallel()
	token, err := claim.NewToken("s1", startTaskIssue, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	first := startTaskLaunchRow(token, startTaskSession, startTaskGeneration)
	second := first
	second.Launch, second.BindingID = 2, "binding-2"
	rig := newTaskNoticeRig(t, givesWork, []store.SavedTaskLaunch{first, second})
	rig.authority.current = []store.SavedTaskLaunch{first, second}
	rig.pass()
	if len(rig.sent) != 2 {
		t.Fatalf("the daemon sent %d notices for two open launches, want one for each: %+v", len(rig.sent), rig.sent)
	}
	rig.at = rig.at.Add(taskNoticePace)
	rig.pass()
	if len(rig.sent) != 2 {
		t.Fatalf("the daemon sent %d notices in the first half minute, want two: one for each launch", len(rig.sent))
	}
	launches := map[uint64]bool{}
	for _, told := range rig.sent {
		var payload taskWaitingNotice
		if err := json.Unmarshal([]byte(told.Payload), &payload); err != nil {
			t.Fatalf("the payload does not read as JSON: %v", err)
		}
		launches[payload.Launch] = true
	}
	if !launches[1] || !launches[2] {
		t.Fatalf("the notices name the launches %v, want 1 and 2", launches)
	}
}

func TestNoNoticeGoesOutWhileTheIssuesWorkIsHeld(t *testing.T) {
	t.Parallel()
	paused := func(context.Context, string) (taskWorkHold, error) { return taskWorkPaused, nil }
	rig := newTaskNoticeRig(t, paused, nil)
	rig.pass()
	if len(rig.sent) != 0 {
		t.Fatalf("the daemon told an agent of a task while the project is paused: %+v", rig.sent)
	}
}

func TestTheEndOfATurnBringsTheNextNoticeForward(t *testing.T) {
	t.Parallel()
	rig := newNoticeRigOf(t)
	rig.pass()
	rig.at = rig.at.Add(2 * taskNoticeFirstRepeat)
	rig.pass()
	rig.at = rig.at.Add(2 * taskNoticeFirstRepeat)
	rig.pass()
	if len(rig.sent) != 3 {
		t.Fatalf("the daemon sent %d notices, want three before the turn ended", len(rig.sent))
	}
	rig.at = rig.at.Add(taskNoticeFirstRepeat)
	rig.pass()
	if len(rig.sent) != 3 {
		t.Fatalf("the daemon sent %d notices after half a minute, want three: the gap is two minutes by now", len(rig.sent))
	}
	rig.notices.shorten(rig.token)
	rig.at = rig.at.Add(taskNoticeFirstRepeat)
	rig.pass()
	if len(rig.sent) != 4 {
		t.Fatalf("the daemon sent %d notices, want four: a turn that ended brings the next one forward", len(rig.sent))
	}
}
