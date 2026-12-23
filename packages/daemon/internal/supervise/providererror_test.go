package supervise

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// providerErrorTaskText is the work the cases below give the claim, so a task's own sentence is
// told from the task behind it.
const providerErrorTaskText = "implement the plan"

// workingClaim is a ready implementer in the turn that took its implementing task: where a turn
// that ends in a provider error ends. set, when it is given, changes the dependencies before the
// machine is built, which is the only way a case gives the machine the notice path
// (Deps.ProviderErrorRunReached).
func workingClaim(t *testing.T, set ...func(*Deps)) *harness {
	t.Helper()
	return workingClaimOf(t, queuedClaim(), set...)
}

// workingClaimOf is workingClaim over the claim c, for a case the claim's role decides: what an
// operator's retry restarts, and so what the claim is sent when it comes back.
//
// The task is the claim's own kind. A phase worker's names the phase and the run it was queued
// for; an architect's names neither, as the workflow queues it (Delivery.Phase).
func workingClaimOf(t *testing.T, c Claim, set ...func(*Deps)) *harness {
	t.Helper()
	h := newBareHarness(t)
	h.token = c.Token
	for _, change := range set {
		change(&h.deps)
	}
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.reach(StateReady)
	task := RequestDeliver{Claim: c.Token, Task: providerErrorTaskText}
	if c.Role != claim.RoleArchitect {
		task.Phase, task.Generation, task.Entry = phase.Implementing, 7, 1
	}
	h.must(task)
	h.must(StreamTurnStart{Claim: c.Token})
	h.take()
	return h
}

// nextTurnSequence is the sequence the plugin numbers the next turn of the claim's current launch
// with: one past the newest report of that launch the claim keeps.
func (h *harness) nextTurnSequence() uint64 {
	h.t.Helper()
	c := h.claim()
	var newest uint64
	for _, o := range c.TurnOutcomes {
		if o.Generation == c.Generation && o.Sequence > newest {
			newest = o.Sequence
		}
	}
	return newest + 1
}

// reportTurn is the plugin's report of one turn of the claim's current launch (RequestTurnOutcome),
// numbered next where r names no sequence. It is marked unprompted, as the report of every turn
// is whose task came as an Envoy card: the daemon sent no prompt it ran, so the report is what
// counts the turn in the claim's run of provider errors and fails the claim for an error that
// cannot clear (unpromptedTurnEnded).
func (h *harness) reportTurn(r RequestTurnOutcome) {
	h.t.Helper()
	r.Claim, r.Generation, r.Unprompted = h.token, h.generation(), true
	if r.Sequence == 0 {
		r.Sequence = h.nextTurnSequence()
	}
	h.must(r)
}

// taskTurnEnds is the end of the turn the claim is in, the last run of it, with its last answer
// stopped on the provider's failure where errored says so (StreamAnswered.StopReason), which is
// all the stream says of the turn that took the task.
func (h *harness) taskTurnEnds(errored bool) {
	h.t.Helper()
	stop := "stop"
	if errored {
		stop = stopReasonError
	}
	h.must(StreamAnswered{Claim: h.token, Model: "anthropic/claude", StopReason: stop, Generation: h.generation()})
	h.must(StreamTurnEnd{Claim: h.token})
}

// errorTurn ends the turn the claim is working in the provider's failure and then reports it
// refused with r's status and class. That is the order the daemon sees: the turn's end on the
// worker stream, which keeps the task the turn took, then the plugin's report over the claim's
// route, which judges the error for the claim.
func (h *harness) errorTurn(r RequestTurnOutcome) {
	h.t.Helper()
	h.taskTurnEnds(true)
	r.Refused = true
	h.reportTurn(r)
}

// climbs walks the ladder's next step: nothing goes before the wait is over, the task goes when
// it is, and the agent takes its card in a turn. It returns the message that step published.
func (h *harness) climbs(sentSoFar int, wait time.Duration) string {
	h.t.Helper()
	h.advance(wait - time.Second)
	h.wantPrompts(sentSoFar)
	h.advance(time.Second)
	sent := h.wantPrompts(sentSoFar + 1)
	h.must(StreamTurnStart{Claim: h.token})
	h.take()
	return sent[sentSoFar].Message
}

// The ladder is exact and has no top step that ends it: 30 s, 60 s, 120 s, doubling to 10 minutes
// and never further apart than that, for as many turns as the provider keeps failing. Each step
// publishes the task under the key its take-back gave it, named by the message the failed turn
// took: that message is written into the session already, so a repeat of its key would reach
// nobody.
func TestAProviderErrorTurnKeepsItsTaskAndSendsItAgainOnAGrowingLadder(t *testing.T) {
	t.Parallel()
	h := workingClaim(t)
	sent := 1
	for attempt, wait := range []time.Duration{
		30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute,
		8 * time.Minute, 10 * time.Minute, 10 * time.Minute, 10 * time.Minute,
	} {
		taken := h.tasks.eventOf(h.pending().ID)
		h.errorTurn(RequestTurnOutcome{Message: "529 overloaded_error", HTTPStatus: 529})
		p := h.pending()
		if !p.ConfirmedAt.IsZero() || p.ProviderErrorRetries != attempt+1 {
			t.Fatalf("attempt %d: the task is %+v, want it untaken and counted %d sends", attempt+1, p, attempt+1)
		}
		if message := h.climbs(sent, wait); !strings.HasSuffix(message, providerErrorTaskText) {
			t.Fatalf("attempt %d sent %q, want the task again", attempt+1, message)
		}
		if published, key := h.tasks.all()[sent], p.ID+"."+taken; published.DedupeKey != key || published.Payload["delivery_id"] != p.ID {
			t.Fatalf("attempt %d was published as %+v, want %s under the key %s of the message the failed turn took", attempt+1, published, p.ID, key)
		}
		sent++
	}
	if state := h.state(); state != StateWorking {
		t.Fatalf("the claim is %s after eight provider errors, want it still working its task", state)
	}
}

