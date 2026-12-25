package supervise

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func (h *harness) report(sequence uint64, refused bool, message string) {
	h.t.Helper()
	h.must(RequestTurnOutcome{
		Claim: h.token, Generation: h.generation(), Sequence: sequence, Refused: refused, Message: message,
	})
}

func (h *harness) wantRefusedRun(want int) {
	h.t.Helper()
	if got := h.claim().RefusedRun(); got != want {
		h.t.Fatalf("refused run = %d, want %d; the claim keeps %+v", got, want, h.claim().TurnOutcomes)
	}
}

func TestTheRefusedRunIsTheSameWhateverOrderTheReportsArriveIn(t *testing.T) {
	t.Parallel()
	for name, arrivals := range map[string][]uint64{
		"in order":                  {1, 2},
		"reversed":                  {2, 1},
		"a repeat of the same turn": {1, 2, 2},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateIdle)

			for _, sequence := range arrivals {
				h.report(sequence, true, "the provider refused this turn")
			}

			h.wantRefusedRun(2)
			h.wantState(StateIdle)
			if got := h.claim().LastRefusal(); got != "the provider refused this turn" {
				t.Errorf("last refusal %q, want the provider's words", got)
			}
		})
	}
}

func (h *harness) refusedTurn(sequence uint64, status int, message string) {
	h.t.Helper()
	h.errorTurn(RequestTurnOutcome{Sequence: sequence, Message: message, HTTPStatus: status})
}

func refusedUntilA400(t *testing.T) (*harness, int) {
	t.Helper()
	h := workingClaim(t)
	limit := testLimits().LaunchFailures
	for turn := 1; turn < limit; turn++ {
		h.refusedTurn(uint64(turn), 529, "overloaded_error: Overloaded")
		h.climbs(turn, promptRetryDelay(turn))
	}
	h.refusedTurn(uint64(limit), 400, "invalid_request_error: messages: unexpected role")
	return h, limit
}

func TestARunOfRefusedTurnsThatCanClearHasNoAttemptLimit(t *testing.T) {
	t.Parallel()
	notices := 0
	h := workingClaim(t, func(d *Deps) {
		d.ProviderErrorRunReached = func(Claim, string) { notices++ }
	})
	spawns, resumes := len(h.calls("Spawn")), len(h.calls("Resume"))
	const turns = 25

	for turn := 1; turn <= turns; turn++ {
		h.refusedTurn(uint64(turn), 529, "overloaded_error: Overloaded")
		if c := h.claim(); c.State == StateFailed {
			t.Fatalf("refused turn %d failed the claim: %q", turn, c.Failure)
		}
		told := 0
		if turn >= providerErrorRunTold {
			told = 1
		}
		if notices != told {
			t.Fatalf("after refused turn %d the run was handed on %d times, want %d: once, at the sixth", turn, notices, told)
		}
		if sent := h.climbs(turn, promptRetryDelay(turn)); !strings.HasSuffix(sent, providerErrorTaskText) {
			t.Fatalf("after refused turn %d the ladder sent %q, want the task again", turn, sent)
		}
	}

	h.wantState(StateWorking)
	if c := h.claim(); c.Session != session || c.Failure != "" {
		t.Fatalf("after %d refused turns the claim records session %q and failure %q, want the session it had and no failure",
			turns, c.Session, c.Failure)
	}
	h.wantCalls("Spawn", spawns)
	h.wantCalls("Resume", resumes)
	h.wantRefusedRun(testLimits().LaunchFailures)
	if got := h.claim().ProviderErrorRun; got != turns {
		t.Errorf("the run of provider errors is %d, want %d: the notice bounds nothing", got, turns)
	}
	if stored := h.store.load(testToken); stored.State == StateFailed || stored.Failure != "" {
		t.Errorf("the stored claim is %s with failure %q, want it live", stored.State, stored.Failure)
	}
	h.wantBudgets(Budgets{})
}

func TestARefusedTurnWhoseErrorCannotClearFailsTheClaimAtOnce(t *testing.T) {
	t.Parallel()
	h, limit := refusedUntilA400(t)

	h.wantState(StateFailed)
	c := h.claim()
	if !strings.Contains(c.Failure, "cannot clear") || !strings.Contains(c.Failure, "HTTP 400") || strings.Contains(c.Failure, "in a row") {
		t.Fatalf("the failure is %q, want the provider error that cannot clear named by its status, not a run of refused turns", c.Failure)
	}
	if c.FailureCause != CauseProviderError {
		t.Errorf("the failure's cause is %q, want %q", c.FailureCause, CauseProviderError)
	}
	if c.Pending == nil {
		t.Error("the failed claim holds no task; the work is still owed and the architect decides it")
	}
	if stored := h.store.load(testToken); stored.State != StateFailed || stored.Failure != c.Failure {
		t.Errorf("the stored claim is %s with failure %q, want the failure persisted", stored.State, stored.Failure)
	}
	h.wantRefusedRun(limit)
	h.advance(promptRetryMax)
	h.wantPrompts(limit)
}

