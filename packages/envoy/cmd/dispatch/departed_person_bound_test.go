package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	dispatchcipher "github.com/sjawhar/envoy/internal/dispatch/cipher"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const holdBoundDivisorEnv = "DISPATCH_TEST_HOLD_BOUND_DIVISOR"

// Only the short Bazel target links a divisor into this test binary.
var holdBoundDivisorBuild string

func holdBoundScale(t *testing.T) clock.DurationScale {
	t.Helper()
	if _, set := os.LookupEnv(holdBoundDivisorEnv); set {
		t.Fatalf("Unset %s for a real-clock run. Only Bazel's dispatch_hold_bounds_test can select a shorter clock.", holdBoundDivisorEnv)
	}
	raw := holdBoundDivisorBuild
	if raw == "" {
		return 0
	}
	divisor, err := strconv.ParseUint(raw, 10, 16)
	if err != nil || divisor < 2 {
		t.Fatalf("the short hold-bound test's linked divisor must be an integer of at least two, got %q", raw)
	}
	t.Logf("hold-bound test intervals divided by %d", divisor)
	return clock.DurationScale(divisor)
}

func TestHoldBoundDefaultSweepKeepsTheDeployedInterval(t *testing.T) {
	t.Parallel()
	if got := (bootConfig{}).maintenanceSweepInterval(); got != time.Minute {
		t.Fatalf("default maintenance sweep interval = %s, want 1m", got)
	}
}

// TestAHoldIsAppliedWithinTheBound probes each credential on its own one-second slots from R, the
// moment the row's bound runs from, to the first slot after the bound. The probed paths are the
// held person's broker token at Dispatch (GET /api/v1/whoami with DPoP), broker introspection of
// that token, the session route at the broker (GET /v1/enrollments/self), and the person's personal
// dsp_ token at Dispatch (GET /api/v1/whoami with Bearer). A request is admitted when its credential
// check passes, and the server records that moment for each probe: Dispatch's BrokerTokenAdmitted
// for the broker token, the broker's Admitted for introspection and the session route. The personal
// token's check has no such hook, so a 200 answer to it is recorded when Dispatch's handler reports
// finishing, which is no earlier than its check passed. The pass rule:
//  1. every scheduled probe starts;
//  2. no request is admitted later than the bound after R: no probe's credential check passes after the bound, at the moment the server records for it;
//  3. at least one probe that starts after the bound completes and is refused;
//  4. if any gap between consecutive probe starts after R exceeds 2 s, if no probe satisfies (3), or if any probe's server-side result is still unknown when its wait ends, the run reports INCONCLUSIVE with the reason: a distinct result (`t.Skip` is not acceptable; fail with a message beginning `INCONCLUSIVE:` and the reason, so CI shows it and nobody reads it as a pass).
//
// Rule 2 is R5's deadline alone: a request admitted after another probe was refused, but before the
// bound, meets R5, since the broker's 30-second answer cache, the 5-second introspection cache and
// 5 seconds in flight may each still admit it.
//
// The row reads the servers' records only after every probe's handler has finished. Each handler
// reports when it finishes: Dispatch's when its ServeHTTP returns in the in-process transport, the
// broker's when its request's server context ends. A probe waits for its answer, and the row for
// its handler's report, at most 30 seconds from the probe's start (boundHandlerWait): the 8-second
// answer window plus the longest bounded wait a handler on these routes makes (the broker's
// 10-second request to Dispatch for a hold), with 12 seconds to spare under load. A probe with no
// answer by then, or whose handler has not reported, has an unknown result.
//
// The first gap runs from the first slot to the first start. Every recorded check is judged by
// rule 2, whether or not its answer came. A probe answered 200 with no check the server recorded
// fails the row, and so does a probe answered with neither 200 nor the credential's MEMBERSHIP_HELD
// refusal. A probe answered after its 8 seconds is neither admitted nor refused. Every run logs
// each credential's jitter, largest gap and last recorded admission, and each row prints exactly one
// line `BOUND ROW VERDICT: <PASS|FAIL|INCONCLUSIVE> <row name> scale=<real|1/N>` when it ends.
// A row reports INCONCLUSIVE only when it found no other failure.
func TestAHoldIsAppliedWithinTheBound(t *testing.T) {
	scale := holdBoundScale(t)
	if scale != 0 {
		// Leave the tight membership schedule and the compiled boot the first serial slots.
		t.Parallel()
	}
	for _, tc := range []struct {
		name, email       string
		googleWait, bound time.Duration
		alreadyLapsed     bool
	}{
		{name: "slow", email: rigAda, googleWait: 8 * time.Second, bound: 120 * time.Second},
		{name: "fast", email: rigAda, googleWait: 500 * time.Millisecond, bound: 40 * time.Second},
		{name: "first request after lapse", email: rigBob, googleWait: 8 * time.Second, bound: 55 * time.Second, alreadyLapsed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := newBoundRow(t, scale)
			r := newBoundRig(t, scale)
			p := boundCredentials(r, tc.email)
			reads := boundReads(r, p)
			r.google.DelayRefreshOf(p.email, scale.Duration(tc.googleWait))
			r.google.RefuseRefreshOf(p.email)

			r.dateConfirmationBack(p.email, time.Hour-time.Second)
			before := len(r.google.TokenRequests())
			for _, read := range reads {
				if held, err := read.held(t.Context()); held || err != nil {
					t.Fatalf("%s before the lapse: %s must work (held=%v, error=%v)", p.email, read.name, held, err)
				}
			}
			if len(r.google.TokenRequests()) != before {
				t.Fatalf("%s was refreshed during the pre-lapse reads", p.email)
			}

			age := time.Hour
			if tc.alreadyLapsed {
				if err := clock.Real().Sleep(t.Context(), scale.Duration(35*time.Second)); err != nil {
					t.Fatal(err)
				}
				age += 10 * time.Minute
			}
			var confirmed time.Time
			if err := r.people.pool.QueryRow(t.Context(), `update people set confirmed_at = clock_timestamp() - make_interval(secs => $2)
				where email = $1 and refresh_token is not null returning confirmed_at`, p.email, age.Seconds()).Scan(&confirmed); err != nil {
				t.Fatalf("set the confirmation age of %s: %v", p.email, err)
			}
			start := confirmed.Add(time.Hour)
			if tc.alreadyLapsed {
				start = time.Now()
			}
			row.inconclusive(pollBoundReads(t, r.admissions, p.email, start, start, scale.Duration(tc.bound), reads, scale))
		})
	}
}

