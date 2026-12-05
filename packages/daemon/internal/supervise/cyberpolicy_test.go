package supervise

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// The cases of this file hold the daemon to two rules. A refusal OpenAI gives a session's content
// for cyber policy clears, as every model failure the plugin falls back from does: the turn goes
// on in the same session on the next model of its chain, and the refused model's cooldown, which
// no prompt of the daemon's ends, decides when the session goes back to it. And a claim a daemon
// before this one failed for such a refusal stays held: its agent is launched again only by a
// retry someone decided, in a new session.

// cyberPluginTurn is a turn that ran no prompt of the daemon's — a phase reminder, an Envoy
// message, a background job's result — that OpenAI refused for cyber policy, as pi-legion
// reports it: unprompted, with the class the host gave the refusal and whatever status a
// gateway relayed it under.
func (h *harness) cyberPluginTurn(sequence uint64, status int) {
	h.t.Helper()
	h.must(RequestTurnOutcome{Claim: h.token, Generation: h.generation(), Sequence: sequence, Refused: true,
		Message: "cyber_policy: synthetic refusal text", HTTPStatus: status, Unprompted: true, Code: codeCyberPolicy})
}

// wantHeldForCyberPolicy fails the case unless the claim failed under CauseCyberPolicy, with a
// sentence that names the class and none of the provider's own words.
func (h *harness) wantHeldForCyberPolicy() {
	h.t.Helper()
	h.wantState(StateFailed)
	c := h.claim()
	if c.FailureCause != CauseCyberPolicy {
		h.t.Fatalf("the failure's cause is %q, want %q", c.FailureCause, CauseCyberPolicy)
	}
	for _, want := range []string{"cannot clear", "cyber_policy"} {
		if !strings.Contains(c.Failure, want) {
			h.t.Errorf("the failure is %q, want it to name %q", c.Failure, want)
		}
	}
	if strings.Contains(c.Failure, "synthetic refusal text") {
		h.t.Errorf("the failure is %q, want none of the provider's own words", c.Failure)
	}
	if stored := h.store.load(h.token); stored.FailureCause != CauseCyberPolicy {
		h.t.Errorf("the stored claim carries cause %q, want %q persisted", stored.FailureCause, CauseCyberPolicy)
	}
}

// A turn that ran no prompt of the daemon's and that OpenAI refused for cyber policy fails
// nothing, whatever status the report carries, a 400 among them: the plugin has moved the session
// to the next model of its chain. The report counts in the claim's run of provider-error turns,
// and the task the daemon queued while that turn ran goes to the same session at the turn's end
// (turnEnded, sendPending). A daemon before this one failed the claim here and sent nothing again.
func TestAPluginTurnRefusedForCyberPolicyFailsNothingAndTheQueuedTaskGoes(t *testing.T) {
	for _, status := range []int{0, 400, 503} {
		t.Run(fmt.Sprintf("HTTP %d", status), func(t *testing.T) {
			h := idleClaim(t)
			sent := len(h.prompts())
			// The plugin's own turn starts (a phase reminder), and the daemon queues a task while it
			// runs.
			h.must(StreamTurnStart{Claim: h.token})
			h.must(RequestDeliver{Claim: h.token, Task: providerErrorTaskText, Phase: phase.Implementing, Generation: 7, Entry: 1})

			h.cyberPluginTurn(1, status)
			h.mustQuiet(StreamTurnEnd{Claim: h.token})

			h.wantNoFailure()
			if c := h.claim(); c.Session != session || c.ProviderErrorRun != 1 {
				t.Errorf("the claim records session %q and a run of %d provider-error turns, want %q and 1", c.Session, c.ProviderErrorRun, session)
			}
			if prompts := h.wantPrompts(sent + 1); !strings.HasSuffix(prompts[sent].Message, providerErrorTaskText) {
				t.Errorf("the turn's end sent %q, want the queued task", prompts[sent].Message)
			}
		})
	}
}

