package supervise

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

// The adoption a phase task makes is of the working copy of the branch its start named
// (Delivery.Branch), the branch of the task its step is of, and it is the one each send of that
// task makes again, after a restart of the daemon too, since the claim keeps the delivery. A task
// of no branch adopts the issue's own working copy, as every task did before tasks had branches
// of their own.
func TestTheAdoptionIsOfTheDeliverysBranch(t *testing.T) {
	const branch = "legion/LEGION-208.b"
	h := adoptingHarness(t)
	h.must(RequestDeliver{Claim: testToken, Task: "implement task b", Phase: phase.Implementing, Branch: branch})
	adoptions := h.wantCalls("AdoptWorkingCopy", 1)
	if adoptions[0].Branch != branch {
		t.Fatalf("the adoption names the branch %q, want the delivery's, %q", adoptions[0].Branch, branch)
	}
	if p := h.pending(); p.Branch != branch {
		t.Fatalf("the pending delivery names the branch %q, want %q: the claim keeps it for each send", p.Branch, branch)
	}
	h.restart()
	if p := h.pending(); p.Branch != branch {
		t.Fatalf("after a restart the pending delivery names the branch %q, want %q", p.Branch, branch)
	}

	plain := adoptingHarness(t)
	plain.must(RequestDeliver{Claim: testToken, Task: "implement it", Phase: phase.Implementing})
	if adoptions := plain.wantCalls("AdoptWorkingCopy", 1); adoptions[0].Branch != "" {
		t.Fatalf("the adoption of a task of no branch names %q, want none: the issue's own working copy", adoptions[0].Branch)
	}
}

// A fresh session after an abandoned one is told to read the branch its task works on: the
// delivery's branch, else the issue's own.
func TestTheAbandonedSessionsSentenceNamesTheDeliverysBranch(t *testing.T) {
	c := Claim{Token: testToken, Issue: "LEGION-208", Role: "implementer", Abandoned: AbandonedSession{Session: "ses-1", Why: "too large"}}
	for _, tc := range []struct {
		d    *Delivery
		want string
	}{
		{&Delivery{Branch: "legion/LEGION-208.b"}, "legion/LEGION-208.b"},
		{&Delivery{}, "legion/LEGION-208"},
		{nil, "legion/LEGION-208"},
	} {
		note := AbandonedSessionNote(c.Issue, c.Role, tc.d.BranchOf(c.Issue), c.Abandoned.Session, c.Abandoned.Why, false)
		if note.Branch != tc.want {
			t.Fatalf("the abandoned session's note for %#v names branch %q, want %q", tc.d, note.Branch, tc.want)
		}
		if got, wantLine := partText(note), "branch: "+tc.want; !strings.Contains(got, wantLine) {
			t.Fatalf("the rendered abandoned session's note for %#v = %q, want %q", tc.d, got, wantLine)
		}
	}
}
