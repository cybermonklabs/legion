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
// Dispatch sequence changes nothing and logs nothing, and an event of an issue the workflow does
// not record is held nowhere, though it leaves its record as processed too. Before the fact's
// transaction, ReadFact neither reads an agent's totals nor opens a transaction to look for the
// agents, since the fact starts and ends no step.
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
		if result, err := intake.ApplyFact(context.Background(), countedFixturePool(pool), "dispatch", eventID, fact, engine, admissionStub{}); err != nil || result.Refusal != nil {
			t.Fatalf("apply the state event %s: %+v, %v", eventID, result.Refusal, err)
		}
	}

	const first = "dispatch-event:LEGION-208:1003"
	firstFact := intake.DispatchCheckState{Key: "LEGION-208", Mark: record.EventMark{Seq: 1003, At: at}, Repo: statesRepo, Head: headOne,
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
	apply(late, intake.DispatchCheckState{Key: "LEGION-208", Mark: record.EventMark{Seq: 1002, At: at}, Repo: statesRepo, Head: headOne,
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
	apply(stranger, intake.DispatchCheckState{Key: "LEGION-999", Mark: record.EventMark{Seq: 1004, At: at}, Repo: statesRepo, Head: headOne,
		Checks: []string{"k1"}, Check: "k1", State: "yes", Roles: []string{"tester"}})
	if held, processed := heldStates(t, pool, "LEGION-999", headOne, stranger); held.Checks != nil || len(held.States) != 0 || processed != 1 {
		t.Fatalf("an event of LEGION-999, which the workflow does not record, left %#v and %d processed records; want nothing held and the record",
			held, processed)
	}
}

func TestAnApprovedCheckVersionRerunsOnlyTheStepThatPassedIt(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	const check = "k1"
	for _, role := range []claim.Role{claim.RoleTester, claim.RoleReviewer} {
		t.Run(string(role), func(t *testing.T) {
			t.Parallel()
			r := newRetroRig(t)
			r.root(t, phase.Admitted)
			seedStepsPlan(t, r.pool, issue, 1, "implementer", string(role))
			r.runTo(t, issue, phase.Merging)
			pr := recordedPR(t, r.pool, issue)
			if pr.State != record.PullRequestOpen || pr.HeadSHA != headOne {
				t.Fatalf("test requires an open pull request at %s, got %+v", headOne, pr)
			}

			before := taskOf(t, r.pool, r.engine, issue)
			starts := func() (all, open int) {
				t.Helper()
				err := r.pool.QueryRow(t.Context(), `select count(*),
					count(*) filter (where task = 'a' and place = 2 and role = $2 and run = 'open')
					from step_starts where issue = $1`, issue, string(role)).Scan(&all, &open)
				if err != nil {
					t.Fatalf("read starts: %v", err)
				}
				return all, open
			}
			original, open := starts()
			if before.Place.Kind != record.PlaceMerge || len(before.Reruns) != 0 || original == 0 || open != 0 {
				t.Fatalf("test requires a completed %s step at an open merge; got task %+v, %d starts, %d open",
					role, before, original, open)
			}
			assertStarts := func(what string, want int) {
				t.Helper()
				task := taskOf(t, r.pool, r.engine, issue)
				if task.Place != before.Place || task.State != before.State || !reflect.DeepEqual(task.Counts, before.Counts) {
					t.Fatalf("%s moved or returned task a: before %+v, after %+v", what, before, task)
				}
				if got, open := starts(); got != original+want || open != want || len(task.Reruns) != want ||
					want == 1 && task.Reruns[0] != 2 {
					t.Fatalf("%s left %d new starts, %d open %s starts and reruns %v; want %d new start at step 2",
						what, got-original, open, role, task.Reruns, want)
				}
			}
			apply := func(id string, seq int64, head string, version int, state, reason string) {
				t.Helper()
				fact := intake.DispatchCheckState{Key: issue, Mark: record.EventMark{Seq: seq, At: r.engine.Now()},
					Repo: statesRepo, Head: head, PullRequests: []int{pr.Number}, Checks: []string{check},
					Check: check, CheckVersion: version, State: state, Reason: reason, Roles: []string{string(role)}}
				result, err := intake.ApplyFact(t.Context(), countedFixturePool(r.pool), "dispatch", id, fact, r.engine, admissionStub{})
				if err != nil || result.Refusal != nil {
					t.Fatalf("apply %s: refusal %+v, error %v", id, result.Refusal, err)
				}
			}

			apply("initial-pass", 1002, headOne, 1, "yes", "")
			// Dispatch still reports the approved version while a draft check edit is pending.
			apply("effective-version-unchanged", 1003, headOne, 1, "yes", "")
			apply("late-approval-event", 1001, headOne, 2, "no", "no_result")
			assertStarts("a draft edit and an out-of-order event", 0)

			apply("old-head-pass", 1004, headTwo, 1, "yes", "")
			apply("old-head-version", 1005, headTwo, 2, "no", "no_result")
			assertStarts("a changed version on a head the pull request does not have", 0)

			apply("approved-version-changed", 1006, headOne, 2, "no", "no_result")
			assertStarts("a changed approved version on the same head", 1)
			apply("approved-version-changed", 1006, headOne, 2, "no", "no_result")
			apply("same-approved-version", 1007, headOne, 2, "no", "no_result")
			assertStarts("duplicates of the change", 1)
		})
	}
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
