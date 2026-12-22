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

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/projection"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func loggedSlotsReading(t *testing.T, logged *bytes.Buffer) record.SlotsReading {
	t.Helper()
	lines := loggedLines(t, logged, "admission: slots reading")
	if len(lines) != 1 {
		t.Fatalf("got %d slots readings, want one:\n%s", len(lines), logged)
	}
	var entry struct {
		Slots *record.SlotsReading `json:"slots"`
	}
	if err := json.Unmarshal(lines[0], &entry); err != nil || entry.Slots == nil {
		t.Fatalf("decode slots reading: %v: %s", err, lines[0])
	}
	return *entry.Slots
}

func slotsReadingSaid(t *testing.T, reading record.SlotsReading) string {
	t.Helper()
	encoded, err := json.Marshal(reading)
	if err != nil {
		t.Fatalf("marshal the slots reading: %v", err)
	}
	return string(encoded)
}

// The committed log and the state route must agree about what the same slots are spent on.
func TestATickLogsTheSlotsReading(t *testing.T) {
	t.Parallel()
	const slotCap = 4
	pool := migratedPool(t)
	steps := config.DesignGate("").Steps()
	var logged bytes.Buffer
	admission := newAdmissionForProject(t, acmeProject, slotCap, steps, slog.New(slog.NewJSONHandler(&logged, nil)))
	registerControllerFor(t, pool, acmeProject)

	// A holder at implementing that took its slot at fixedNow and has had no turn: idle since
	// its slot's admittedAt.
	seedSlottedInPhase(t, pool, acmeProject, "ACME-1", "a", phase.Implementing, nil)
	approvedGate(t, pool, "ACME-1")
	// A holder its architect held from implementing: stopped, at a time the record does not hold.
	seedSlottedInPhase(t, pool, acmeProject, "ACME-2", "c", phase.Held, func(issue *record.Issue) {
		issue.Hold = &record.Hold{From: phase.Implementing}
	})
	approvedGate(t, pool, "ACME-2")
	// A root waiting on a person's answer to an ask since two hours before fixedNow. Its design
	// gate is not open, so the pass's reconciliation answers nothing of its wait.
	personSince := fixedNow.Add(-2 * time.Hour)
	seedSlottedInPhase(t, pool, acmeProject, "ACME-3", "d", phase.AwaitingPerson, func(issue *record.Issue) {
		issue.Awaiting = &record.Awaiting{Ask: "ask-3", Since: record.EventMark{Seq: 5, At: personSince}}
	})
	// A holder whose implementer has been in a turn for half an hour.
	seedSlottedInPhase(t, pool, acmeProject, "ACME-5", "e", phase.Implementing, nil)
	approvedGate(t, pool, "ACME-5")
	// A holder that starts outside the cap, P0 by the priority Dispatch resolves for it with
	// none of its own: it takes a slot beside the four the cap counts and has had no turn.
	seedSlottedInPhase(t, pool, acmeProject, "ACME-6", "f", phase.Implementing, func(issue *record.Issue) {
		issue.Resolved = record.Resolved{Priority: record.P0, From: "OTHER-9", Known: true}
	})
	approvedGate(t, pool, "ACME-6")
	turnStart := fixedNow.Add(-30 * time.Minute)
	records := claimStore(t, pool)
	if err := records.PutClaim(context.Background(), supervise.Claim{Token: acmeToken(t, "ACME-5", claim.RoleImplementer),
		Project: acmeProjectToken(t), Tree: "ACME-5", Issue: "ACME-5", Role: claim.RoleImplementer, TreeEpoch: 1, Generation: 1,
		State: supervise.StateWorking, Session: "ses_implementer_5", LastTurnStart: turnStart}); err != nil {
		t.Fatalf("record the implementer's claim of ACME-5: %v", err)
	}
	// A root waiting for its tree to be opened, ranked below ACME-1 and above the other three
	// holders, while the cap is full.
	seedWaitingForProject(t, pool, acmeProject, "ACME-4", "b")
	seedFixtureRank(t, pool, admission)

	tick(t, pool, admission, "tick-slots")

	reading := loggedSlotsReading(t, &logged)
	assertControllerNotices(t, pool, nil)
	want := record.SlotsReading{
		InUse: 5, Cap: slotCap, P0: 1,
		Working:           record.StateCount{Count: 1, Oldest: &turnStart},
		Stopped:           record.StateCount{Count: 1},
		Person:            record.StateCount{Count: 1, Oldest: &personSince},
		Idle:              record.StateCount{Count: 2, Oldest: &fixedNow},
		BelowFirstWaiting: &record.BelowFirstWaiting{Count: 3, First: "ACME-4"},
	}
	want.Line = record.SlotsLine(want)
	if got, wanted := slotsReadingSaid(t, reading), slotsReadingSaid(t, want); got != wanted {
		t.Fatalf("the logged slots = %s, want %s", got, wanted)
	}
	if !strings.HasPrefix(reading.Line, "slots: 5 of 4 in use (1 P0): 1 working") ||
		!strings.Contains(reading.Line, "ACME-4, which waits for a slot.") {
		t.Fatalf("the slots line = %q, want 5 of 4 in use, 1 of them P0, and ACME-4 waiting", reading.Line)
	}

	// The state's own reading over the same records, read through internal/projection.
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
		t.Fatal("state over the same records has no admission.slots")
	}
	if got, ticked := slotsReadingSaid(t, *stated), slotsReadingSaid(t, reading); got != ticked {
		t.Fatalf("admission.slots = %s, logged slots = %s; want the same reading", got, ticked)
	}
}

// unreadHolderClaims is the record store whose read of the slot holders' claims
// (record.Store.HolderClaims) fails as a real failed read does: it sends a statement Postgres
// refuses, `select 1/0`, on the transaction it is given, which aborts that transaction, and
// answers that statement's error. It counts its reads, so a test can say the read was made. Every
// other read and write is the real store's.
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

// A real SQL error in the diagnostic read must not roll back the tick's promotion.
func TestATickWhoseSlotsReadingFailsStillPromotes(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	var logged bytes.Buffer
	admission := newAdmission(t, 2, slog.New(slog.NewJSONHandler(&logged, nil)))
	unread := &unreadHolderClaims{Store: admission.store}
	admission.store = unread
	registerController(t, pool)

	// A running root, and a child of its tree held at admitted behind an issue still in progress.
	seedSlotted(t, pool, "LEGION-208", "A")
	putIssue(t, pool, record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: testProject, Title: "LEGION-209", Tree: "LEGION-208", Phase: phase.Admitted, Generation: 1, Status: "todo", Rank: "C"})
	seedMirror(t, pool, "LEGION-209", "todo", "LEGION-300")
	seedMirror(t, pool, "LEGION-300", "in_progress")
	// A root that waits on a Dispatch issue nobody has finished, so it keeps its place in the line,
	// and a root ranked below it, which the one free slot takes.
	seedWaiting(t, pool, "LEGION-211", "B")
	seedMirror(t, pool, "LEGION-211", "todo", "LEGION-301")
	seedWaiting(t, pool, "LEGION-212", "D")
	seedFixtureRank(t, pool, admission)

	if _, err := intake.ApplyFact(context.Background(), countedFixturePool(pool), "controller", "tick-unread", intake.ReconcileTick{}, engineStub{}, admission); err != nil {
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
