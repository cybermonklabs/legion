package workflow

import (
	"bytes"
	"context"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// statesRepo is the repository the check states of these tests are on.
const statesRepo = "sjawhar/legion"

// heldStates is what the record holds of issue's checks at head of statesRepo, read through
// record.Store as a later reader reads it, and how many processed records it holds of eventID.
func heldStates(t *testing.T, pool *pgxpool.Pool, issue, head, eventID string) (record.HeadStates, int) {
	t.Helper()
	var held record.HeadStates
	var processed int
	seedRecord(t, pool, func(tx pgx.Tx) error {
		var records record.Store = record.NewStore()
		var err error
		if held, err = records.HeadStates(t.Context(), tx, issue, statesRepo, head); err != nil {
			return err
		}
		return tx.QueryRow(t.Context(), `select count(*) from processed_events where source = 'dispatch' and event_id = $1`, eventID).Scan(&processed)
	})
	return held, processed
}

// heldLine is the line the engine logs for a state event that changed a row.
const heldLine = "workflow: a check state is held"

// A check.state_changed event of an issue the workflow records, applied through intake.ApplyFact
// and the engine as the live consumer applies a fact, leaves the head's set and the check's state
// in the record, which record.Store's HeadStates reads back, beside the event's record as
// processed, logs that it is held, and moves nothing. A later event of the same check at a lower
// Dispatch sequence changes nothing and logs nothing. An event of an issue the workflow does not
// record is held the same way, so the issue's first testing move reads it, and records no issue.
// Before the fact's transaction, ReadFact neither reads an agent's totals nor opens a transaction
// to look for the agents, since the fact starts and ends no step.
func TestAStateEventReachesTheRecordThroughTheEngine(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: statesRepo, DefaultBranch: "main", GitHubRepo: statesRepo,
		Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Testing, Generation: 1, Status: PhaseStatus(phase.Testing), Rank: "U"}, phase.Testing)
	var logged bytes.Buffer
	engine := testEngine(config.DesignGateRootIssues, slog.New(slog.NewTextHandler(&logged, nil)))
	at := time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)
	apply := func(eventID string, fact intake.DispatchCheckState) {
		t.Helper()
		if result, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "dispatch", eventID, fact, engine, admissionStub{}); err != nil || result.Refusal != nil {
			t.Fatalf("apply the state event %s: %+v, %v", eventID, result.Refusal, err)
		}
	}

	const first = "dispatch-event:LEGION-208:1003"
	firstFact := intake.DispatchCheckState{Key: "LEGION-208", Mark: record.EventMark{Seq: 1003, At: at}, Serial: 3, Repo: statesRepo, Head: headOne,
		Checks: []string{"k1", "k2"}, Check: "k1", State: "no", Reason: "fail", Roles: []string{"implementer"}, CICase: "not_completed"}
	apply(first, firstFact)
	want := record.HeadStates{Checks: []string{"k1", "k2"}, States: map[string]record.HeldCheckState{"k1": {Issue: "LEGION-208", Repo: statesRepo,
		Head: headOne, Check: "k1", State: "no", Reason: "fail", Roles: []string{"implementer"}, CICase: "not_completed", Seq: 1003}}}
	if held, processed := heldStates(t, pool, "LEGION-208", headOne, first); !reflect.DeepEqual(held, want) || processed != 1 {
		t.Fatalf("after the event the record holds %#v and %d processed records; want %#v and the record", held, processed, want)
	}
	if got := strings.Count(logged.String(), heldLine); got != 1 {
		t.Fatalf("after the first event the engine logged %q %d times, want once:\n%s", heldLine, got, logged.String())
	}

	const late = "dispatch-event:LEGION-208:1002"
	apply(late, intake.DispatchCheckState{Key: "LEGION-208", Mark: record.EventMark{Seq: 1002, At: at}, Serial: 2, Repo: statesRepo, Head: headOne,
		Checks: []string{"k1"}, Check: "k1", State: "yes", Roles: []string{"tester"}})
	if held, processed := heldStates(t, pool, "LEGION-208", headOne, late); !reflect.DeepEqual(held, want) || processed != 1 {
		t.Fatalf("after the late event of sequence 1002 the record holds %#v and %d processed records of it; want %#v kept and the record",
			held, processed, want)
	}
	if got := strings.Count(logged.String(), heldLine); got != 1 {
		t.Fatalf("after the late event the engine logged %q %d times, want once: the late event changed no row:\n%s", heldLine, got, logged.String())
	}

	var got *record.Issue
	seedRecord(t, pool, func(tx pgx.Tx) error {
		var err error
		got, err = record.NewStore().Issue(t.Context(), tx, "LEGION-208")
		return err
	})
	if got == nil || got.Phase != phase.Testing {
		t.Fatalf("LEGION-208 after its state events = %+v, want it still in testing: a state moves nothing", got)
	}

	reader := testEngine(config.DesignGateRootIssues, nil)
	totals := 0
	reader.cfg.ReadTotals = func(context.Context, []claim.Token) (FactReads, FactPendingFinals) {
		totals++
		return nil, nil
	}
	counted := &beginCounter{Pool: pool}
	reader.ReadFact(t.Context(), counted, firstFact)
	if counted.begun != 0 || totals != 0 {
		t.Fatalf("before the state event's transaction ReadFact began %d transactions and read totals %d times, want neither: it starts and ends no step",
			counted.begun, totals)
	}

	const stranger = "dispatch-event:LEGION-999:1004"
	apply(stranger, intake.DispatchCheckState{Key: "LEGION-999", Mark: record.EventMark{Seq: 1004, At: at}, Serial: 1, Repo: statesRepo, Head: headOne,
		Checks: []string{"k1"}, Check: "k1", State: "yes", Roles: []string{"tester"}})
	wantStranger := record.HeadStates{Checks: []string{"k1"}, States: map[string]record.HeldCheckState{"k1": {
		Issue: "LEGION-999", Repo: statesRepo, Head: headOne, Check: "k1", State: "yes",
		Roles: []string{"tester"}, Seq: 1004,
	}}}
	if held, processed := heldStates(t, pool, "LEGION-999", headOne, stranger); !reflect.DeepEqual(held, wantStranger) || processed != 1 {
		t.Fatalf("an event of unrecorded LEGION-999 left %#v and %d processed records; want %#v and the record",
			held, processed, wantStranger)
	}
	var strangerIssue *record.Issue
	seedRecord(t, pool, func(tx pgx.Tx) error {
		var err error
		strangerIssue, err = record.NewStore().Issue(t.Context(), tx, "LEGION-999")
		return err
	})
	if strangerIssue != nil {
		t.Fatalf("the event of unrecorded LEGION-999 recorded it as %+v, want no record", strangerIssue)
	}
}