// The turn's end decides the task it took and the turn reports decide the claim's run of provider
// errors, whichever reaches the daemon first: the stream says which task a turn read and whether
// its last run ended on the provider's failure, and the plugin's reports, numbered in the order the
// turns ran, say what the provider answered (turnOutcome). A clean turn numbered before another
// turn's refusal ends no run that refusal is part of, and a refused turn numbered after a clean
// report counts like any other. The task is retired at a clean end and kept, with one send counted,
// at an end on the provider's failure, whatever the reports count.
func TestATurnsEndDecidesItsTaskAndItsReportsDecideTheRun(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// errored is whether the task's turn ended on the provider's failure, which its own
		// report, numbered sequence, says too; the other turn's report is numbered 2.
		errored      bool
		sequence     uint64
		otherRefused bool
		otherFirst   bool
		wantRun      int
	}{
		{"clean before a later refusal, the refusal first", false, 1, true, true, 1},
		{"clean before a later refusal, the task's turn first", false, 1, true, false, 1},
		{"clean after the refusal", false, 3, true, true, 0},
		{"refused after the clean report", true, 3, false, true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := workingClaim(t)
			own := RequestTurnOutcome{Sequence: tc.sequence, Refused: tc.errored}
			if tc.errored {
				own.Message, own.HTTPStatus = "529 overloaded_error", 529
			}
			other := RequestTurnOutcome{Sequence: 2, Refused: tc.otherRefused}
			if tc.otherRefused {
				other.Message, other.HTTPStatus = "529 overloaded_error", 529
			}
			if tc.otherFirst {
				h.reportTurn(other)
			}
			h.taskTurnEnds(tc.errored)
			h.reportTurn(own)
			if !tc.otherFirst {
				h.reportTurn(other)
			}
			if live, stored := h.claim().ProviderErrorRun, h.store.load(h.token).ProviderErrorRun; live != tc.wantRun || stored != tc.wantRun {
				t.Fatalf("provider-error run live=%d stored=%d, want %d", live, stored, tc.wantRun)
			}
			if tc.errored {
				if p := h.claim().Pending; p == nil || p.ProviderErrorRetries != 1 || !p.ConfirmedAt.IsZero() {
					t.Fatalf("the failed turn's task is %+v, want it kept untaken with one send counted", p)
				}
			} else if p := h.claim().Pending; p != nil {
				t.Fatalf("the clean turn's task is %+v, want it retired", p)
			}
		})
	}
}

// A refused turn numbered before another turn's clean report counts in no run when the daemon
// already holds that clean report, and counts like any other when it arrives first. Either way the
// task its turn took keeps its own effect: an error that can clear is recorded, and the task is
// kept with one send counted and sent again on the ladder; one that cannot fails the claim.
func TestARefusedTurnBeforeACleanReportKeepsItsTasksOwnEffect(t *testing.T) {
	t.Parallel()
	const recordedLine = "supervise: a turn that ran no prompt of the daemon's ended in a provider error"
	for _, refusedFirst := range []bool{false, true} {
		name := map[bool]string{false: "clean report first", true: "refused turn first"}[refusedFirst]
		t.Run(name, func(t *testing.T) {
			h := workingClaim(t)
			numbered := RequestTurnOutcome{Message: "529 overloaded_error", HTTPStatus: 529, Sequence: 1}
			clean := RequestTurnOutcome{Sequence: 2}
			if refusedFirst {
				h.errorTurn(numbered)
				h.reportTurn(clean)
			} else {
				h.reportTurn(clean)
				h.errorTurn(numbered)
			}
			if live, stored := h.claim().ProviderErrorRun, h.store.load(h.token).ProviderErrorRun; live != 0 || stored != 0 {
				t.Fatalf("provider-error run live=%d stored=%d, want 0", live, stored)
			}
			if p := h.pending(); p.ProviderErrorRetries != 1 {
				t.Fatalf("the task is %+v, want it kept with one send counted", p)
			}
			lines := h.records.of(recordedLine)
			if len(lines) != 1 {
				t.Fatalf("%d records of %q, want 1", len(lines), recordedLine)
			}
			if status, ok := lines[0].attr("httpStatus"); !ok || status.Int64() != 529 {
				t.Fatalf("the recorded error's status is %v (%v), want 529", status, ok)
			}
			// The error counts only when it reaches the daemon before the clean report.
			wantRun := map[bool]int64{false: 0, true: 1}[refusedFirst]
			if run, ok := lines[0].attr("providerErrorRun"); !ok || run.Int64() != wantRun {
				t.Fatalf("the error was recorded at provider-error run %v (%v), want %d", run, ok, wantRun)
			}
			if message := h.climbs(1, promptRetryFirst); !strings.HasSuffix(message, providerErrorTaskText) {
				t.Fatalf("after %s the claim sent %q, want the task again", promptRetryFirst, message)
			}
			if state := h.state(); state != StateWorking {
				t.Fatalf("the claim is %s, want working", state)
			}
		})
	}
	t.Run("cannot clear", func(t *testing.T) {
		h := workingClaim(t)
		h.reportTurn(RequestTurnOutcome{Sequence: 2})
		h.errorTurn(RequestTurnOutcome{Message: "400 invalid_request_error", HTTPStatus: 400, Sequence: 1})
		h.wantState(StateFailed)
		if live := h.claim().ProviderErrorRun; live != 0 {
			t.Fatalf("provider-error run %d, want 0: the error is numbered before the clean report", live)
		}
		if failure := h.claim().Failure; !strings.Contains(failure, "HTTP 400") {
			t.Fatalf("the claim's failure is %q, want it to name HTTP 400", failure)
		}
	})
}

