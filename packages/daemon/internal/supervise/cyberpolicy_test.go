package supervise

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// The cases of this file hold the daemon to one rule for every model fallback
// (dispatch://LINUX-2296/comment/7ff463a6-225f-4e14-9e4b-3f213e7eff98). A refusal OpenAI gives a
// session's content for cyber policy clears, as every model failure the plugin falls back from
// does: the turn goes on in the same session on the next model of its chain, and the refused
// model's cooldown, which no prompt of the daemon's ends, decides when the session goes back to it.
// A claim a daemon before this one failed for such a refusal, and held, is retried as any claim
// failed for a provider error that cannot clear, resuming its recorded session.

// cyberPluginTurn is a turn that ran no prompt of the daemon's — a phase reminder, an Envoy
// message, a background job's result — that OpenAI refused for cyber policy, as pi-legion
// reports it: unprompted, with the class the host gave the refusal and whatever status a
// gateway relayed it under.
func (h *harness) cyberPluginTurn(sequence uint64, status int) {
	h.t.Helper()
	h.must(RequestTurnOutcome{Claim: h.token, Generation: h.generation(), Sequence: sequence, Refused: true,
		Message: "cyber_policy: synthetic refusal text", HTTPStatus: status, Unprompted: true, Code: codeCyberPolicy})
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

// failedByAnEarlierDaemon has the claim, idle, failed and stored under cause as a daemon before
// this one left it after OpenAI's cyber-policy refusal, with that daemon's sentence, and this
// daemon start over it. The failure itself is a 400 that cannot clear, so the process goes as a
// failure lets it go. cause is CauseCyberPolicy, the word that daemon held the claim under, or
// CauseProviderError, the word the claim store reads once migration
// 20261205174728_release_cyber_policy_holds has cleared claims.held_for.
func failedByAnEarlierDaemon(h *harness, cause FailureCause) {
	h.t.Helper()
	h.pluginTurn(1, true, 400)
	h.wantState(StateFailed)
	c := h.store.load(h.token)
	c.FailureCause, c.Failure = cause, heldForCyberPolicyFailure
	if err := h.store.PutClaim(h.ctx, c); err != nil {
		h.t.Fatal(err)
	}
	h.restart()
	if c := h.claim(); c.State != StateFailed || c.FailureCause != cause || c.Session != session {
		h.t.Fatalf("the claim is %s under %q recording %q, want it failed under %q with %q", c.State, c.FailureCause, c.Session, cause, session)
	}
}

// A claim a daemon before this one failed for OpenAI's cyber-policy refusal, and held, is retried
// as any claim failed for a provider error that cannot clear. The daemon's own retry
// (RequestRetry: a role's next phase start, a re-admission of its tree, a production check's look)
// and the retry the operator or the controller asks (RequestAskedRetry) each launch the agent again
// on its recorded session, with fresh budgets, of a failed claim and of one an operator stopped
// after it failed alike. The daemon before refused the first and started the second in a new
// session. The refused model's cooldown in that session's transcript decides when the session goes
// back to that model.
func TestEveryRetryResumesAClaimAnEarlierDaemonHeldForCyberPolicy(t *testing.T) {
	for _, cause := range []FailureCause{CauseCyberPolicy, CauseProviderError} {
		for _, tc := range []struct {
			name    string
			stopped bool
			retry   Event
		}{
			{"the daemon's own retry", false, RequestRetry{Claim: testToken}},
			{"the daemon's own retry of a claim an operator stopped after it failed", true, RequestRetry{Claim: testToken}},
			{"the operator's retry", false, RequestAskedRetry{Claim: testToken, By: SuspendedByOperator}},
			{"the controller's retry", false, RequestAskedRetry{Claim: testToken, By: SuspendedByController}},
		} {
			t.Run(string(cause)+": "+tc.name, func(t *testing.T) {
				h := idleClaim(t)
				failedByAnEarlierDaemon(h, cause)
				if tc.stopped {
					h.must(RequestStop{Claim: h.token, By: SuspendedByOperator})
					h.wantState(StateRetired)
				}
				resumes, spawns := len(h.calls("Resume")), len(h.calls("Spawn"))
				h.must(tc.retry)
				h.wantState(StateLaunching)
				h.wantNoFailure()
				h.wantCalls("Resume", resumes+1)
				h.wantCalls("Spawn", spawns)
				if c := h.claim(); c.Session != session || c.Abandoned.Session != "" {
					t.Fatalf("the retried claim records session %q and abandoned %+v, want %q resumed", c.Session, c.Abandoned, session)
				}
			})
		}
	}
}

// The daemon's controller is retried by its keeper alone, whatever failed it: the keeper's retry
// (RequestRetry) of a controller a daemon before this one held for a cyber-policy refusal launches
// it again, and the operator's retry is refused as for every controller
// (TestTheOperatorsRetryOfTheControllerIsRefused). The daemon before refused the keeper's retry
// and admitted the operator's.
func TestTheKeeperRetriesAControllerAnEarlierDaemonHeldForCyberPolicy(t *testing.T) {
	for _, cause := range []FailureCause{CauseCyberPolicy, CauseProviderError} {
		t.Run(string(cause), func(t *testing.T) {
			h := newHarnessOf(t, controllerClaim())
			h.reach(StateIdle)
			failedByAnEarlierDaemon(h, cause)

			if err := h.handle(RequestAskedRetry{Claim: h.token, By: SuspendedByOperator}); !errors.Is(err, ErrRetryNotTheController) {
				t.Fatalf("the operator's retry of the controller returned %v, want ErrRetryNotTheController", err)
			}
			h.wantState(StateFailed)
			h.must(RequestRetry{Claim: h.token})
			h.wantState(StateLaunching)
			if c := h.claim(); c.Role != claim.RoleController || c.FailureCause != "" {
				t.Fatalf("the retried controller is %+v, want it launching with no failure record", c)
			}
		})
	}
}

// A retry that leaves the recorded session behind does so only once the claim is admitted
// (retry, revive's admitted): an admission the tree lifecycle refuses — its cleanup is reserved —
// leaves the claim exactly as it was, its session, its file, its run of provider-error turns and
// its failure record kept on the live machine, which `legion claims list` reads, and nothing
// abandoned or logged as a retry in a new session. The operator's --fresh-session retry takes that
// road. Once the reservation is gone, the same retry leaves the session behind and launches the
// agent in a new one, which is the control: the claim is one the retry does reach.
func TestARefusedAdmissionLeavesTheSessionARetryInANewSessionWouldLeaveBehind(t *testing.T) {
	stopped := retiredOfEpoch(1)
	stopped.ProviderErrorRun = 3
	store := &epochStore{epoch: 1, reserved: true}
	h := lifecycleHarness(t, store, stopped)
	retry := RequestAskedRetry{Claim: h.token, FreshSession: true, By: SuspendedByOperator}
	before := h.m.Claim()
	lines := len(h.records.of("supervise: retrying in a new session"))

	if err := h.handle(retry); !errors.Is(err, treelifecycle.ErrCleanupReserved) {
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
	h.must(retry)
	if c := h.m.Claim(); c.State != StateLaunching || c.Session != "" || c.Abandoned.Session != before.Session || c.ProviderErrorRun != 0 {
		t.Fatalf("the admitted retry left the claim %s with session %q, abandoned %q and %d provider-error turns; want it launching in a new session, %q abandoned, the run at 0",
			c.State, c.Session, c.Abandoned.Session, c.ProviderErrorRun, before.Session)
	}
	if spawns := len(h.rt.CallsOf("Spawn")); spawns != 1 || len(h.rt.CallsOf("Resume")) != 0 {
		t.Fatalf("the admitted retry made %d spawns and %d resumes, want one spawn", spawns, len(h.rt.CallsOf("Resume")))
	}
}

// One classification decides what a provider error is called, the code the daemon's texts carry
// where they name it (namedCode), and whether it fails the claim (classifyProviderError), so the
// three cannot drift for a class. A cyber-policy refusal is named by its class and clears whatever
// its status, a 400 among them; a client error that is none of 401, 403, 408 and 429 fails under
// provider_error, a cost cap among them, and every other error clears.
func TestOneClassificationNamesAProviderErrorAndDecidesItsFailure(t *testing.T) {
	for _, tc := range []struct {
		status int
		code   string
		cause  string
		kept   string
		fails  FailureCause
	}{
		{0, codeCyberPolicy, "OpenAI's cyber_policy refusal of this session's content", fault.CyberPolicy, ""},
		{400, codeCyberPolicy, "OpenAI's cyber_policy refusal of this session's content (HTTP 400)", fault.CyberPolicy, ""},
		{503, codeCyberPolicy, "OpenAI's cyber_policy refusal of this session's content (HTTP 503)", fault.CyberPolicy, ""},
		{0, fault.CostCap, "the session's cost cap (Oh My Pi's session.maxCost, cost_cap)", fault.CostCap, ""},
		{400, fault.CostCap, "the session's cost cap (Oh My Pi's session.maxCost, cost_cap)", fault.CostCap, CauseProviderError},
		{0, fault.NoRoute, "no model this session may use can serve its turn (no_route)", fault.NoRoute, ""},
		{400, "", "a provider error (HTTP 400)", "400", CauseProviderError},
		{429, "", "a provider error (HTTP 429)", "429", ""},
		{401, "", "a provider error (HTTP 401)", "401", ""},
		{529, "", "a provider error (HTTP 529)", "529", ""},
		{0, "", "a provider error", fault.UnknownCode, ""},
	} {
		if got := classifyProviderError(tc.status, tc.code); got != (providerErrorClass{cause: tc.cause, code: tc.kept, fails: tc.fails}) {
			t.Errorf("classifyProviderError(%d, %q) = %+v, want cause %q and code %q failing under %q", tc.status, tc.code, got, tc.cause, tc.kept, tc.fails)
		}
	}
}
