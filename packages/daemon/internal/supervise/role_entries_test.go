package supervise

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// claimOfRole is the harness's queued claim with role as its own role (Claim.Role).
func claimOfRole(role claim.Role) Claim {
	c := queuedClaim()
	c.Role = role
	return c
}

// A claim whose agent works steps of two roles is given each role's entries apart: the tester's
// claim given the tester's entry 4 is still owed the reviewer's entry 1, so that task is queued and
// sent, and the reviewer's entry goes to the reviewer's record (Claim.RoleEntries), leaving the
// tester's GivenEntry where it stands. A second request of the reviewer's entry 1 is still taken as
// given. The same holds for the owner's retro on the architect's claim: an architect given its own
// entry 3 is still sent the implementer's entry 1.
func TestATaskOfAnotherRoleIsWeighedAgainstThatRolesEntryAlone(t *testing.T) {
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
			h.must(RequestDeliver{Claim: testToken, Task: "the own role's task", ID: "outbox:40", Row: 40,
				Phase: tc.ownPhase, Generation: 7, Entry: tc.ownEntry, Role: tc.own})
			h.must(StreamTurnStart{Claim: testToken})
			h.must(StreamTurnEnd{Claim: testToken})
			h.wantPrompts(1)

			h.must(RequestDeliver{Claim: testToken, Task: "the other role's task", ID: "outbox:41", Row: 41,
				Phase: tc.otherPhase, Generation: 7, Entry: tc.otherEntry, Role: tc.other})

			if p := h.claim().Pending; p == nil || p.ID != "outbox:41" || p.Role != tc.other || p.Entry != tc.otherEntry {
				t.Fatalf("the %s's entry %d queued %+v, want its task pending: the claim was given the %s's entry %d, which says nothing of the %s's",
					tc.other, tc.otherEntry, p, tc.own, tc.ownEntry, tc.other)
			}
			h.wantPrompts(2)
			c := h.claim()
			if c.GivenEntry != tc.ownEntry || c.GivenEntryOf(tc.other) != tc.otherEntry || c.Handshake.Entry != tc.ownEntry {
				t.Fatalf("the claim was given %d of its own role (handshake %d) and %d of the %s, want %d, %d and %d",
					c.GivenEntry, c.Handshake.Entry, c.GivenEntryOf(tc.other), tc.other, tc.ownEntry, tc.ownEntry, tc.otherEntry)
			}
			if stored := h.store.load(testToken); stored.GivenEntryOf(tc.other) != tc.otherEntry || stored.GivenEntry != tc.ownEntry {
				t.Fatalf("the stored claim was given %d of its own role and %d of the %s, want %d and %d",
					stored.GivenEntry, stored.GivenEntryOf(tc.other), tc.other, tc.ownEntry, tc.otherEntry)
			}

			h.must(RequestDeliver{Claim: testToken, Task: "the other role's task", ID: "outbox:42", Row: 42,
				Phase: tc.otherPhase, Generation: 7, Entry: tc.otherEntry, Role: tc.other})
			if p := h.claim().Pending; p == nil || p.ID != "outbox:41" {
				t.Fatalf("a second row of the %s's entry %d left %+v pending, want the first row's task: that entry was given", tc.other, tc.otherEntry, p)
			}
			h.wantPrompts(2)
		})
	}
}

// A task of another role's entry moves that role's two numbers at its retirement and leaves the
// claim's own: confirmed, it raises that role's served entry, and unconfirmed it puts that role's
// given entry back to its served one, so that entry is owed again; GivenEntry and ServedEntry, the
// claim's own role's, stand.
func TestTheRetirementOfAnotherRolesTaskMovesThatRolesEntriesAlone(t *testing.T) {
	h := newHarnessOf(t, claimOfRole(claim.RoleTester))
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "test it", ID: "outbox:40", Row: 40,
		Phase: phase.Testing, Generation: 7, Entry: 4, Role: claim.RoleTester})
	h.must(StreamTurnStart{Claim: testToken})
	h.must(StreamTurnEnd{Claim: testToken})
	h.must(RequestDeliver{Claim: testToken, Task: "review task b", ID: "outbox:41", Row: 41,
		Phase: phase.Reviewing, Generation: 7, Entry: 1, Role: claim.RoleReviewer})
	h.must(StreamTurnStart{Claim: testToken})
	h.must(StreamTurnEnd{Claim: testToken})

	if c := h.claim(); c.ServedEntry != 4 || c.GivenEntry != 4 || c.RoleEntries[claim.RoleReviewer] != (RoleEntry{Given: 1, Served: 1}) {
		t.Fatalf("after the reviewer's turn the claim was given %d and served %d of its own role and %+v of the reviewer, want 4, 4 and given 1 served 1",
			c.GivenEntry, c.ServedEntry, c.RoleEntries[claim.RoleReviewer])
	}

	h.must(RequestDeliver{Claim: testToken, Task: "review task b again", ID: "outbox:42", Row: 42,
		Phase: phase.Reviewing, Generation: 7, Entry: 2, Role: claim.RoleReviewer})
	h.must(RequestSuspend{Claim: testToken, Reason: "the tree of LEGION-208 lingers", By: SuspendedByDaemon})

	if p := h.claim().Pending; p != nil {
		t.Fatalf("the suspension left %+v pending, want the reviewer's entry 2 retired with its phase", p)
	}
	c := h.claim()
	if c.GivenEntry != 4 || c.ServedEntry != 4 || c.RoleEntries[claim.RoleReviewer] != (RoleEntry{Given: 1, Served: 1}) {
		t.Fatalf("after the unconfirmed retirement the claim was given %d and served %d of its own role and %+v of the reviewer, want 4, 4 and given 1 served 1: entry 2 is owed again",
			c.GivenEntry, c.ServedEntry, c.RoleEntries[claim.RoleReviewer])
	}
	if stored := h.store.load(testToken); stored.RoleEntries[claim.RoleReviewer] != (RoleEntry{Given: 1, Served: 1}) || stored.GivenEntry != 4 {
		t.Fatalf("the stored claim holds %+v of the reviewer and %d of its own role, want given 1 served 1 and 4", stored.RoleEntries[claim.RoleReviewer], stored.GivenEntry)
	}
}

