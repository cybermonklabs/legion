package admit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/projection"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
)

func slotsReadingSaid(t *testing.T, reading record.SlotsReading) string {
	t.Helper()
	encoded, err := json.Marshal(reading)
	if err != nil {
		t.Fatalf("marshal the slots reading: %v", err)
	}
	return string(encoded)
}

// The tick reads the slots for the daemon's log and sends the controller nothing
// (dispatch://INFRA-3570/spec#b-w-engine-controller-feeds).
func TestTheTickLogsTheSlotsLine(t *testing.T) {
	t.Parallel()
	const slotCap = 4
	pool := migratedPool(t)
	steps := config.DesignGate("").Steps()
	var logged bytes.Buffer
	admission := newAdmissionForProject(t, acmeProject, slotCap, steps, slog.New(slog.NewJSONHandler(&logged, nil)))
	registerControllerFor(t, pool, acmeProject)

	seedSlottedInPhase(t, pool, acmeProject, "ACME-1", "a", phase.Implementing, nil)
	approvedGate(t, pool, "ACME-1")
	seedSlottedInPhase(t, pool, acmeProject, "ACME-2", "c", phase.Held, func(issue *record.Issue) {
		issue.Hold = &record.Hold{From: phase.Implementing}
	})
	approvedGate(t, pool, "ACME-2")
	personSince := fixedNow.Add(-2 * time.Hour)
	seedSlottedInPhase(t, pool, acmeProject, "ACME-3", "d", phase.AwaitingPerson, func(issue *record.Issue) {
		issue.Awaiting = &record.Awaiting{Ask: "ask-3", Since: record.EventMark{Seq: 5, At: personSince}}
	})
	seedSlottedInPhase(t, pool, acmeProject, "ACME-5", "e", phase.Implementing, nil)
	approvedGate(t, pool, "ACME-5")
	seedSlottedInPhase(t, pool, acmeProject, "ACME-6", "f", phase.Implementing, func(issue *record.Issue) {
		issue.Resolved = record.Resolved{Priority: record.P0, From: "OTHER-9", Known: true}
	})
	approvedGate(t, pool, "ACME-6")
	turnStart := fixedNow.Add(-30 * time.Minute)
	records := claimStore(t, pool)
	if _, err := records.PutClaim(context.Background(), supervise.Claim{Token: acmeToken(t, "ACME-5", claim.RoleImplementer),
		Project: acmeProjectToken(t), Tree: "ACME-5", Issue: "ACME-5", Role: claim.RoleImplementer, TreeEpoch: 1, Generation: 1,
		State: supervise.StateWorking, Session: "ses_implementer_5", LastTurnStart: turnStart}); err != nil {
		t.Fatalf("record the implementer's claim of ACME-5: %v", err)
	}
	seedWaitingForProject(t, pool, acmeProject, "ACME-4", "b")
	seedFixtureRank(t, pool, admission)

	tick(t, pool, admission, "tick-slots")

	assertControllerNotices(t, pool, nil)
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
	ticked := line.Slots
	want := record.SlotsReading{
		InUse: 5, Cap: slotCap, P0: 1,
		Working:           record.StateCount{Count: 1, Oldest: &turnStart},
		Stopped:           record.StateCount{Count: 1},
		Person:            record.StateCount{Count: 1, Oldest: &personSince},
		Idle:              record.StateCount{Count: 2, Oldest: &fixedNow},
		BelowFirstWaiting: &record.BelowFirstWaiting{Count: 3, First: "ACME-4"},
	}
	want.Line = record.SlotsLine(want)
	if got, wanted := slotsReadingSaid(t, *ticked), slotsReadingSaid(t, want); got != wanted {
		t.Fatalf("the tick's slots reading = %s, want %s", got, wanted)
	}
	if !strings.HasPrefix(ticked.Line, "slots: 5 of 4 in use (1 P0): 1 working") ||
		!strings.Contains(ticked.Line, "ACME-4, which waits for a slot.") {
		t.Fatalf("the tick's line is %q, want the slots line naming 5 of 4 in use, 1 of them P0, and ACME-4 waiting", ticked.Line)
	}

	var stated *record.SlotsReading
	inTx(t, pool, func(tx pgx.Tx) {
		claims, err := testpg.ClaimSnapshotTx(context.Background(), records, tx, acmeProjectToken(t))
		if err != nil {
			t.Fatalf("read the claims: %v", err)
		}
		state, err := projection.Project(context.Background(), projection.Inputs{
			Tx: tx, Store: record.NewStore(), Project: acmeProject, Steps: steps, Claims: claims,
			HolderClaims: record.HolderClaimsOf(claims), Now: fixedNow, Cap: slotCap,
		})
		if err != nil {
			t.Fatalf("project the state: %v", err)
		}
		stated = state.Admission.Slots
	})
	if stated == nil {
		t.Fatalf("the state over the same records carries no admission.slots, while the tick logged %s", lines[0])
	}
	if got, tickedSaid := slotsReadingSaid(t, *stated), slotsReadingSaid(t, *ticked); got != tickedSaid {
		t.Fatalf("the state's admission.slots = %s and the tick's slots reading = %s: one reading of one project reads the same wherever it is read", got, tickedSaid)
	}
}