// The plugin's report and the worker stream's turn end come from one agent_end on two channels,
// in no fixed order. Where the turn's end reaches the daemon first and a task waits, that task is
// sent before the report arrives. OpenAI refuses it for cyber policy too: the prompt's own result
// keeps the task and arms the ladder's first step, and the report that arrives after it counts in
// the run and changes nothing of that ladder: the task goes again 30 s after the refusal, behind
// a sentence that names it. A daemon before this one failed the claim on that result.
func TestALateCyberPolicyReportLeavesTheLadderOfTheRacingPromptAsItIs(t *testing.T) {
	h := idleClaim(t)
	sent := len(h.prompts())
	h.must(StreamTurnStart{Claim: h.token})
	h.must(RequestDeliver{Claim: h.token, Task: providerErrorTaskText, Phase: phase.Implementing, Generation: 7, Entry: 1})

	// The stream's end of the refused plugin turn wins the race: the queued task goes.
	h.mustQuiet(StreamTurnEnd{Claim: h.token})
	h.wantPrompts(sent + 1)
	h.must(StreamTurnStart{Claim: h.token})
	h.errorTurn(StreamPromptResult{Error: "cyber_policy: synthetic refusal text", Provider: "openai", Model: "gpt-5.5", Code: codeCyberPolicy})
	h.wantNoFailure()

	// The plugin's report of the first turn arrives late.
	h.must(RequestTurnOutcome{Claim: h.token, Generation: h.generation(), Sequence: 1, Refused: true,
		Message: "cyber_policy: synthetic refusal text", Unprompted: true, Code: codeCyberPolicy})
	h.wantNoFailure()
	message := h.climbs(sent+1, 30*time.Second)
	if !strings.Contains(message, "cyber_policy") || !strings.HasSuffix(message, providerErrorTaskText) || strings.Contains(message, "synthetic refusal text") {
		t.Fatalf("the task went again as %q, want it behind a sentence naming cyber_policy and none of the provider's own words", message)
	}
	if c := h.claim(); c.ProviderErrorRun != 2 {
		t.Errorf("the claim's run of provider-error turns is %d, want 2: the prompt's refusal and the report's", c.ProviderErrorRun)
	}
}

// heldForCyberPolicyFailure is the sentence a daemon before this one wrote when it failed a claim
// for OpenAI's cyber-policy refusal of a turn that ran no prompt of the daemon's.
const heldForCyberPolicyFailure = "a provider error that cannot clear ended a turn this claim's agent ran with no prompt of the daemon's: OpenAI's cyber_policy refusal of this session's content"

// heldForCyberPolicy is c as a daemon before this one stored it after it failed c for OpenAI's
// cyber-policy refusal: failed, under CauseCyberPolicy, with that daemon's sentence. This daemon
// writes no such claim (classifyProviderError), so the cases of the hold build it here.
func heldForCyberPolicy(c Claim) Claim {
	c.State, c.FailureCause, c.Failure = StateFailed, CauseCyberPolicy, heldForCyberPolicyFailure
	return c
}

// holdForCyberPolicy has the claim, idle, failed and stored as a daemon before this one left it
// after OpenAI's cyber-policy refusal (heldForCyberPolicy), and this daemon start over it. The
// failure itself is a 400 that cannot clear, so the process goes as a failure lets it go, and the
// stored claim then takes the cause and sentence of the refusal.
func (h *harness) holdForCyberPolicy() {
	h.t.Helper()
	h.pluginTurn(1, true, 400)
	h.wantState(StateFailed)
	if err := h.store.PutClaim(h.ctx, heldForCyberPolicy(h.store.load(h.token))); err != nil {
		h.t.Fatal(err)
	}
	h.restart()
}

// failedForCyberPolicy is a phase worker a daemon before this one failed for OpenAI's cyber-policy
// refusal of a turn that ran no prompt of the daemon's.
func failedForCyberPolicy(t *testing.T) *harness {
	t.Helper()
	h := idleClaim(t)
	h.holdForCyberPolicy()
	h.wantHeldForCyberPolicy()
	return h
}

// wantStartedInANewSession fails the case unless retry, admitted for a claim held for a
// cyber-policy refusal, launched the claim's agent again in a new session: one spawn and no
// resume, the recorded session abandoned under the failure's sentence, the run of provider-error
// turns started over, and the one line of a retry in a new session, saying why. A resume would
// hand the refused session the retry's first task, which ends Oh My Pi's hold and sends that
// content to OpenAI again.
func (h *harness) wantStartedInANewSession(retry Event) {
	h.t.Helper()
	resumes, spawns := len(h.calls("Resume")), len(h.calls("Spawn"))
	lines := len(h.records.of("supervise: retrying in a new session"))
	h.must(retry)
	h.wantState(StateLaunching)
	h.wantNoFailure()
	h.wantCalls("Spawn", spawns+1)
	h.wantCalls("Resume", resumes)
	c := h.claim()
	if c.Session != "" || c.SessionFile != "" || c.Abandoned.Session != session || !strings.Contains(c.Abandoned.Why, "cyber_policy") {
		h.t.Fatalf("the retried claim records session %q (%s) and abandoned %+v, want %q left behind under the failure's sentence",
			c.Session, c.SessionFile, c.Abandoned, session)
	}
	if c.ProviderErrorRun != 0 {
		h.t.Errorf("the retried claim keeps a run of %d provider-error turns, want it started over with the new session", c.ProviderErrorRun)
	}
	if got := h.records.of("supervise: retrying in a new session"); len(got) != lines+1 {
		h.t.Errorf("the retry logged %d lines of a retry in a new session, want one", len(got)-lines)
	}
}

