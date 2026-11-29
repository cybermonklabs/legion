package supervise

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// judgedRefusal is a statement the server answered and refused (an exception a trigger raises,
// SQLSTATE P0001), which writeOwed owes nothing.
func judgedRefusal() *pgconn.PgError {
	return &pgconn.PgError{Code: "P0001", Message: "acceptance: the store refuses this row", Severity: "ERROR"}
}

func (h *harness) refuseWrites(err error) {
	h.store.fail("PutClaim", err)
	h.store.fail("PutClaimAndDelivery", err)
	h.store.fail("RetireDelivery", err)
}

func (h *harness) takeWrites() { h.refuseWrites(nil) }

// refusedEnd asks ask of h's claim while the store refuses every claim write with a judged
// refusal: memory holds ended, the row holds what it held before, and nothing is owed. It returns
// the refusal, which the store still answers.
func refusedEnd(t *testing.T, h *harness, ask Event, ended ClaimState) *pgconn.PgError {
	t.Helper()
	refusal := judgedRefusal()
	before := h.store.load(testToken).State
	h.refuseWrites(refusal)
	if err := h.handle(ask); err == nil {
		t.Fatalf("the %T whose write the server refused answered no error", ask)
	}
	h.wantState(ended)
	if h.m.owedWrite != nil {
		t.Fatal("a write the server judged is owed; writeOwed's rule makes no judged write again on the daemon's own")
	}
	if stored := h.store.load(testToken).State; stored != before {
		t.Fatalf("the store holds %s after the refused %T, want %s, what it held before", stored, ask, before)
	}
	return refusal
}

// wantRow fails the test unless the store holds state for the claim.
func (h *harness) wantRow(state ClaimState, why string) {
	h.t.Helper()
	if stored := h.store.load(testToken); stored.State != state {
		h.t.Fatalf("%s: the store holds %s, want %s", why, stored.State, state)
	}
}

var (
	operatorStop      = RequestStop{Claim: testToken, By: SuspendedByOperator, Asked: true}
	operatorSuspend   = RequestSuspend{Claim: testToken, By: SuspendedByOperator, Asked: true}
	controllerStop    = RequestStop{Claim: testToken, By: SuspendedByController, Asked: true}
	controllerSuspend = RequestSuspend{Claim: testToken, By: SuspendedByController, Asked: true}
)

// The end's own row answers the same request asked again from memory ("already retired",
// "already suspended") and writes nothing, and nothing else writes a retired claim. The operator or
// the controller asking for the end again makes its write once, and the store takes the end.
func TestAnEndWhoseWriteTheServerRefusedIsWrittenWhenTheEndIsAskedAgain(t *testing.T) {
	for _, tc := range []struct {
		name  string
		ask   Event
		ended ClaimState
	}{
		{"the operator's stop", operatorStop, StateRetired},
		{"the operator's suspension", operatorSuspend, StateSuspended},
		{"the controller's stop", controllerStop, StateRetired},
		{"the controller's suspension", controllerSuspend, StateSuspended},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, counted := newCountedHarness(t)
			h.reach(StateIdle)
			refusedEnd(t, h, tc.ask, tc.ended)
			h.takeWrites()
			attempted := counted.mark()
			// The end's own row still answers the repeat from memory: a stop of a retired claim is
			// nothing to do, and a suspend of a suspended one may be refused.
			_ = h.handle(tc.ask)

			if asked := counted.writes()[attempted:]; len(asked) == 0 {
				t.Fatalf("%s asked again made no claim write; the store still holds %s", tc.name, h.store.load(testToken).State)
			}
			h.wantRow(tc.ended, tc.name+" asked again")
			h.wantState(tc.ended)
		})
	}
}