func TestALateReportLandsInItsOwnPlaceInTheRun(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateIdle)
	h.report(1, true, "first")
	h.report(3, true, "third")
	h.wantRefusedRun(2)

	h.report(2, true, "second, reported late")

	h.wantRefusedRun(3)
	h.wantState(StateIdle)
	if got := h.claim().LastRefusal(); got != "third" {
		t.Fatalf("the newest refusal is %q, want turn 3's: the order is the turns', not the arrivals'", got)
	}
}

func TestARunOfRefusedReportsPastTheLimitLeavesTheClaimWhereItWas(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateIdle)
	limit := testLimits().LaunchFailures

	for turn := 1; turn <= 3*limit; turn++ {
		h.report(uint64(turn), true, "the provider ended the turn with an error at 226k tokens of context")
		h.wantState(StateIdle)
	}

	h.wantRefusedRun(limit)
	if c := h.claim(); c.Failure != "" || c.Session != session || c.Locator == nil {
		t.Fatalf("the claim records failure %q, session %q and process %+v, want no failure, its session and its process",
			c.Failure, c.Session, c.Locator)
	}
	if stored := h.store.load(testToken); stored.State != StateIdle || stored.RefusedRun() != limit {
		t.Errorf("the stored claim is %s with a run of %d, want idle with the run of %d persisted", stored.State, stored.RefusedRun(), limit)
	}
}

func TestACleanTurnBetweenRefusalsStartsTheRunAgain(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateIdle)

	h.report(1, true, "refused")
	h.report(2, true, "refused")
	h.wantRefusedRun(2)

	h.report(3, false, "")

	h.wantRefusedRun(0)
	h.report(4, true, "refused again")
	h.report(5, true, "refused again")
	h.wantState(StateIdle)
	h.wantRefusedRun(2)
}

func TestTheRefusedRunCarriesAcrossAGenerationThatResumesTheSameSession(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateIdle)
	h.report(1, true, "refused")
	h.report(2, true, "refused")

	h.observe(runtime.Gone)
	h.relaunched()
	if h.generation() != 2 {
		t.Fatalf("generation %d, want the relaunch's 2", h.generation())
	}
	h.wantRefusedRun(2)

	h.report(1, true, "refused in the resumed session too")

	h.wantRefusedRun(3)
	if c := h.claim(); c.State == StateFailed || c.LastRefusal() != "refused in the resumed session too" {
		t.Fatalf("the claim is %s with newest refusal %q, want it live and the resumed generation's own refusal newest", c.State, c.LastRefusal())
	}
}