// No retry the daemon makes by itself launches again the agent of a claim a daemon before this one
// held for a cyber-policy refusal: the next start of its role, a re-admission of its tree, a
// production check's look, the controller keeper (RequestRetry with no decision behind it). Each
// is refused with ErrHeldForCyberPolicy, and the claim stays failed with its record, its session
// and its task. A retry someone decided launches the agent again: the held phase's retry, which
// the architect's retry_or_escalate, the operator's `legion claims retry` of a phase worker and a
// person's todo on a held root each start (RequestRetry.Decided), and the retry the operator or
// the controller asks (RequestAskedRetry). Each of those starts the agent in a new session, asked
// for or not: the recorded session would send the refused content again. A claim an operator
// stopped after it failed keeps the record, so a retired one is held the same way.
func TestOnlyADecidedRetryLaunchesTheAgentOfAHeldClaimAgain(t *testing.T) {
	refused := func(t *testing.T, h *harness, from string) {
		t.Helper()
		before, calls, sent := h.claim(), len(h.rt.Calls()), len(h.prompts())
		err := h.handle(RequestRetry{Claim: h.token})
		var refusal *RefusedError
		if !errors.Is(err, ErrHeldForCyberPolicy) || !errors.As(err, &refusal) || refusal.State != before.State {
			t.Fatalf("the daemon's own retry of a claim %s returned %v, want ErrHeldForCyberPolicy", from, err)
		}
		if want := "`" + RetryCommand(h.token) + "`"; !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "--fresh-session") {
			t.Errorf("the refusal %q names no way back, want the operator's %s and no flag it does not need", err, want)
		}
		if after := h.claim(); after.State != before.State || after.FailureCause != CauseCyberPolicy ||
			after.Session != before.Session || after.Generation != before.Generation {
			t.Errorf("the refused retry moved the claim: %+v -> %+v", before, after)
		}
		if got := h.rt.Calls()[calls:]; len(got) != 0 {
			t.Errorf("the refused retry asked the runtime %+v", got)
		}
		h.advance(2 * promptRetryMax)
		h.wantPrompts(sent)
	}
	stopped := func(t *testing.T) *harness {
		t.Helper()
		h := failedForCyberPolicy(t)
		h.must(RequestStop{Claim: h.token, By: SuspendedByOperator})
		h.wantState(StateRetired)
		return h
	}

	t.Run("failed", func(t *testing.T) {
		refused(t, failedForCyberPolicy(t), "failed for cyber policy")
	})
	t.Run("retired after it failed", func(t *testing.T) {
		refused(t, stopped(t), "an operator stopped after it failed for cyber policy")
	})
	for _, tc := range []struct {
		name  string
		claim func(*testing.T) *harness
		retry Event
	}{
		{"the held phase's retry", failedForCyberPolicy, RequestRetry{Claim: testToken, Decided: true}},
		{"the held phase's retry asking for a new session", failedForCyberPolicy, RequestRetry{Claim: testToken, Decided: true, FreshSession: true}},
		{"the operator's retry", failedForCyberPolicy, RequestAskedRetry{Claim: testToken, By: SuspendedByOperator}},
		{"the operator's retry in a new session", failedForCyberPolicy, RequestAskedRetry{Claim: testToken, FreshSession: true, By: SuspendedByOperator}},
		{"the controller's retry", failedForCyberPolicy, RequestAskedRetry{Claim: testToken, By: SuspendedByController}},
		{"the operator's retry of a claim it stopped after it failed", stopped, RequestAskedRetry{Claim: testToken, By: SuspendedByOperator}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.claim(t).wantStartedInANewSession(tc.retry)
		})
	}
	// A claim held for any other cause is retried by the daemon as before, on its recorded
	// session: the control that the new session above is the hold's and no retry's own.
	t.Run("a provider error that cannot clear", func(t *testing.T) {
		h := idleClaim(t)
		h.pluginTurn(1, true, 400)
		h.wantState(StateFailed)
		resumes := len(h.calls("Resume"))
		h.must(RequestRetry{Claim: h.token})
		h.wantState(StateLaunching)
		h.wantCalls("Resume", resumes+1)
		if c := h.claim(); c.Session != session || c.Abandoned.Session != "" {
			t.Fatalf("the retried claim records session %q and abandoned %+v, want %q resumed", c.Session, c.Abandoned, session)
		}
	})
}

