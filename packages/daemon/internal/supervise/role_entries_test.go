package supervise

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

func claimOfRole(role claim.Role) Claim {
	c := queuedClaim()
	c.Role = role
	return c
}

func TestEntryGivenRecordsAnotherRolesEntryUnderThatRole(t *testing.T) {
	t.Parallel()
	h := newHarnessOf(t, claimOfRole(claim.RoleTester))
	h.reach(StateReady)
	if err := h.m.EntryGiven(h.ctx, claim.RoleTester, 4); err != nil {
		t.Fatalf("record the tester's entry 4 as given: %v", err)
	}
	if err := h.m.EntryGiven(h.ctx, claim.RoleReviewer, 1); err != nil {
		t.Fatalf("record the reviewer's entry 1 as given: %v", err)
	}
	if c := h.claim(); c.GivenEntry != 4 || c.GivenEntryOf(claim.RoleReviewer) != 1 {
		t.Fatalf("the claim was given %d of its own role and %d of the reviewer, want 4 and 1", c.GivenEntry, c.GivenEntryOf(claim.RoleReviewer))
	}
	if stored := h.store.load(testToken); stored.GivenEntryOf(claim.RoleReviewer) != 1 {
		t.Fatalf("the stored claim was given %d of the reviewer, want 1", stored.GivenEntryOf(claim.RoleReviewer))
	}
}

func TestAClaimServesEachRolesEntryAtItsServingRun(t *testing.T) {
	t.Parallel()
	c := claimOfRole(claim.RoleTester)
	c.ServingGeneration, c.GivenEntry, c.ServedEntry = 7, 5, 4
	c.RoleEntries = RoleEntries{claim.RoleReviewer: {Given: 3, Served: 2}}
	for _, tc := range []struct {
		role  claim.Role
		entry int64
	}{
		{role: claim.RoleTester, entry: 4},
		{role: "", entry: 4},
		{role: claim.RoleReviewer, entry: 2},
		{role: claim.RoleImplementer, entry: 0},
	} {
		if run, entry := c.ServingAt(tc.role); run != 7 || entry != tc.entry || c.ServingEntry(tc.role) != tc.entry {
			t.Errorf("the tester's claim serves the %q step at run %d, entry %d (ServingEntry %d), want run 7, entry %d",
				tc.role, run, entry, c.ServingEntry(tc.role), tc.entry)
		}
	}
	c.ServingGeneration = 0
	if run, entry := c.ServingAt(claim.RoleReviewer); run != 0 || entry != 0 {
		t.Errorf("a claim that serves no run serves the reviewer's step at run %d, entry %d, want nothing", run, entry)
	}
}

func TestTheEntriesOfEachRoleOutlastTurnsAndAnEnd(t *testing.T) {
	t.Parallel()
	restored := claimOfRole(claim.RoleTester)
	restored.GivenEntry, restored.ServedEntry = 4, 4
	restored.RoleEntries = RoleEntries{claim.RoleReviewer: {Given: 2, Served: 1}}
	h := newHarnessOf(t, restored)
	h.reach(StateReady)
	h.must(StreamTurnStart{Claim: testToken})
	h.must(StreamTurnEnd{Claim: testToken})
	if err := h.m.EntryGiven(h.ctx, claim.RoleReviewer, 1); err != nil {
		t.Fatalf("record the reviewer's earlier entry 1 as given: %v", err)
	}
	h.must(RequestEnd{Claim: testToken, Reason: "the tree of LEGION-208 lingers"})

	for whose, c := range map[string]Claim{"the claim": h.claim(), "the stored claim": h.store.load(testToken)} {
		if c.GivenEntry != 4 || c.ServedEntry != 4 || c.RoleEntries[claim.RoleReviewer] != (RoleEntry{Given: 2, Served: 1}) {
			t.Fatalf("%s after a turn, an earlier entry and an end was given %d and served %d of its own role and holds %+v of the reviewer, want 4, 4 and given 2 served 1",
				whose, c.GivenEntry, c.ServedEntry, c.RoleEntries[claim.RoleReviewer])
		}
	}
}