// TestAHoldIsAppliedWithinTheBoundByThePass's worst schedule rests on a premise: the pass's
// signed-out step starts its three broker asks before the step's 10-second ask cutoff, and the
// broker answers each within the client's 5 seconds. The step closes its window with the cause
// identity.ErrPassPhaseCutoff, and the row reads that cause, not the time. The row judges each
// signed-out row on its own. It fails on a row asked more than once, a row asked once whose token is
// not then forgotten, an ask that fails without a broker call timeout, an unasked row with no cutoff
// of its own, and a forgotten-token count that differs from the step's forgets. An unasked row is
// INCONCLUSIVE only when the cutoff stopped its ask: its claim was released, or its token read found
// the window closed, while the window's cause was the cutoff; or it was never claimed and either the
// step's next claim failed with a context error under that cause, or the step ended with its window
// closed by that cause after a successful claim. A row whose own broker call timed out is
// INCONCLUSIVE. Ada's session route at the broker and her personal token at Dispatch are probed by
// TestAHoldIsAppliedWithinTheBound's pass rule.
func TestAHoldIsAppliedWithinTheBoundByThePass(t *testing.T) {
	scale := holdBoundScale(t)
	t.Run("worst schedule", func(t *testing.T) { testHoldBoundWorstSchedule(t, scale) })
	t.Run("compiled default sweep", func(t *testing.T) { testHoldBoundCompiledDefaultSweep(t, scale) })
}

func testHoldBoundCompiledDefaultSweep(t *testing.T, scale clock.DurationScale) {
	newBoundRow(t, scale)
	google := newProcessGoogle(t)
	broker := newBrokerStandIn(t)
	database := storetest.Open(t)
	first := startMembershipPassProcess(t, database, google, broker, sweepAfterADay)
	processSignIn(t, first, google, rigAda, googleSubject(rigAda))
	stopDispatch(t, first)
	google.RefuseRefreshOf(rigAda)
	setConfirmationAge(t, database.Pool, rigAda, 2*time.Hour)
	before := google.Refreshes()

	env := broker.env(t)
	if scale != 0 {
		env[holdBoundDivisorEnv] = strconv.FormatUint(uint64(scale), 10)
	}
	process := startDispatchProcessWith(t, databaseURLOf(t, database), domainSignInOptions(google,
		dispatchOptions{SigningKey: membershipPassSigningKey, Env: env}))
	process.waitHealthy(t)
	ready := time.Now()
	limit := scale.Duration(90 * time.Second)
	for time.Since(ready) < limit {
		if google.Refreshes() > before && readPassRow(t, database.Pool, rigAda).held() {
			t.Logf("compiled Dispatch refreshed and held idle %s %.3f seconds after readiness", rigAda, time.Since(ready).Seconds())
			return
		}
		select {
		case <-process.Exited:
			t.Fatalf("compiled Dispatch exited before the default sweep: %s", process.Output.String())
		case <-time.After(scale.Duration(250 * time.Millisecond)):
		}
	}
	t.Fatalf("default sweep did not refresh and hold idle %s within %s after readiness (refreshes=%d)",
		rigAda, limit, google.Refreshes()-before)
}