// The daemon's controller is retried by its keeper alone, so the operator's retry of it is refused
// (TestTheOperatorsRetryOfTheControllerIsRefused). A controller a daemon before this one held for a
// cyber-policy refusal is the exception: its keeper retries it no more (Claim.KeeperRetries), so
// the operator's retry is the one way back, and it is admitted, in a new session whether it asks
// for one or not.
func TestTheOperatorsRetryStartsAHeldControllerInANewSession(t *testing.T) {
	for _, fresh := range []bool{false, true} {
		t.Run(fmt.Sprintf("--fresh-session %t", fresh), func(t *testing.T) {
			h := newHarnessOf(t, controllerClaim())
			h.reach(StateIdle)
			h.holdForCyberPolicy()
			h.wantHeldForCyberPolicy()
			if h.claim().KeeperRetries() {
				t.Fatal("the held controller reads as one its keeper retries")
			}

			if err := h.handle(RequestRetry{Claim: h.token}); !errors.Is(err, ErrHeldForCyberPolicy) {
				t.Fatalf("the keeper's retry of the held controller returned %v, want ErrHeldForCyberPolicy", err)
			}
			h.wantStartedInANewSession(RequestAskedRetry{Claim: h.token, FreshSession: fresh, By: SuspendedByOperator})
			if c := h.claim(); c.Role != claim.RoleController || !c.KeeperRetries() {
				t.Fatalf("the retried controller is %+v, want it the keeper's again", c)
			}
		})
	}
}

// A retry that leaves the recorded session behind does so only once the claim is admitted
// (retry, revive's admitted): an admission the tree lifecycle refuses — its cleanup is reserved —
// leaves the claim exactly as it was, its session, its file, its run of provider-error turns and
// its failure record kept on the live machine, which `legion claims list` reads, and nothing
// abandoned or logged as a retry in a new session. Every decided retry of a claim a daemon before
// this one held for a cyber-policy refusal takes that road, and so does the operator's
// --fresh-session retry of any claim. Once the reservation is gone, the same retry leaves the
// session behind and launches the agent in a new one, which is the control: the claim is one the
// retry does reach.
func TestARefusedAdmissionLeavesTheSessionARetryInANewSessionWouldLeaveBehind(t *testing.T) {
	held := func() Claim {
		c := heldForCyberPolicy(retiredOfEpoch(1))
		c.ProviderErrorRun = 3
		return c
	}
	stopped := retiredOfEpoch(1)
	stopped.ProviderErrorRun = 3
	for _, tc := range []struct {
		name  string
		claim Claim
		retry func(claim.Token) Event
	}{
		{"the held phase's retry of a claim held for cyber policy", held(),
			func(token claim.Token) Event { return RequestRetry{Claim: token, Decided: true} }},
		{"the operator's retry of a claim held for cyber policy", held(),
			func(token claim.Token) Event { return RequestAskedRetry{Claim: token, By: SuspendedByOperator} }},
		{"the operator's --fresh-session retry of a stopped claim", stopped,
			func(token claim.Token) Event {
				return RequestAskedRetry{Claim: token, FreshSession: true, By: SuspendedByOperator}
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &epochStore{epoch: 1, reserved: true}
			h := lifecycleHarness(t, store, tc.claim)
			before := h.m.Claim()
			lines := len(h.records.of("supervise: retrying in a new session"))

			if err := h.handle(tc.retry(h.token)); !errors.Is(err, treelifecycle.ErrCleanupReserved) {
				t.Fatalf("the retry during a reserved cleanup = %v, want the reservation's wait", err)
			}
			after := h.m.Claim()
			if after.Session != before.Session || after.SessionFile != before.SessionFile || after.Abandoned.Session != "" ||
				after.ProviderErrorRun != before.ProviderErrorRun || after.FailureCause != before.FailureCause || after.State != before.State {
				t.Fatalf("the refused retry left the live claim %s with session %q (%s), abandoned %q, %d provider-error turns and cause %q; want it as it was: %s, %q (%s), nothing abandoned, %d, %q",
					after.State, after.Session, after.SessionFile, after.Abandoned.Session, after.ProviderErrorRun, after.FailureCause,
					before.State, before.Session, before.SessionFile, before.ProviderErrorRun, before.FailureCause)
			}
			if got := h.records.of("supervise: retrying in a new session"); len(got) != lines {
				t.Errorf("the refused retry logged %d lines of a retry in a new session, want none", len(got)-lines)
			}
			if calls := len(h.rt.CallsOf("Resume")) + len(h.rt.CallsOf("Spawn")); calls != 0 {
				t.Fatalf("the refused retry started %d launches, want none", calls)
			}

			store.reserved = false
			h.must(tc.retry(h.token))
			if c := h.m.Claim(); c.State != StateLaunching || c.Session != "" || c.Abandoned.Session != before.Session || c.ProviderErrorRun != 0 {
				t.Fatalf("the admitted retry left the claim %s with session %q, abandoned %q and %d provider-error turns; want it launching in a new session, %q abandoned, the run at 0",
					c.State, c.Session, c.Abandoned.Session, c.ProviderErrorRun, before.Session)
			}
			if spawns := len(h.rt.CallsOf("Spawn")); spawns != 1 || len(h.rt.CallsOf("Resume")) != 0 {
				t.Fatalf("the admitted retry made %d spawns and %d resumes, want one spawn", spawns, len(h.rt.CallsOf("Resume")))
			}
		})
	}
}

