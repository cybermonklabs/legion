package workflow

import (
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// While the tree waits on a person, a confirmed conflict that needs a merge records the
// implementer's ask on the pull request, told to no launch, so every reader of the record's ask
// (the conflict notice, the deferred review, a worker's hold) reads it as owed; no row of it is
// queued, and the end of the wait sends it once to the implementer's live launch. The control
// records it and asks at the read.
func TestAHeldAskIsRecordedAndSentOnceAtTheEnd(t *testing.T) {
	t.Parallel()
	why := record.ConflictCheckNotGreen
	for _, waits := range []bool{true, false} {
		name := "control: no question open"
		if waits {
			name = "with the question open"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool := seedConflictIssue(t, phase.Implementing, "in_progress", settledGreen("lint"))
			seedLaunch(t, pool, 1)
			if waits {
				waitsOnThePerson(t, pool)
			}
			confirmsConflict(t, pool, &record.BaseRules{Required: []string{"ci"}})
			asked := recordedPR(t, pool, "LEGION-208").MergeForward
			if asked == nil || asked.Asked() != claim.RoleImplementer || asked.Head != conflictHead || asked.SentLaunch != 0 {
				t.Fatalf("the record's merge forward = %+v, want the implementer's ask of %s, told to no launch", asked, conflictHead)
			}
			if notices := conflictNotices(t, pool); len(notices) != 0 {
				t.Fatalf("conflict notices to %v, want none: the record holds the ask", notices)
			}
			want := []record.MergeForwardMessage{withChecks(implementerAsked(phase.Implementing, why), "ci")}
			if waits {
				if got := mergeForwardMessages(t, pool); len(got) != 0 {
					t.Fatalf("merge-forward messages %+v while the tree waits on a person, want none", got)
				}
				closesTheQuestion(t, pool, readsAfter(3*conflictConfirmWait))
				want = []record.MergeForwardMessage{sentAgain(withChecks(implementerAsked(phase.Implementing, why), "ci"), 1)}
			}
			if got := mergeForwardMessages(t, pool); !reflect.DeepEqual(got, want) {
				t.Fatalf("merge-forward messages %+v, want %+v", got, want)
			}
		})
	}
}

// A wait that held nothing sends nothing at its end: the head's settlement stood before the
// question opened and the implementer was told it then, so closing the question tells no role a
// CI message again.
func TestAWaitThatHeldNoSettlementTellsNoneAtItsEnd(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Implementing, "in_progress", settledGreen("lint"))
	seedLaunch(t, pool, 1)
	waitsOnThePerson(t, pool)
	closesTheQuestion(t, pool, readsAfter(time.Minute))
	if got := checksMessages(t, pool); len(got) != 0 {
		t.Fatalf("the end of a wait that held no CI message sent CI messages to %v, want none", got)
	}
}

// The end of a wait reads GitHub's merge state for an issue in merging once, in its base's
// batch, and only for a conflict confirmed at its head; it starts no read ladder for it, and reads
// nothing for a head with no conflict.
func TestAnIssueInMergingIsReadOnceAtTheWaitsEnd(t *testing.T) {
	t.Parallel()
	for name, conflicting := range map[string]bool{"a head with no conflict": false, "a conflict confirmed at the head": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pr := settledGreen("ci")
			if conflicting {
				pr.ConflictingHead = conflictHead
			}
			pool := seedConflictIssue(t, phase.Merging, PhaseStatus(phase.Merging), pr)
			waitsOnThePerson(t, pool)
			ladder, once := []string{}, []string{}
			engine := readsAfter(time.Minute)
			engine.cfg.ReadMergeState = func(pr PullRequestKey) { ladder = append(ladder, prName(pr.Repo, pr.Number)) }
			engine.cfg.ReadBaseMergeStates = func(_, _ string, reads []BaseRead) {
				for _, read := range reads {
					if read.Once {
						once = append(once, prName(read.Repo, read.Number))
					} else {
						ladder = append(ladder, prName(read.Repo, read.Number))
					}
				}
			}
			closesTheQuestion(t, pool, engine)
			if len(ladder) != 0 {
				t.Fatalf("the wait's end started read ladders for %v, want none for an issue in merging", ladder)
			}
			want := []string{}
			if conflicting {
				want = []string{"sjawhar/legion#42"}
			}
			if !reflect.DeepEqual(once, want) {
				t.Fatalf("the wait's end asked single reads of %v, want %v", once, want)
			}
		})
	}
}
