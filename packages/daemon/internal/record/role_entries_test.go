package record

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A news-only start reaches a claim that was given the entry of its holder's own role: the
// tester's claim given the tester's entry 4 takes no news of the reviewer's step at entry 1 while
// it records none of the reviewer's entries, and takes it once it records the reviewer's entry 1.
func TestARecordedClaimTakesNewsByTheEntryOfTheHoldersRole(t *testing.T) {
	t.Parallel()
	held := &RoleClaim{Role: claim.RoleTester, State: supervise.StateIdle, GivenEntry: 4}
	if !RecordedClaimTakesNews(held, claim.RoleTester, 4) {
		t.Fatal("the tester's claim given the tester's entry 4 takes no news of the tester's step at entry 4, want it to")
	}
	if RecordedClaimTakesNews(held, claim.RoleReviewer, 1) {
		t.Fatal("the tester's claim given no entry of the reviewer takes the news of the reviewer's step at entry 1, want its start to carry it")
	}
	given := *held
	given.RoleEntries = supervise.RoleEntries{claim.RoleReviewer: {Given: 1}}
	if !RecordedClaimTakesNews(&given, claim.RoleReviewer, 1) {
		t.Fatal("the claim given the reviewer's entry 1 takes no news of the reviewer's step at entry 1, want it to")
	}
}
