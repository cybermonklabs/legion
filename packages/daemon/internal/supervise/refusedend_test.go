package supervise

import (
	"context"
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
	before := h.store.load(h.token).State
	h.refuseWrites(refusal)
	if err := h.handle(ask); err == nil {
		t.Fatalf("the %T whose write the server refused answered no error", ask)
	}
	h.wantState(ended)
	if h.m.owedWrite != nil {
		t.Fatal("a write the server judged is owed; writeOwed's rule makes no judged write again on the daemon's own")
	}
	if stored := h.store.load(h.token).State; stored != before {
		t.Fatalf("the store holds %s after the refused %T, want %s, what it held before", stored, ask, before)
	}
	return refusal
}

// wantRow fails the test unless the store holds state for the claim.
func (h *harness) wantRow(state ClaimState, why string) {
	h.t.Helper()
	if stored := h.store.load(h.token); stored.State != state {
		h.t.Fatalf("%s: the store holds %s, want %s", why, stored.State, state)
	}
}

var (
	operatorStop      = RequestStop{Claim: testToken, By: SuspendedByOperator, Asked: true}
	operatorSuspend   = RequestSuspend{Claim: testToken, By: SuspendedByOperator, Asked: true}
	controllerStop    = RequestStop{Claim: testToken, By: SuspendedByController, Asked: true}
	controllerSuspend = RequestSuspend{Claim: testToken, By: SuspendedByController, Asked: true}
)

// newCountedRootHarness is newCountedHarness over the tree's root claim, the one claim an
// operator's close reaches.
func newCountedRootHarness(t *testing.T) (*harness, *countingStore) {
	t.Helper()
	h := newBareHarness(t)
	counted := &countingStore{Store: h.store}
	h.deps.Store = counted
	h.token = rootToken
	c := rootClaim()
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	return h, counted
}

// An operator's close of a tree's root retires the root, and its row (operatorCloseRetired)
// answers a close asked again of a retired root with closeRefusal alone. So a close whose
// retirement the server refused was never written, and the tree's cleanup, which reads the
// root's row (pendingTreeClaims), waited on it for good. The close asked again now writes the
// retirement, once closeRefusal lets it; a close it refuses writes nothing.
func TestAnOperatorsCloseWhoseRetirementWasRefusedIsWrittenWhenTheCloseIsAskedAgain(t *testing.T) {
	closeRoot := RequestOperatorClose{Claim: rootToken}

	t.Run("the close asked again", func(t *testing.T) {
		h, counted := newCountedRootHarness(t)
		h.reach(StateIdle)
		refusedEnd(t, h, closeRoot, StateRetired)
		h.takeWrites()
		attempted := counted.mark()
		if err := h.handle(closeRoot); err != nil {
			t.Fatalf("the close asked again with the store taking writes answered %v", err)
		}
		if asked := counted.writes()[attempted:]; len(asked) == 0 {
			t.Fatalf("the operator's close asked again made no claim write; the store still holds %s", h.store.load(rootToken).State)
		}
		h.wantRow(StateRetired, "the operator's close asked again after its retirement was refused")
	})

	t.Run("a close closeRefusal refuses", func(t *testing.T) {
		h, counted := newCountedRootHarness(t)
		h.reach(StateIdle)
		refusedEnd(t, h, closeRoot, StateRetired)
		h.takeWrites()
		h.m.deps.TreeClosable = func(context.Context, Claim) (bool, error) { return false, nil }
		attempted := counted.mark()
		err := h.handle(closeRoot)
		var refused *RefusedError
		if !errors.As(err, &refused) {
			t.Fatalf("the close of a tree a workflow issue backs answered %v, want its refusal", err)
		}
		if asked := counted.writes()[attempted:]; len(asked) != 0 {
			t.Fatalf("the refused close made the writes %v", asked)
		}
		h.wantRow(StateIdle, "the close closeRefusal refused")
	})
}

// A tree's root ends only with its tree's close, which also reserves the tree's cleanup, and the
// stop's row refuses a stop of a root (rootStopRefusal). A retired root never reaches that row, so
// a stop asked of a root whose close the store refused must not write the root's retirement: the
// controller, which may not stop a root, and the operator's stop would otherwise end the root
// outside its close. Only the close asked again writes it.
func TestAStopOfARootWhoseCloseWasRefusedWritesNothing(t *testing.T) {
	for _, tc := range []struct {
		name string
		stop RequestStop
	}{
		{"the controller's stop", RequestStop{Claim: rootToken, By: SuspendedByController, Asked: true}},
		{"the operator's stop", RequestStop{Claim: rootToken, By: SuspendedByOperator, Asked: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, counted := newCountedRootHarness(t)
			h.reach(StateIdle)
			refusedEnd(t, h, RequestOperatorClose{Claim: rootToken}, StateRetired)
			h.takeWrites()
			attempted := counted.mark()
			_ = h.handle(tc.stop)
			if asked := counted.writes()[attempted:]; len(asked) != 0 {
				t.Fatalf("%s of a retired root made the writes %v; only the root's close may write its retirement", tc.name, asked)
			}
			h.wantRow(StateIdle, tc.name+" of a root whose close the store refused")

			if err := h.handle(RequestOperatorClose{Claim: rootToken}); err != nil {
				t.Fatalf("the close asked again after %s answered %v", tc.name, err)
			}
			h.wantRow(StateRetired, "the close asked again after "+tc.name)
		})
	}
}

