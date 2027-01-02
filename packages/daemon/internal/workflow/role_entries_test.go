package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestOwedEntryWeighsARoleAgainstItsOwnEntries(t *testing.T) {
	t.Parallel()
	root := record.Issue{Key: "LEGION-801", Tree: "LEGION-801", Generation: 7}
	tester := &record.RoleClaim{Role: claim.RoleTester, State: supervise.StateIdle, GivenEntry: 4}
	if !OwedEntry(record.RoleRun{Claim: tester}, root, claim.RoleReviewer, 1) {
		t.Fatal("the tester's claim given the tester's entry 4 reads as holding the reviewer's entry 1, want it owed")
	}
	if OwedEntry(record.RoleRun{Claim: tester}, root, claim.RoleTester, 4) {
		t.Fatal("the tester's claim given the tester's entry 4 reads as owed it, want it level")
	}
	given := *tester
	given.RoleEntries = supervise.RoleEntries{claim.RoleReviewer: {Given: 1}}
	if OwedEntry(record.RoleRun{Claim: &given}, root, claim.RoleReviewer, 1) {
		t.Fatal("the claim given the reviewer's entry 1 reads as owed it, want it level")
	}

	queued := func(role claim.Role, entry int64) record.QueuedSupervise {
		return record.QueuedSupervise{ID: 9, Request: record.SuperviseRequest{Op: "start", Role: role, Generation: 7, Entry: entry}}
	}
	none := &record.RoleClaim{Role: claim.RoleTester, State: supervise.StateIdle}
	if !OwedEntry(record.RoleRun{Claim: none, Queued: []record.QueuedSupervise{queued(claim.RoleTester, 4)}}, root, claim.RoleReviewer, 1) {
		t.Fatal("a queued start of the tester's entry 4 holds back the reviewer's entry 1, want the reviewer owed")
	}
	if OwedEntry(record.RoleRun{Claim: none, Queued: []record.QueuedSupervise{queued(claim.RoleReviewer, 1)}}, root, claim.RoleReviewer, 1) {
		t.Fatal("a queued start of the reviewer's entry 1 holds nothing back, want the reviewer not owed a second one")
	}
}
