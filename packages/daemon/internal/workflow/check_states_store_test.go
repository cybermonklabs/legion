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

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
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

func TestTheImplementerHearsTheCurrentCheckFailureBeforeSettlement(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	pool := migratedPool(t)
	seedAt(t, pool, record.Issue{Key: issue, Repo: statesRepo, DefaultBranch: "main", GitHubRepo: statesRepo,
		Tree: issue, Project: "LEGION", Title: "root", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U"}, phase.Testing)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: issue, Repo: statesRepo,
		Number: 42, Branch: "legion/" + issue, HeadSHA: headOne})
	seedPhase(t, pool, record.PhaseRow{Issue: issue, Role: claim.RoleImplementer, Claim: "implement-claim"})
	seedPhase(t, pool, record.PhaseRow{Issue: issue, Role: claim.RoleTester, Claim: "tester-claim"})
	engine := mergingEngine()
	event := intake.DispatchCheckState{Key: issue, Repo: statesRepo, Head: headOne, PullRequests: []int{42},
		Checks: []string{"k1", "k2"}, Check: "k1", State: "no", Reason: "no_result", CICase: "not_completed",
		Mark: record.EventMark{Seq: 1001, At: stepClock}}
	applyRefusingNothing(t, pool, engine, event)
	event.Check = "k2"
	event.Mark.Seq++
	applyRefusingNothing(t, pool, engine, event)
	event.Check, event.CICase, event.Reason, event.Head = "k1", "failure", "fail", "former-head"
	event.Results = []string{"ci-run:7"}
	event.FailedCIRunIDs = []int64{7}
	event.Mark.Seq++
	applyRefusingNothing(t, pool, engine, event)
	if messages := roleMessagesOf(t, pool, issue); len(messages) != 0 {
		t.Fatalf("a pending check or a former head sent %v, want no message", messages)
	}
	event.Head = headOne
	event.State, event.Reason = "unknown", "read_failed"
	event.Mark.Seq++
	applyRefusingNothing(t, pool, engine, event)
	messages := roleMessagesOf(t, pool, issue)
	if len(messages) != 1 || messages[0].Role != roleToken(t, claim.RoleImplementer) ||
		!strings.Contains(messages[0].Body, headOne) || !strings.Contains(messages[0].Body, "k1") {
		t.Errorf("the failure with undecided check standing before settlement sent %+v, want one message naming the check and head to the implementer", messages)
	}
	event.State, event.Reason = "no", "fail"
	event.Mark.Seq++
	applyRefusingNothing(t, pool, engine, event)
	if again := roleMessagesOf(t, pool, issue); len(again) != 1 {
		t.Fatalf("a second event for the same failure sent %+v, want only the first message", again)
	}
	event.Check, event.State, event.Reason = "k2", "yes", ""
	event.Results = []string{"ci-run:12"}
	event.Mark.Seq++
	applyRefusingNothing(t, pool, engine, event)
	held, _ := heldStates(t, pool, issue, headOne, "")
	if held.States["k1"].CICase != "failure" || held.States["k2"].CICase != "failure" {
		t.Errorf("the direct and mapped checks must both hold the failure: %+v", held.States)
	}
	if again := roleMessagesOf(t, pool, issue); len(again) != 1 {
		t.Errorf("the same failed run with a different passing proof sent %+v, want just the direct check's notice", again)
	}
	event.Check = "k1"
	event.Results = nil
	event.FailedCIRunIDs = []int64{7, 9}
	event.Mark.Seq++
	applyRefusingNothing(t, pool, engine, event)
	if distinct := roleMessagesOf(t, pool, issue); len(distinct) != 2 || !strings.Contains(distinct[1].Body, `"k1"`) {
		t.Errorf("a different run under the same check sent %+v, want two notices in total", distinct)
	}
	event.Check, event.FailedCIRunIDs = "k2", []int64{9}
	event.Mark.Seq++
	applyRefusingNothing(t, pool, engine, event)
	if again := roleMessagesOf(t, pool, issue); len(again) != 2 {
		t.Errorf("run 9 was already reported as part of a mapped result: %+v", again)
	}
	applyRefusingNothing(t, pool, engine,
		settledRunsAt(headOne, 1, []record.AttemptRun{{Name: "unit", ID: 7}, {Name: "integration", ID: 8}}, "unit", "integration"))
	var reports []string
	for _, message := range roleMessagesOf(t, pool, issue) {
		if message.Role == roleToken(t, claim.RoleImplementer) {
			reports = append(reports, message.Body)
		}
	}
	if len(reports) != 3 || strings.Contains(reports[2], `"unit"`) || !strings.Contains(reports[2], `"integration"`) {
		t.Fatalf("the suite settlement sent the implementer %+v, want a summary with the other failure but not a repeat of run 7", reports)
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
