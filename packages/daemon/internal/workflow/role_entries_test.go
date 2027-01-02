package workflow

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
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

func TestArchitectStartPendingSupersedesNoTaskOfAnotherRole(t *testing.T) {
	t.Parallel()
	root := record.Issue{Key: "LEGION-802", Tree: "LEGION-802", Generation: 7}
	retro := &supervise.Delivery{ID: "outbox:5", Task: "the retro", Generation: 7, Entry: 1, Phase: phase.Retro,
		Role: claim.RoleImplementer, QueuedAt: time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC)}
	run := record.RoleRun{Claim: &record.RoleClaim{Role: claim.RoleArchitect, State: supervise.StateIdle, GivenEntry: 1, Pending: retro}}
	if why, pending := ArchitectStartPending(root, 2, run); !pending {
		t.Fatalf("the architect's claim holding the implementer's entry 1 untaken reads as no start on its way (%q), want the start held back behind it", why)
	}
}
