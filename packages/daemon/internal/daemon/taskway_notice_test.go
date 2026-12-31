package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/taskway"
)

type taskNoticeRig struct {
	notices   *taskwayNotices
	token     claim.Token
	sent      []notify.Message
	sendFails error
	authority *startTaskAuthority
	at        time.Time
	told      []string
	early     int
	workflow  *workflowRuntime

	generation uint64
	ends       *endRecorder
	away       bool
	endFails   error
	board      dispatch.WorkflowSnapshot
	unread     error
	snapshots  int
	architect  map[string]string
	unkept     error
}

func newTaskNoticeRig(t *testing.T, hold func(context.Context, string) (taskWorkHold, error),
	rows []store.SavedTaskLaunch,
) *taskNoticeRig {
	t.Helper()
	token, err := claim.NewToken("s1", startTaskIssue, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	rig := &taskNoticeRig{token: token, authority: &startTaskAuthority{eligible: true},
		at: time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC), generation: startTaskGeneration, ends: &endRecorder{taken: map[string]bool{}},
		architect: map[string]string{}}
	if rows == nil {
		rows = []store.SavedTaskLaunch{startTaskLaunchRow(token, startTaskSession, startTaskGeneration)}
	}
	rig.board = dispatch.WorkflowSnapshot{Issue: startTaskIssue, Open: true, People: &dispatch.WorkflowPeople{}}
	for _, row := range rows {
		rig.board.Attempts = append(rig.board.Attempts, dispatch.WorkflowAttempt{ID: row.Attempt, TaskKey: row.Task, TeamRun: row.TeamRun,
			Current: true, Launches: []dispatch.WorkflowLaunch{{Number: row.Launch, Session: row.Session}}})
	}
	rig.newDaemon(startTaskLaunches{rows: rows}, hold)
	return rig
}

func (r *taskNoticeRig) newDaemon(launches taskwayLaunchReader, hold func(context.Context, string) (taskWorkHold, error)) {
	registry, agents := taskway.NewRegistry(), taskway.NewAgents()
	registry.Ordered(r.token, taskway.Run{Generation: r.generation, PodUID: "pod-8"})
	r.notices = newTaskwayNotices(registry, agents, launches, r.authority, hold,
		func(_ context.Context, msg notify.Message) error {
			if r.sendFails == nil {
				r.sent = append(r.sent, msg)
			}
			return r.sendFails
		}, idleAgents{
			connection: func(token claim.Token) (uint64, bool) {
				state, _ := agents.State(token)
				return state.Connection, !r.away
			},
			ends: r.ends,
			snapshot: func(context.Context, string) (dispatch.WorkflowSnapshot, error) {
				r.snapshots++
				return r.board, r.unread
			},
			endWait: r.endWait,
			tellArchitect: func(_ context.Context, _, key, reason string) error {
				if _, told := r.architect[key]; !told {
					r.architect[key] = reason
				}
				return nil
			},
			tellOfModel: func(_ context.Context, issue string, role claim.Role, key, reason string) error {
				if r.unkept != nil {
					return r.unkept
				}
				r.architect[fmt.Sprintf("model/%s/%s/%s", issue, role, key)] = reason
				return nil
			},
		}, "S1", func() time.Time { return r.at }, quietLogger())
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

type answeringAuthority struct {
	*startTaskAuthority
	answered func()
}

func (a answeringAuthority) TaskLaunchText(ctx context.Context, launch claim.TaskLaunch, session string, proof claim.TaskLaunchProof) (dispatch.TaskLaunchWord, error) {
	defer a.answered()
	return a.startTaskAuthority.TaskLaunchText(ctx, launch, session, proof)
}

func TestAnAgentThatBeginsATurnWhileTheDaemonAsksDispatchIsNotIdle(t *testing.T) {
	t.Parallel()
	rig := newNoticeRigOf(t)
	rig.authority.textRead = true
	rig.endsTurn("turn-1", nil)
	rig.passes(idleBeforeQuestion)
	rig.notices.authority = answeringAuthority{rig.authority, func() { rig.beginsTurn("turn-2") }}
	rig.passes(10 * time.Minute)
	if len(rig.sent) != 0 || len(rig.ends.asked) != 0 {
		t.Fatalf("the agent is in a turn, and it was asked for its report: %+v", rig.sent)
	}
	rig.notices.authority = rig.authority
	rig.endsTurn("turn-2", nil)
	rig.passes(time.Minute)
	if len(rig.sent) != 1 {
		t.Fatalf("the turn ended, and the agent got %d messages, want one", len(rig.sent))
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
				if err := w.settleTaskDelivery(t.Context(), dispatch.WorkflowSnapshot{Issue: startTaskIssue,
					Attempts: []dispatch.WorkflowAttempt{attempt}}, row); err != nil {
					t.Fatal(err)
				}
			}
			rig.authority.textRead = true
			rig.passes(time.Minute)
			rig.endsTurn("turn-1", nil)
			rig.authority.err = &dispatch.Error{Status: http.StatusConflict, Code: "RUN_REPORT_CONFLICT"}
			asked := rig.authority.asked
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
			rig.pass()
			if len(rig.sent) != 1 {
				t.Fatalf("the launch is current again, and its agent got %d messages, want one", len(rig.sent))
			}
		})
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