func TestCheckStatesAreHeldWithoutLoadingCoreForAClosedIssue(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		at   phase.Phase
		want int
	}{{"running", phase.Testing, 1}, {"closed", phase.Done, 0}} {
		t.Run(tc.name, func(t *testing.T) {
			const key = "LEGION-208"
			pool := migratedPool(t)
			seedAt(t, pool, record.Issue{Key: key, Repo: statesRepo, GitHubRepo: statesRepo, DefaultBranch: "main", Tree: key,
				Project: "LEGION", Title: "check states", Phase: tc.at, Status: PhaseStatus(tc.at), Generation: 1, Rank: "U"}, tc.at)
			engine := stepEngine(nil)
			spy := &countTestingEvents{CoreEvents: engine.coreEvents}
			engine.coreEvents = spy
			const event = "check-state-test"
			applyFactOf(t, pool, engine, "dispatch", event, intake.DispatchCheckState{
				Key: key, Repo: statesRepo, Head: headOne, Serial: 1, Mark: record.EventMark{Seq: 1},
				Check: "build", Checks: []string{"build"}, State: "no", Reason: "fail", CICase: "failure",
			})
			held, processed := heldStates(t, pool, key, headOne, event)
			if processed != 1 || held.States["build"].State != "no" {
				t.Fatalf("fixture did not apply the real state event: processed=%d, states=%+v", processed, held)
			}
			if spy.calls != tc.want {
				t.Fatalf("core testing loads at %s = %d, want %d", tc.at, spy.calls, tc.want)
			}
		})
	}
}

type countTestingEvents struct {
	CoreEvents
	calls int
}

func (s *countTestingEvents) Testing(ctx context.Context, tx pgx.Tx, issue, key, cause string, wait record.TestingWait) error {
	s.calls++
	return s.CoreEvents.Testing(ctx, tx, issue, key, cause, wait)
}

// beginCounter is a pool that counts each transaction begun on it.
type beginCounter struct {
	*pgxpool.Pool
	begun int
}

func (p *beginCounter) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	p.begun++
	return p.Pool.BeginTx(ctx, options)
}
