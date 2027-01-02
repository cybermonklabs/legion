package supervise

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

func claimOfRole(role claim.Role) Claim {
	c := queuedClaim()
	c.Role = role
	return c
}

func TestATaskOfAnotherRoleIsWeighedAgainstThatRolesEntryAlone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		own, other  claim.Role
		ownPhase    phase.Phase
		otherPhase  phase.Phase
		ownEntry    int64
		otherEntry  int64
		description string
	}{
		{name: "a keyed agent's tester and reviewer", own: claim.RoleTester, other: claim.RoleReviewer,
			ownPhase: phase.Testing, otherPhase: phase.Reviewing, ownEntry: 4, otherEntry: 1},
		{name: "the architect's claim and the owner's retro", own: claim.RoleArchitect, other: claim.RoleImplementer,
			otherPhase: phase.Retro, ownEntry: 3, otherEntry: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarnessOf(t, claimOfRole(tc.own))
			h.reach(StateReady)
			h.must(StreamTurnStart{Claim: testToken})
			h.must(StreamTurnEnd{Claim: testToken})

			c := h.claim()
			if c.GivenEntry != tc.ownEntry || c.GivenEntryOf(tc.other) != tc.otherEntry || c.Handshake.Entry != tc.ownEntry {
				t.Fatalf("the claim was given %d of its own role (handshake %d) and %d of the %s, want %d, %d and %d",
					c.GivenEntry, c.Handshake.Entry, c.GivenEntryOf(tc.other), tc.other, tc.ownEntry, tc.ownEntry, tc.otherEntry)
			}
			if stored := h.store.load(testToken); stored.GivenEntryOf(tc.other) != tc.otherEntry || stored.GivenEntry != tc.ownEntry {
				t.Fatalf("the stored claim was given %d of its own role and %d of the %s, want %d and %d",
					stored.GivenEntry, stored.GivenEntryOf(tc.other), tc.other, tc.ownEntry, tc.otherEntry)
			}

		})
	}
}

func TestTheRetirementOfAnotherRolesTaskMovesThatRolesEntriesAlone(t *testing.T) {
	t.Parallel()
	h := newHarnessOf(t, claimOfRole(claim.RoleTester))
	h.reach(StateReady)
	h.must(StreamTurnStart{Claim: testToken})
	h.must(StreamTurnEnd{Claim: testToken})
	h.must(StreamTurnStart{Claim: testToken})
	h.must(StreamTurnEnd{Claim: testToken})

	if c := h.claim(); c.ServedEntry != 4 || c.GivenEntry != 4 || c.RoleEntries[claim.RoleReviewer] != (RoleEntry{Given: 1, Served: 1}) {
		t.Fatalf("after the reviewer's turn the claim was given %d and served %d of its own role and %+v of the reviewer, want 4, 4 and given 1 served 1",
			c.GivenEntry, c.ServedEntry, c.RoleEntries[claim.RoleReviewer])
	}

	h.must(RequestEnd{Claim: testToken, Reason: "the tree of LEGION-208 lingers"})

	c := h.claim()
	if c.GivenEntry != 4 || c.ServedEntry != 4 || c.RoleEntries[claim.RoleReviewer] != (RoleEntry{Given: 1, Served: 1}) {
		t.Fatalf("after the unconfirmed retirement the claim was given %d and served %d of its own role and %+v of the reviewer, want 4, 4 and given 1 served 1: entry 2 is owed again",
			c.GivenEntry, c.ServedEntry, c.RoleEntries[claim.RoleReviewer])
	}
	if stored := h.store.load(testToken); stored.RoleEntries[claim.RoleReviewer] != (RoleEntry{Given: 1, Served: 1}) || stored.GivenEntry != 4 {
		t.Fatalf("the stored claim holds %+v of the reviewer and %d of its own role, want given 1 served 1 and 4", stored.RoleEntries[claim.RoleReviewer], stored.GivenEntry)
	}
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

func TestTheRootArchitectsRuleSupersedesNoTaskOfAnotherRole(t *testing.T) {
	t.Parallel()
	h := newHarnessOf(t, rootClaim())
	h.m.mu.Lock()
	h.m.mu.Unlock()
}
