package admit

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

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
			if _, err := claims.PutClaim(context.Background(), supervise.Claim{Token: acmeToken(t, key, claim.RoleImplementer),
				Project: acmeProjectToken(t), Tree: "ACME-1", Issue: key, Role: claim.RoleImplementer, Generation: 1,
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

		var logged bytes.Buffer
		tickThrough(t, pool, ruledAdmission(t, 5, rule, slog.New(slog.NewJSONHandler(&logged, nil))), "tick")
<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
=======
		assertControllerNotices(t, pool, nil)
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31

		lines := loggedLines(t, &logged, "admission: slots reading")
		if len(lines) != 1 {
			t.Fatalf("the tick logged %d slots readings, want 1:\n%s", len(lines), logged.String())
		}
		var line struct {
			Slots *record.SlotsReading `json:"slots"`
		}
		if err := json.Unmarshal(lines[0], &line); err != nil || line.Slots == nil {
			t.Fatalf("the slots reading's log line carries no reading (%v): %s", err, lines[0])
		}
		oldestTurn := turnStarts["ACME-2"]
		working, person := record.StateCount{Count: 2, Oldest: &oldestTurn}, record.StateCount{Count: 2, Oldest: &askSince}
		waitingParent := record.StateCount{Count: 1, Oldest: &fixedNow}
		want := record.SlotsReading{InUse: 4, Cap: 5, Working: working, Person: person, StartedWithoutSlot: waitingParent}
		want.Line = record.SlotsLine(want)
		if got, wanted := slotsReadingSaid(t, *line.Slots), slotsReadingSaid(t, want); got != wanted {
			t.Fatalf("the tick's slots reading = %s, want %s", got, wanted)
		}
	})
}
