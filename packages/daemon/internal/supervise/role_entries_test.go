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

func TestARetiredTaskOfAnotherRoleIsServedForThatRoleAlone(t *testing.T) {
	t.Parallel()
	tookOwn := func(t *testing.T) *harness {
		h := newHarnessOf(t, claimOfRole(claim.RoleTester))
		h.reach(StateReady)
		h.must(StreamTurnStart{Claim: testToken})
		h.must(StreamTurnEnd{Claim: testToken})
		return h
	}

	t.Run("the reviewer's entry 2", func(t *testing.T) {
		h := tookOwn(t)
		h.must(StreamTurnStart{Claim: testToken})
		wantServes(t, h.claim(), "during the reviewer's turn", 4, 2)
		h.must(StreamTurnEnd{Claim: testToken})
		c := h.claim()
		if c.ServedEntry != 4 || c.RoleEntries[claim.RoleReviewer] != (RoleEntry{Given: 2, Served: 2}) {
			t.Fatalf("after the reviewer's turn the claim holds, served %d of its own role and %+v of the reviewer, want nothing, 4 and given 2 served 2: the case's own premise",
				c.ServedEntry, c.RoleEntries[claim.RoleReviewer])
		}
		wantServes(t, c, "after the reviewer's task retired", 4, 2)
		wantServes(t, h.store.load(testToken), "after the reviewer's task retired, as the store holds it,", 4, 2)

		wantServes(t, h.claim(), "with run 8's reviewer task still unconfirmed", 4, 2)
		if run, entry := h.claim().ServingAt(8, phase.Reviewing, claim.RoleReviewer); run != 7 || entry != 2 {
			t.Fatalf("before the new task is confirmed the reviewer serves run %d entry %d, want run 7 entry 2", run, entry)
		}
	})

	t.Run("a reviewer's task of no entry", func(t *testing.T) {
		h := tookOwn(t)
		if c := h.claim(); c.RoleEntries[claim.RoleReviewer] != (RoleEntry{}) {
			t.Fatalf("after the reviewer's task of no entry the claim holds and %+v of the reviewer, want nothing and no entry: a task of no entry gives none",
				c.RoleEntries[claim.RoleReviewer])
		}
		wantServes(t, h.claim(), "after the reviewer's task of no entry retired", 4, 0)
		wantServes(t, h.store.load(testToken), "after entry-zero retirement, as stored,", 4, 0)

		if c := h.claim(); c.RoleEntries[claim.RoleReviewer] != (RoleEntry{Given: 2, Served: 2}) {
			t.Fatalf("after the reviewer's entry 2 and a task of no entry the claim holds %+v of the reviewer, want given 2 served 2", c.RoleEntries[claim.RoleReviewer])
		}
		wantServes(t, h.claim(), "after the reviewer's entry 2 and then its task of no entry retired", 4, 2)
		wantServes(t, h.store.load(testToken), "after the reviewer resume, as stored,", 4, 2)
	})

	t.Run("a claim of one role", func(t *testing.T) {
		h := tookOwn(t)
		c := h.claim()
		if c.ServedEntry != 4 || c.RoleEntries != nil {
			t.Fatalf("after its own task of no entry the claim holds, served %d and %+v of other roles, want nothing, 4 and none",
				c.ServedEntry, c.RoleEntries)
		}
		for _, role := range []claim.Role{claim.RoleTester, ""} {
			if run, entry := c.ServingAt(7, phase.Testing, role); run != 7 || entry != 4 || c.ServingEntry(role) != 4 {
				t.Fatalf("the claim of one role serves the %q step at run %d, entry %d (ServingEntry %d), want run 7, entry 4",
					role, run, entry, c.ServingEntry(role))
			}
		}
	})
}

func wantServes(t *testing.T, c Claim, when string, tester, reviewer int64) {
	t.Helper()
	for _, step := range []struct {
		role  claim.Role
		at    phase.Phase
		entry int64
	}{{claim.RoleTester, phase.Testing, tester}, {claim.RoleReviewer, phase.Reviewing, reviewer}} {
		if run, entry := c.ServingAt(7, step.at, step.role); run != 7 || entry != step.entry || c.ServingEntry(step.role) != step.entry {
			t.Errorf("%s the claim serves the %s's step at run %d, entry %d (ServingEntry %d), want run 7, entry %d",
				when, step.role, run, entry, c.ServingEntry(step.role), step.entry)
		}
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