// promptRetryDelay is read by nothing else, and the step it is asked for comes from a persisted
// count: an attempt a restart reads back past the ladder's top is still the top step. Attempts 29
// to 31 are the ladder past the point where a shift of promptRetryFirst leaves int64: a wait the
// claim would have taken as "send it again now".
func TestThePromptRetryLadderStopsGrowingAtTenMinutes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		attempt int
		want    time.Duration
	}{{0, 30 * time.Second}, {1, 30 * time.Second}, {2, time.Minute}, {5, 8 * time.Minute},
		{6, 10 * time.Minute}, {29, 10 * time.Minute}, {30, 10 * time.Minute},
		{31, 10 * time.Minute}, {40, 10 * time.Minute}, {1 << 20, 10 * time.Minute},
		{math.MaxInt, 10 * time.Minute}} {
		if got := promptRetryDelay(tc.attempt); got != tc.want {
			t.Errorf("promptRetryDelay(%d) = %s, want %s", tc.attempt, got, tc.want)
		}
	}
}

// A credential error, a rate limit and a timeout all send the task again, as an overload does
// (TestAProviderErrorTurnKeepsItsTaskAndSendsItAgainOnAGrowingLadder), and none costs the claim a
// prompt failure: chargePrompt retires and then fails a claim past Limits.PromptFailures, which
// would fail every claim of a project at once in a provider outage — and a credential is the
// fleet's, so a 401 or a 403 reaches every claim of the project at once (classifyProviderError).
func TestAStatusThatClearsChargesNoPromptBudgetHoweverOftenItHappens(t *testing.T) {
	t.Parallel()
	for _, status := range []int{401, 403, 408, 429} {
		t.Run(fmt.Sprintf("HTTP %d", status), func(t *testing.T) {
			h := workingClaim(t)
			sent := 1
			// More turns than the claim's prompt-failure limit, which is what used to retire and
			// then fail it.
			for turn := range h.deps.Limits.PromptFailures + 2 {
				h.errorTurn(RequestTurnOutcome{Message: "the provider answered an error", HTTPStatus: status})
				h.climbs(sent, promptRetryDelay(turn+1))
				sent++
			}
			h.wantBudgets(Budgets{})
			if state := h.state(); state == StateFailed {
				t.Fatalf("the claim failed after %d provider errors: %q", sent-1, h.claim().Failure)
			}
			if h.claim().Pending == nil {
				t.Fatal("the claim holds no task; a provider error keeps the work it was given")
			}
		})
	}
}

// A content filter's refusal carries no HTTP status at all, and it is sent to the same session
// again: the plugin has already moved the session down its model chain, so the next send goes to
// another model. Nothing is waited for first — the turn's end is the whole of what the task's
// decision reads — so the ladder's first step is armed in the same step the turn ends.
func TestAStatuslessRefusalIsSentAgainOnTheLadder(t *testing.T) {
	t.Parallel()
	h := workingClaim(t)

	h.taskTurnEnds(true)
	p := h.claim().Pending
	if p == nil || p.ProviderErrorRetries != 1 || p.ProviderErrorNote == "" || !h.m.waitsForProviderError(p.ID) {
		t.Fatalf("pending %+v, want the task kept, counted one send, carrying the sentence it goes behind, and the ladder's wait armed at the turn's end", p)
	}
	h.reportTurn(RequestTurnOutcome{Refused: true, Message: "Refusal (reasoning_extraction): I will not help with that."})

	if p := h.claim().Pending; p == nil || p.ProviderErrorRetries != 1 {
		t.Fatalf("pending %+v after the turn's report, want the task still kept with one send counted", p)
	}
	h.climbs(1, 30*time.Second)
	if state := h.state(); state != StateWorking {
		t.Fatalf("the claim is %s, want it working the task it was sent again", state)
	}
}

// The one error that holds the issue for its architect: a client error the provider answered
// that is none of a credential (401, 403), a timeout (408) and a rate limit (429). A malformed
// request is the case this exists for.
func TestAMalformedRequestFailsTheClaim(t *testing.T) {
	t.Parallel()
	h := workingClaim(t)

	h.errorTurn(RequestTurnOutcome{Message: "400 invalid_request_error", HTTPStatus: 400})

	h.wantState(StateFailed)
	if failure := h.claim().Failure; !strings.Contains(failure, "HTTP 400") {
		t.Errorf("the failure is %q, want it to name the status the provider answered", failure)
	}
	if h.claim().Pending == nil {
		t.Error("the failed claim holds no task; the work is still owed and the architect decides it")
	}
	if got := h.store.load(testToken).ProviderErrorRun; got != 1 {
		t.Errorf("the stored claim's run of provider errors is %d, want 1", got)
	}
	// One publish: the task itself. A malformed request is not sent again at all.
	h.wantPrompts(1)
}

