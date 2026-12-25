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

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

const statesRepo = "sjawhar/legion"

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

const heldLine = "workflow: a check state is held"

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

type beginCounter struct {
	*pgxpool.Pool
	begun int
}

func (p *beginCounter) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	p.begun++
	return p.Pool.BeginTx(ctx, options)
}

func ciSettledMessages(t *testing.T, pool *pgxpool.Pool, head string) []record.RoleMessage {
	t.Helper()
	var told []record.RoleMessage
	for _, message := range roleMessagesOf(t, pool, "LEGION-208") {
		if strings.Contains(message.Body, "CI settled") && strings.Contains(message.Body, head) {
			told = append(told, message)
		}
	}
	return told
}

func toldOncePerRole(t *testing.T, told []record.RoleMessage, why string) {
	t.Helper()
	seen := map[string]bool{}
	for _, message := range told {
		if seen[message.Role] {
			t.Fatalf("%s was told CI settled more than once in %+v, want once: %s", message.Role, told, why)
		}
		seen[message.Role] = true
	}
}

func TestCISettledIsToldOnlyWhenDispatchsSettledAnswerOfTheHeadChanges(t *testing.T) {
	t.Parallel()
	unchanged := func(t *testing.T, pool *pgxpool.Pool, want []record.RoleMessage, after string) {
		t.Helper()
		if got := ciSettledMessages(t, pool, headOne); !slices.Equal(got, want) {
			t.Fatalf("after %s the CI settled messages are %+v, want the %d Dispatch's unchanged answer was told in, %+v", after, got, len(want), want)
		}
	}

	t.Run("GitHub's snapshots of the head after Dispatch settled", func(t *testing.T) {
		t.Parallel()
		pool, _, apply := uncheckedRound(t)
		apply("dispatch-event:LEGION-208:1001", heldAnswer(1001, statesRepo, headOne, "k1", dispatchPassed, "k1"))
		told := ciSettledMessages(t, pool, headOne)
		for i, snapshot := range []intake.Fact{
			settledRunsAt(headOne, 1, []record.AttemptRun{{Name: "unit", ID: 1}}),
			settledRunsAt(headOne, 2, []record.AttemptRun{{Name: "unit", ID: 2}}, "unit"),
			settledRunsAt(headOne, 3, []record.AttemptRun{{Name: "unit", ID: 3}, {Name: "lint", ID: 3}}),
			settledRunsAt(headOne, 1, []record.AttemptRun{{Name: "unit", ID: 1}}),
		} {
			apply(fmt.Sprintf("settled-%d", i+1), snapshot)
			unchanged(t, pool, told, fmt.Sprintf("GitHub's snapshot %d of the head", i+1))
		}
		if len(told) == 0 {
			t.Fatalf("Dispatch's settled pass of the head was told to nobody, want it told: role messages %+v", roleMessagesOf(t, pool, "LEGION-208"))
		}
		toldOncePerRole(t, told, "Dispatch settled one answer for the head")
	})

	t.Run("Dispatch's answer delivered again, then changed", func(t *testing.T) {
		t.Parallel()
		pool, _, apply := uncheckedRound(t)
		apply("dispatch-event:LEGION-208:1001", heldAnswer(1001, statesRepo, headOne, "k1", dispatchPending, "k1"))
		if told := ciSettledMessages(t, pool, headOne); len(told) != 0 {
			t.Fatalf("a pending answer was told as CI settled %+v, want nothing: k1 has no result yet", told)
		}
		apply("dispatch-event:LEGION-208:1002", heldAnswer(1002, statesRepo, headOne, "k1", dispatchPassed, "k1"))
		first := ciSettledMessages(t, pool, headOne)
		if len(first) == 0 {
			t.Fatalf("Dispatch's settled pass of the head was told to nobody, want it told: role messages %+v", roleMessagesOf(t, pool, "LEGION-208"))
		}
		toldOncePerRole(t, first, "Dispatch settled one answer for the head")
		apply("dispatch-event:LEGION-208:1003", heldAnswer(1003, statesRepo, headOne, "k1", dispatchPassed, "k1"))
		unchanged(t, pool, first, "Dispatch's same pass delivered again")

		apply("dispatch-event:LEGION-208:1004", heldAnswer(1004, statesRepo, headOne, "k1", dispatchFailed, "k1"))
		changed := ciSettledMessages(t, pool, headOne)
		if len(changed) <= len(first) {
			t.Fatalf("after Dispatch's answer of the head changed from a pass to a failure the CI settled messages are %+v, want more than the %d of the pass", changed, len(first))
		}
		toldOncePerRole(t, changed[len(first):], "Dispatch settled one changed answer for the head")
		apply("dispatch-event:LEGION-208:1005", heldAnswer(1005, statesRepo, headOne, "k1", dispatchFailed, "k1"))
		unchanged(t, pool, changed, "Dispatch's same failure delivered again")
	})
}