type unreadHolderClaims struct {
	record.Store
	reads int
}

func (s *unreadHolderClaims) HolderClaims(ctx context.Context, tx pgx.Tx, _, _ string) ([]record.HolderClaim, error) {
	s.reads++
	var quotient int
	if err := tx.QueryRow(ctx, "select 1/0").Scan(&quotient); err != nil {
		return nil, fmt.Errorf("read the slot holders' claims: %w", err)
	}
	return nil, errors.New("select 1/0 answered a row")
}

func TestATickWhoseSlotsReadingFailsStillPromotesAndLogsTheFailure(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	var logged bytes.Buffer
	admission := newAdmission(t, 2, slog.New(slog.NewJSONHandler(&logged, nil)))
	unread := &unreadHolderClaims{Store: admission.store}
	admission.store = unread
	registerController(t, pool)

	seedSlotted(t, pool, "LEGION-208", "A")
	putIssue(t, pool, record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: testProject, Title: "LEGION-209", Tree: "LEGION-208", Phase: phase.Admitted, Generation: 1, Status: "todo", Rank: "C"})
	seedMirror(t, pool, "LEGION-209", "todo", "LEGION-300")
	seedMirror(t, pool, "LEGION-300", "in_progress")
	seedWaiting(t, pool, "LEGION-211", "B")
	seedMirror(t, pool, "LEGION-211", "todo", "LEGION-301")
	seedWaiting(t, pool, "LEGION-212", "D")
	seedFixtureRank(t, pool, admission)

	if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "controller", "tick-unread", intake.ControllerTick{}, engineStub{}, admission); err != nil {
		t.Fatalf("the tick whose slots reading failed = %v, want its fact to commit as it would without the reading", err)
	}
	if unread.reads != 1 {
		t.Fatalf("the tick read the slot holders' claims %d times, want 1, the read that fails", unread.reads)
	}
	var marked int
	if err := pool.QueryRow(context.Background(), `select count(*) from processed_events where source = 'controller' and event_id = 'tick-unread'`).Scan(&marked); err != nil {
		t.Fatalf("read the tick's mark: %v", err)
	}
	if marked != 1 {
		t.Fatalf("the tick's fact is marked %d times, want 1: its fact commits", marked)
	}
	assertSlots(t, pool, []record.Slot{{Issue: "LEGION-208", Index: 0, AdmittedAt: fixedNow}, {Issue: "LEGION-212", Index: 1, AdmittedAt: fixedNow}})
	assertWaiting(t, pool, []string{"LEGION-211"})

	assertControllerNotices(t, pool, nil)

	if loggedMessage(t, &logged, "admission: slots reading") {
		t.Fatalf("the daemon logged a slots reading for a tick whose reading failed:\n%s", logged.String())
	}
	failures := loggedLines(t, &logged, "admission: slots reading failed")
	if len(failures) != 1 {
		t.Fatalf("the daemon logged %d lines of the failed slots reading, want 1:\n%s", len(failures), logged.String())
	}
	var failure struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(failures[0], &failure); err != nil || !strings.Contains(failure.Error, "division by zero") {
		t.Fatalf("the failed slots reading's line = %s (%v), want its error, the division by zero", failures[0], err)
	}
}