// The rule, status by status, beside the tests of the malformed request, the four exceptions and
// the statusless refusal above. A 400 to 499 other than 401, 403, 408 and 429 holds the
// issue; every other error — 5xx, the four exceptions, and the statusless turn every
// content-filter refusal ends in — keeps the task and sends it again. 401 and 403 are a
// credential, which is the fleet's and not this claim's work: failing every claim whose turn
// hits one is worse than sending the task again, and the notice at providerErrorRunTold comes
// at six such turns in a row (dispatch://INFRA-956/comment/838bf35d-69dd-4fb2-a1b3-4b474b4525b3).
func TestOnlyAClientErrorThatIsNoCredentialNoTimeoutAndNoRateLimitHoldsTheIssue(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		status int
		holds  bool
	}{
		{404, true}, {422, true}, {499, true}, {500, false}, {503, false},
	} {
		t.Run(fmt.Sprintf("HTTP %d", tc.status), func(t *testing.T) {
			h := workingClaim(t)

			h.errorTurn(RequestTurnOutcome{Message: "the provider answered an error", HTTPStatus: tc.status})

			if held := h.state() == StateFailed; held != tc.holds {
				t.Fatalf("HTTP %d left the claim %s, want holds=%v", tc.status, h.state(), tc.holds)
			}
			if tc.holds {
				return
			}
			if p := h.pending(); p.ProviderErrorRetries != 1 {
				t.Fatalf("pending %+v, want the task kept and counted one send", p)
			}
			h.climbs(1, 30*time.Second)
		})
	}
}

// A session past Oh My Pi's cost cap is the other class the daemon reads: it can clear when a
// person raises the cap, and a refused send costs nothing, so the task climbs the ladder as a
// statusless error does, and the cause is named rather than "a provider error", so the
// controller's notice says what to raise. The class is the one the turn's report carries
// (RequestTurnOutcome.Code).
func TestACostCapClimbsTheLadderAndIsNamed(t *testing.T) {
	t.Parallel()
	var reasons []string
	h := workingClaim(t, func(d *Deps) {
		d.ProviderErrorRunReached = func(_ Claim, reason string) { reasons = append(reasons, reason) }
	})
	refusal := "Cost cap reached: this session spent $5.01 of its $5.00 cap (--max-cost / session.maxCost), so the next model request was not sent."

	sent := 1
	for turn := range providerErrorRunTold {
		h.errorTurn(RequestTurnOutcome{Message: refusal, Code: fault.CostCap})
		h.climbs(sent, promptRetryDelay(turn+1))
		sent++
	}
	if state := h.state(); state != StateWorking {
		t.Fatalf("the claim is %s after %d cost-cap turns, want it working the task it was sent again", state, providerErrorRunTold)
	}
	if len(reasons) != 1 || !strings.Contains(reasons[0], "cost_cap") {
		t.Fatalf("the controller was told %q, want one notice naming cost_cap", reasons)
	}
}

// A route stop as the daemon reads it: the report of a run Oh My Pi ended because no model the
// session may use can serve the turn, which wrote no reply and sent no request: refused with no
// status, carrying the class of the stop (RequestTurnOutcome.Code), in the plugin's own words.
const (
	noRouteCode   = "no_route"
	noRouteReport = "Oh My Pi ended this run with no reply and sent no provider request for it"
)

// A turn that no model the session may use can serve is named by its class, as the cost cap is,
// so the controller's notice says that no model may serve the session. It fails nothing: a usage
// limit or reserve that held the models back clears with time, so the task climbs the ladder, sent
// again behind the sentence of a task a provider error took back and none of the report's words.
func TestANoRouteStopIsNamedByItsClassAndFailsNothing(t *testing.T) {
	t.Parallel()
	const want = "no model this session may use can serve its turn (no_route)"
	if class := classifyProviderError(0, noRouteCode); class.cause != want || class.fails != "" {
		t.Fatalf("classifyProviderError(0, %q) = %+v, want cause %q and no failure", noRouteCode, class, want)
	}

	h := workingClaim(t)
	h.errorTurn(RequestTurnOutcome{Message: noRouteReport, Code: noRouteCode})

	h.wantNoFailure()
	if p := h.pending(); p.ProviderErrorRetries != 1 {
		t.Fatalf("pending %+v, want the task kept and counted one send", p)
	}
	message := h.climbs(1, 30*time.Second)
	if again := providerErrorTask(classifyProviderError(0, "").cause) + "\n\n" + providerErrorTaskText; !strings.HasSuffix(message, again) {
		t.Fatalf("the task went again as %q, want it to end with %q", message, again)
	}
}

// Six turns in a row that no model may serve, each ending on the provider's failure and each with
// the plugin's refused report of the same run, which reaches the daemon before the turn's end or
// after it: each turn counts once in the run of provider errors, since its report judges it and
// its end on the stream keeps its task and counts nothing. So the run reaches six at the sixth
// turn, not the third, and is handed on once, naming the class.
func TestSixNoRouteTurnsWithThePluginsRefusedReportsAreToldOnceAtTheSixth(t *testing.T) {
	t.Parallel()
	var reasons []string
	h := workingClaim(t, func(d *Deps) {
		d.ProviderErrorRunReached = func(_ Claim, reason string) { reasons = append(reasons, reason) }
	})

	for turn := 1; turn <= providerErrorRunTold; turn++ {
		report := RequestTurnOutcome{Message: noRouteReport, Code: noRouteCode, Sequence: uint64(turn)}
		if turn%2 == 1 {
			report.Refused = true
			h.reportTurn(report)
			h.taskTurnEnds(true)
		} else {
			h.errorTurn(report)
		}
		if got := h.claim().ProviderErrorRun; got != turn {
			t.Fatalf("after turn %d the run of provider errors is %d, want %d: one turn counts once", turn, got, turn)
		}
		if want := turn / providerErrorRunTold; len(reasons) != want {
			t.Fatalf("after turn %d the run was handed on %d times, want %d", turn, len(reasons), want)
		}
		h.climbs(turn, promptRetryDelay(turn))
	}

	h.wantNoFailure()
	if state := h.state(); state != StateWorking {
		t.Fatalf("the claim is %s after %d no_route turns, want it working the task it was sent again", state, providerErrorRunTold)
	}
	if !strings.Contains(reasons[0], "no model this session may use can serve its turn (no_route)") {
		t.Fatalf("the controller was told %q, want the notice to name the no_route class", reasons[0])
	}
}