// The remake runs before the request's own row, so it must apply that row's authority checks, the
// row's own code and not a copy: a request its row refuses writes nothing here either. Two
// requests that pass every check of the remake's own but one of their row's: a stop that names a
// source askedBy refuses, and an operator's suspension carrying a pause's id, which suspendRequest
// refuses on any source but the release's.
func TestARequestItsOwnRowRefusesWritesNoRefusedEnd(t *testing.T) {
	for _, tc := range []struct {
		name    string
		refused Event
		ended   ClaimState
		ask     Event
	}{
		{"a stop naming a source askedBy refuses", operatorStop, StateRetired,
			RequestStop{Claim: testToken, By: SuspendedByDaemon, Asked: true}},
		{"an operator's suspension carrying a pause's id", operatorSuspend, StateSuspended,
			RequestSuspend{Claim: testToken, By: SuspendedByOperator, Pause: 7, Asked: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, counted := newCountedHarness(t)
			h.reach(StateIdle)
			refusedEnd(t, h, tc.refused, tc.ended)
			h.takeWrites()
			attempted := counted.mark()
			if err := h.handle(tc.ask); err == nil {
				t.Fatalf("%s answered no error; its own row refuses it", tc.name)
			}
			if asked := counted.writes()[attempted:]; len(asked) != 0 {
				t.Fatalf("%s made the writes %v; a request its own row refuses must write nothing", tc.name, asked)
			}
			h.wantRow(StateIdle, tc.name)
		})
	}
}

// A claim write through a pause's stop transaction (Deps.PauseStopped) is a claim write like any
// other. Here the pause's stop of the claim is owed (its write, and the repair at the head of the
// next decision, fail for a connection), and the operator's suspension takes the claim over
// (suspendedAgain), whose write goes through the stop transaction (putStops) and lands. The same
// suspension asked again finds the row holding it, so it writes nothing and answers no error even
// while the store refuses every claim write. The head repair must fail too: a repair that lands
// writes the pause's claim first, and the suspension's own write then goes through PutClaim.
func TestAnEndWrittenThroughAPausesStopTransactionIsNotWrittenAgain(t *testing.T) {
	h, flag, stops := pauseHarness(t, queuedClaim())
	h.reach(StateIdle)
	flag.set(7)
	stops.failNext(2, brokenConnection())
	_ = h.handleQuiet(RequestSuspend{Claim: h.token, By: SuspendedByReleased, Pause: 7, Reason: "the project is paused"})
	if owed := h.owedStopsNow(); len(owed) != 1 {
		t.Fatalf("the machine owes %+v after the pause's stop failed, want its stop owed", owed)
	}
	before := len(stops.made())
	if err := h.handle(operatorSuspend); err != nil {
		t.Fatalf("the operator's suspension over the pause's owed stop answered %v", err)
	}
	calls := stops.made()[before:]
	if len(calls) < 2 || calls[0].landed || !calls[len(calls)-1].landed || calls[len(calls)-1].claim.SuspendedBy != SuspendedByOperator {
		t.Fatalf("the decision made the stop-transaction writes %+v, want the head repair failing and the takeover landing there", calls)
	}
	if stored := h.store.load(h.token); stored.State != StateSuspended || stored.SuspendedBy != SuspendedByOperator {
		t.Fatalf("the store holds %s by %q after the takeover, want suspended by the operator", stored.State, stored.SuspendedBy)
	}

	h.refuseWrites(judgedRefusal())
	if err := h.handle(operatorSuspend); err != nil {
		t.Fatalf("the operator's suspension asked again answered %v for an end the row already holds", err)
	}
}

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
// workflow's close, the boot's stop of a controller an earlier boot launched) and the agent's (a
// ready the fences refuse) never do. The boot's stop names the operator and is still not asked:
// it is the daemon's decision at boot, which nothing asks again, so it is the stop that keeps
// RequestStop.Asked meaning something. A retired claim's rows write nothing for any of these, so
// any claim write here would be the remake alone. Then the operator's stop asked again makes it.
func TestNoEventButTheEndAskedAgainMakesARefusedWrite(t *testing.T) {
	for _, tc := range []struct {
		name string
		ev   Event
	}{
		{"an outbox delivery", RequestDeliver{Claim: testToken, Task: "the phase's task", ID: "outbox:9", Generation: 1}},
		{"a boot's relaunch", RequestSpawn{Claim: testToken}},
		{"the workflow's close", RequestTreeClose{Claim: testToken}},
		{"a stale ready the fences refuse", RequestReady{Claim: testToken, Generation: 1, Session: "ses-stale"}},
		{"the boot's stop of a controller an earlier boot launched, which nothing asks again", RequestStop{Claim: testToken, By: SuspendedByOperator}},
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