func TestARetryResumesTheRecordedSessionUnlessItAsksForANewOne(t *testing.T) {
	t.Parallel()
	const run = 20
	const newSessionLine = "supervise: retrying in a new session"
	refusedRun := func(status int) func(*testing.T) *harness {
		return func(t *testing.T) *harness {
			t.Helper()
			h := newHarness(t)
			h.reach(StateReady)
			for turn := 1; turn <= run; turn++ {
				h.pluginTurn(uint64(turn), true, status)
			}
			for range testLimits().LaunchFailures {
				h.observe(runtime.Gone)
			}
			h.wantState(StateFailed)
			h.wantRefusedRun(testLimits().LaunchFailures)
			return h
		}
	}
	failedByA400 := func(t *testing.T) *harness {
		t.Helper()
		h := workingClaim(t)
		h.refusedTurn(1, 400, "400 invalid_request_error: prompt is too long")
		h.wantState(StateFailed)
		return h
	}
	diedOut := func(c Claim) func(*testing.T) *harness {
		return func(t *testing.T) *harness {
			t.Helper()
			h := newHarnessOf(t, c)
			h.reach(StateReady)
			h.report(1, true, "refused once, which is not the budget")
			for range testLimits().LaunchFailures {
				h.observe(runtime.Gone)
			}
			h.wantState(StateFailed)
			return h
		}
	}
	byWorkflow := func(fresh bool) func(claim.Token) Event {
		return func(token claim.Token) Event { return RequestRetry{Claim: token, FreshSession: fresh} }
	}
	byOperator := func(fresh bool) func(claim.Token) Event {
		return func(token claim.Token) Event {
			return RequestAskedRetry{Claim: token, FreshSession: fresh, By: SuspendedByOperator}
		}
	}

	for _, tc := range []struct {
		name  string
		claim func(*testing.T) *harness
		retry func(claim.Token) Event
		fresh bool
	}{
		{"a run of 20 refused turns that ends in a 429 resumes its session", refusedRun(429), byWorkflow(false), false},
		{"a run of 20 refused turns that ends in a report with no status resumes its session", refusedRun(0), byWorkflow(false), false},
		{"a claim a refused turn's 400 failed resumes its session", failedByA400, byWorkflow(false), false},
		{"a claim that died out, retried by the workflow, resumes its session", diedOut(queuedClaim()), byWorkflow(false), false},
		{"a claim that died out, retried by an operator, resumes its session", diedOut(rootClaim()), byOperator(false), false},
		{"a run of 20 refused turns that ends in a 429, retried with --fresh-session, starts a new session", refusedRun(429), byWorkflow(true), true},
		{"a claim that died out, retried by the workflow asking for a new session, starts one", diedOut(queuedClaim()), byWorkflow(true), true},
		{"a claim that died out, retried by an operator asking for a new session, starts one", diedOut(rootClaim()), byOperator(true), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := tc.claim(t)
			ev := tc.retry(h.token)
			if _, workflow := ev.(RequestRetry); workflow {
				h.advance(time.Hour)
			}
			resumes, spawns := len(h.calls("Resume")), len(h.calls("Spawn"))

			h.must(ev)

			h.wantState(StateLaunching)
			lines := h.records.of(newSessionLine)
			if !tc.fresh {
				h.wantCalls("Resume", resumes+1)
				h.wantCalls("Spawn", spawns)
				if c := h.claim(); c.Session != session || c.SessionFile != sessionFile || c.Abandoned.Session != "" {
					t.Fatalf("the retried claim records session %q (%s) and abandoned %+v, want %q resumed and nothing abandoned",
						c.Session, c.SessionFile, c.Abandoned, session)
				}
				h.wantBudgets(Budgets{})
				if len(lines) != 0 {
					t.Fatalf("the retry logged %q %d times, want never", newSessionLine, len(lines))
				}
				return
			}
			h.wantCalls("Spawn", spawns+1)
			h.wantCalls("Resume", resumes)
			if c := h.claim(); c.Session != "" || c.SessionFile != "" || c.Abandoned.Session != session {
				t.Fatalf("the retried claim records session %q (%s) and abandoned %+v, want the recorded %q forgotten",
					c.Session, c.SessionFile, c.Abandoned, session)
			}
			h.wantRefusedRun(0)
			if len(lines) != 1 {
				t.Fatalf("the retry logged %q %d times, want once", newSessionLine, len(lines))
			}
			if why, ok := lines[0].attr("why"); !ok || why.String() != "the retry asked for a new session" {
				t.Fatalf("the line's why is %v, want the retry's own ask", why)
			}
		})
	}
}

func TestTheWindowKeepsOnlyTheNewestReportsTheRunCanBeDerivedFrom(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateIdle)
	limit := testLimits().LaunchFailures

	for turn := 1; turn <= 4*limit; turn++ {
		h.report(uint64(turn), false, "")
	}

	kept := h.claim().TurnOutcomes
	if len(kept) != limit {
		t.Fatalf("the window keeps %d reports, want the launch failure limit of %d", len(kept), limit)
	}
	if kept[0].Sequence != uint64(4*limit-limit+1) || kept[len(kept)-1].Sequence != uint64(4*limit) {
		t.Fatalf("the window keeps turns %d..%d, want the newest %d", kept[0].Sequence, kept[len(kept)-1].Sequence, limit)
	}
	h.wantRefusedRun(0)
}

func TestAReportOlderThanAFullWindowIsDropped(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateIdle)
	limit := testLimits().LaunchFailures
	h.report(11, false, "")
	for turn := 2; turn <= limit; turn++ {
		h.report(uint64(10+turn), true, "refused")
	}
	h.wantRefusedRun(limit - 1)
	full := h.claim().TurnOutcomes
	if len(full) != limit {
		t.Fatalf("the window keeps %+v, want it full at %d", full, limit)
	}

	h.report(1, false, "a turn from long before these")

	h.wantState(StateIdle)
	h.wantRefusedRun(limit - 1)
	if kept := h.claim().TurnOutcomes; len(kept) != limit || kept[0].Sequence != 11 {
		t.Fatalf("the window keeps %+v, want the same %d newest reports", kept, limit)
	}
}