// R2: a newer daemon task for the claim replaces the task a provider error took back, and goes at
// once. Nothing works the owed task, the ladder's next step can be ten minutes away and a run of
// errors has no end of its own, so a task that waited behind it would wait that long. What the
// ladder counted is the owed delivery's own and goes with it, so the task that replaces it starts
// its own ladder at the first step; the claim's run of provider-error turns is the claim's and
// stays.
//
// The owed row is retired before the newer task's row is written, and nothing is written under
// its id afterwards. A root architect's task names what a person decided while nobody in its
// tree could hear it, and the store holds those rows under the delivery that names them: the
// delete is what leaves them KEPT for whichever tree is owed them (the claim store's
// RetireDelivery and releaseKeptDecisions). A row overwritten in place would leave them held
// by a delivery id that is gone, or move them to the task that replaced it, whose text never
// named them, to be told at that task's confirmation.
func TestANewerTaskQueuedWhileTheLadderWaitsReplacesTheTaskItKept(t *testing.T) {
	t.Parallel()
	h := workingClaim(t)
	h.errorTurn(RequestTurnOutcome{Message: "529 overloaded_error", HTTPStatus: 529})
	owed := h.pending()
	if owed.ProviderErrorRetries != 1 || owed.ProviderErrorNote == "" {
		t.Fatalf("the owed task is %+v, want one send counted against it and the sentence it would go behind", owed)
	}

	h.must(RequestDeliver{Claim: testToken, Task: "test the change", Phase: phase.Testing, Generation: 8, Entry: 2})

	sent := h.wantPrompts(2)[1]
	if sent.Message != "test the change" || sent.DeliveryID == owed.ID {
		t.Fatalf("sent %+v, want the newer task at once under an id of its own", sent)
	}
	p := h.pending()
	if p.ProviderErrorRetries != 0 || p.ProviderErrorNote != "" {
		t.Errorf("the task that replaced the owed one is %+v, want a ladder of its own from the first step", p)
	}
	if _, armed := h.m.timers[TimerPromptRetry]; armed {
		t.Error("the ladder's wait is still armed for a task the claim no longer holds")
	}
	if run := h.claim().ProviderErrorRun; run != 1 {
		t.Errorf("the claim's run of provider-error turns is %d, want 1: the run is the claim's, not the task's", run)
	}
	log := h.store.deliveryLog()
	retired := slices.Index(log, "retire "+owed.ID)
	if retired < 0 {
		t.Fatalf("the store saw %q, want the replaced delivery %s retired: nothing else releases what it holds", log, owed.ID)
	}
	if again := slices.Index(log[retired:], "put "+owed.ID); again >= 0 {
		t.Errorf("the store saw %q, want nothing written under %s after its retirement", log, owed.ID)
	}
	if last := log[len(log)-1]; last != "put "+p.ID {
		t.Errorf("the store's last delivery write is %q, want the newer task %s", last, p.ID)
	}
}

// olderDaemonsLadderStep is the first step of the ladder an older daemon took over its own ask of
// an update round, before the deploy replaced it: a turn of the ask ended in a provider error,
// that daemon took the ask back unconfirmed, and its wait for the next send was that daemon's
// timer, which went with it.
func olderDaemonsLadderStep(d *Delivery) {
	d.ProviderErrorRetries, d.ProviderErrorNote = 1, providerErrorTask(classifyProviderError(529, "").cause)
}

// A question an older daemon queued as a task and kept on the provider-error ladder is dropped
// rather than sent again, for the round the claim is still in as for any other. This daemon
// restores the claim holding the ask, owed and unconfirmed, with no wait armed for it, and the
// claim's next send is where it reads the ask (sendPending). Sending it would put the older
// daemon's words in front of the worker again, words that can tell it that the end of its turn
// answers the round; the drop frees the slot, and the round's ask is the sweep's, on the role's
// topic.
func TestAQuestionTheLadderKeptForAnOlderDaemonIsDroppedRatherThanSentAgain(t *testing.T) {
	t.Parallel()
	h := newBareHarness(t)
	c := queuedClaim()
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.reach(StateReady)
	h.openUpdate(testRound, testReasons)
	owed := h.olderDaemonsAsk(testRound, true, olderDaemonsLadderStep)
	sent := len(h.prompts())
	if _, armed := h.m.timers[TimerPromptRetry]; armed {
		t.Fatal("the restored claim has a ladder wait armed; the wait was the older daemon's timer")
	}

	// The daemon's next observation of the live process is the claim's next send.
	h.observe(runtime.Alive)

	if p := h.claim().Pending; p != nil {
		t.Fatalf("the claim holds %+v, want the older daemon's question %s dropped", *p, owed.ID)
	}
	// This daemon publishes nothing of the ask.
	h.wantPrompts(sent)
	if d, ok := h.store.delivery(testToken); ok {
		t.Errorf("the store holds %+v, want the dropped question's row gone", d)
	}
	h.wantRound(testRound)

	h.openUpdate(testRound, testReasons)

	h.wantPrompts(sent)
	if p := h.claim().Pending; p != nil {
		t.Errorf("pending after the sweep's next post = %+v, want nothing: the machine queues no ask of %s", *p, testRound)
	}
}

