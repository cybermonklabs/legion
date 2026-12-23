package supervise

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

// A launch whose GitHub token GitHub refused (runtime.CredentialRefused: the App's installation on
// the owner is missing or suspended) starts nothing and charges nothing, where a refusal of any
// other kind is charged at every try until the claim fails: the claim stays launching with the
// refusal as its last start failure, which its start's obligation records too, and the launch is
// held and tried again each credentialHoldRetry, past the launch budget, until the token is minted.
// The decision answers no error, as a try parked at its pod's gate answers none: its caller reads
// the claim launching, as it is.
func TestALaunchWhoseGitHubTokenIsRefusedIsHeldChargingNothing(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	const refusal = "the implement App's github_apps.implement.token_command released no installation on acme: " +
		"agent-secrets: github app has no installation on acme"
	refused := fake.SpawnResult{Err: fmt.Errorf("spawn %s: write the github credential: %w", testToken,
		&runtime.CredentialRefused{Err: errors.New(refusal)})}
	withPreviousTree := fake.SpawnResult{Err: errors.Join(refused.Err, runtime.ErrPreviousTreeInUse)}
	h.rt.ScriptSpawn(withPreviousTree, refused, refused, refused)
	obligation := StartObligation{Project: "LEGION", Issue: "LEGION-208", Generation: 2, Kind: "step", Subject: "LEGION-208/a/1/tester/1", Episode: 17}
	var recorded []string
	h.m.deps.RecordStartFailure = func(_ context.Context, _ claim.Token, got StartObligation, _ uint64, text string) (bool, error) {
		if got == obligation {
			recorded = append(recorded, text)
		}
		return true, nil
	}

	if err := h.handle(RequestSpawn{Claim: testToken, Start: StartWork{Phase: phase.Implementing, Generation: 1, Obligation: obligation}}); err != nil {
		t.Fatalf("spawn whose GitHub token is refused = %v, want no error: the launch is held", err)
	}
	for try := 1; ; try++ {
		h.wantCalls("Spawn", try)
		h.wantState(StateLaunching)
		h.wantBudgets(Budgets{})
		c := h.claim()
		if !strings.Contains(c.LastStartFailure, refusal) || len(c.LaunchFailureTimes) != 0 {
			t.Fatalf("try %d: the held claim records start failure %q and failed launches %v, want the refusal and none charged",
				try, c.LastStartFailure, c.LaunchFailureTimes)
		}
		if len(recorded) != try || !strings.Contains(recorded[try-1], refusal) {
			t.Fatalf("try %d: the start's obligation recorded %q, want the refusal at each try", try, recorded)
		}
		if try == 4 {
			break
		}
		h.advance(credentialHoldRetry - time.Millisecond)
		h.wantCalls("Spawn", try)
		h.advance(time.Millisecond)
	}

	h.advance(credentialHoldRetry)
	h.wantCalls("Spawn", 5)
	h.wantBudgets(Budgets{})
	if c := h.claim(); c.State != StateLaunching || c.Locator == nil {
		t.Fatalf("the claim is %s with locator %v once GitHub minted its token, want launched", c.State, c.Locator)
	}
	if held, faults := h.logs.lines(credentialHeldLine), h.logs.lines("supervise: timer"); len(held) != 4 || len(faults) != 0 {
		t.Errorf("the hold logged %d hold lines and the timer faults %q, want a hold line at each of its 4 tries and no fault", len(held), faults)
	}
}