func testHoldBoundWorstSchedule(t *testing.T, scale clock.DurationScale) {
	verdict := newBoundRow(t, scale)
	r := newBoundRig(t, scale)
	ada := boundCredentials(r, rigAda)
	var ahead, signedOut []string
	for i := range 17 {
		ahead = append(ahead, r.signIn(fmt.Sprintf("due-%02d@example.com", i)).email)
	}
	for i := range 3 {
		signedOut = append(signedOut, r.signIn(fmt.Sprintf("signed-out-%d@example.com", i)).email)
	}
	r.slowBroker(scale.Duration(4500 * time.Millisecond))
	r.google.RefuseRefreshOf(ada.email)
	arrivals := make(chan time.Time, 32)
	issuerWait := time.Second
	if scale != 0 {
		// At divisor 16, 17 waits of 750ms/16 leave about 453ms of the 1.25s
		// start window for real PostgreSQL work. The measured gaps between
		// claims were 50–53ms (47ms issuer wait plus about 3–6ms for the rest).
		// The measured run claimed Ada with about 380ms to spare.
		// These short rows check for regressions on each PR, not as a substitute
		// for real-clock c-bound. The shorter waits give the 17 refreshes about
		// 4.25s of extra room at real scale. A 16s cutoff can therefore pass here,
		// although the real row's 17 one-second waits cannot fit in 16s.
		issuerWait = 750 * time.Millisecond
	}
	r.google.DelayTokenOn(boundIssuerClock{Clock: clock.Real(), arrivals: arrivals}, scale.Duration(issuerWait))

	pool := r.people.pool
	lapsing := make(chan boundLapse, 1)
	claimed := make(chan boundClaim, len(ahead)+1)
	people := &boundPassPeople{PassPeople: r.people, claimed: claimed, afterEmpty: func(ctx context.Context) {
		if _, err := pool.Exec(ctx, `update people set signed_out_at = clock_timestamp()
				where email = any($1::text[])`, signedOut); err != nil {
			lapsing <- boundLapse{err: fmt.Errorf("mark the signed-out rows: %w", err)}
			return
		}
		var due time.Time
		err := pool.QueryRow(ctx, `with stamp as (select statement_timestamp() as at), changed as (
				update people p set confirmed_at = stamp.at - interval '1 hour' + ordered.n * interval '1 millisecond'
				from stamp, unnest($1::text[]) with ordinality as ordered(email, n)
				where p.email = ordered.email and p.refresh_token is not null
				returning p.email, p.confirmed_at
			) select confirmed_at + interval '1 hour' from changed where email = $2`, append(slices.Clone(ahead), ada.email), ada.email).Scan(&due)
		lapsing <- boundLapse{at: due, err: err}
	}}
	boot := resolveWith(t, googleSignInEnvironment(map[string]string{
		"DISPATCH_TEST_HOOKS": "1", "DISPATCH_TEST_SIGNIN_DOMAIN_ISSUER": "1", "DISPATCH_SIGNIN_ISSUER": r.google.URL(),
	}))
	boot.HoldTimingScale = scale
	membership := &identity.Membership{
		People: r.people, Sessions: peoplestore.NewPgSessionStore(pool), SignIn: signInFlow(boot), Rule: signInRule(boot), TimingScale: scale,
	}
	brokerTokenFile := writeFile(t, "pass-broker-account-token", r.broker.UIToken+"\n")
	outliving := dispatchcipher.PassOutlivingAsk(pool, dispatchcipher.New(r.brokerFront.url, brokerTokenFile,
		dispatchcipher.WithTimeout(scale.Duration(dispatchcipher.CallTimeout))))
	pass := identity.MembershipPass{
		People: people, Membership: membership,
		Outliving: func(ctx, beforeStart context.Context, email string, mayStart func() bool) (bool, error) {
			began := time.Now()
			outlives, err := outliving(ctx, beforeStart, email, mayStart)
			step := people.signedOutStep.Load()
			step.add("ask", email, began, outlives, context.Cause(beforeStart), err)
			return outlives, err
		},
	}
	leases := storetest.Leases(t, pool)
	sweepDelay := scale.Duration(29*time.Second + 500*time.Millisecond)
	results := make(chan boundPassResult, 1)
	ctx, cancel := context.WithCancel(t.Context())
	finished := make(chan struct{})
	defer func() { cancel(); <-finished }()
	go func() {
		defer close(finished)
		api.RunMaintenanceSweep(ctx, pool, scale.Duration(api.MaintenanceSweepInterval), leases, func(ctx context.Context) error {
			if people.afterEmpty == nil {
				return clock.Real().Sleep(ctx, sweepDelay)
			}
			return nil
		}, func(ctx context.Context) {
			step := &boundSignedOutStep{}
			people.signedOutStep.Store(step)
			if n := pass.Run(ctx); n.Held != 0 || n.Confirmed != 0 || n.CouldNotAsk != 0 {
				select {
				case results <- boundPassResult{counts: n, signedOutStep: step}:
				default:
				}
			}
		})
	}()

	lap := receiveBound(t, lapsing, time.Now().Add(scale.Duration(140*time.Second)), "an empty refresh sweep")
	if lap.err != nil {
		t.Fatalf("set up the lapses after the empty sweep: %v", lap.err)
	}
	latest := lap.at.Add(scale.Duration(210 * time.Second))
	var claim boundClaim
	var arrived time.Time
	for _, email := range append(slices.Clone(ahead), ada.email) {
		claim = receiveBound(t, claimed, latest, "the pass to claim "+email)
		if claim.email != email {
			t.Fatalf("the pass claimed %s ahead of %s", claim.email, email)
		}
		arrived = receiveBound(t, arrivals, latest, "the fake issuer to receive the refresh of "+email)
		if arrived.Before(claim.at) {
			t.Fatalf("the fake issuer received an extra request before the pass claimed %s", email)
		}
	}
	refusalBound := scale.Duration(55 * time.Second)
	if !arrived.Before(claim.at.Add(refusalBound)) {
		t.Fatalf("%s's %s refusal deadline from the confirmation claim expired before Google received the refresh (%s after claim)",
			ada.email, refusalBound, arrived.Sub(claim.at))
	}
	delay := arrived.Sub(lap.at)
	t.Logf("the fake issuer received %s's refresh %s after the lapse", ada.email, delay.Round(time.Millisecond))
	upper, lower := scale.Duration(125*time.Second), scale.Duration(110*time.Second)
	if delay >= upper {
		t.Fatalf("%s's refresh reached Google after %s, outside the %s bound", ada.email, delay, upper)
	}
	if delay < lower {
		t.Fatalf("%s's refresh reached Google after %s, short of %s: the schedule is not near the worst case", ada.email, delay, lower)
	}
	asks := make([]int, len(signedOut))
	for i, email := range signedOut {
		asks[i] = r.personAccessAsks(email)
	}

	inconclusive := pollBoundReads(t, r.admissions, ada.email, claim.at, arrived.Add(scale.Duration(time.Second)), refusalBound,
		[]boundRead{boundSessionRead(r, ada), boundPersonalTokenRead(r, ada)}, scale)
	result := receiveBound(t, results, time.Now().Add(scale.Duration(time.Second)), "the membership pass result")
	n := result.counts
	if n.Confirmed != len(ahead) || n.Held != 1 || n.Kept != 0 || n.CouldNotAsk != 0 {
		t.Errorf("the membership pass counted %+v; want %d confirmations, one hold, nothing kept and no failed ask", n, len(ahead))
	}
	result.signedOutStep.log(t)
	failures, excused := result.signedOutStep.judge(signedOut, asks, n.Forgot)
	for _, failure := range failures {
		t.Errorf("the pass's signed-out step: %s", failure)
	}
	for _, reason := range excused {
		inconclusive = append(inconclusive, "the worst schedule's premise failed: "+reason)
	}
	if row := r.membership(ada.email); !row.Held || row.RefreshToken != "" {
		t.Errorf("%s's row after the pass: held=%v, refresh token kept=%v; want a recorded hold and no token", ada.email, row.Held, row.RefreshToken != "")
	}
	verdict.inconclusive(inconclusive)
}