// R3: the operator stops a claim whose provider keeps refusing its session and retries it with
// a fresh one, and the task the ladder kept is the task that fresh session is sent. The stop
// takes the claim's timers with it (letGo), so no wait names that task any more — and the task
// is still the claim's work, not one the claim owes with nothing left to send it, so the phase
// restart's own task waits behind it (ErrDeliveryPending) until the turn on the owed task
// retires it. Only the task R2 names is replaced (replaceable);
// scripts/e2e/provider-error-retry.sh step 5 is this case live.
func TestThePhaseRestartsTaskWaitsBehindTheTaskTheLadderKept(t *testing.T) {
	t.Parallel()
	h := workingClaim(t)
	h.errorTurn(RequestTurnOutcome{Message: "529 overloaded_error", HTTPStatus: 529})
	owed := h.pending()

	h.must(RequestStop{Claim: testToken, By: SuspendedByOperator})
	h.wantState(StateRetired)
	h.must(RequestAskedRetry{Claim: testToken, By: SuspendedByOperator})

	err := h.handle(RequestDeliver{Claim: testToken, Task: "Continue the issue whose provider is overloaded.",
		Phase: phase.Implementing, Generation: 8, Entry: 2})

	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("the phase restart's task was answered %v, want it to wait behind the task the ladder kept", err)
	}
	p := h.pending()
	if p.ID != owed.ID || p.Task != owed.Task {
		t.Fatalf("pending %+v, want the task the ladder kept, %s: the retried session is sent that task", p, owed.ID)
	}
	if p.ProviderErrorRetries != owed.ProviderErrorRetries {
		t.Errorf("the owed task counts %d sends, want the %d its ladder had", p.ProviderErrorRetries, owed.ProviderErrorRetries)
	}
}

// A wait left armed names the task it was armed for. The guard reads that id rather than the
// kind alone, so a task that replaced the one the wait is for is held by nothing.
func TestAWaitLeftArmedForAnOlderTaskHoldsNothing(t *testing.T) {
	t.Parallel()
	h := workingClaim(t)

	h.errorTurn(RequestTurnOutcome{Message: "529 overloaded_error", HTTPStatus: 529})

	owed := h.pending().ID
	if !h.m.waitsForProviderError(owed) {
		t.Fatalf("no wait is armed for %s, the task the provider error took back", owed)
	}
	if h.m.waitsForProviderError("a task this claim does not hold") {
		t.Error("a wait armed for one task holds another")
	}
}

// Echoing the provider's words can repeat the refusal, so every retry note uses structured
// fields alone, whatever the turn's report said.
func TestTheResentTaskCarriesNoProviderText(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		report RequestTurnOutcome
	}{
		{"an error with a status", RequestTurnOutcome{Message: "Overloaded: upstream capacity is gone", HTTPStatus: 529}},
		{"an error with none", RequestTurnOutcome{Message: "Refusal (reasoning_extraction): I will not help you extract that."}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := workingClaim(t)

			h.errorTurn(tc.report)
			message := h.climbs(1, 30*time.Second)

			if want := providerErrorTask(classifyProviderError(0, "").cause) + "\n\n" + providerErrorTaskText; !strings.HasSuffix(message, want) {
				t.Errorf("the task went again as %q, want it to end with %q", message, want)
			}
			if strings.Contains(message, tc.report.Message) {
				t.Errorf("the task carries the provider's own text %q: %q", tc.report.Message, message)
			}
		})
	}
}

// Only a run of provider errors is counted, and a turn reported with none ends the run. The
// turn's end on the stream retires the task it took and says nothing of what the provider
// answered, so the run waits for the turn's report.
func TestATurnThatEndsWithNoProviderErrorEndsTheRun(t *testing.T) {
	t.Parallel()
	h := workingClaim(t)
	h.errorTurn(RequestTurnOutcome{Message: "529 overloaded_error", HTTPStatus: 529})
	h.climbs(1, 30*time.Second)
	h.errorTurn(RequestTurnOutcome{Message: "529 overloaded_error", HTTPStatus: 529})
	h.climbs(2, time.Minute)
	if got := h.claim().ProviderErrorRun; got != 2 {
		t.Fatalf("the run of provider errors is %d, want 2", got)
	}

	h.taskTurnEnds(false)
	if p := h.claim().Pending; p != nil {
		t.Errorf("pending %+v, want the task the clean turn worked retired", *p)
	}
	if got := h.claim().ProviderErrorRun; got != 2 {
		t.Errorf("the run of provider errors is %d at the clean turn's end, want 2 until its report", got)
	}
	h.reportTurn(RequestTurnOutcome{})

	if got := h.claim().ProviderErrorRun; got != 0 {
		t.Errorf("the run of provider errors is %d after a clean turn, want 0", got)
	}
	if got := h.store.load(testToken).ProviderErrorRun; got != 0 {
		t.Errorf("the stored run of provider errors is %d after a clean turn, want 0", got)
	}
}