// EntryGiven weighs an entry against its own role's number: the tester's claim given the tester's
// entry 4 records the reviewer's entry 1 as given, under the reviewer, and leaves its own number.
func TestEntryGivenRecordsAnotherRolesEntryUnderThatRole(t *testing.T) {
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

// The handshake is the claim's own role's: a task of another role carrying the same entry and run
// confirms none of it, and a take-back of such a task's confirmation takes back none of it.
func TestAnotherRolesTaskMovesNoHandshake(t *testing.T) {
	queued, confirmed := epoch, epoch.Add(time.Minute)
	h := EntryHandshake{Entry: 1, Generation: 7, QueuedAt: queued}
	other := Delivery{ID: "outbox:41", Entry: 1, Generation: 7, ConfirmedAt: confirmed, Role: claim.RoleReviewer}
	if got := h.confirmed(other); !got.ConfirmedAt.IsZero() {
		t.Fatalf("the reviewer's task of entry 1 confirmed the handshake at %s, want it unconfirmed: the handshake is the claim's own role's", got.ConfirmedAt)
	}
	held := EntryHandshake{Entry: 1, Generation: 7, QueuedAt: queued, ConfirmedAt: confirmed}
	if got, moved := held.unconfirmed(other); moved || got != held {
		t.Fatalf("the take-back of the reviewer's task moved the handshake to %+v (moved %t), want it as it stood", got, moved)
	}
	own := other
	own.Role = ""
	if got := h.confirmed(own); !got.ConfirmedAt.Equal(confirmed) {
		t.Fatalf("the own role's task of entry 1 left the handshake unconfirmed, want it confirmed at %s", confirmed)
	}
}

// The root architect's rule supersedes a task only by a request of the task's own role: the
// implementer's entry 2 of the owner's retro, above the architect's entry 1 its claim holds
// unconfirmed, is no newer work of the architect's, and the architect's own entry 2 still is.
func TestTheRootArchitectsRuleSupersedesNoTaskOfAnotherRole(t *testing.T) {
	h := newHarnessOf(t, rootClaim())
	held := Delivery{ID: "outbox:1", Task: "the architect's entry 1", Generation: 7, Entry: 1, QueuedAt: epoch}
	h.m.mu.Lock()
	retro := h.m.supersedes(held, RequestDeliver{Claim: rootToken, ID: "outbox:2", Row: 2, Generation: 7, Entry: 2,
		Role: claim.RoleImplementer, Phase: phase.Retro})
	own := h.m.supersedes(held, RequestDeliver{Claim: rootToken, ID: "outbox:3", Row: 3, Generation: 7, Entry: 2,
		Role: claim.RoleArchitect})
	h.m.mu.Unlock()
	if retro {
		t.Fatal("the implementer's entry 2 supersedes the architect's entry 1, want not: each role numbers its entries apart")
	}
	if !own {
		t.Fatal("the architect's own entry 2 does not supersede its entry 1, want it to: the rule stands for the architect's own role")
	}
}

// A claim holds the task of a role's entry only where the task is of that role.
func TestHoldsEntryOfReadsTheTasksRole(t *testing.T) {
	c := claimOfRole(claim.RoleTester)
	c.Pending = &Delivery{ID: "outbox:41", Entry: 1, Role: claim.RoleReviewer}
	if !c.HoldsEntryOf(claim.RoleReviewer, 1) {
		t.Fatal("the claim holding the reviewer's entry 1 does not hold it, want it held")
	}
	if c.HoldsEntryOf(claim.RoleTester, 1) {
		t.Fatal("the claim holding the reviewer's entry 1 holds the tester's entry 1, want not: the two are numbered apart")
	}
}