func TestTheReportsSurviveARestartAndTheRunGoesOnFromThem(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateIdle)
	h.report(1, true, "refused")
	h.report(2, true, "refused")

	h.restart()

	h.wantRefusedRun(2)
	h.report(3, true, "refused after the restart")
	h.wantRefusedRun(3)
	h.wantState(StateIdle)
}

func TestAStoredRefusalOfAnEarlierTaskCannotReofferTheCurrentTask(t *testing.T) {
	t.Parallel()
	h := readyHarness(t)
	report := RequestTurnOutcome{Claim: h.token, Generation: h.generation(), Sequence: 1,
		Refused: true, Unprompted: true, Carried: "earlier-card-event", Message: "the earlier task was refused"}
	if answer, err := h.m.HandleTurnOutcome(h.ctx, report); err != nil || answer.RefusedRun != 1 {
		t.Fatalf("setup: the earlier refusal returned %+v, %v, want one refused turn", answer, err)
	}
	event := publishedTask(h, "another-task")
	stored := h.store.load(h.token)
	if stored.Pending == nil || stored.Pending.EventID != event || !stored.Pending.ConfirmedAt.IsZero() || len(stored.TurnOutcomes) != 1 {
		t.Fatalf("setup: want the newer published task and the earlier refusal, got pending %+v, outcomes %+v",
			stored.Pending, stored.TurnOutcomes)
	}
	jsonb, err := json.Marshal(stored.TurnOutcomes)
	if err != nil {
		t.Fatal(err)
	}
	stored.TurnOutcomes = nil
	if err := json.Unmarshal(jsonb, &stored.TurnOutcomes); err != nil {
		t.Fatal(err)
	}
	if err := h.store.PutClaim(h.ctx, StoredClaim(stored)); err != nil {
		t.Fatal(err)
	}

	h.restart()
	h.connect()
	h.must(StreamTaskIdle{Claim: h.token, Delivery: "another-task", Key: "another-task",
		Generation: h.generation(), ConnSequence: h.conn.Sequence()})
	if sent := h.tasks.all(); len(sent) != 1 || h.pending().EventID != event {
		t.Fatalf("the earlier refusal changed the newer task after restart: published %+v, pending %+v", sent, h.pending())
	}
}

func TestAStoredRefusalOfThePublishedCardReoffersThatTaskAfterRestart(t *testing.T) {
	t.Parallel()
	h := readyHarness(t)
	event := publishedTask(h, "row-1")
	stored := h.store.load(h.token)
	stored.TurnOutcomes = []TurnOutcome{{Generation: stored.Generation, Sequence: 1,
		Refused: true, Carried: event, RefusedRun: 1}}
	data, err := json.Marshal(stored.TurnOutcomes)
	if err != nil {
		t.Fatal(err)
	}
	stored.TurnOutcomes = nil
	if err := json.Unmarshal(data, &stored.TurnOutcomes); err != nil {
		t.Fatal(err)
	}
	if err := h.store.PutClaim(h.ctx, StoredClaim(stored)); err != nil {
		t.Fatal(err)
	}
	h.restart()
	h.connect()
	h.must(StreamTaskIdle{Claim: h.token, Delivery: "row-1", Key: "row-1",
		Generation: h.generation(), ConnSequence: h.conn.Sequence()})
	if sent := h.tasks.all(); len(sent) != 2 || sent[1].DedupeKey != "row-1."+event ||
		sent[1].Payload["replaces"] != "row-1" || sent[1].EventID == event {
		t.Fatalf("the matching stored refusal left %+v; want one replacement of row-1 linked to %s", sent, event)
	}
}

func TestAnExplicitAskCanRecoverAStoredTaskAfterAnUnkeyedRefusal(t *testing.T) {
	t.Parallel()
	h := readyHarness(t)
	h.report(1, true, "an older daemon recorded no task key")
	event := publishedTask(h, "row-1")
	h.restart()
	h.connect()
	h.must(StreamTaskIdle{Claim: h.token, Delivery: "row-1", Key: "row-1",
		Generation: h.generation(), ConnSequence: h.conn.Sequence()})
	p := h.pending()
	if p.EventID != event || len(h.tasks.all()) != 1 {
		t.Fatalf("an unidentified refusal replaced the published task: %+v", p)
	}
	asked, err := h.m.AskTask(h.ctx, h.claim(), p.Generation, p.Phase, nil)
	if err != nil || asked.DeliveryID != "row-1" {
		t.Fatalf("the worker explicitly asked for the still-owed task and received %+v, %v; want row-1", asked, err)
	}
	if sent := h.tasks.all(); len(sent) != 1 {
		t.Fatalf("the explicit ask published a second card: %+v", sent)
	}
}

