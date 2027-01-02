package daemon

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify"
)

// Envoy reports that messages reach a session again. A notice of a waiting task that went out before that report can be
// lost, so the daemon says it again at once to an agent that has not read its task.

func (r *taskNoticeRig) takes(t *testing.T, fact intake.Fact) {
	t.Helper()
	w := &workflowRuntime{}
	w.taskNotices.Store(r.notices)
	if _, err := intake.ApplyFact(t.Context(), isolatedOutboxPool(t), "test", "fact", fact, noticeEvents{w}); err != nil {
		t.Fatal(err)
	}
}

func TestAReportThatMessagesReachASessionAgainSaysItsWaitingTaskAtOnce(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		kind, session string
		before        func(*taskNoticeRig)
		want          int
	}{
		"the agent has not read its task": {session: startTaskSession, want: 1},
		"the agent read its task": {session: startTaskSession, before: func(r *taskNoticeRig) {
			r.authority.textRead = true
		}},
		"the report names another session": {session: "another-session"},
		"another kind of report":           {kind: intake.ListenerWakeAgent, session: startTaskSession},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newNoticeRigOf(t)
			rig.passes(20 * time.Minute)
			rig.pass()
			before := len(rig.sent)
			if before == 0 {
				t.Fatal("UNKNOWN: the daemon told the agent of no task before the report")
			}
			if c.before != nil {
				c.before(rig)
			}
			rig.at = rig.at.Add(taskNoticePace)
			before = len(rig.sent)
			rig.pass()
			if len(rig.sent) != before {
				t.Fatalf("UNKNOWN: a notice was due before the report: %d sent, then %d", before, len(rig.sent))
			}
			if c.kind == "" {
				c.kind = intake.ListenerWakeReady
			}
			rig.takes(t, intake.ListenerWake{Kind: c.kind, Session: c.session, At: rig.at})
			rig.pass()
			rig.pass()
			if sent := len(rig.sent) - before; sent != c.want {
				t.Fatalf("the daemon sent %d notices after the report, want %d", sent, c.want)
			}
			if c.want == 1 && rig.sent[before].IdempotencyKey == rig.sent[before-1].IdempotencyKey {
				t.Fatal("the notice after the report carries the key of the notice before it, so Envoy takes it for the same message")
			}
		})
	}
}

// TestAReportThatComesWhileANoticeIsSentSaysTheTaskAgain: the notice that is out went before the report, so it can be lost.
func TestAReportThatComesWhileANoticeIsSentSaysTheTaskAgain(t *testing.T) {
	t.Parallel()
	for name, answer := range map[string]error{"Envoy takes that notice": nil, "that notice fails": errors.New("the listener did not answer")} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newNoticeRigOf(t)
			send, reported := rig.notices.send, false
			rig.notices.send = func(ctx context.Context, msg notify.Message) error {
				if reported {
					return send(ctx, msg)
				}
				reported = true
				rig.notices.reached(startTaskSession, rig.at)
				return errors.Join(send(ctx, msg), answer)
			}
			rig.pass()
			rig.pass()
			if !reported || len(rig.sent) != 1 {
				t.Fatalf("UNKNOWN: the report came during a send: %t, and %d notices went out, want one", reported, len(rig.sent))
			}
			rig.at = rig.at.Add(taskNoticePace)
			rig.passes(time.Hour)
			if len(rig.sent) != 2 {
				t.Fatalf("the daemon sent %d notices, the one during which the report came included, want 2", len(rig.sent))
			}
		})
	}
}

// TestAReportThatMessagesReachASessionAgainDoesNotEndTheWaitOfItsAgent: a message would end a wait that the agent declared.
func TestAReportThatMessagesReachASessionAgainDoesNotEndTheWaitOfItsAgent(t *testing.T) {
	t.Parallel()
	r := newWaitingAgentRig(t)
	r.declared()
	r.passes(1)
	r.notices.pass(r.ctx)
	r.notices.reached(r.board.proof.Session, r.now)
	r.looks(time.Minute)
	if len(r.told) != 0 {
		t.Fatalf("an agent that waits got %+v after the report, want no message", r.told)
	}
}

// TestABurstOfReportsSaysAWaitingTaskOnceInAPace: the first report brings a notice at once, and the last one still brings
// one, since the notice before it can be lost.
func TestABurstOfReportsSaysAWaitingTaskOnceInAPace(t *testing.T) {
	t.Parallel()
	rig := newNoticeRigOf(t)
	rig.passes(20 * time.Minute)
	rig.at = rig.at.Add(taskNoticePace)
	before := len(rig.sent)
	const reports = 100
	for range reports {
		rig.notices.reached(startTaskSession, rig.at)
		rig.pass()
		rig.at = rig.at.Add(taskNoticePace / reports)
	}
	if sent := len(rig.sent) - before; before == 0 || sent != 1 {
		t.Fatalf("the daemon sent %d notices before the reports and %d within one pace of %d reports, want some and one", before, sent, reports)
	}
	for range 2 {
		rig.pass()
		rig.at = rig.at.Add(taskNoticePace)
	}
	if sent := len(rig.sent) - before; sent != 2 {
		t.Fatalf("the daemon sent %d notices after the reports ended, want the one at once and one more for the last report", sent)
	}
}