type boundPassResult struct {
	counts        identity.PassCounts
	signedOutStep *boundSignedOutStep
}

type boundSignedOutStep struct {
	mu       sync.Mutex
	cutoff   time.Time
	window   context.Context
	done     bool
	endCause error
	events   []boundStepEvent
}

type boundStepEvent struct {
	what, email  string
	began, ended time.Time
	ok           bool
	cause, err   error
}

func (s *boundSignedOutStep) open(window context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.window == nil {
		s.window = window
		s.cutoff, _ = window.Deadline()
	}
}

func (s *boundSignedOutStep) windowCause() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.window == nil {
		return nil
	}
	return context.Cause(s.window)
}

func (s *boundSignedOutStep) end() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.done {
		s.done = true
		if s.window != nil {
			s.endCause = context.Cause(s.window)
		}
	}
}

func (s *boundSignedOutStep) add(what, email string, began time.Time, ok bool, cause, err error) {
	ended := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, boundStepEvent{what: what, email: email, began: began, ended: ended, ok: ok, cause: cause, err: err})
}

func (s *boundSignedOutStep) log(t *testing.T) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, e := range s.events {
		t.Logf("signed-out step: %s %q ok=%t from %+.3fs to %+.3fs of its ask cutoff (window cause %v; error %v)",
			e.what, e.email, e.ok, e.began.Sub(s.cutoff).Seconds(), e.ended.Sub(s.cutoff).Seconds(), e.cause, e.err)
	}
	t.Logf("signed-out step: its window's cause when the step ended: %v", s.endCause)
}

func (s *boundSignedOutStep) judge(signedOut []string, asks []int, forgotCount int) (failures, excused []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	claims := map[string]boundStepEvent{}
	asked := map[string]boundStepEvent{}
	forgets := map[string]boundStepEvent{}
	var lastClaim *boundStepEvent
	forgotten := 0
	for i, e := range s.events {
		switch e.what {
		case "claim", "claim of no row":
			lastClaim = &s.events[i]
			if e.ok {
				claims[e.email] = e
			}
		case "ask":
			asked[e.email] = e
		case "forget":
			forgets[e.email] = e
			if e.ok && e.err == nil {
				forgotten++
			}
		}
	}
	if forgotCount != forgotten {
		failures = append(failures, fmt.Sprintf("the pass counted %d forgotten tokens, but the step forgot %d", forgotCount, forgotten))
	}
	for i, email := range signedOut {
		ask, hasAsk := asked[email]
		switch {
		case asks[i] > 1:
			failures = append(failures, fmt.Sprintf("%d person-access asks at the broker for %s, want 1", asks[i], email))
		case asks[i] == 1 && !hasAsk:
			failures = append(failures, fmt.Sprintf("the broker received an ask for %s that the step did not make", email))
		case asks[i] == 1 && ask.err == nil:
			if forget := forgets[email]; ask.ok || !forget.ok || forget.err != nil {
				failures = append(failures, fmt.Sprintf("%s was asked once (outlives=%t), and its token was not forgotten (forgot=%t, error %v)", email, ask.ok, forget.ok, forget.err))
			}
		case asks[i] == 1 && boundBrokerTimedOut(ask.err):
			excused = append(excused, fmt.Sprintf("the broker call about %s timed out after %.3fs: %v", email, ask.ended.Sub(ask.began).Seconds(), ask.err))
		case asks[i] == 1:
			failures = append(failures, fmt.Sprintf("the ask about %s failed without a broker call timeout: %v", email, ask.err))
		default:
			if evidence := s.cutoffBeforeAsk(email, claims, asked, lastClaim); evidence != "" {
				excused = append(excused, fmt.Sprintf("%s was not asked: %s", email, evidence))
			} else {
				failures = append(failures, fmt.Sprintf("%s was not asked, and the step shows no cutoff before its ask", email))
			}
		}
	}
	return failures, excused
}

