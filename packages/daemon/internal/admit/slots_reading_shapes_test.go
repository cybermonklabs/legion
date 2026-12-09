package admit

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The slots reading names the shapes a deployment reported where they stand. A tree root
// in implementing whose implementer is idle with no pending task, holding its slot while its
// children run and one more child is open, stops its phase and waits on its children in
// awaiting_children with no slot. A root in awaiting_person, on an ask or on its design gate,
// also releases its row. The two children remain working under their own rows.
//
// The shapes: ACME-1, a root in implementing, holds its slot since 329 hours before the tick; its
// implementer's claim is idle with no task, its newest turn lasting seven seconds and ending two
// hours before the tick; ACME-2 and ACME-3, its children in implementing, hold slots and their
// implementers are in turns since 40 and 25 minutes before; ACME-4, a child of ACME-1 filed in
// backlog, is open and unreleased. ACME-5, a root in awaiting_person on an ask since six hours
// before, and ACME-6, a root in awaiting_person on its design gate's version 1 since two hours
// before, hold slots and have no claim in a turn.
//
// The tick moves the parent into awaiting_children and releases all three waiting roots'
// rows. Only ACME-2 and ACME-3 remain counted: 2 of 5 in use, both working. ACME-1 is started
// work without a slot from the tick, when it entered its child wait. The person waits stand
// outside the returned line until answered. The changed holders invalidate the stored rank.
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

		tickThrough(t, pool, ruledAdmission(t, 5, rule, silent()), "tick")

		notice, payload := tickNoticeOf(t, pool, acmeProject)
		if notice.Slots == nil {
			t.Fatalf("the tick notice carries no slots reading: %s", payload)
		}
		oldestTurn := turnStarts["ACME-2"]
		working := record.StateCount{Count: 2, Oldest: &oldestTurn}
		waitingParent := record.StateCount{Count: 1, Oldest: &fixedNow}
		want := record.SlotsReading{InUse: 2, Cap: 5, Working: working, StartedWithoutSlot: waitingParent}
		want.Line = record.SlotsLine(want)
		if got, wanted := slotsReadingSaid(t, *notice.Slots), slotsReadingSaid(t, want); got != wanted {
			t.Fatalf("the tick notice's slots = %s, want %s", got, wanted)
		}
	})
}
