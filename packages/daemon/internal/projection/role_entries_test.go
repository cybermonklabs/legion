package projection

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// An issue's view reads what its worker's claim was given of the worker's step's role: the tester's
// claim, given the tester's entry 4 and the reviewer's entry 1, shows 1 beside a reviewer's step and
// no handshake there, since the handshake is the claim's own role's, and 4 and its handshake beside
// a tester's step.
func TestTheViewReadsTheEntryOfTheStepsRole(t *testing.T) {
	handshake := supervise.EntryHandshake{Entry: 4, Generation: 7, QueuedAt: time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC)}
	c := supervise.Claim{Role: claim.RoleTester, GivenEntry: 4, Handshake: handshake,
		RoleEntries: supervise.RoleEntries{claim.RoleReviewer: {Given: 1}}}
	if got := entryOf(c, claim.RoleReviewer); got.given != 1 || got.handshake != (supervise.EntryHandshake{}) {
		t.Fatalf("the reviewer's step reads given %d and handshake %+v, want 1 and none: the claim's entry 4 is the tester's", got.given, got.handshake)
	}
	if got := entryOf(c, claim.RoleTester); got.given != 4 || got.handshake != handshake {
		t.Fatalf("the tester's step reads given %d and handshake %+v, want 4 and %+v", got.given, got.handshake, handshake)
	}
}