// Every write path of an end leaves memory ahead of the row when the server refuses it, and the
// end asked again writes it whichever path it took: a suspension held for the agent's turn, which
// the turn's end writes, and a stop whose claim holds an older daemon's ask of an update round,
// which retirePending writes with the ask's delete (RetireDelivery).
//
// The held suspension is held over a turn of the agent's own, with no task pending. Over a turn
// that runs a task, the next decision's settle retires that task (RetireDelivery) and writes the
// claim as memory holds it beside the delete, so the row catches up whatever the end asked again
// does, and that case cannot tell a remake from no remake.
func TestEveryWritePathOfARefusedEndIsWrittenWhenTheEndIsAskedAgain(t *testing.T) {
	t.Run("a suspension held for the agent's own turn", func(t *testing.T) {
		h, counted := newCountedHarness(t)
		h.reach(StateIdle)
		h.must(StreamTurnStart{Claim: testToken})
		if p := h.claim().Pending; p != nil {
			t.Fatalf("the agent's own turn holds the task %s; this case needs a turn no settle retires a task after", p.ID)
		}
		if err := h.handle(operatorSuspend); !errors.Is(err, ErrSuspendHeld) {
			t.Fatalf("the operator's suspend of an agent in a turn returned %v, want it held", err)
		}
		h.refuseWrites(judgedRefusal())
		if err := h.handle(StreamTurnEnd{Claim: testToken}); err == nil {
			t.Fatal("the turn's end, whose suspension write the server refused, answered no error")
		}
		h.wantState(StateSuspended)
		h.wantRow(StateWorking, "the turn's end whose suspension write the server refused")

		h.takeWrites()
		attempted := counted.mark()
		_ = h.handle(operatorSuspend)
		if asked := counted.writes()[attempted:]; len(asked) == 0 {
			t.Fatal("the operator's suspension asked again after the held one's write was refused made no claim write")
		}
		h.wantRow(StateSuspended, "the operator's suspension asked again after the held one's write was refused")
	})

	t.Run("a stop that retires an update round's ask", func(t *testing.T) {
		h := updateHarness(t, PodUpdateContract)
		h.reach(StateIdle)
		h.openUpdate(testRound, testReasons)
		ask := h.unsentAsk(testRound)
		h.refuseWrites(judgedRefusal())
		if err := h.handle(operatorStop); err == nil {
			t.Fatal("the stop whose retirement the server refused answered no error")
		}
		h.wantState(StateRetired)
		if stored := h.store.load(testToken); stored.State == StateRetired {
			t.Fatal("the store took the retirement it was set to refuse")
		}

		h.takeWrites()
		_ = h.handle(operatorStop)
		h.wantRow(StateRetired, "the operator's stop asked again after its retirement was refused")
		if p := h.store.load(testToken).Pending; p != nil && p.ID == ask.ID {
			t.Fatalf("the store still holds the round's ask %s for the retired claim", ask.ID)
		}
	})
}

// Only the same end, asked again by the operator or the controller as the source the end records,
// makes the refused write. The daemon's own events (an outbox delivery, a boot's relaunch, the
// workflow's close) and the agent's (a ready the fences refuse) never do. A retired claim's rows
// write nothing for any of these, so any claim write here would be the remake alone. Then the
// operator's stop asked again makes it.
func TestNoEventButTheEndAskedAgainMakesARefusedWrite(t *testing.T) {
	for _, tc := range []struct {
		name string
		ev   Event
	}{
		{"an outbox delivery", RequestDeliver{Claim: testToken, Task: "the phase's task", ID: "outbox:9", Generation: 1}},
		{"a boot's relaunch", RequestSpawn{Claim: testToken}},
		{"the workflow's close", RequestTreeClose{Claim: testToken}},
		{"a stale ready the fences refuse", RequestReady{Claim: testToken, Generation: 1, Session: "ses-stale"}},
		{"a tree close's stop of the claim, which is not asked of it", RequestStop{Claim: testToken, By: SuspendedByOperator}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, counted := newCountedHarness(t)
			h.reach(StateIdle)
			refusedEnd(t, h, operatorStop, StateRetired)
			h.takeWrites()
			attempted := counted.mark()
			_ = h.handle(tc.ev)

			if asked := counted.writes()[attempted:]; len(asked) != 0 {
				t.Fatalf("%s of the retired claim made the writes %v; a write was remade for an event that is not the end asked again", tc.name, asked)
			}
			h.wantRow(StateIdle, tc.name)

			attempted = counted.mark()
			_ = h.handle(operatorStop)
			if asked := counted.writes()[attempted:]; len(asked) == 0 {
				t.Fatalf("the operator's stop asked again after %s made no claim write", tc.name)
			}
			h.wantRow(StateRetired, "the operator's stop asked again after "+tc.name)
		})
	}
}

