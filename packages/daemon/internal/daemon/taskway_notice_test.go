package daemon

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/taskway"
)

type noticeRig struct {
	notices   *taskwayNotices
	token     claim.Token
	sent      []notify.Message
	authority *startTaskAuthority
	at        time.Time
}

func newNoticeRig(t *testing.T, hold func(context.Context, string) (taskWorkHold, error)) *noticeRig {
	t.Helper()
	token, err := claim.NewToken("s1", startTaskIssue, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	registry := taskway.NewRegistry()
	registry.Ordered(token, taskway.Run{Generation: startTaskGeneration, PodUID: "pod-8"})
	rig := &noticeRig{token: token, authority: &startTaskAuthority{eligible: true},
		at: time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC)}
	launches := startTaskLaunches{rows: []store.SavedTaskLaunch{startTaskLaunchRow(token, startTaskSession, startTaskGeneration)}}
	rig.notices = newTaskwayNotices(registry, launches, rig.authority, hold,
		func(_ context.Context, msg notify.Message) error {
			rig.sent = append(rig.sent, msg)
			return nil
		}, "S1", func() time.Time { return rig.at }, quietLogger())
	return rig
}

func (r *noticeRig) pass() { r.notices.pass(context.Background()) }

func TestAnAgentIsToldOnceThatATaskWaitsAndAgainOnlyAfterTheGap(t *testing.T) {
	t.Parallel()
	rig := newNoticeRig(t, givesWork)
	rig.pass()
	rig.pass()
	if len(rig.sent) != 1 {
		t.Fatalf("the daemon sent %d notices, want one: %+v", len(rig.sent), rig.sent)
	}
	told := rig.sent[0]
	if told.Target != startTaskSession || told.Payload == "" || !told.LiveOnly {
		t.Fatalf("the notice = %+v, want the agent's own session, a payload and no handoff", told)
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

func TestATaskTheWorkerAlreadyReadIsSaidNoMore(t *testing.T) {
	t.Parallel()
	rig := newNoticeRig(t, givesWork)
	rig.authority.textRead = true
	rig.pass()
	if len(rig.sent) != 0 {
		t.Fatalf("the daemon told the agent of a task it read: %+v", rig.sent)
	}
	rig.authority.textRead = false
	rig.pass()
	if len(rig.sent) != 1 {
		t.Fatalf("the daemon sent %d notices for an unread task, want one", len(rig.sent))
	}
}

func TestNoNoticeGoesOutWhileTheIssuesWorkIsHeld(t *testing.T) {
	t.Parallel()
	paused := func(context.Context, string) (taskWorkHold, error) { return taskWorkPaused, nil }
	rig := newNoticeRig(t, paused)
	rig.pass()
	if len(rig.sent) != 0 {
		t.Fatalf("the daemon told an agent of a task while the project is paused: %+v", rig.sent)
	}
}

func TestTheEndOfATurnBringsTheNextNoticeForward(t *testing.T) {
	t.Parallel()
	rig := newNoticeRig(t, givesWork)
	rig.pass()
	rig.at = rig.at.Add(2 * taskNoticeFirstRepeat)
	rig.pass()
	rig.at = rig.at.Add(2 * taskNoticeFirstRepeat)
	rig.pass()
	if len(rig.sent) != 2 {
		t.Fatalf("the daemon sent %d notices, want two before the turn ended", len(rig.sent))
	}
	rig.notices.shorten(rig.token)
	rig.at = rig.at.Add(taskNoticeFirstRepeat)
	rig.pass()
	if len(rig.sent) != 3 {
		t.Fatalf("the daemon sent %d notices, want three: a turn that ended brings the next one forward", len(rig.sent))
	}
}
