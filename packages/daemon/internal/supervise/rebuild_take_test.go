package supervise

import (
	"errors"
	"testing"
	"time"
)

func TestARebuildKeepsAFailedTakeOnlyForTheSameUntakenRevision(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*Claim)
		want   bool
	}{
		{"same unconfirmed delivery at the same revision", nil, true},
		{"same unconfirmed delivery without a persisted seen report", func(c *Claim) { c.TaskSeenRevision = TaskRevision{} }, true},
		{"replaced delivery", func(c *Claim) { c.Pending.ID = "outbox:another" }, false},
		{"new written revision", func(c *Claim) { c.TaskWrittenRevision.Revision++ }, false},
		{"newer reported revision", func(c *Claim) { c.TaskSeenRevision.Revision++ }, false},
		{"the take committed", func(c *Claim) { c.Pending.ConfirmedAt = epoch }, false},
		{"a push row", func(c *Claim) { c.Pending.Number = 0 }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newTakeHarness(t)
			h.manualTakes()
			h.reach(StateReady)
			h.mustQuiet(RequestDeliver{Claim: h.token, ID: "outbox:1", Task: "Read the plan."})
			value := h.seen()
			row := h.claim()
			if tc.mutate != nil {
				tc.mutate(&row)
			}
			// The failed acceptance recorded its refusal in memory, but the store did not take the write.
			m := h.m
			m.mu.Lock()
			m.claim.recordTake(RequestTake{Revision: value.revision()}, TakeRefused)
			m.rewrite = valueRewrite{number: value.Number, cause: TaskValueTakeFailed}
			m.giveBackHeld()
			m.rebuild(h.ctx, row)
			rewrite := m.rewrite
			m.mu.Unlock()
			got := m.Claim()
			if tc.want {
				if rewrite != (valueRewrite{number: value.Number, cause: TaskValueTakeFailed}) || got.TaskTakeState != TakeRefused || got.TaskSeenRevision != value.revision() {
					t.Fatalf("rebuild left rewrite %+v and take state %q at %+v, want the failed take at %+v", rewrite, got.TaskTakeState, got.TaskSeenRevision, value.revision())
				}
			} else if rewrite != (valueRewrite{}) || got.TaskTakeState != row.TaskTakeState || got.TaskSeenRevision != row.TaskSeenRevision {
				t.Fatalf("rebuild left rewrite %+v and take state %q at %+v, want the stored state %q at %+v with no rewrite", rewrite, got.TaskTakeState, got.TaskSeenRevision, row.TaskTakeState, row.TaskSeenRevision)
			}
		})
	}
}

func TestARefusedWriteKeepsTheLiveTakeConnectionThroughItsNextTurn(t *testing.T) {
	h := boundsHarness(t)
	number := h.takeOf("the live task")
	refuseReadyWrite(h)

	h.wantUnarmed("after the rebuild over a whole view with no ask", TimerRegistration)
	if p := h.pending(); p.Number != number || !p.taken() {
		t.Fatalf("after rebuild, pending = %+v; want the accepted take of task %d", p, number)
	}
	h.advance(h.deps.Timeouts.Probe)
	h.mustQuiet(StreamTurnStart{Claim: h.token})
	h.wantState(StateWorking)
	h.advance(h.m.reconnectBound())

	got := h.claim()
	if got.State != StateWorking || got.Budgets.LaunchFailures != 0 || got.PendingCause != "" {
		t.Fatalf("after the reconnect bound: state=%s LaunchFailures:%d cause=%q, want the live turn still working without a launch failure",
			got.State, got.Budgets.LaunchFailures, got.PendingCause)
	}
	h.wantCalls("Suspend", 0)
	h.wantCharges()
}

