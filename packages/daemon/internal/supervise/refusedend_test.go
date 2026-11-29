package supervise

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// refusedEnd reaches an idle claim and asks ask while the store refuses every claim write with a
// statement the server judged (an exception a trigger raises, SQLSTATE P0001, as
// v-holders-published's real-session run of dispatch://INFRA-3994 has the store refuse the end's
// outbox row). Memory holds the end, the store holds the claim idle, and nothing is owed:
// writeOwed's rule never makes a judged write again on the daemon's own. It returns the harness,
// its counting store and the refusal, which the store still answers.
func refusedEnd(t *testing.T, ask Event, ended ClaimState) (*harness, *countingStore, *pgconn.PgError) {
	t.Helper()
	h, counted := newCountedHarness(t)
	h.reach(StateIdle)
	refusal := &pgconn.PgError{Code: "P0001", Message: "acceptance: the store refuses this row", Severity: "ERROR"}
	h.store.fail("PutClaim", refusal)
	h.store.fail("PutClaimAndDelivery", refusal)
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

func (h *harness) takeWrites() {
	h.store.fail("PutClaim", nil)
	h.store.fail("PutClaimAndDelivery", nil)
}

// An end whose claim write the server refused was never written. The end's own row answers the
// same request asked again from memory ("already retired", "already suspended") and writes
// nothing, so the store kept the claim idle, Dispatch kept listing its session as the role's
// holder, and a restart read the stopped claim back as idle. The operator or the controller
// asking for the end again is the one place it is made: the write is made once, for that request,
// and the store takes the end.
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
			// The end's own row answers the repeat from memory, as it did before: a stop of a
			// retired claim is nothing to do, and a suspend of a suspended one may be refused.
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

// The daemon's own events never make the refused write: an outbox delivery, a boot's relaunch or
// the workflow's close is not someone asking for the decision again, and writeOwed's rule makes no
// judged write again on the daemon's own. A retired claim's rows write nothing for any of them (a
// delivery to a retired claim is ignored, a spawn of one has no launch to make, a close of one is
// `already retired`), so any claim write here would be the remake alone. Then the operator's stop
// asked again makes it: the narrowing stops the daemon's events, not the person's.
func TestTheDaemonsOwnRequestsDoNotMakeAWriteTheServerRefused(t *testing.T) {
	for _, tc := range []struct {
		name string
		ev   Event
	}{
		{"an outbox delivery", RequestDeliver{Claim: testToken, Task: "the phase's task", ID: "outbox:9", Generation: 1}},
		{"a boot's relaunch", RequestSpawn{Claim: testToken}},
		{"the workflow's close", RequestTreeClose{Claim: testToken}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, counted, _ := refusedEnd(t, RequestStop{Claim: testToken, By: SuspendedByOperator}, StateRetired)
			h.takeWrites()
			attempted := counted.mark()
			_ = h.handle(tc.ev)

			if asked := counted.writes()[attempted:]; len(asked) != 0 {
				t.Fatalf("%s of the retired claim made the writes %v; the daemon remade a write the server refused on its own", tc.name, asked)
			}
			if stored := h.store.load(testToken); stored.State != StateIdle {
				t.Fatalf("the store holds %s after %s, want idle: nothing of the daemon's own made the refused write", stored.State, tc.name)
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

// A store that keeps refusing the end's write fails the end asked again with that refusal: the
// request must not answer from memory that the end was made while the row still holds the claim
// idle. The mark stays, and the next request, with the store taking writes again, makes it.
func TestAnEndAskedAgainWhileTheStoreStillRefusesItsWriteFails(t *testing.T) {
	h, counted, refusal := refusedEnd(t, RequestStop{Claim: testToken, By: SuspendedByOperator}, StateRetired)
	attempted := counted.mark()
	err := h.handle(RequestStop{Claim: testToken, By: SuspendedByOperator})
	if err == nil {
		t.Fatal("the stop asked again while the store still refuses its write answered no error; its asker would read the end as made")
	}
	if asked := counted.writes()[attempted:]; len(asked) != 1 {
		t.Fatalf("the stop asked again made the writes %v, want the one remade claim write", asked)
	}
	if stored := h.store.load(testToken); stored.State != StateIdle {
		t.Fatalf("the store holds %s, want idle: it refused the write", stored.State)
	}
	if !h.m.refusedWrite {
		t.Fatal("the refusal asked again dropped the mark")
	}
	if !errors.Is(err, refusal) {
		t.Fatalf("the stop asked again failed with %v, want the store's refusal %v", err, refusal)
	}

	h.takeWrites()
	_ = h.handle(RequestStop{Claim: testToken, By: SuspendedByOperator})
	if stored := h.store.load(testToken); stored.State != StateRetired {
		t.Fatalf("after the store took writes again and the stop was asked a third time the store holds %s, want retired", stored.State)
	}
}