// A new session starts the run of provider errors again: the run counts the turns one session
// had refused in a row, and the session the claim is about to start has had none. Without the
// reset a claim whose run was handed on once (Deps.ProviderErrorRunReached) could never be handed
// on again until a turn of it ended with no error at all — and the fresh session the controller
// starts for it (api's freshSession) is what makes the second notice worth having.
func TestForgettingTheSessionStartsTheRunOfProviderErrorsAgain(t *testing.T) {
	t.Parallel()
	h := workingClaim(t)
	for turn := range providerErrorRunTold {
		h.errorTurn(RequestTurnOutcome{Message: "529 overloaded_error", HTTPStatus: 529})
		h.climbs(turn+1, promptRetryDelay(turn+1))
	}
	if got := h.claim().ProviderErrorRun; got != providerErrorRunTold {
		t.Fatalf("the run of provider errors is %d, want the %d at which it is handed on", got, providerErrorRunTold)
	}
	// The claim is in the turn that took the last send's card, as a claim climbing the ladder is;
	// the fresh session the controller asks for comes between turns, which is where this one is.
	h.must(StreamTurnEnd{Claim: testToken})
	h.must(RequestSuspend{Claim: testToken, Reason: "a fresh session was asked for", By: SuspendedByOperator})

	h.must(RequestForgetSession{Claim: testToken, Session: session, By: SuspendedByOperator})

	if got := h.claim().ProviderErrorRun; got != 0 {
		t.Errorf("the run of provider errors is %d after the session was forgotten, want 0", got)
	}
	if got := h.store.load(testToken).ProviderErrorRun; got != 0 {
		t.Errorf("the stored run of provider errors is %d after the session was forgotten, want 0", got)
	}
}

// At providerErrorRunTold the run of provider errors is handed to Deps.ProviderErrorRunReached
// once, and the run goes on past it: a seventh refused turn counts 7. There is no hold and no
// attempt limit behind the notice.
func TestTheSixthProviderErrorTurnInARowHandsTheRunOnOnce(t *testing.T) {
	t.Parallel()
	type told struct {
		claim  Claim
		reason string
	}
	var notices []told
	h := workingClaim(t, func(d *Deps) {
		d.ProviderErrorRunReached = func(c Claim, reason string) { notices = append(notices, told{c, reason}) }
	})

	sent := 1
	for turn := range 7 {
		h.errorTurn(RequestTurnOutcome{Message: "Refusal (reasoning_extraction): no."})
		if turn == 5 && len(notices) != 1 {
			t.Fatalf("the run was handed on %d times at the sixth turn, want once", len(notices))
		}
		h.climbs(sent, promptRetryDelay(turn+1))
		sent++
	}

	if len(notices) != 1 {
		t.Fatalf("the run was handed on %d times over seven turns, want once", len(notices))
	}
	notice := notices[0]
	if notice.claim.Issue != "LEGION-209" || notice.claim.Role != claim.RoleImplementer {
		t.Errorf("the notice names %s of %s, want the implementer of LEGION-209", notice.claim.Role, notice.claim.Issue)
	}
	// The cause is what the report's own fields give, and a content filter's refusal carries no
	// status at all, so the notice names neither a status nor the filter's own words.
	for _, want := range []string{"6 turns in a row", "ended in a provider error"} {
		if !strings.Contains(notice.reason, want) {
			t.Errorf("the reason is %q, want it to name %q", notice.reason, want)
		}
	}
	if strings.Contains(notice.reason, "reasoning_extraction") {
		t.Errorf("the reason is %q, want none of the provider's own words", notice.reason)
	}
	if got := h.claim().ProviderErrorRun; got != 7 {
		t.Errorf("the run of provider errors is %d, want 7: the notice bounds nothing", got)
	}
}

// A claim whose retry restarts no phase keeps the task the ladder kept: that retry relaunches
// this same claim and sends what the claim kept (table.go's retry), and nothing else ever gives
// the task again, because the outbox row that gave it is recorded on the claim
// (Claim.DeliveredRows). An architect is such a claim.
func TestAnArchitectsStopKeepsTheTaskTheLadderKeptAndTheRetrySendsIt(t *testing.T) {
	t.Parallel()
	h := workingClaimOf(t, subArchitectClaim())
	h.errorTurn(RequestTurnOutcome{Message: "529 overloaded_error", HTTPStatus: 529})
	owed := h.pending()

	h.must(RequestStop{Claim: h.token, By: SuspendedByOperator})

	h.wantState(StateRetired)
	p := h.pending()
	if p.ID != owed.ID || p.Task != owed.Task {
		t.Fatalf("the stopped architect holds %+v, want the task %s it owes: no retry of its outbox row gives it again", p, owed.ID)
	}
	if p.ProviderErrorRetries != owed.ProviderErrorRetries || !p.DeliveredAt.Equal(owed.DeliveredAt) {
		t.Errorf("the task is %+v, want the step of the ladder and the read mark it stood with: %+v", p, owed)
	}
	if d, ok := h.store.delivery(h.token); !ok || d.ID != owed.ID {
		t.Fatalf("the store holds %+v (%t) for the stopped claim, want the owed task %s", d, ok, owed.ID)
	}
	h.wantPrompts(1)

	h.must(RequestAskedRetry{Claim: h.token, By: SuspendedByOperator})
	h.relaunched()

	again := h.wantPrompts(2)[1]
	if again.DeliveryID != owed.ID || !strings.HasSuffix(again.Message, providerErrorTaskText) {
		t.Errorf("the publish after the retry = %+v, want the owed task %s", again, owed.ID)
	}
}

