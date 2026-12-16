package workflow

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/checkstatetest"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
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

// State events retain the newest set and check state by Dispatch sequence, including events that
// arrive before the issue is recorded. The event of an issue the workflow does not record is held
// the same way and records no issue.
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
		if result, err := intake.ApplyFact(context.Background(), pool, "dispatch", eventID, fact, engine, admissionStub{}); err != nil || result.Refusal != nil {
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
		t.Fatalf("LEGION-208 after its state events = %+v, want it still in testing: the tester has not completed", got)
	}

	seedArchitectClaim(t, pool, "LEGION-208")
	var agents []claim.Token
	engine.cfg.ReadTotals = func(_ context.Context, tokens []claim.Token) (FactReads, FactPendingFinals) {
		agents = append(agents, tokens...)
		return nil, nil
	}
	engine.ReadFact(t.Context(), pool, firstFact)
	if len(agents) != 0 {
		t.Fatalf("the state event read %v before the tester completed, want no agents", agents)
	}
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleTester, HandoffRecord: "test-1", HandoffCommit: headOne, StatesSerial: new(int64(0))})
	engine.ReadFact(t.Context(), pool, firstFact)
	if want := []claim.Token{"legion-legion-legion-208-architect"}; !slices.Equal(agents, want) {
		t.Fatalf("the state event read %v after the tester completed, want %v", agents, want)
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

// A state event's state, its head's set and its serial are written in the fact's own transaction,
// so they commit with the event's record as processed and never apart from it: a failure after
// the workflow's handler leaves none of them and no processed record, and the event applied again
// leaves all four. The event is the issue's first, serial 1, so the fence of serial 1 is reached
// exactly when its serial is held.
func TestAStateEventIsStoredInTheFactsOwnTransaction(t *testing.T) {
	t.Parallel()
	r := newStatesRig(t, phase.Testing)
	state := intake.DispatchCheckState{Check: "k1", State: "no", Reason: "fail", Roles: []string{"implementer"}, CICase: "not_completed",
		Checks: []string{"k1", "k2"}, Serial: 1}
	fact, _, err := intake.DecodeDispatchEvent("LEGION", "LEGION-208", checkstatetest.Event(t, "LEGION-208", statesRepo, headOne, checkstatetest.Seq(1), state))
	if err != nil {
		t.Fatalf("decode the state event: %v", err)
	}
	const eventID = "dispatch-event:LEGION-208:1001"
	stored := func() (record.HeadStates, bool, int) {
		var held record.HeadStates
		var reached bool
		var processed int
		seedRecord(t, r.pool, func(tx pgx.Tx) error {
			records := record.NewStore()
			var err error
			if held, err = records.HeadStates(context.Background(), tx, "LEGION-208", statesRepo, headOne); err != nil {
				return err
			}
			if reached, err = records.StatesFenceReached(context.Background(), tx, "LEGION-208", 1); err != nil {
				return err
			}
			return tx.QueryRow(context.Background(), `select count(*) from processed_events where source = 'dispatch' and event_id = $1`, eventID).Scan(&processed)
		})
		return held, reached, processed
	}

	if _, err := intake.ApplyFact(context.Background(), r.pool, "dispatch", eventID, fact, r.engine, laterHandlerFails{}); err == nil {
		t.Fatal("the state event applied with a failing handler after the workflow's, want the failure")
	}
	if held, reached, processed := stored(); held.Checks != nil || len(held.States) != 0 || reached || processed != 0 {
		t.Fatalf("after the failed apply the store holds the set %v, states %v, serial 1 %t and %d processed records; want none of them", held.Checks, held.States, reached, processed)
	}

	if result, err := intake.ApplyFact(context.Background(), r.pool, "dispatch", eventID, fact, r.engine); err != nil || result.Refusal != nil {
		t.Fatalf("apply the state event: %+v, %v", result.Refusal, err)
	}
	held, reached, processed := stored()
	want := record.HeldCheckState{Issue: "LEGION-208", Repo: statesRepo, Head: headOne, Check: "k1", State: "no", Reason: "fail", CICase: "not_completed",
		Roles: []string{"implementer"}, Seq: checkstatetest.Seq(1)}
	if !reflect.DeepEqual(held.Checks, []string{"k1", "k2"}) || !reflect.DeepEqual(held.States, map[string]record.HeldCheckState{"k1": want}) || !reached || processed != 1 {
		t.Fatalf("after the apply the store holds the set %v, states %+v, serial 1 %t and %d processed records; want [k1 k2], k1 %+v, the serial and the record", held.Checks, held.States, reached, processed, want)
	}
}

// betweenReadAndWrite is a handler whose read before a fact's transaction (intake.Reader) runs
// after the engine's own read. Its first read runs move, as a fact that commits between the
// engine's read and the transaction; each later one reads LEGION-208's phase and whether serial 2
// is held then (seen), which is what the attempt before it ended and held.
type betweenReadAndWrite struct {
	t        *testing.T
	pool     *pgxpool.Pool
	move     func()
	attempts int
	seen     []string
}

func (b *betweenReadAndWrite) ReadFact(ctx context.Context, _ store.TxPool, _ intake.Fact) context.Context {
	b.t.Helper()
	if b.attempts++; b.attempts == 1 {
		if b.move != nil {
			b.move()
		}
		return ctx
	}
	var at string
	var held bool
	if err := b.pool.QueryRow(ctx, `select phase, exists (select from check_state_serials where issue = key and serial = 2) from issues where key = 'LEGION-208'`).
		Scan(&at, &held); err != nil {
		b.t.Fatalf("read LEGION-208 at attempt %d: %v", b.attempts, err)
	}
	b.seen = append(b.seen, fmt.Sprintf("%s, serial 2 held %t", at, held))
	return ctx
}

func (*betweenReadAndWrite) Apply(context.Context, pgx.Tx, intake.Fact) (intake.Result, error) {
	return intake.Result{}, nil
}

// A check state event's transaction ends the testing step only on the read made for that step.
// LEGION-208 stands in testing at headOne with k1, its head's one check, yes at serial 1, and the
// event of serial 2, k1 yes again, reaches the fence of the tester's completion, which names
// serial 2, and passes the step. The engine reads LEGION-208's agents before the event's
// transaction (Engine.ReadFact), and in each row the step moves, or does not, before the
// transaction runs on that read (betweenReadAndWrite). Where nothing moves, the one attempt
// passes the step: the control that the event ends a step at all. Where the tester's completion
// is applied after the read, which found the move unable to decide and read no agent, and where a
// later entry of testing's tester completes after the read, made for the earlier entry, the
// transaction ends nothing and holds nothing, so the next attempt finds LEGION-208 in testing with
// serial 2 not held, and that attempt, on its own read, passes the step. Control: with the
// comparison in staleTestingRead removed, each moved row's one attempt passes the step on the
// read made before the move.
func TestAStateEventEndsNoStepOnAReadMadeForAnother(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		completed bool
		move      func(r *statesRig)
		seen      []string
	}{
		{name: "nothing moves", completed: true},
		{name: "the tester completes", move: func(r *statesRig) { r.complete(headOne, 2) }, seen: []string{"testing, serial 2 held false"}},
		{name: "a later entry of testing completes", completed: true, seen: []string{"testing, serial 2 held false"}, move: func(r *statesRig) {
			row := roleRowOf(r.t, r.pool, r.engine, "LEGION-208", claim.RoleTester)
			row.Entry++
			row.HandoffRecord, row.CompletedAt = "test-2", row.CompletedAt.Add(time.Minute)
			seedPhase(r.t, r.pool, row)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newStatesRig(t, phase.Testing)
			seedArchitectClaim(t, r.pool, "LEGION-208")
			r.states(headOne, 1, ofSet(passOf("k1", "tester"), "k1"))
			if tc.completed {
				r.complete(headOne, 2)
			}
			assertPhase(t, r.pool, phase.Testing)
			r.engine.cfg.ReadTotals = func(context.Context, []claim.Token) (FactReads, FactPendingFinals) { return nil, nil }
			between := &betweenReadAndWrite{t: t, pool: r.pool}
			if tc.move != nil {
				between.move = func() { tc.move(r) }
			}
			fact, id := checkstatetest.Decoded(t, "LEGION-208", statesRepo, headOne, intake.DispatchCheckState{Check: "k1", State: "yes",
				Roles: []string{"tester"}, Checks: []string{"k1"}, Serial: 2})
			if result, err := intake.ApplyFact(context.Background(), r.pool, "dispatch", id, fact, r.engine, between, admissionStub{}); err != nil || result.Refusal != nil {
				t.Fatalf("apply the state event of serial 2: %+v, %v", result.Refusal, err)
			}
			if want := len(tc.seen) + 1; between.attempts != want || !slices.Equal(between.seen, tc.seen) {
				t.Fatalf("the state event took %d attempts, seeing %q before each after the first; want %d, seeing %q: an attempt on a read made before the move ends nothing",
					between.attempts, between.seen, want, tc.seen)
			}
			assertPhase(t, r.pool, phase.Reviewing)
		})
	}
}

