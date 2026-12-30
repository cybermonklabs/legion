package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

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

func TestDispatchIsAskedEverMoreRarelyAboutALaunchThatItRefused(t *testing.T) {
	t.Parallel()
	for name, refused := range map[string]*dispatch.Error{
		"another session holds it": {Status: http.StatusForbidden, Code: "RUN_REPORT_FORBIDDEN"},
		"it is not current":        {Status: http.StatusConflict, Code: "TASK_LAUNCH_NOT_CURRENT"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newNoticeRigOf(t)
			rig.authority.err = refused
			for end := rig.at.Add(10 * time.Minute); rig.at.Before(end); rig.at = rig.at.Add(taskNoticePace) {
				rig.pass()
			}
			if rig.authority.asked < 2 || rig.authority.asked > 6 {
				t.Fatalf("Dispatch was asked %d times in ten minutes, want the gaps of a notice", rig.authority.asked)
			}

			rig.authority.err = nil
			rig.notices.shorten(rig.token)
			rig.at = rig.at.Add(taskNoticeFirstRepeat)
			rig.pass()
			if len(rig.sent) != 1 {
				t.Fatalf("the agent got %d notices half a minute after its turn ended, want one: Dispatch takes the launch again", len(rig.sent))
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
	rig.notices.shorten(rig.token)
	rig.at = rig.at.Add(10 * time.Minute)
	rig.pass()
	if len(rig.sent) != 0 || rig.authority.asked != 1 {
		t.Fatalf("after Dispatch said the text was read the daemon asked %d times and sent %+v, want one ask and nothing sent",
			rig.authority.asked, rig.sent)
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