// A launch whose GitHub token could not be minted for a reason a later try may not meet
// (runtime.CredentialWaits: an outage, a rate limit, a token_command failure that does not say
// which) starts nothing and charges nothing: the same launch is tried again after the launch
// backoff, which doubles with each wait in a row, or after the Retry-After GitHub's rate limit asked
// for where that is longer, past the launch budget, until the token is minted.
func TestALaunchWhoseGitHubTokenWaitsBacksOffHonouringRetryAfterChargingNothing(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	waits := func(retryAfter time.Duration, why string) fake.SpawnResult {
		return fake.SpawnResult{Err: fmt.Errorf("spawn %s: write the github credential: %w", testToken,
			&runtime.CredentialWaits{Err: errors.New(why), RetryAfter: retryAfter})}
	}
	const outage = "GitHub App token exchange failed (502)"
	h.rt.ScriptSpawn(waits(0, outage), waits(0, outage), waits(10*time.Minute, "you have exceeded a secondary rate limit"), waits(0, outage))
	recorded := 0
	h.m.deps.RecordStartFailure = func(context.Context, claim.Token, StartObligation, uint64, string) (bool, error) {
		recorded++
		return true, nil
	}
	obligation := StartObligation{Project: "LEGION", Issue: "LEGION-208", Generation: 2, Kind: "step", Subject: "LEGION-208/a/1/tester/1", Episode: 17}

	if err := h.handle(RequestSpawn{Claim: testToken, Start: StartWork{Phase: phase.Implementing, Generation: 1, Obligation: obligation}}); err != nil {
		t.Fatalf("spawn whose GitHub token waits = %v, want no error: the launch waits", err)
	}
	if c := h.claim(); !strings.Contains(c.LastStartFailure, outage) {
		t.Fatalf("the waiting claim records %q as its last start failure, want the outage", c.LastStartFailure)
	}
	// Each wait is drawn from between half its step and the whole of it (backoff.Wait), the step
	// doubling from the launch backoff; the rate limit's 10 minutes outlast its step. A wait runs
	// from its try, the moment the claim recorded that try's failure.
	for try, wait := range []struct{ least, most time.Duration }{
		{testLaunchBackoff / 2, testLaunchBackoff},
		{testLaunchBackoff, 2 * testLaunchBackoff},
		{10 * time.Minute, 10 * time.Minute},
		{4 * testLaunchBackoff, 8 * testLaunchBackoff},
	} {
		h.wantCalls("Spawn", try+1)
		h.wantState(StateLaunching)
		h.wantBudgets(Budgets{})
		tried := h.claim().LastStartFailureAt
		h.advance(tried.Add(wait.least - time.Millisecond).Sub(h.clock.Now()))
		h.wantCalls("Spawn", try+1)
		h.advance(tried.Add(wait.most).Sub(h.clock.Now()))
	}
	h.wantCalls("Spawn", 5)
	h.wantBudgets(Budgets{})
	if c := h.claim(); c.Locator == nil || len(c.LaunchFailureTimes) != 0 || recorded != 0 {
		t.Fatalf("the claim has locator %v, failed launches %v and %d recorded start failures once its token was minted, want launched with none",
			c.Locator, c.LaunchFailureTimes, recorded)
	}
	if waited, faults := h.logs.lines(credentialWaitLine), h.logs.lines("supervise: timer"); len(waited) != 4 || len(faults) != 0 {
		t.Errorf("the wait logged %d wait lines and the timer faults %q, want a wait line at each of its 4 tries and no fault", len(waited), faults)
	}
}

// A spec whose build met GitHub's trouble on a mint waits as a launch's own mint does
// (runtime.CredentialWaits), however else its builder marked it: a reviewer's read of its pull
// request whose token mint met a rate limit is also a spec that waits for what it reads
// (ErrLaunchWaits), whose retry comes at the probe interval, as does a previous tree still in
// use. The launch is tried again only once the 10 minutes GitHub asked for have passed.
func TestASpecWhoseMintMetARateLimitWaitsItsRetryAfter(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.specs.err = fmt.Errorf("read pull request #42: mint the implement App token for acme: %w: %w: %w",
		&runtime.CredentialWaits{Err: errors.New("you have exceeded a secondary rate limit"), RetryAfter: 10 * time.Minute},
		ErrLaunchWaits, runtime.ErrPreviousTreeInUse)

	if err := h.handle(RequestSpawn{Claim: testToken}); err != nil {
		t.Fatalf("spawn whose spec's mint met a rate limit = %v, want no error: the launch waits", err)
	}
	h.specs.err = nil
	h.advance(testProbe)
	h.advance(10*time.Minute - testProbe - time.Millisecond)
	h.wantCalls("Spawn", 0)
	h.wantState(StateLaunching)
	h.wantBudgets(Budgets{})

	h.advance(time.Millisecond)
	h.wantCalls("Spawn", 1)
	h.wantBudgets(Budgets{})
}

