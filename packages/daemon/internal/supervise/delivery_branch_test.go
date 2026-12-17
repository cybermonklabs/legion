package supervise

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

<<<<<<< ours
// The adoption a phase task makes is of the working copy of the branch its start named
// (Delivery.Branch), the branch of the task its step is of, and it is the one each send of that
// task makes again, after a restart of the daemon too, since the claim keeps the delivery. A task
// of no branch adopts the issue's own working copy, as every task did before tasks had branches
// of their own.
func TestTheAdoptionIsOfTheDeliverysBranch(t *testing.T) {
	t.Parallel()
||||||| base
// The adoption a phase task makes is of the working copy of the branch its start named
// (Delivery.Branch), the branch of the task its step is of, and it is the one each send of that
// task makes again, after a restart of the daemon too, since the claim keeps the delivery. A task
// of no branch adopts the issue's own working copy, as every task did before tasks had branches
// of their own.
func TestTheAdoptionIsOfTheDeliverysBranch(t *testing.T) {
=======
// Every send of a phase task of a branch of its own (Delivery.Branch) opens with the command that
// makes that branch's working copy, after a restart of the daemon too, since the claim keeps the
// delivery. A task of no branch works the issue's own working copy, which its role's launch made,
// and opens with no command.
func TestEverySendOfATaskOfItsOwnBranchNamesTheCommandForItsWorkingCopy(t *testing.T) {
>>>>>>> theirs
	const branch = "legion/LEGION-208.b"
	command := "`legion working-copy --branch " + branch + "`"
	h := newHarness(t)
	h.reach(StateReady)
	h.conn.FailPrompt(errBoom)
	h.must(RequestDeliver{Claim: testToken, Task: "implement task b", Phase: phase.Implementing, Branch: branch})
	if sent := h.wantPrompts(1)[0].Message; !opensWith(sent, command) {
		t.Fatalf("sent %q, want it to open with %s", sent, command)
	}
	h.restart()
	if p := h.pending(); p.Branch != branch {
		t.Fatalf("after a restart the pending delivery names the branch %q, want %q: the claim keeps it for each send", p.Branch, branch)
	}
	h.conn.FailPrompt(nil)
	h.observe(runtime.Alive)
	if prompts := h.prompts(); len(prompts) != 2 || !opensWith(prompts[1].Message, command) {
		t.Fatalf("prompts %+v, want the task sent again after the restart, opening with %s", prompts, command)
	}

	plain := newHarness(t)
	plain.reach(StateReady)
	plain.must(RequestDeliver{Claim: testToken, Task: "implement it", Phase: phase.Implementing})
	if sent := plain.wantPrompts(1)[0].Message; sent != "implement it" {
		t.Fatalf("a task of no branch was sent %q, want the task alone", sent)
	}
}

// A fresh session after an abandoned one is told to read the branch its task works on: the
// delivery's branch, else the issue's own.
func TestTheAbandonedSessionsSentenceNamesTheDeliverysBranch(t *testing.T) {
	t.Parallel()
	c := Claim{Token: testToken, Issue: "LEGION-208", Role: "implementer", Abandoned: AbandonedSession{Session: "ses-1", Why: "too large"}}
	for _, tc := range []struct {
		d    *Delivery
		want string
	}{
		{&Delivery{Branch: "legion/LEGION-208.b"}, "your branch legion/LEGION-208.b "},
		{&Delivery{}, "your branch legion/LEGION-208 "},
		{nil, "your branch legion/LEGION-208 "},
	} {
		if got := abandonedTask(c, tc.d, true); !strings.Contains(got, tc.want) {
			t.Fatalf("the abandoned session's sentence for %#v = %q, want it to name %q", tc.d, got, tc.want)
		}
	}
}
