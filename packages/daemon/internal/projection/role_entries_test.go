package projection

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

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