func (s *boundSignedOutStep) cutoffBeforeAsk(email string, claims, asked map[string]boundStepEvent, lastClaim *boundStepEvent) string {
	cut := func(cause error) bool { return errors.Is(cause, identity.ErrPassPhaseCutoff) }
	if _, ok := claims[email]; ok {
		if ask, ok := asked[email]; ok && errors.Is(ask.err, auth.ErrOutlivingStartWindow) && cut(ask.cause) {
			return "its token read found the step's window closed by its cutoff"
		}
		for _, e := range s.events {
			if e.what == "release" && e.email == email && cut(e.cause) {
				return "the step released its claim after its cutoff closed the window"
			}
		}
		return ""
	}
	switch {
	case lastClaim == nil || lastClaim.what == "claim of no row":
		return ""
	case lastClaim.err != nil:
		if (errors.Is(lastClaim.err, context.Canceled) || errors.Is(lastClaim.err, context.DeadlineExceeded)) && cut(lastClaim.cause) {
			return fmt.Sprintf("the step's next claim was cut by its cutoff (%v)", lastClaim.err)
		}
		return ""
	case cut(s.endCause):
		return fmt.Sprintf("the step's cutoff closed its window after the last row it claimed, %s", lastClaim.email)
	}
	return ""
}

func boundBrokerTimedOut(err error) bool {
	var call *url.Error
	return errors.As(err, &call) && call.Timeout()
}

type boundLapse struct {
	at  time.Time
	err error
}

type boundClaim struct {
	email string
	at    time.Time
}

type boundPassPeople struct {
	identity.PassPeople
	claimed       chan<- boundClaim
	afterEmpty    func(context.Context)
	signedOutStep atomic.Pointer[boundSignedOutStep]
}

func (p *boundPassPeople) ClaimSignedOutHolder(ctx context.Context, age time.Duration) (auth.SignedOutClaim, bool, error) {
	began := time.Now()
	claim, ok, err := p.PassPeople.ClaimSignedOutHolder(ctx, age)
	step := p.signedOutStep.Load()
	step.open(ctx)
	what := "claim"
	if !ok && err == nil {
		what = "claim of no row"
	}
	step.add(what, claim.Email, began, ok, context.Cause(ctx), err)
	return claim, ok, err
}

func (p *boundPassPeople) ReleaseSignedOutHolder(ctx context.Context, claim auth.SignedOutClaim) error {
	began := time.Now()
	step := p.signedOutStep.Load()
	cause := step.windowCause()
	err := p.PassPeople.ReleaseSignedOutHolder(ctx, claim)
	step.add("release", claim.Email, began, false, cause, err)
	return err
}

func (p *boundPassPeople) ForgetSignedOut(ctx context.Context, email string, signedOutAt, signedInAt time.Time) (bool, error) {
	began := time.Now()
	forgot, err := p.PassPeople.ForgetSignedOut(ctx, email, signedOutAt, signedInAt)
	p.signedOutStep.Load().add("forget", email, began, forgot, nil, err)
	return forgot, err
}

func (p *boundPassPeople) ClaimOverdueConfirmation(ctx context.Context, age time.Duration) (auth.ConfirmationClaim, bool, error) {
	if step := p.signedOutStep.Load(); step != nil {
		step.end()
	}
	claim, ok, err := p.PassPeople.ClaimOverdueConfirmation(ctx, age)
	if err == nil {
		if ok {
			select {
			case p.claimed <- boundClaim{email: claim.Email, at: time.Now()}:
			case <-ctx.Done():
			}
		} else if p.afterEmpty != nil {
			p.afterEmpty(ctx)
			p.afterEmpty = nil
		}
	}
	return claim, ok, err
}

type boundIssuerClock struct {
	clock.Clock
	arrivals chan<- time.Time
}

func (c boundIssuerClock) Sleep(ctx context.Context, d time.Duration) error {
	select {
	case c.arrivals <- c.Now():
	case <-ctx.Done():
		return ctx.Err()
	}
	return c.Clock.Sleep(ctx, d)
}

func receiveBound[T any](t *testing.T, values <-chan T, deadline time.Time, event string) T {
	t.Helper()
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	select {
	case value := <-values:
		return value
	case <-timer.C:
		t.Fatalf("timed out waiting for %s", event)
	case <-t.Context().Done():
		t.Fatalf("test ended waiting for %s: %v", event, t.Context().Err())
	}
	panic("unreachable")
}

func boundCredentials(r *credentialsRig, email string) *rigPerson {
	p := r.signIn(email)
	r.mintPersonalToken(p)
	r.mintMachineLogin(p)
	r.enrollSession(p)
	r.mintBrokerToken(p)
	return p
}

type boundRead struct {
	name string
	held func(context.Context) (bool, error)
}

