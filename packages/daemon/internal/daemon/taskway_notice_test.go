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
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/taskway"
)

type taskNoticeRig struct {
	notices   *taskwayNotices
	token     claim.Token
	sent      []notify.Message
	authority *startTaskAuthority
	at        time.Time
	told      []string
	early     int
	workflow  *workflowRuntime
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
	rig.notices = newTaskwayNotices(registry.Runs, startTaskLaunches{rows: rows}, rig.authority, hold, nobodyWaits,
		func(_ context.Context, msg notify.Message) error {
			rig.sent = append(rig.sent, msg)
			return nil
		}, "S1", func() time.Time { return rig.at }, quietLogger())
	return rig
}

func nobodyWaits(context.Context, []store.SavedTaskLaunch) (bool, error) { return false, nil }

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

func TestAnAgentIsToldOnceThatATaskWaits(t *testing.T) {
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
	if !strings.Contains(told.Text, "`dispatch task start`") {
		t.Fatalf("the notice gives no command to start its task: %q", told.Text)
	}
	var payload taskWaitingNotice
	if err := json.Unmarshal([]byte(told.Payload), &payload); err != nil {
		t.Fatalf("the payload does not read as JSON: %v", err)
	}
	if payload.Kind != "task-waiting" || payload.Issue != startTaskIssue || payload.Attempt != startTaskAttempt ||
		payload.Launch != 1 || payload.Task != "build" {
		t.Fatalf("the payload = %+v, want the waiting task of this launch", payload)
	}

	rig.passes(6 * time.Hour)
	if len(rig.sent) != 1 || rig.authority.asked != 1 {
		t.Fatalf("in six hours the daemon sent %d notices of one launch and asked Dispatch %d times, want one of each", len(rig.sent), rig.authority.asked)
	}
}

func TestAnAgentHearsOfItsTaskOnlyOnceItsConversationIsOpen(t *testing.T) {
	t.Parallel()
	rig := newNoticeRigOf(t)
	registry, runs := taskway.NewRegistry(), newTaskwayRuns()
	registry.Ordered(rig.token, taskway.Run{Generation: startTaskGeneration, PodUID: "pod-8"})
	runs.serve(taskway.NewAgents(), registry, func(claim.Token, supervise.Event) bool { return true }, &endRecorder{}, time.Now, quietLogger())
	rig.notices.runs = runs.openRuns
	agent := &shimwire.LauncherAgent{Session: startTaskSession, Conversation: startTaskSession, Turn: "turn-2"}
	for _, said := range []struct {
		what    string
		child   *shimwire.LauncherChild
		notices int
	}{
		{"the launcher has said nothing", nil, 0},
		{"the process before had its conversation open", &shimwire.LauncherChild{Generation: startTaskGeneration - 1, Agent: agent}, 0},
		{"the program runs and its conversation is not open", &shimwire.LauncherChild{Generation: startTaskGeneration}, 0},
		{"the launcher goes on with the interrupted turn", &shimwire.LauncherChild{Generation: startTaskGeneration, Agent: agent}, 1},
	} {
		if said.child != nil {
			runs.AgentStateTold(rig.token, "pod-8", 1, *said.child)
		}
		rig.passes(time.Minute)
		if len(rig.sent) != said.notices {
			t.Fatalf("when %s, the agent had %d notices, want %d: %+v", said.what, len(rig.sent), said.notices, rig.sent)
		}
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

func TestATaskTheWorkerAlreadyReadIsSaidNoMore(t *testing.T) {
	t.Parallel()
	rig := newNoticeRigOf(t)
	rig.authority.textRead = true
	rig.pass()
	if len(rig.sent) != 0 {
		t.Fatalf("the daemon told the agent of a task it read: %+v", rig.sent)
	}
	rig.authority.textRead = false
	rig.notices.resumed()
	rig.notices.reached(startTaskSession, rig.at)
	rig.at = rig.at.Add(10 * time.Minute)
	rig.pass()
	if len(rig.sent) != 0 || rig.authority.asked != 1 {
		t.Fatalf("after Dispatch said the text was read the daemon asked %d times and sent %+v, want one ask and nothing sent",
			rig.authority.asked, rig.sent)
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
		t.Fatalf("the daemon sent %d notices, want two: one for each launch", len(rig.sent))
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