// A launch with no start's obligation (an operator's spawn, the controller, or a relaunch after its
// process ran) has no obligation whose deadline tells anyone of a launch that never starts, so its
// hold or wait on its GitHub token ends an hour after its first hold or wait: the
// claim fails at its first try at or after that hour that still meets a hold or a wait, which
// GitHub's Retry-After can put past the hour, as a claim whose launch budget ran out, with
// GitHub's last answer as its failure. A launch whose start's obligation holds it goes on being
// held past that hour: the obligation's deadline tells its owner and the controller. A relaunch
// after its process died counts its hour from its own first hold, not from the holds of the launch
// that started that process, and a launch held again after a charged failure counts its hour from
// that new hold.
func TestAHeldLaunchOfNoStartsWorkFailsAtItsBound(t *testing.T) {
	t.Parallel()
	const refusal = "agent-secrets: github app has no installation on acme"
	const limit = "you have exceeded a secondary rate limit"
	obligation := StartObligation{Project: "LEGION", Issue: "LEGION-208", Generation: 2, Kind: "step", Subject: "LEGION-208/a/1/tester/1", Episode: 17}
	work := StartWork{Phase: phase.Implementing, Generation: 1, Obligation: obligation}
	refused := &runtime.CredentialRefused{Err: errors.New(refusal)}
	for _, tc := range []struct {
		name  string
		start StartWork
		// died is a launch held for 40 minutes, whose process then runs idle for 30 and dies, so the
		// hold under test is its relaunch's; failedBetween is a launch held for 50 minutes whose
		// next try fails for a reason of its own, which is charged, so the hold under test is the
		// try after that.
		died, failedBetween bool
		answer              error
		// retry is how long after each try the next comes: credentialHoldRetry for a hold, the
		// Retry-After GitHub named for this wait, which outlasts the launch backoff.
		retry time.Duration
		// fails is the cause the claim fails with at the first try at or after its hour, and ""
		// for a claim that goes on being held.
		fails FailureCause
	}{
		{name: "an operator's spawn held", answer: refused, retry: credentialHoldRetry, fails: failureCause(runtime.OutcomeLaunchFailed)},
		{name: "a start's work held", start: work, answer: refused, retry: credentialHoldRetry},
		{name: "an operator's spawn waiting out GitHub's rate limit", retry: 25 * time.Minute, fails: failureCause(runtime.OutcomeLaunchFailed),
			answer: &runtime.CredentialWaits{Err: errors.New(limit), RetryAfter: 25 * time.Minute}},
		// The relaunch keeps the cause its process's death left pending (failLaunch).
		{name: "a relaunch after its process died", start: work, died: true, answer: refused, retry: credentialHoldRetry, fails: CauseDied},
		{name: "an operator's spawn held again after a charged failure", failedBetween: true, answer: refused, retry: credentialHoldRetry,
			fails: failureCause(runtime.OutcomeLaunchFailed)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.m.deps.RecordStartFailure = func(context.Context, claim.Token, StartObligation, uint64, string) (bool, error) { return true, nil }
			h.specs.err = tc.answer
			from := h.clock.Now()
			if err := h.handle(RequestSpawn{Claim: testToken, Start: tc.start}); err != nil {
				t.Fatalf("spawn whose GitHub token is held or waits = %v, want no error: the launch is held", err)
			}
			switch {
			case tc.died:
				h.advance(40 * time.Minute)
				h.specs.err = nil
				h.advance(credentialHoldRetry)
				h.reach(StateIdle)
				h.advance(30 * time.Minute)
				h.specs.err = tc.answer
				from = h.clock.Now()
				h.observe(runtime.Gone)
			case tc.failedBetween:
				// The charged try and the try after it run in one decision, so the runtime's
				// script answers both: the start fails, and the try after it is held again.
				h.advance(50 * time.Minute)
				h.specs.err = nil
				held := []fake.SpawnResult{{Err: errBoom}}
				for range 70 {
					held = append(held, fake.SpawnResult{Err: tc.answer})
				}
				h.rt.ScriptSpawn(held...)
				from = h.clock.Now()
				h.advance(credentialHoldRetry)
			}
			first, charged := h.claim().LastStartFailureAt, h.claim().Budgets.LaunchFailures
			if c := h.claim(); c.State != StateLaunching || first.Before(from) || !strings.Contains(c.LastStartFailure, tc.answer.Error()) {
				t.Fatalf("the claim is %s with start failure %q at %s, want launching, held or waiting on its GitHub token since %s", c.State, c.LastStartFailure, first, from)
			}
			next := first.Add(tc.retry)
			for next.Before(first.Add(time.Hour)) {
				h.advance(next.Sub(h.clock.Now()))
				if c := h.claim(); c.State != StateLaunching || !c.LastStartFailureAt.Equal(next) || c.Budgets.LaunchFailures != charged {
					t.Fatalf("%s after the first hold: the claim is %s, last tried at %s, with %d failed launches, want launching, tried then, charged nothing more than %d",
						next.Sub(first), c.State, c.LastStartFailureAt, c.Budgets.LaunchFailures, charged)
				}
				next = next.Add(tc.retry)
			}
			h.advance(next.Sub(h.clock.Now()) - time.Millisecond)
			h.wantState(StateLaunching)
			h.advance(time.Millisecond)
			c := h.claim()
			if tc.fails == "" {
				if c.State != StateLaunching || c.Budgets.LaunchFailures != 0 {
					t.Fatalf("the claim of a start's work is %s with budgets %+v past the bound, want still held, charged nothing", c.State, c.Budgets)
				}
				return
			}
			if c.State != StateFailed || c.FailureCause != tc.fails || !strings.Contains(c.Failure, tc.answer.Error()) {
				t.Fatalf("the claim is %s (%s, %q) at the first try %s after its first hold or wait, want failed as %s with GitHub's answer",
					c.State, c.FailureCause, c.Failure, next.Sub(first), tc.fails)
			}
		})
	}
}

