package admit

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The slots reading separates a parent waiting at a new start from roots waiting on a person and
// children whose workers are still in a turn.
//
// The shapes: ACME-1, a root in implementing, holds its slot since 329 hours before the tick; its
// implementer's claim is idle with no task, its newest turn lasting seven seconds and ending two
// hours before the tick; ACME-2 and ACME-3, its children in implementing, hold slots and their
// implementers are in turns since 40 and 25 minutes before; ACME-4, a child of ACME-1 filed in
// backlog, is open with no Legion record. ACME-5, a root in awaiting_person on an ask since six hours
// before, and ACME-6, a root in awaiting_person on its design gate's version 1 since two hours
// before, hold slots and have no claim in a turn.
//
// After ACME-1 completes implementing, its next start waits and gives back its slot. The tick
// reports four of five slots in use and ACME-1 as started without a slot, not waiting for one.
func TestTheSlotsReadingNamesAWaitingParentAndARootWaitingOnAPerson(t *testing.T) {
	t.Parallel()
	lastTurnEnd := fixedNow.Add(-2 * time.Hour)
	turnStarts := map[string]time.Time{"ACME-2": fixedNow.Add(-40 * time.Minute), "ACME-3": fixedNow.Add(-25 * time.Minute)}
	askSince, gateSince := fixedNow.Add(-6*time.Hour), fixedNow.Add(-2*time.Hour)
	rule := record.MainRule
	t.Run(rule.Name, func(t *testing.T) {
		pool := migratedPool(t)
		registerControllerFor(t, pool, acmeProject)
		claims := claimStore(t, pool)
		putClaim := func(key string, state supervise.ClaimState, start, end time.Time) {
			t.Helper()
			if err := claims.PutClaim(context.Background(), supervise.Claim{Token: acmeToken(t, key, claim.RoleImplementer),
				Project: acmeProjectToken(t), Tree: "ACME-1", Issue: key, Role: claim.RoleImplementer, TreeEpoch: 1, Generation: 1,
				State: state, Session: "ses_implementer_" + key, LastTurnStart: start, LastTurnEnd: end}); err != nil {
				t.Fatalf("record the implementer's claim of %s: %v", key, err)
			}
		}

		acmeRoot(t, pool, "ACME-1", phase.Implementing, "in_progress", "a", nil, nil)
		approvedGate(t, pool, "ACME-1")
		takeSlotAt(t, pool, "ACME-1", fixedNow.Add(-329*time.Hour))
		putClaim("ACME-1", supervise.StateIdle, lastTurnEnd.Add(-7*time.Second), lastTurnEnd)
		parent := "ACME-1"
		for i, key := range []string{"ACME-2", "ACME-3"} {
			putIssue(t, pool, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: acmeProject, Title: key, Tree: "ACME-1", Parent: &parent, Phase: phase.Implementing, Generation: 1,
				Status: "in_progress", DispatchStatus: "in_progress", Rank: fmt.Sprintf("a%d", i+1), LastDispatchSeq: 1})
			takeSlotAt(t, pool, key, turnStarts[key].Add(-time.Hour))
			putClaim(key, supervise.StateWorking, turnStarts[key], time.Time{})
		}
		openChild(t, pool, "ACME-4", "ACME-1")

		acmeRoot(t, pool, "ACME-5", phase.AwaitingPerson, "in_progress", "b", nil, func(root *record.Issue) {
			root.Awaiting = &record.Awaiting{Ask: "ask-ACME-5", Since: record.EventMark{Seq: 5, At: askSince}}
		})
		takeSlotAt(t, pool, "ACME-5", askSince.Add(-time.Hour))
		acmeRoot(t, pool, "ACME-6", phase.AwaitingPerson, "in_progress", "c", nil, func(root *record.Issue) {
			root.Awaiting = &record.Awaiting{GateVersion: 1, Artifact: "spec-ACME-6", Since: record.EventMark{Seq: 5, At: gateSince}}
		})
		seedGate(t, pool, record.DesignGate{Issue: "ACME-6", ArtifactID: "spec-ACME-6", LatestVersion: 1})
		takeSlotAt(t, pool, "ACME-6", gateSince.Add(-time.Hour))

		admission := ruledAdmission(t, 5, rule, silent())
		pwPullRequest(t, pool, parent, record.PullRequestOpen)
		applyThroughCompletion(t, pool, admission, "implementer-completed", intake.HandoffComplete{
			Generation: 1, Issue: parent, Role: claim.RoleImplementer, Claim: acmeToken(t, parent, claim.RoleImplementer),
			Summary: "implemented", Commit: "head-42", HandoffRecord: "implement-1", HandoffVersion: 1,
		})
		if got := issue(t, pool, parent); got.Phase != phase.AwaitingChildren || got.ChildrenWait == nil || got.ChildrenWait.Start != phase.Testing {
			t.Fatalf("%s = phase %s, wait %+v; want a held testing start before reading slots", parent, got.Phase, got.ChildrenWait)
		}
		tickThrough(t, pool, admission, "tick")

		notice, payload := tickNoticeOf(t, pool, acmeProject)
		if notice.Slots == nil {
			t.Fatalf("the tick notice carries no slots reading: %s", payload)
		}
		oldestTurn := turnStarts["ACME-2"]
		working, person := record.StateCount{Count: 2, Oldest: &oldestTurn}, record.StateCount{Count: 2, Oldest: &askSince}
		waitingParent := record.StateCount{Count: 1, Oldest: &fixedNow}
		want := record.SlotsReading{InUse: 4, Cap: 5, Working: working, Person: person, StartedWithoutSlot: waitingParent,
			BelowFirstWaiting: &record.BelowFirstWaiting{}}
		want.Line = record.SlotsLine(want)
		if got, wanted := slotsReadingSaid(t, *notice.Slots), slotsReadingSaid(t, want); got != wanted {
			t.Fatalf("the tick notice's slots = %s, want %s", got, wanted)
		}
	})
}
