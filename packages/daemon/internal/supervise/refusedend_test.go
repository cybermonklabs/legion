package supervise

import (
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// An end whose claim write the server refused (a statement it judged: here an exception a trigger
// raises, SQLSTATE P0001, as v-holders-published's real-session run of dispatch://INFRA-3994 has
// the store refuse the end's outbox row) leaves memory holding the end and the store the claim as
// it was, and owes nothing: writeOwed's rule never makes a judged write again on the daemon's own.
// Before this change nothing ever made it at all. The end's own row answers the same request asked
// again from memory ("already retired", "already suspended") and writes nothing, so the store kept
// the claim idle, Dispatch kept listing its session as the role's holder, and a restart read the
// stopped claim back as idle. A request asked again is the one place the end is made: the person
// or the controller asked for it a second time, so the write is made once for that request, and the
// store takes the end.
func TestAnEndWhoseWriteTheServerRefusedIsWrittenWhenTheEndIsAskedAgain(t *testing.T) {
	for _, tc := range []struct {
		name  string
		ask   Event
		ended ClaimState
	}{
		{"stop", RequestStop{Claim: testToken, By: SuspendedByOperator}, StateRetired},
		{"suspend", RequestSuspend{Claim: testToken, By: SuspendedByOperator}, StateSuspended},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, counted := newCountedHarness(t)
			h.reach(StateIdle)
			refusal := &pgconn.PgError{Code: "P0001", Message: "acceptance: the store refuses this row", Severity: "ERROR"}
			h.store.fail("PutClaim", refusal)
			h.store.fail("PutClaimAndDelivery", refusal)

			if err := h.handle(tc.ask); err == nil {
				t.Fatalf("the %s whose write the server refused answered no error", tc.name)
			}
			h.wantState(tc.ended)
			if h.m.owedWrite != nil {
				t.Fatal("a write the server judged is owed; writeOwed's rule makes no judged write again on the daemon's own")
			}
			if stored := h.store.load(testToken); stored.State != StateIdle {
				t.Fatalf("the store holds %s after the refused %s, want idle", stored.State, tc.name)
			}

			h.store.fail("PutClaim", nil)
			h.store.fail("PutClaimAndDelivery", nil)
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
		})
	}
}