// The hour a launch with no start's obligation waits on its GitHub token starts at its first hold
// or wait, not when the launch was raised: a spec that waited for what it reads (ErrLaunchWaits)
// for more than an hour charges nothing and spends none of that hour, and a spec wait between two
// waits on the token does not start the hour again.
func TestASpecThatWaitedAnHourStillWaitsAnHourOnItsGitHubToken(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	const limit = "you have exceeded a secondary rate limit"
	specWaits := errors.Join(errors.New("the store's copy of the plan has not caught up"), ErrLaunchWaits)
	tokenWaits := fmt.Errorf("mint the implement App token for acme: %w", &runtime.CredentialWaits{Err: errors.New(limit), RetryAfter: 10 * time.Minute})
	h.specs.err = specWaits
	if err := h.handle(RequestSpawn{Claim: testToken}); !errors.Is(err, ErrLaunchWaits) {
		t.Fatalf("spawn whose spec waits = %v, want the spec's wait", err)
	}
	raised := h.claim().StartOwedSince
	for h.clock.Now().Before(raised.Add(61 * time.Minute)) {
		h.advance(testProbe)
	}
	h.wantState(StateLaunching)
	h.wantBudgets(Budgets{})

	h.specs.err = tokenWaits
	h.advance(testProbe)
	first := h.claim().LastStartFailureAt
	if c := h.claim(); c.State != StateLaunching || !strings.Contains(c.LastStartFailure, limit) {
		t.Fatalf("the claim is %s (%s, %q) at its first wait on its GitHub token, %s after its launch was raised, want launching, waiting",
			c.State, c.FailureCause, c.Failure, first.Sub(raised))
	}
	// The try GitHub's wait asked for meets the spec's wait again, and the try after it GitHub's
	// rate limit, whose wait then sets every later try.
	h.specs.err = specWaits
	h.advance(10 * time.Minute)
	if c := h.claim(); c.State != StateLaunching || !strings.Contains(c.LastStartFailure, "has not caught up") {
		t.Fatalf("the claim is %s with start failure %q 10 minutes after its first wait on its GitHub token, want launching, waiting on its spec", c.State, c.LastStartFailure)
	}
	h.specs.err = tokenWaits
	h.advance(testProbe)
	next := h.claim().LastStartFailureAt.Add(10 * time.Minute)
	for next.Before(first.Add(time.Hour)) {
		h.advance(next.Sub(h.clock.Now()))
		h.wantState(StateLaunching)
		h.wantBudgets(Budgets{})
		next = next.Add(10 * time.Minute)
	}
	h.advance(next.Sub(h.clock.Now()) - time.Millisecond)
	h.wantState(StateLaunching)
	h.advance(time.Millisecond)
	if c := h.claim(); c.State != StateFailed || c.FailureCause != failureCause(runtime.OutcomeLaunchFailed) || !strings.Contains(c.Failure, limit) {
		t.Fatalf("the claim is %s (%s, %q) at the first try %s after its first wait on its GitHub token, want failed as launch_refused with GitHub's answer",
			c.State, c.FailureCause, c.Failure, next.Sub(first))
	}
}