func boundReads(r *credentialsRig, p *rigPerson) []boundRead {
	dispatch := &http.Client{Transport: cipherclient.NewDPoPTransport(p.machineKey, boundRouterTransport{handler: r.handler, admissions: r.admissions})}
	broker := &http.Client{Transport: r.transport}
	return []boundRead{
		{"broker token at Dispatch", func(ctx context.Context) (bool, error) {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, rigOrigin+"/api/v1/whoami", nil)
			if err != nil {
				return false, err
			}
			req.Header.Set("Authorization", "DPoP "+p.brokerToken)
			status, body, err := boundRequest(dispatch, req)
			if err != nil {
				return false, err
			}
			return boundHeld(answerOf(status, body), http.StatusUnauthorized)
		}},
		{"broker introspection", func(ctx context.Context) (bool, error) {
			form := url.Values{"token": {p.brokerToken}}
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.broker.URL+"/v1/oauth/introspect", strings.NewReader(form.Encode()))
			if err != nil {
				return false, err
			}
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("Authorization", "Bearer "+r.broker.ListenerToken)
			boundMarkProbe(req)
			status, body, err := boundRequest(broker, req)
			if err != nil {
				return false, err
			}
			if status != http.StatusOK {
				return false, fmt.Errorf("introspection answered %s, want 200", answerOf(status, body))
			}
			var a oauthwire.Introspection
			if err := json.Unmarshal(body, &a); err != nil {
				return false, err
			}
			if !a.Active || a.Person != p.email {
				return false, fmt.Errorf("introspection returned active=%v and person=%q, want an active token of %s", a.Active, a.Person, p.email)
			}
			return a.Held, nil
		}},
		boundSessionRead(r, p),
		boundPersonalTokenRead(r, p),
	}
}

func boundPersonalTokenRead(r *credentialsRig, p *rigPerson) boundRead {
	dispatch := &http.Client{Transport: boundRouterTransport{handler: r.handler, admissions: r.admissions, recordsA200: true}}
	return boundRead{"personal token at Dispatch", func(ctx context.Context) (bool, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, rigOrigin+"/api/v1/whoami", nil)
		if err != nil {
			return false, err
		}
		req.Header.Set("Authorization", "Bearer "+p.dsp)
		status, body, err := boundRequest(dispatch, req)
		if err != nil {
			return false, err
		}
		return boundHeld(answerOf(status, body), http.StatusUnauthorized)
	}}
}

type boundRouterTransport struct {
	handler     http.Handler
	admissions  *boundAdmissions
	recordsA200 bool
}

func (r boundRouterTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	id, _ := req.Context().Value(boundProbeKey{}).(string)
	finished := r.admissions.handle(id)
	response := httptest.NewRecorder()
	r.handler.ServeHTTP(response, req)
	if r.recordsA200 && response.Code == http.StatusOK {
		r.admissions.note(id)
	}
	finished()
	return response.Result(), nil
}

func boundSessionRead(r *credentialsRig, p *rigPerson) boundRead {
	broker := &http.Client{Transport: r.transport}
	return boundRead{"session route at the broker", func(ctx context.Context) (bool, error) {
		const path = "/v1/enrollments/self"
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.broker.URL+path, nil)
		if err != nil {
			return false, err
		}
		signed, err := proof.Sign(p.sessionKey, p.enrollment, http.MethodGet, r.client.PublicURL+path, time.Now())
		if err != nil {
			return false, err
		}
		req.Header.Set("Proof", signed)
		boundMarkProbe(req)
		status, body, err := boundRequest(broker, req)
		if err != nil {
			return false, err
		}
		return boundHeld(answerOf(status, body), http.StatusForbidden)
	}}
}

func boundRequest(client *http.Client, req *http.Request) (int, []byte, error) {
	response, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	return response.StatusCode, body, err
}

func boundHeld(answer credentialAnswer, refusalStatus int) (bool, error) {
	if answer.status == http.StatusOK {
		return false, nil
	}
	if answer.status == refusalStatus && answer.code == "MEMBERSHIP_HELD" {
		return true, nil
	}
	return false, fmt.Errorf("unexpected answer %s, want 200 or %d MEMBERSHIP_HELD", answer, refusalStatus)
}

type boundSample struct {
	id                     string
	due, started, finished time.Time
	held                   bool
	err                    error
	late, unknown          bool
	unknownWhy             string
	admitted               time.Time
	recorded               bool
}

func (s boundSample) answerNote() string {
	switch {
	case s.unknown:
		return ", and its result is unknown: " + s.unknownWhy
	case s.late:
		return fmt.Sprintf(", and its answer came after %s", boundProbeTimeout)
	}
	return ""
}

type boundProbeKey struct{}

const boundProbeHeader = "X-Bound-Probe"

type boundAdmissions struct {
	mu       sync.Mutex
	next     int
	at       map[string]time.Time
	handlers map[string]*boundHandling
}

type boundHandling struct{ began, ended int }

func (a *boundAdmissions) probe(ctx context.Context) (context.Context, string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.next++
	id := fmt.Sprint(a.next)
	return context.WithValue(ctx, boundProbeKey{}, id), id
}

func (a *boundAdmissions) note(id string) {
	if id == "" {
		return
	}
	at := time.Now()
	a.mu.Lock()
	defer a.mu.Unlock()
	a.at[id] = at
}