// A check.state_changed event of an issue the workflow does not record yet is held — the head's
// set, the check's state and the serial, behind the same lower-sequence guards — and decides
// nothing, since there is no move. When the workflow then records the issue in testing and the
// tester completes naming the serial those early events reached, the move decides from the held
// states: the fence of serial 1 is reached from the events held before the issue was recorded.
// This is the shape an issue leaves whose first state events the live consumer took before the
// workflow recorded it.
func TestAnUnrecordedIssuesStateEventsAreHeldAndMoveTheLaterCompletionWithNoRead(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	var logged bytes.Buffer
	engine := testEngine(config.DesignGateRootIssues, slog.New(slog.NewJSONHandler(&logged, nil)))
	applyStates(t, pool, engine, "LEGION-208", statesRepo, headOne, 1, passOf("k1", "tester"), passOf("k2", "tester"))

	var held record.HeadStates
	var reachedOne bool
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		var err error
		if held, err = records.HeadStates(context.Background(), tx, "LEGION-208", statesRepo, headOne); err != nil {
			return err
		}
		reachedOne, err = records.StatesFenceReached(context.Background(), tx, "LEGION-208", 1)
		return err
	})
	if !reflect.DeepEqual(held.Checks, []string{"k1", "k2"}) || held.States["k1"].State != "yes" || held.States["k2"].State != "yes" || !reachedOne {
		t.Fatalf("the events of unrecorded LEGION-208 left the set %v, states %+v and serial 1 %t; want [k1 k2], both yes, and the serial held", held.Checks, held.States, reachedOne)
	}

	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: statesRepo, DefaultBranch: "main", GitHubRepo: statesRepo, Tree: "LEGION-208", Project: "LEGION",
		Title: "root", Phase: phase.Testing, Generation: 1, Status: PhaseStatus(phase.Testing), Rank: "U"}, phase.Testing)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: statesRepo, Number: 42, Branch: "legion/LEGION-208",
		HeadSHA: headOne, CheckedHead: headOne, Failing: []string{}})
	tester := wakeTokenOf(t, "LEGION-208", claim.RoleTester)
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleTester, Claim: tester})
	result, err := intake.ApplyFact(context.Background(), pool, "api", "test-complete", intake.HandoffComplete{
		Generation: 1, Issue: "LEGION-208", Role: claim.RoleTester, Claim: tester, Summary: "Every check passes.",
		Commit: headOne, HandoffRecord: "test-1", HandoffVersion: 1, StatesSerial: new(int64(2)),
	}, engine, admissionStub{})
	if err != nil || result.Refusal != nil {
		t.Fatalf("apply the tester's completion: %+v, %v", result.Refusal, err)
	}
	assertPhase(t, pool, phase.Reviewing)
}
