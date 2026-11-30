package workflow

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// statesRepo is the repository the check states of these tests are on.
const statesRepo = "sjawhar/legion"

// heldStates is what the record holds of issue's checks at head of statesRepo, read through
// record.Store as a later reader reads it, whether it holds issue's state event of serial, and how
// many processed records it holds of eventID.
func heldStates(t *testing.T, pool *pgxpool.Pool, issue, head string, serial int64, eventID string) (record.HeadStates, bool, int) {
	t.Helper()
	var held record.HeadStates
	var reached bool
	var processed int
	seedRecord(t, pool, func(tx pgx.Tx) error {
		var records record.Store = record.NewStore()
		var err error
		if held, err = records.HeadStates(t.Context(), tx, issue, statesRepo, head); err != nil {
			return err
		}
		if reached, err = records.StatesFenceReached(t.Context(), tx, issue, serial); err != nil {
			return err
		}
		return tx.QueryRow(t.Context(), `select count(*) from processed_events where source = 'dispatch' and event_id = $1`, eventID).Scan(&processed)
	})
	return held, reached, processed
}

// A check.state_changed event of an issue the workflow records, applied through intake.ApplyFact
// and the engine as the live consumer applies a fact, leaves the head's set, the check's state and
// the event's serial in the record, which record.Store's HeadStates and StatesFenceReached read
// back, beside the event's record as processed, and moves nothing. A later event of the same check
// at a lower Dispatch sequence changes nothing, and an event of an issue the workflow does not
// record is held nowhere.
func TestAStateEventReachesTheRecordThroughTheEngine(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedIssue(t, pool, record.Issue{Key: "LEGION-208", Repo: statesRepo, DefaultBranch: "main", GitHubRepo: statesRepo,
		Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Testing, Generation: 1, Status: PhaseStatus(phase.Testing), Rank: "U"})
	engine := testEngine(config.DesignGateRootIssues, nil)
	at := time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)
	apply := func(eventID string, fact intake.DispatchCheckState) {
		t.Helper()
		if result, err := intake.ApplyFact(context.Background(), pool, "dispatch", eventID, fact, engine, admissionStub{}); err != nil || result.Refusal != nil {
			t.Fatalf("apply the state event %s: %+v, %v", eventID, result.Refusal, err)
		}
	}

	const first = "dispatch-event:LEGION-208:1003"
	apply(first, intake.DispatchCheckState{Key: "LEGION-208", Mark: record.EventMark{Seq: 1003, At: at}, Repo: statesRepo, Head: headOne,
		PullRequests: []int{42}, Checks: []string{"k1", "k2"}, Check: "k1", CheckVersion: 1, State: "no", Reason: "fail",
		Roles: []string{"implementer"}, CICase: "not_completed", Serial: 3})
	want := record.HeadStates{Checks: []string{"k1", "k2"}, States: map[string]record.CheckState{"k1": {Issue: "LEGION-208", Repo: statesRepo,
		Head: headOne, Check: "k1", State: "no", Reason: "fail", Roles: []string{"implementer"}, CICase: "not_completed", Seq: 1003}}}
	held, reached, processed := heldStates(t, pool, "LEGION-208", headOne, 3, first)
	if !reflect.DeepEqual(held, want) || !reached || processed != 1 {
		t.Fatalf("after the event the record holds %#v, serial 3 %t and %d processed records; want %#v, the serial and the record",
			held, reached, processed, want)
	}

	const late = "dispatch-event:LEGION-208:1002"
	apply(late, intake.DispatchCheckState{Key: "LEGION-208", Mark: record.EventMark{Seq: 1002, At: at}, Repo: statesRepo, Head: headOne,
		PullRequests: []int{42}, Checks: []string{"k1"}, Check: "k1", CheckVersion: 1, State: "yes", Roles: []string{"tester"}, Serial: 2})
	if held, reached, processed := heldStates(t, pool, "LEGION-208", headOne, 3, late); !reflect.DeepEqual(held, want) || !reached || processed != 1 {
		t.Fatalf("after the late event of sequence 1002 the record holds %#v, serials through 3 %t and %d processed records of it; want %#v kept, the serials and the record",
			held, reached, processed, want)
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

	const stranger = "dispatch-event:LEGION-999:1004"
	apply(stranger, intake.DispatchCheckState{Key: "LEGION-999", Mark: record.EventMark{Seq: 1004, At: at}, Repo: statesRepo, Head: headOne,
		Checks: []string{"k1"}, Check: "k1", CheckVersion: 1, State: "yes", Roles: []string{"tester"}, Serial: 1})
	if held, reached, _ := heldStates(t, pool, "LEGION-999", headOne, 1, stranger); held.Checks != nil || len(held.States) != 0 || reached {
		t.Fatalf("an event of LEGION-999, which the workflow does not record, left %#v and serial 1 %t; want nothing held", held, reached)
	}
}