func (a *boundAdmissions) handle(id string) (finished func()) {
	if id == "" {
		return func() {}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.handlers == nil {
		a.handlers = map[string]*boundHandling{}
	}
	h := a.handlers[id]
	if h == nil {
		h = &boundHandling{}
		a.handlers[id] = h
	}
	h.began++
	var once sync.Once
	return func() {
		once.Do(func() {
			a.mu.Lock()
			defer a.mu.Unlock()
			h.ended++
		})
	}
}

func (a *boundAdmissions) handled(id string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	h := a.handlers[id]
	return h != nil && h.began > 0 && h.ended == h.began
}

func (a *boundAdmissions) dispatchAdmitted(ctx context.Context) {
	id, _ := ctx.Value(boundProbeKey{}).(string)
	a.note(id)
}

func (a *boundAdmissions) brokerAdmitted(r *http.Request) { a.note(r.Header.Get(boundProbeHeader)) }

func (a *boundAdmissions) brokerServing(r *http.Request) {
	id := r.Header.Get(boundProbeHeader)
	if a == nil || id == "" {
		return
	}
	context.AfterFunc(r.Context(), a.handle(id))
}

func (a *boundAdmissions) of(id string) (time.Time, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	at, ok := a.at[id]
	return at, ok
}

func boundMarkProbe(req *http.Request) {
	if id, _ := req.Context().Value(boundProbeKey{}).(string); id != "" {
		req.Header.Set(boundProbeHeader, id)
	}
}

func newBoundRig(t *testing.T, scale clock.DurationScale) *credentialsRig {
	t.Helper()
	var admissions atomic.Pointer[boundAdmissions]
	r := newCredentialsRig(t, rigOptions{holdTimingScale: scale, broker: []ciphertest.Option{ciphertest.WithObserver(func(req *http.Request) {
		admissions.Load().brokerServing(req)
	})}})
	admissions.Store(r.admissions)
	return r
}

type boundRow struct {
	t       *testing.T
	scale   clock.DurationScale
	mu      sync.Mutex
	reasons []string
}

func newBoundRow(t *testing.T, scale clock.DurationScale) *boundRow {
	row := &boundRow{t: t, scale: scale}
	t.Cleanup(row.verdict)
	return row
}

func (r *boundRow) inconclusive(reasons []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reasons = append(r.reasons, reasons...)
}

func (r *boundRow) verdict() {
	r.mu.Lock()
	defer r.mu.Unlock()
	t := r.t
	verdict := "PASS"
	switch {
	case t.Failed() || t.Skipped():
		verdict = "FAIL"
		for _, reason := range r.reasons {
			t.Logf("the failed run also could not see: %s", reason)
		}
	case len(r.reasons) > 0:
		verdict = "INCONCLUSIVE"
		for _, reason := range r.reasons {
			t.Errorf("INCONCLUSIVE: %s", reason)
		}
	}
	scale := "real"
	if r.scale > 1 {
		scale = fmt.Sprintf("1/%d", r.scale)
	}
	fmt.Printf("BOUND ROW VERDICT: %s %s scale=%s\n", verdict, t.Name(), scale)
}

func pollBoundReads(t *testing.T, admissions *boundAdmissions, email string, start, firstSlot time.Time, bound time.Duration, reads []boundRead, scale clock.DurationScale) (inconclusive []string) {
	t.Helper()
	deadline := start.Add(bound)
	samples := make([][]boundSample, len(reads))
	var schedulers sync.WaitGroup
	for i, read := range reads {
		schedulers.Go(func() {
			samples[i] = sampleBoundRead(t.Context(), admissions, read, firstSlot, deadline, scale)
		})
	}
	schedulers.Wait()
	collectBoundResults(t.Context(), admissions, samples, scale)
	for i, read := range reads {
		inconclusive = append(inconclusive, checkBoundSamples(t, email, read.name, start, deadline, samples[i], scale)...)
	}
	return inconclusive
}

const (
	boundProbePeriod   = time.Second
	boundProbeTimeout  = 8 * time.Second
	boundProbeGapLimit = 2 * time.Second
	boundHandlerWait   = 30 * time.Second
)

func sampleBoundRead(ctx context.Context, admissions *boundAdmissions, read boundRead, firstSlot, deadline time.Time, scale clock.DurationScale) []boundSample {
	period, wait, timeout := scale.Duration(boundProbePeriod), scale.Duration(boundHandlerWait), scale.Duration(boundProbeTimeout)
	last := 0
	if !deadline.Before(firstSlot) {
		last = int(deadline.Sub(firstSlot)/period) + 1
	}
	samples := make([]boundSample, last+1)
	var inFlight sync.WaitGroup
	for i := range samples {
		due := firstSlot.Add(time.Duration(i) * period)
		samples[i].due = due
		if err := clock.Real().Sleep(ctx, time.Until(due)); err != nil {
			break
		}
		inFlight.Go(func() {
			request, cancel := context.WithTimeout(ctx, wait)
			defer cancel()
			request, id := admissions.probe(request)
			sample := &samples[i]
			sample.id = id
			sample.started = time.Now()
			sample.held, sample.err = read.held(request)
			sample.finished = time.Now()
			switch {
			case sample.err != nil && request.Err() != nil:
				sample.unknown = true
				sample.unknownWhy = fmt.Sprintf("it had no answer within %s", wait)
			case sample.finished.Sub(sample.started) > timeout:
				sample.late = true
			}
		})
	}
	inFlight.Wait()
	return samples
}

func collectBoundResults(ctx context.Context, admissions *boundAdmissions, samples [][]boundSample, scale clock.DurationScale) {
	wait := scale.Duration(boundHandlerWait)
	for i := range samples {
		for j := range samples[i] {
			sample := &samples[i][j]
			if sample.id == "" || sample.unknown {
				continue
			}
			for !admissions.handled(sample.id) {
				left := time.Until(sample.started.Add(wait))
				if left <= 0 || clock.Real().Sleep(ctx, min(left, 10*time.Millisecond)) != nil {
					sample.unknown = true
					sample.unknownWhy = fmt.Sprintf("its handler did not report finishing within %s of its start", wait)
					break
				}
			}
		}
	}
	for i := range samples {
		for j := range samples[i] {
			if sample := &samples[i][j]; sample.id != "" {
				sample.admitted, sample.recorded = admissions.of(sample.id)
			}
		}
	}
}

func checkBoundSamples(t *testing.T, email, name string, start, deadline time.Time, samples []boundSample, scale clock.DurationScale) (inconclusive []string) {
	t.Helper()
	second := func(at time.Time) float64 { return at.Sub(start).Seconds() }
	failed := false
	var starts []time.Time
	var maxJitter, sumJitter time.Duration
	var maxJitterDue, firstRefusal, lastAdmission time.Time
	var unknown []string
	late := 0
	refusedAfterBound := false
	for _, sample := range samples {
		if sample.started.IsZero() {
			t.Errorf("%s's %s did not start its probe due at second %.3f", email, name, second(sample.due))
			failed = true
			continue
		}
		starts = append(starts, sample.started)
		jitter := sample.started.Sub(sample.due)
		sumJitter += jitter
		if jitter > maxJitter || maxJitterDue.IsZero() {
			maxJitter, maxJitterDue = jitter, sample.due
		}
		switch {
		case sample.unknown:
			unknown = append(unknown, fmt.Sprintf("the probe started at second %.3f: %s", second(sample.started), sample.unknownWhy))
		case sample.err != nil:
			t.Errorf("%s's %s at second %.3f: %v", email, name, second(sample.started), sample.err)
			failed = true
		case sample.late:
			late++
		case sample.held:
			if firstRefusal.IsZero() || sample.finished.Before(firstRefusal) {
				firstRefusal = sample.finished
			}
			refusedAfterBound = refusedAfterBound || sample.started.After(deadline)
		}
		if sample.recorded && sample.admitted.After(lastAdmission) {
			lastAdmission = sample.admitted
		}
	}
	slices.SortFunc(starts, time.Time.Compare)
	var gap time.Duration
	var gapEnd time.Time
	previous := samples[0].due
	for _, started := range starts {
		if started.Sub(previous) > gap {
			gap, gapEnd = started.Sub(previous), started
		}
		previous = started
	}
	meanJitter := time.Duration(0)
	if len(starts) > 0 {
		meanJitter = sumJitter / time.Duration(len(starts))
	}
	t.Logf("%s's %s: %d of %d probes started; jitter max %.3fs (slot at second %.3f), mean %.3fs; largest gap between probe starts %.3fs, ending at second %.3f; %d answered after %s; %d with an unknown result",
		email, name, len(starts), len(samples), maxJitter.Seconds(), second(maxJitterDue), meanJitter.Seconds(), gap.Seconds(), second(gapEnd), late, scale.Duration(boundProbeTimeout), len(unknown))
	if !firstRefusal.IsZero() {
		t.Logf("%s's %s first refused at second %.3f", email, name, second(firstRefusal))
	}
	if !lastAdmission.IsZero() {
		t.Logf("%s's %s: the last credential check the server recorded passing was at second %.3f", email, name, second(lastAdmission))
	}
	for _, sample := range samples {
		if sample.started.IsZero() {
			continue
		}
		if !sample.unknown && sample.err == nil && !sample.held && !sample.recorded {
			t.Errorf("%s's %s was admitted at second %.3f, and the server recorded no credential check for it",
				email, name, second(sample.started))
			failed = true
			break
		}
		if sample.recorded && sample.admitted.After(deadline) {
			t.Errorf("%s's %s: a request that started at second %.3f passed its credential check at second %.3f, after the %s bound%s",
				email, name, second(sample.started), second(sample.admitted), deadline.Sub(start), sample.answerNote())
			failed = true
			break
		}
	}
	if failed {
		return nil
	}
	if gapLimit := scale.Duration(boundProbeGapLimit); gap > gapLimit {
		inconclusive = append(inconclusive, fmt.Sprintf("%s's %s: a gap of %.3fs between probe starts, ending at second %.3f, exceeds %s",
			email, name, gap.Seconds(), second(gapEnd), gapLimit))
	}
	if !refusedAfterBound {
		inconclusive = append(inconclusive, fmt.Sprintf("%s's %s: no probe that started after the %s bound completed with a refusal; largest gap between probe starts %.3fs, ending at second %.3f",
			email, name, deadline.Sub(start), gap.Seconds(), second(gapEnd)))
	}
	if len(unknown) > 0 {
		inconclusive = append(inconclusive, fmt.Sprintf("%s's %s: %d probes' server-side results are unknown: %s",
			email, name, len(unknown), strings.Join(unknown, "; ")))
	}
	return inconclusive
}
