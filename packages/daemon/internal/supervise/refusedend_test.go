package supervise

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// refusedEnd reaches an idle claim and asks ask while the store refuses every claim write with a
// statement the server judged (an exception a trigger raises, SQLSTATE P0001). Memory holds the
// end, the store holds the claim idle, and nothing is owed. It returns the harness, its counting
// store and the refusal, which the store still answers.
func refusedEnd(t *testing.T, ask Event, ended ClaimState) (*harness, *countingStore, *pgconn.PgError) {
	t.Helper()
	h, counted := newCountedHarness(t)
	h.reach(StateIdle)
	refusal := &pgconn.PgError{Code: "P0001", Message: "acceptance: the store refuses this row", Severity: "ERROR"}
	h.refuseWrites(refusal)
	if err := h.handle(ask); err == nil {
		t.Fatalf("the %T whose write the server refused answered no error", ask)
	}
	h.wantState(ended)
	if h.m.owedWrite != nil {
		t.Fatal("a write the server judged is owed; writeOwed's rule makes no judged write again on the daemon's own")
	}
	if stored := h.store.load(testToken); stored.State != StateIdle {
		t.Fatalf("the store holds %s after the refused %T, want idle", stored.State, ask)
	}
	return h, counted, refusal
}

func (h *harness) refuseWrites(err error) {
	h.store.fail("PutClaim", err)
	h.store.fail("PutClaimAndDelivery", err)
}

func (h *harness) takeWrites() { h.refuseWrites(nil) }

// The end's own row answers the same request asked again from memory ("already retired",
// "already suspended") and writes nothing, and nothing else writes a retired claim. The operator or
// the controller asking for the end again makes its write once, and the store takes the end.
func TestAnEndWhoseWriteTheServerRefusedIsWrittenWhenTheEndIsAskedAgain(t *testing.T) {
	for _, tc := range []struct {
		name  string
		ask   Event
		ended ClaimState
	}{
		{"stop", RequestStop{Claim: testToken, By: SuspendedByOperator}, StateRetired},
		{"suspend", RequestSuspend{Claim: testToken, By: SuspendedByOperator}, StateSuspended},
		{"the controller's stop", RequestStop{Claim: testToken, By: SuspendedByController}, StateRetired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, counted, _ := refusedEnd(t, tc.ask, tc.ended)
			h.takeWrites()
			attempted := counted.mark()
			// The end's own row still answers the repeat from memory: a stop of a retired claim is
			// nothing to do, and a suspend of a suspended one may be refused.
			_ = h.handle(tc.ask)

			if asked := counted.writes()[attempted:]; len(asked) == 0 {
				t.Fatalf("the %s asked again made no claim write; the store still holds %s", tc.name, h.store.load(testToken).State)
			}
			if stored := h.store.load(testToken); stored.State != tc.ended {
				t.Fatalf("after the %s was asked again the store holds %s, want %s", tc.name, stored.State, tc.ended)
			}
			h.wantState(tc.ended)
			if h.m.refusedWrite {
				t.Fatal("the write that landed left the refused mark standing")
			}
		})
	}
}

// Only the end asked again makes the refused write. The daemon's own events (an outbox delivery,
// a boot's relaunch, the workflow's close) and the agent's (a ready the fences refuse) never do,
// so writeOwed's rule still holds for them. A retired claim's rows write nothing for any of these,
// so any claim write here would be the remake alone. Then the operator's stop asked again makes
// it.
func TestOnlyTheEndAskedAgainMakesAWriteTheServerRefused(t *testing.T) {
	for _, tc := range []struct {
		name string
		ev   Event
	}{
		{"an outbox delivery", RequestDeliver{Claim: testToken, Task: "the phase's task", ID: "outbox:9", Generation: 1}},
		{"a boot's relaunch", RequestSpawn{Claim: testToken}},
		{"the workflow's close", RequestTreeClose{Claim: testToken}},
		{"a stale ready the fences refuse", RequestReady{Claim: testToken, Generation: 1, Session: "ses-stale"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, counted, _ := refusedEnd(t, RequestStop{Claim: testToken, By: SuspendedByOperator}, StateRetired)
			h.takeWrites()
			attempted := counted.mark()
			_ = h.handle(tc.ev)

			if asked := counted.writes()[attempted:]; len(asked) != 0 {
				t.Fatalf("%s of the retired claim made the writes %v; the remake ran for an event that is no end asked again", tc.name, asked)
			}
			if stored := h.store.load(testToken); stored.State != StateIdle {
				t.Fatalf("the store holds %s after %s, want idle", stored.State, tc.name)
			}
			if !h.m.refusedWrite {
				t.Fatalf("%s dropped the refused mark; the operator's next stop would not make the write", tc.name)
			}

			attempted = counted.mark()
			_ = h.handle(RequestStop{Claim: testToken, By: SuspendedByOperator})
			if asked := counted.writes()[attempted:]; len(asked) == 0 {
				t.Fatalf("the operator's stop asked again after %s made no claim write", tc.name)
			}
			if stored := h.store.load(testToken); stored.State != StateRetired {
				t.Fatalf("after the operator's stop the store holds %s, want retired", stored.State)
			}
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
		{"stop", RequestStop{Claim: testToken, By: SuspendedByOperator}, StateRetired},
		{"suspend", RequestSuspend{Claim: testToken, By: SuspendedByOperator}, StateSuspended},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, counted, refusal := refusedEnd(t, tc.ask, tc.ended)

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
			if stored := h.store.load(testToken); stored.State != StateIdle {
				t.Fatalf("the store holds %s after the second refusal, want idle", stored.State)
			}
			if !h.m.refusedWrite {
				t.Fatal("the second refusal dropped the mark")
			}

			h.takeWrites()
			_ = h.handle(tc.ask)
			if stored := h.store.load(testToken); stored.State != tc.ended {
				t.Fatalf("after the store took writes again and the %s was asked a third time the store holds %s, want %s", tc.name, stored.State, tc.ended)
			}
			if h.m.refusedWrite {
				t.Fatal("the third request's write landed and left the mark standing")
			}
		})
	}
}

// A judged refusal of any decision that is not an end the operator or the controller asked marks
// nothing: such a write may carry a report or a record (a failed claim's, a pause's stop) that a
// later remake would not make. A turn's end is one.
func TestAJudgedRefusalOfAnotherDecisionLeavesNoMark(t *testing.T) {
	h := newHarness(t)
	h.reach(StateWorking)
	h.refuseWrites(&pgconn.PgError{Code: "P0001", Message: "acceptance: the store refuses this row", Severity: "ERROR"})
	_ = h.handle(StreamTurnEnd{Claim: testToken})
	if h.m.refusedWrite {
		t.Fatal("a judged refusal of a turn's end marked the write; only an end asked by the operator or the controller is marked")
	}
}