// The one decoder of a stored cause and its held_for (DecodeCause), which the claim store and the
// record store's role-claim read both use: held_for counts only beside the `provider_error` it was
// written with, so a cause a release before migration 20261125223008_claim_held_for rewrote after
// a rollback reads as that release wrote it, and an empty held_for leaves every word as it is.
func TestAStoredCauseReadsAsCyberPolicyOnlyBesideItsProviderError(t *testing.T) {
	for _, tc := range []struct {
		column, heldFor string
		want            FailureCause
	}{
		{"provider_error", "cyber_policy", CauseCyberPolicy},
		{"provider_error", "", CauseProviderError},
		{"died", "cyber_policy", CauseDied},
		{"", "cyber_policy", ""},
		{"never_registered", "", CauseNeverRegistered},
	} {
		if got := DecodeCause(tc.column, tc.heldFor); got != tc.want {
			t.Errorf("DecodeCause(%q, %q) = %q, want %q", tc.column, tc.heldFor, got, tc.want)
		}
	}
}

// One classification decides both what a provider error is called and whether it fails the claim
// (classifyProviderError), so the two cannot drift for a class. A cyber-policy refusal is named by
// its class and clears whatever its status, a 400 among them; a client error that is none of 401,
// 403, 408 and 429 fails under provider_error, a cost cap among them, and every other error clears.
// A 429 alone carries advice, the notice's word against a compaction (rateLimitAdvice).
func TestOneClassificationNamesAProviderErrorAndDecidesItsFailure(t *testing.T) {
	for _, tc := range []struct {
		status int
		code   string
		cause  string
		fails  FailureCause
		advice string
	}{
		{0, codeCyberPolicy, "OpenAI's cyber_policy refusal of this session's content", "", ""},
		{400, codeCyberPolicy, "OpenAI's cyber_policy refusal of this session's content (HTTP 400)", "", ""},
		{503, codeCyberPolicy, "OpenAI's cyber_policy refusal of this session's content (HTTP 503)", "", ""},
		{0, codeCostCap, "the session's cost cap (Oh My Pi's session.maxCost, cost_cap)", "", ""},
		{400, codeCostCap, "the session's cost cap (Oh My Pi's session.maxCost, cost_cap)", CauseProviderError, ""},
		{400, "", "a provider error (HTTP 400)", CauseProviderError, ""},
		{429, "", "a provider error (HTTP 429)", "", rateLimitAdvice},
		{401, "", "a provider error (HTTP 401)", "", ""},
		{529, "", "a provider error (HTTP 529)", "", ""},
		{0, "", "a provider error", "", ""},
	} {
		want := providerErrorClass{cause: tc.cause, fails: tc.fails, advice: tc.advice}
		if got := classifyProviderError(tc.status, tc.code); got != want {
			t.Errorf("classifyProviderError(%d, %q) = %+v, want cause %q failing under %q with advice %q",
				tc.status, tc.code, got, tc.cause, tc.fails, tc.advice)
		}
	}
}
