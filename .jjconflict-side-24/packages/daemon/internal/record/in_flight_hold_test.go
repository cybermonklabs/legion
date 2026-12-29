package record

import (
	"encoding/json"
	"testing"
)

// TestAnInFlightHeadHoldsTheCloseOnItsOwn is the close gate's own statement: a head an open pull
// request of the issue still holds is the wait's only term, and the close waits on it. Remove the
// InFlight term from CloseWait.Done and this fails.
func TestAnInFlightHeadHoldsTheCloseOnItsOwn(t *testing.T) {
	t.Parallel()
	clean := rulesClean(t)
	if cleared := CloseWaitOf(clean); !cleared.Done() {
		t.Fatalf("the clean wait is %+v, want done: the case starts from a close nothing holds", cleared)
	}
	held := clean
	held.InFlight = []UnmergedHead{{Task: "t", Head: "8f0ecfb8"}}
	wait := CloseWaitOf(held)
	if len(wait.InFlight) != 1 || wait.InFlight[0].Head != "8f0ecfb8" {
		t.Fatalf("the wait holds %+v in flight, want the one head: the case is not reached", wait.InFlight)
	}
	if len(wait.Unmerged) != 0 || len(wait.Defects) != 0 || wait.Unread {
		t.Fatalf("the wait holds %+v unmerged, %v defects and unread %t, want the in-flight head as its only term",
			wait.Unmerged, wait.Defects, wait.Unread)
	}
	if wait.Done() {
		t.Fatal("a wait whose only term is an in-flight head is done: the close would go while an open pull request still holds the head")
	}
}

// TestAPendingHeadIsNoUnmergedHeadOfTheWait states the other half of the same read: the answer names
// a pending head in both lists, for a release before this change, and this release takes it as a
// hold and not as work no merge holds, so no next change is opened for it.
func TestAPendingHeadIsNoUnmergedHeadOfTheWait(t *testing.T) {
	t.Parallel()
	facts := rulesClean(t)
	pending := UnmergedHead{Task: "t", Head: "8f0ecfb8"}
	standing := UnmergedHead{Task: "u", Head: "d093ac43"}
	facts.Unmerged = []UnmergedHead{pending, standing}
	facts.InFlight = []UnmergedHead{pending}
	wait := CloseWaitOf(facts)
	if len(wait.Unmerged) != 1 || wait.Unmerged[0] != standing {
		t.Fatalf("the wait names %+v as unmerged, want only the head no merge holds", wait.Unmerged)
	}
	if len(wait.InFlight) != 1 || wait.InFlight[0] != pending {
		t.Fatalf("the wait names %+v in flight, want the pending head", wait.InFlight)
	}
	if wait.Done() {
		t.Fatal("the wait is done while a head no merge holds and a pending head stand")
	}
}

// TestTheAnswerKeepsTheFieldNamesAnOlderReleaseReads pins the stored names of the answer's head
// lists. A release before this change reads unmerged and held_carried_heads, so renaming either
// would break a rollback without failing anything else.
func TestTheAnswerKeepsTheFieldNamesAnOlderReleaseReads(t *testing.T) {
	t.Parallel()
	encoded, err := json.Marshal(CheckReadAnswer{Unmerged: []UnmergedHead{{Task: "t", Head: "8f0ecfb8"}},
		InFlight: []UnmergedHead{{Task: "t", Head: "8f0ecfb8"}}, HeldLiveHeads: []string{"d093ac43"}})
	if err != nil {
		t.Fatal(err)
	}
	var stored map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &stored); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"unmerged", "in_flight", "held_carried_heads"} {
		if _, ok := stored[name]; !ok {
			t.Errorf("the stored answer %s has no field %q", encoded, name)
		}
	}
}