func TestRebuildKeepsTheReconnectDeadlineOfAnUnansweredStalePluginAsk(t *testing.T) {
	h := restoreStaleTake(t)
	h.conn.FailGetState(errBoom)
	askedAt := h.clock.Now()
	h.connect()
	// An end with no observed start makes the view whole without answering the ask.
	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	h.wantState(StateReady)
	h.wantArmedFromNow(TimerRegistration, deadline, "after the turn frame")
	h.advance(time.Second)

	cuts, wholes := len(h.records.of(viewCutLine)), len(h.records.of(viewWholeLine))
	refuseReadyWrite(h)

	h.wantState(StateReady)
	if !h.m.askTurn || !h.m.askedAt.Equal(askedAt) || h.m.askTrigger != "boot" {
		t.Errorf("after rebuild, ask open = %t, dated %s, trigger %q; want the boot ask dated %s",
			h.m.askTurn, h.m.askedAt, h.m.askTrigger, askedAt)
	}
	if gotCuts, gotWholes := len(h.records.of(viewCutLine)), len(h.records.of(viewWholeLine)); gotCuts != cuts || gotWholes != wholes {
		t.Errorf("rebuild logged %d view cuts and %d whole views; want none", gotCuts-cuts, gotWholes-wholes)
	}
	h.wantArmedFromNow(TimerRegistration, deadline-time.Second, "after rebuild")
	h.advance(deadline - 2*time.Second)
	h.wantCalls("Resume", 0)

	h.advance(time.Second)
	h.wantCalls("Resume", 1)
	h.wantBudgets(Budgets{})
	h.wantCharges()
}

func TestRebuildKeepsTheReconnectDeadlineOfAClosedView(t *testing.T) {
	h := boundsHarness(t)
	h.takeOf("the task held across the close")
	h.reconnectLater()
	h.wantArmedFromNow(TimerRegistration, deadline, "after the close")
	h.advance(time.Second)

	refuseReadyWrite(h)

	if got := h.m.connSeen; got != viewClosed {
		t.Fatalf("view after rebuild = %v; want closed", got)
	}
	h.wantArmedFromNow(TimerRegistration, deadline-time.Second, "after rebuild")
}

func TestRebuildKeepsTheStandingReconnectDeadline(t *testing.T) {
	for _, view := range []struct {
		name string
		want connView
	}{
		{"no hello", viewNoHello},
		{"hello with an unanswered ask", viewAsked},
	} {
		for _, read := range []struct {
			name  string
			retry bool
		}{
			{"reread succeeds", false},
			{"reread must retry", true},
		} {
			t.Run(view.name+"/"+read.name, func(t *testing.T) {
				h := newBareTakeHarness(t)
				h.manualTakes()
				h.restore(reconnectFixture(StateReady))
				if view.want == viewAsked {
					h.conn.FailGetState(errBoom)
					h.connect()
				}
				if h.m.connSeen != view.want || !h.m.askedAt.IsZero() {
					t.Fatalf("before refusal: view = %v, ask dated %v; want view %v and no dated ask",
						h.m.connSeen, h.m.askedAt, view.want)
				}
				due, armed := h.dueOf(TimerRegistration)
				if !armed {
					t.Fatal("before refusal: no reconnect deadline")
				}
				h.advance(time.Second)

				if read.retry {
					h.store.fail("ReadClaim", errBoom)
				}
				refuseReadyWrite(h)
				if read.retry {
					h.wantUnarmed("while the reread is owed", TimerRegistration)
					if !h.armed(TimerReread) {
						t.Fatal("failed reread did not arm its retry")
					}
					h.store.fail("ReadClaim", nil)
					h.advance(h.deps.Timeouts.Probe)
				}

				if got := h.m.connSeen; got != view.want {
					t.Errorf("view after rebuild = %v; want %v", got, view.want)
				}
				if got, armed := h.dueOf(TimerRegistration); !armed || !got.Equal(due) {
					t.Errorf("deadline after rebuild = %v, armed %t; want original deadline %v", got, armed, due)
				}
			})
		}
	}
}

func refuseReadyWrite(h *takeHarness) {
	h.t.Helper()
	refused := checkRefusal()
	h.store.fail("PutClaim", refused)
	err := h.handle(RequestReady{Claim: h.token, Generation: h.generation(), Session: session})
	h.store.fail("PutClaim", nil)
	if !errors.Is(err, refused) {
		h.t.Fatalf("ready returned %v, want the store's refusal", err)
	}
}
