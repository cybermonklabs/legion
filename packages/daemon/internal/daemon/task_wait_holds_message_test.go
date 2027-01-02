package daemon

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
)

const waitingAssignmentText = "Read the build report and verify the release."

// waitingAgentRig is an agent that waits in the task it read, and then gets the launch of another task.
type waitingAgentRig struct {
	*liveWaitRig
	other   store.SavedTaskLaunch
	notices *taskwayNotices
	told    []notify.Message
	read    bool
	unread  bool
	texts   int
	asked   func(times int)
}

func newWaitingAgentRig(t *testing.T) *waitingAgentRig {
	t.Helper()
	r := &waitingAgentRig{liveWaitRig: newLiveWaitRig(t)}
	launch := claim.TaskLaunch{Issue: custodyTestIssue, Task: "review", Attempt: "6f2b0c5e-7a44-4f0e-8a51-3d5b1c9e7f10", Launch: 1}
	other, err := r.st.ReserveRunningTaskLaunch(r.ctx, launch, r.team, r.second.Claim, r.second.ProcessGeneration)
	if err == nil {
		err = r.st.RecordTaskSession(r.ctx, other, r.board.proof.Session)
	}
	if err != nil {
		t.Fatalf("give the agent the launch of another task: %v", err)
	}
	r.other = other
	r.startsNotices()
	return r
}

func (r *waitingAgentRig) startsNotices() {
	_, registry, _ := r.runs.held()
	r.notices = newTaskwayNotices(registry, r.st, r, givesWork, r.w.declaredWaitStands,
		func(_ context.Context, m notify.Message) error {
			r.told = append(r.told, m)
			return nil
		}, "LEGION", r.w.now, quietLogger())
}

// TaskLaunchText says that the agent read the text of each task but the other one, or of none when unread is set.
func (r *waitingAgentRig) TaskLaunchText(_ context.Context, launch claim.TaskLaunch, _ string, _ claim.TaskLaunchProof) (dispatch.TaskLaunchWord, error) {
	if r.texts++; r.asked != nil {
		r.asked(r.texts)
	}
	text := &report.SavedTaskText{BoundAt: &r.now, Text: waitingAssignmentText}
	if !r.unread && (launch != r.other.TaskLaunch || r.read) {
		text.ReadAt = &r.now
	}
	return dispatch.TaskLaunchWord{Eligible: true, TaskText: text}, nil
}

func (r *waitingAgentRig) looks(d time.Duration) {
	for until := r.now.Add(d); r.now.Before(until); r.now = r.now.Add(taskNoticePace) {
		r.notices.pass(r.ctx)
	}
}

// wantTold gives the daemon a minute to tell the agent of the other task, lets the agent read it, and looks for an hour more.
func (r *waitingAgentRig) wantTold() {
	r.t.Helper()
	for until := r.now.Add(time.Minute); len(r.told) == 0 && r.now.Before(until); r.now = r.now.Add(taskNoticePace) {
		r.notices.pass(r.ctx)
	}
	r.read = true
	r.looks(time.Hour)
	if len(r.told) != 1 || r.told[0].Target != r.board.proof.Session || !strings.Contains(r.told[0].Text, ": review, attempt ") {
		r.t.Errorf("the agent got the messages %+v, want one about the other task", r.told)
	}
}

func TestTheMessageAboutATaskGoesOutWhenTheWaitOfItsAgentEnds(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		ends func(*waitingAgentRig)
		want report.WaitEndReason
	}{
		"its time came": {want: report.WaitEndDeadline, ends: func(r *waitingAgentRig) {
			r.now = r.now.Add(time.Hour)
		}},
		"a later turn began": {want: report.WaitEndInterrupted, ends: func(r *waitingAgentRig) {
			r.runsTurn("turn-2")
		}},
		"delivery reaches the waiting session before the next turn": {want: report.WaitEndInterrupted, ends: func(r *waitingAgentRig) {
			r.w.taskNotices.Store(r.notices)
			if _, err := intake.ApplyFact(r.ctx, r.st.Pool(), "listener", "delivery-ready", intake.ListenerWake{
				Kind: intake.ListenerWakeReady, Session: r.board.proof.Session, At: r.now,
			}, noticeEvents{r.w}); err != nil {
				r.t.Fatal(err)
			}
			r.passes(1)
			r.wantEnded("after delivery, before the next turn")
			if len(r.told) != 0 || len(r.sent) != 0 {
				r.t.Fatalf("while the wait stands, task notices = %v, deadline notices = %v, want none", r.told, r.sent)
			}
			r.runsTurn("turn-2")
		}},
		"its time came while the daemon was down": {want: report.WaitEndDeadline, ends: func(r *waitingAgentRig) {
			r.now = r.now.Add(time.Hour)
			r.restarts()
			r.startsNotices()
		}},
		"a later turn began and ended while the daemon was down": {want: report.WaitEndInterrupted, ends: func(r *waitingAgentRig) {
			r.restarts()
			r.startsNotices()
			r.ends(2, shimwire.LauncherTurnEnd{Turn: "turn-2"})
			r.rests()
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newWaitingAgentRig(t)
			r.declared()
			r.passes(1)
			r.looks(20 * time.Minute)
			if len(r.told) != 0 {
				t.Fatalf("while the agent waits it got %+v, want no message", r.told)
			}
			c.ends(r)
			r.passes(1)
			r.wantEnded("then", c.want)
			r.wantTold()
			r.passes(2)
			r.wantEnded("after the original deadline", c.want)
			deadlineNotices := 0
			if c.want == report.WaitEndDeadline {
				deadlineNotices = 1
			}
			if len(r.sent) != deadlineNotices {
				t.Fatalf("got %d deadline notices, want %d", len(r.sent), deadlineNotices)
			}
		})
	}
}