// The remake matches the end memory holds and the source that asked for it. A suspension does not
// write a refused stop; the controller's suspension does not write the operator's refused one,
// whose own row then refuses the controller and changes nothing; and the daemon's own suspension
// that names the operator (a boot's session conflict) is not asked, so it writes nothing.
func TestARefusedEndIsWrittenOnlyForTheSameEndBySameSource(t *testing.T) {
	for _, tc := range []struct {
		name    string
		refused Event
		ended   ClaimState
		other   Event
		refuses bool
	}{
		{"a suspension after a refused stop", operatorStop, StateRetired, operatorSuspend, false},
		{"the controller's suspension after the operator's refused one", operatorSuspend, StateSuspended, controllerSuspend, true},
		{"a boot's session-conflict suspension after the operator's refused one", operatorSuspend, StateSuspended,
			RequestSuspend{Claim: testToken, Reason: "session name not its own", By: SuspendedByOperator}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, counted := newCountedHarness(t)
			h.reach(StateIdle)
			refusedEnd(t, h, tc.refused, tc.ended)
			h.takeWrites()
			attempted := counted.mark()
			err := h.handle(tc.other)

			if asked := counted.writes()[attempted:]; len(asked) != 0 {
				t.Fatalf("%s made the writes %v; it is not the end memory holds asked by its source", tc.name, asked)
			}
			h.wantRow(StateIdle, tc.name)
			if tc.refuses && err == nil {
				t.Fatalf("%s answered no error; its own row refuses it", tc.name)
			}

			_ = h.handle(tc.refused)
			h.wantRow(tc.ended, "the refused end asked again by its own source after "+tc.name)
		})
	}
}

// A refusal that stands: the end is refused, refused again when it is asked again, and taken
// when it is asked a third time with the store taking writes. The second request must fail with
// the store's refusal rather than answer from memory that the end was made.
func TestAnEndRefusedTwiceFailsTheSecondRequestAndLandsAtTheThird(t *testing.T) {
	for _, tc := range []struct {
		name  string
		ask   Event
		ended ClaimState
	}{
		{"stop", operatorStop, StateRetired},
		{"suspend", operatorSuspend, StateSuspended},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, counted := newCountedHarness(t)
			h.reach(StateIdle)
			refusal := refusedEnd(t, h, tc.ask, tc.ended)

			attempted := counted.mark()
			err := h.handle(tc.ask)
			if err == nil {
				t.Fatalf("the %s asked again while the store still refuses its write answered no error; its asker would read the end as made", tc.name)
			}
			if !errors.Is(err, refusal) {
				t.Fatalf("the %s asked again failed with %v, want the store's refusal %v", tc.name, err, refusal)
			}
			if asked := counted.writes()[attempted:]; len(asked) != 1 {
				t.Fatalf("the %s asked again made the writes %v, want the one remade claim write", tc.name, asked)
			}
			h.wantRow(StateIdle, "the second refusal")

			h.takeWrites()
			_ = h.handle(tc.ask)
			h.wantRow(tc.ended, "the "+tc.name+" asked a third time with the store taking writes")
		})
	}
}

// A refused end, then a remake the store could not be reached for (owed), then a repair the
// server refuses, then the store taking writes. The repair's refusal drops the owed write, and the
// end memory holds is still ahead of the row, so the end asked again fails with that refusal
// rather than answer from memory; the next one, with the store taking writes, lands.
func TestAnEndAskedAgainAfterAnOwedWriteAndARefusedRepairStillFails(t *testing.T) {
	h, counted := newCountedHarness(t)
	h.reach(StateIdle)
	refusal := refusedEnd(t, h, operatorStop, StateRetired)

	h.refuseWrites(brokenConnection())
	if err := h.handle(operatorStop); err == nil {
		t.Fatal("the stop asked again while the store could not be reached answered no error")
	}
	if h.m.owedWrite == nil {
		t.Fatal("the remake the store could not be reached for is not owed")
	}

	h.refuseWrites(refusal)
	attempted := counted.mark()
	err := h.handle(operatorStop)
	if err == nil {
		t.Fatal("the stop asked again after the repair's refusal answered no error; its asker would read the end as made")
	}
	if !errors.Is(err, refusal) {
		t.Fatalf("the stop asked again after the repair's refusal failed with %v, want the store's refusal %v", err, refusal)
	}
	if asked := counted.writes()[attempted:]; len(asked) != 1 {
		t.Fatalf("the decision made the writes %v, want the repair's one: one decision makes no judged write twice", asked)
	}
	h.wantRow(StateIdle, "the repair the server refused")

	h.takeWrites()
	_ = h.handle(operatorStop)
	h.wantRow(StateRetired, "the stop asked again with the store taking writes")
}