// What the claim keeps is its own work, not the round's question. A round's ask an older daemon
// queued as a task, whose turn ended in a provider error, is a question the claim owes, waiting
// on the ladder, and this daemon restores the claim holding it; the stop retires the claim and
// the round goes with it (clearUpdate), so nothing of this claim will ever answer that question,
// and no send of this daemon would carry it (sendPending drops it). It is retired with the round
// (dropsUpdateTask).
//
// The stop is one write of the retired claim, carrying the delete of that question: the round
// goes before the write rather than after it, so no store ever holds a retired claim that
// still records a round, which is the state a crash between two writes would leave behind.
func TestAStopRetiresTheRoundsQuestionTheLadderKept(t *testing.T) {
	t.Parallel()
	h := newBareHarness(t)
	c := queuedClaim()
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.reach(StateReady)
	h.openUpdate(testRound, testReasons)
	owed := h.olderDaemonsAsk(testRound, true, olderDaemonsLadderStep)
	if p := h.pending(); !asksRound(p.ID, testRound) || !p.ConfirmedAt.IsZero() || p.ProviderErrorRetries != 1 {
		t.Fatalf("pending %+v, want the round's question unconfirmed and waiting on the ladder", p)
	}

	h.must(RequestStop{Claim: testToken, By: SuspendedByOperator})

	h.wantState(StateRetired)
	if p := h.claim().Pending; p != nil {
		t.Errorf("the stopped claim holds %+v, want nothing: the question %s went with the round", *p, owed.ID)
	}
	if d, ok := h.store.delivery(testToken); ok {
		t.Errorf("the store holds %+v for the stopped claim, want no delivery", d)
	}
	var stopped []Claim
	for _, written := range h.store.history() {
		if written.State == StateRetired {
			stopped = append(stopped, written)
		}
	}
	if len(stopped) != 1 {
		t.Fatalf("the store saw %d writes of the retired claim, want one", len(stopped))
	}
	if round := stopped[0].UpdateRound; round != "" {
		t.Errorf("the one write of the retired claim records round %q, want none", round)
	}
}

// The same task at the other end of a claim's life. A failure keeps the pending delivery for
// whoever decides what happens next, and the task the ladder kept is that delivery. The failure
// here is the one every provider error can end in: the turn the ladder's own send started ended
// in a malformed request, which holds the issue (classifyProviderError).
func TestAFailureKeepsTheTaskTheLadderKept(t *testing.T) {
	t.Parallel()
	h := workingClaim(t)
	h.errorTurn(RequestTurnOutcome{Message: "529 overloaded_error", HTTPStatus: 529})
	owed := h.pending()
	h.climbs(1, 30*time.Second)

	h.errorTurn(RequestTurnOutcome{Message: "400 invalid_request_error", HTTPStatus: 400})

	h.wantState(StateFailed)
	if failure := h.claim().Failure; !strings.Contains(failure, "HTTP 400") {
		t.Errorf("the failure is %q, want the status the provider answered", failure)
	}
	p := h.pending()
	if p.Task != owed.Task {
		t.Fatalf("the failed claim holds %+v, want the task %s it owes", p, owed.ID)
	}
	if d, ok := h.store.delivery(testToken); !ok || d.Task != owed.Task {
		t.Errorf("the store holds %+v (%t) for the failed claim, want the owed task", d, ok)
	}
}

// The window the task the ladder kept is in once it is published again and before the agent takes
// its card: no send of the machine's own is out, the task is not taken, and the bound for its
// take is armed. The ladder's own wait went when the timer fired, so nothing but this decides it.
// The task is in the agent's hands there, so a newer task waits behind it (ErrDeliveryPending). A
// task replaced in that window would be lost: its card is on the holder's subject, and the agent
// would take and work it while the claim holds the task that replaced it, with the owed task's
// outbox row already recorded as delivered.
func TestANewerTaskDoesNotReplaceTheLaddersTaskOnceItIsPublished(t *testing.T) {
	t.Parallel()
	h := workingClaim(t)
	h.errorTurn(RequestTurnOutcome{Message: "529 overloaded_error", HTTPStatus: 529})
	owed := h.pending()
	h.advance(30 * time.Second)
	sent := h.wantPrompts(2)[1]
	if sent.DeliveryID != owed.ID {
		t.Fatalf("the publish the ladder made = %+v, want the owed task %s", sent, owed.ID)
	}
	if p := h.pending(); !p.ConfirmedAt.IsZero() || p.DeliveredAt.IsZero() {
		t.Fatalf("the owed task is %+v, want it published and not yet taken", p)
	}

	err := h.handle(RequestDeliver{Claim: testToken, Task: "test the change", Phase: phase.Testing, Generation: 8, Entry: 2})

	if !errors.Is(err, ErrDeliveryPending) {
		t.Fatalf("the newer task was answered %v, want it refused: the task it would replace is in the agent's hands", err)
	}
	if p := h.pending(); p.ID != owed.ID {
		t.Fatalf("pending %+v, want the owed task %s, whose card the agent has", p, owed.ID)
	}
	h.wantPrompts(2)

	h.must(StreamTurnStart{Claim: testToken})
	h.take()

	if p := h.pending(); p.ID != owed.ID || p.ConfirmedAt.IsZero() {
		t.Errorf("the card's take confirmed %+v, want the owed task %s it was published for", p, owed.ID)
	}
}