func TestAnUnreadAssignmentGoesOutDuringTheTurnAndDoesNotGoOutAgain(t *testing.T) {
	t.Parallel()
	r := newWaitingAgentRig(t)
	r.declared()
	r.notices.pass(r.ctx)
	if len(r.told) != 0 {
		t.Fatalf("the daemon sent %+v during the wait", r.told)
	}
	r.runsTurn("turn-2")
	r.passes(1)
	r.wantEnded("the second turn began", report.WaitEndInterrupted)
	r.notices.pass(r.ctx)
	if len(r.told) != 1 || r.told[0].Target != r.board.proof.Session ||
		!strings.Contains(r.told[0].Text, ": review, attempt ") {
		t.Fatalf("during the second turn the daemon sent %+v, want one notice of the new assignment to the bound session", r.told)
	}
	if strings.Contains(r.told[0].Text, waitingAssignmentText) || strings.Contains(r.told[0].Payload, waitingAssignmentText) {
		t.Fatalf("the task notice includes the assignment text: %+v", r.told[0])
	}

	r.looks(10 * time.Minute)
	r.ends(2, shimwire.LauncherTurnEnd{Turn: "turn-2"})
	r.rests()
	r.looks(10 * time.Minute)
	if len(r.told) != 1 {
		t.Fatalf("the daemon sent %d notices while the assignment stayed unread across the turn end, want one", len(r.told))
	}
	r.wantEnded("after the second turn ended", report.WaitEndInterrupted)
}

func TestOnlyTheWaitOfTheAgentItselfHoldsTheMessageAboutItsTask(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*waitingAgentRig){
		"nobody waits": func(r *waitingAgentRig) { r.snapshot.People = nil },
		"another agent of the issue waits": func(r *waitingAgentRig) {
			held := r.snapshot.People.Waits[0].TaskWait
			held.Attempt, held.Task, held.Session = "0d7c1b0a-52f3-4f0c-9b61-2f6f4c1d8e21", "test", "another-session"
		},
		"its wait has ended": func(r *waitingAgentRig) {
			held := r.snapshot.People.Waits[0].TaskWait
			held.Current, held.EndedAt = false, &r.now
		},
		"Dispatch no longer has the issue": func(r *waitingAgentRig) {
			r.w.dispatch = &unreadWaits{deadWaitDispatch: r.board, err: &dispatch.Error{Status: 404, Code: "ISSUE_NOT_FOUND"}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newWaitingAgentRig(t)
			change(r)
			r.notices.pass(r.ctx)
			if len(r.told) != 1 {
				t.Errorf("the agent got %d messages at the first look, want one", len(r.told))
			}
		})
	}
}

func TestTheMessageAboutATaskIsHeldWhileTheWaitsCannotBeRead(t *testing.T) {
	t.Parallel()
	r := newWaitingAgentRig(t)
	r.snapshot.People = nil
	unread := &unreadWaits{deadWaitDispatch: r.board, err: errors.New("Dispatch returned 503")}
	r.w.dispatch = unread
	r.looks(time.Minute)
	if len(r.told) != 0 {
		t.Fatalf("while Dispatch is away the agent got %+v, want no message", r.told)
	}
	unread.err = nil
	r.wantTold()
}

func TestTheWaitsOfAnAgentAreReadOnceInHalfAMinuteForAllItsHeldMessages(t *testing.T) {
	t.Parallel()
	for name, err := range map[string]error{"while it waits": nil, "while Dispatch is away": errors.New("Dispatch returned 503")} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newWaitingAgentRig(t)
			r.unread = true
			counted := &unreadWaits{deadWaitDispatch: r.board, err: err}
			r.w.dispatch = counted
			r.looks(10 * time.Minute)
			if len(r.told) != 0 || counted.reads != 20 {
				t.Errorf("in ten minutes the daemon read the waits %d times for two held messages and sent %d, want 20 reads and none", counted.reads, len(r.told))
			}
		})
	}
}