func TestAReplayedKeyedRefusalReturnsItsCountAfterACleanTurn(t *testing.T) {
	t.Parallel()
	h := readyHarness(t)
	refused := RequestTurnOutcome{Claim: h.token, Generation: h.generation(), Sequence: 1,
		Refused: true, Unprompted: true, Carried: "refused-card-event", Message: "the provider refused"}
	got, err := h.m.HandleTurnOutcome(h.ctx, refused)
	if err != nil || got.RefusedRun != 1 {
		t.Fatalf("setup: the refusal returned %+v, %v, want one refused turn", got, err)
	}
	for i := range testLimits().LaunchFailures {
		request := RequestTurnOutcome{Claim: h.token, Generation: h.generation(), Sequence: uint64(i) + 2,
			Unprompted: true, Carried: "clean-card-event"}
		if clean, err := h.m.HandleTurnOutcome(h.ctx, request); err != nil || clean.RefusedRun != 0 {
			t.Fatalf("setup: clean turn %d returned %+v, %v, want zero refused turns", request.Sequence, clean, err)
		}
	}
	h.restart()
	for _, recorded := range h.m.Claim().TurnOutcomes {
		if recorded.Sequence == refused.Sequence {
			t.Fatalf("the first report is still in the refusal window: %+v", recorded)
		}
	}
	replay, err := h.m.HandleTurnOutcome(h.ctx, refused)
	if err != nil || replay.RefusedRun != 1 {
		t.Errorf("the replay returned %+v, %v; want the original refused count of one", replay, err)
	}
	h.wantRefusedRun(0)
}

type suspendWithLiveContext struct {
	runtime.Runtime
}

func (r suspendWithLiveContext) Suspend(ctx context.Context, loc runtime.Locator) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return r.Runtime.Suspend(ctx, loc)
}

func TestPermanentTurnOutcomeStopsTheProcessAfterTheWriteContextEnds(t *testing.T) {
	t.Parallel()
	h := workingClaim(t, func(d *Deps) {
		d.Runtime = suspendWithLiveContext{d.Runtime}
		d.CommitTurnOutcome = func(ctx context.Context, _ bool, commit func(context.Context) error) error {
			writing, cancel := context.WithCancel(ctx)
			defer cancel()
			return commit(writing)
		}
	})
	stops := len(h.calls("Suspend"))
	request := RequestTurnOutcome{Claim: h.token, Generation: h.generation(), Sequence: 1,
		Refused: true, Unprompted: true, HTTPStatus: 400}
	want := TurnOutcomeAnswer{RefusedRun: 1, Failed: true}
	if answer, err := h.m.HandleTurnOutcome(h.ctx, request); err != nil || answer != want {
		t.Fatalf("the failed report returned %+v, %v, want %+v", answer, err, want)
	}
	h.wantCalls("Suspend", stops+1)
	if answer, err := h.m.HandleTurnOutcome(h.ctx, request); err != nil || answer != want {
		t.Fatalf("the same-generation replay returned %+v, %v, want %+v", answer, err, want)
	}
	h.wantCalls("Suspend", stops+1)
}

func TestTurnOutcomeRollbackKeepsTheConfirmedDeliveryAtStorePrecision(t *testing.T) {
	t.Parallel()
	confirmed := time.Date(2026, time.January, 2, 3, 4, 5, 123456789, time.UTC)
	before := Claim{Generation: 7, Pending: &Delivery{ID: "task", EventID: "card", ConfirmedAt: confirmed}}
	recovery := turnOutcomeRecovery{before: before, turnsTask: before.Pending.ID}
	read := copyClaim(before)
	read.Pending.ConfirmedAt = confirmed.Truncate(time.Microsecond)
	m := Machine{claim: read}
	report := RequestTurnOutcome{Generation: 7, Sequence: 1, Carried: "card"}
	recovery.restoreTaskEvidence(&m)
	if got := m.askTakeBack(report); got != askBackPending {
		t.Fatalf("the replay's task is held as %v after rollback, want the confirmed delivery", got)
	}
	m.turnsDelivery = ""
	m.claim.Pending.EventID = "replacement"
	recovery.restoreTaskEvidence(&m)
	if m.turnsDelivery != "" {
		t.Fatalf("a replacement card inherited turn evidence for %q", m.turnsDelivery)
	}
}