func TestAWaitThatBeginsWhileTheDaemonAsksForTheTextsHoldsEachMessage(t *testing.T) {
	t.Parallel()
	r := newWaitingAgentRig(t)
	r.unread = true
	people := r.snapshot.People
	r.snapshot.People = nil
	r.asked = func(times int) {
		if times == 2 {
			r.snapshot.People = people
		}
	}
	r.looks(time.Minute)
	if len(r.told) != 0 {
		t.Errorf("the agent waits since the daemon asked for the second text, and it got %+v, want no message", r.told)
	}
}

func TestTheWaitInATaskOfAnotherIssueHoldsTheMessageToo(t *testing.T) {
	t.Parallel()
	r := newWaitingAgentRig(t)
	const elsewhere = "OTHER-1"
	waits, held := r.snapshot, r.snapshot.People.Waits[0].TaskWait
	launches := []store.SavedTaskLaunch{r.other, {Session: held.Session,
		TaskLaunch: claim.TaskLaunch{Issue: elsewhere, Task: held.Task, Attempt: held.Attempt, Launch: held.Launch}}}
	away := errors.New("Dispatch returned 503")
	for name, c := range map[string]struct {
		issues map[string]dispatch.WorkflowSnapshot
		errs   map[string]error
		want   bool
		err    error
	}{
		"the other issue has the wait": {issues: map[string]dispatch.WorkflowSnapshot{elsewhere: waits}, want: true},
		"the team's issue is gone": {issues: map[string]dispatch.WorkflowSnapshot{elsewhere: waits},
			errs: map[string]error{custodyTestIssue: &dispatch.Error{Status: 404, Code: "ISSUE_NOT_FOUND"}}, want: true},
		"the other issue cannot be read":                             {errs: map[string]error{elsewhere: away}, err: away},
		"the wait is in a task of the same name on the team's issue": {issues: map[string]dispatch.WorkflowSnapshot{custodyTestIssue: waits}},
	} {
		r.w.dispatch = &waitsByIssue{deadWaitDispatch: r.board, issues: c.issues, errs: c.errs}
		if stands, err := r.w.declaredWaitStands(r.ctx, launches); stands != c.want || !errors.Is(err, c.err) {
			t.Errorf("%s: a wait of the agent stands %t, %v; want %t, %v", name, stands, err, c.want, c.err)
		}
	}
}

func TestTheRoleOfATaskComesFromItsAttempt(t *testing.T) {
	t.Parallel()
	r := newWaitingAgentRig(t)
	const issue = "OTHER-1"
	snapshot := dispatch.WorkflowSnapshot{Attempts: []dispatch.WorkflowAttempt{
		{ID: "a-1", Definition: dispatch.WorkflowTask{Role: "implementer"}}, {ID: "a-2", Definition: dispatch.WorkflowTask{Role: "acceptance"}}}}
	away := errors.New("Dispatch returned 503")
	for name, c := range map[string]struct {
		attempt string
		err     error
		want    string
		fails   bool
	}{
		"its attempt is there":     {attempt: "a-2", want: "acceptance"},
		"its attempt is gone":      {attempt: "a-3"},
		"the issue is gone":        {attempt: "a-2", err: &dispatch.Error{Status: 404, Code: "ISSUE_NOT_FOUND"}},
		"Dispatch does not answer": {attempt: "a-2", err: away, fails: true},
	} {
		r.w.dispatch = &waitsByIssue{deadWaitDispatch: r.board, issues: map[string]dispatch.WorkflowSnapshot{issue: snapshot}, errs: map[string]error{issue: c.err}}
		role, err := r.w.taskRole(r.ctx, store.SavedTaskLaunch{TaskLaunch: claim.TaskLaunch{Issue: issue, Task: "accept", Attempt: c.attempt, Launch: 1}})
		if role != c.want || (err != nil) != c.fails || c.fails && !errors.Is(err, away) {
			t.Errorf("%s: the role is %q, %v; want %q and an error: %t", name, role, err, c.want, c.fails)
		}
	}
}

type waitsByIssue struct {
	*deadWaitDispatch
	issues map[string]dispatch.WorkflowSnapshot
	errs   map[string]error
}

func (d *waitsByIssue) WorkflowSnapshot(_ context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	return d.issues[issue], d.errs[issue]
}

type unreadWaits struct {
	*deadWaitDispatch
	err   error
	reads int
}

func (d *unreadWaits) WorkflowSnapshot(ctx context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	d.reads++
	if d.err != nil {
		return dispatch.WorkflowSnapshot{}, d.err
	}
	return d.deadWaitDispatch.WorkflowSnapshot(ctx, issue)
}
