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
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	dispatchcipher "github.com/sjawhar/envoy/internal/dispatch/cipher"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestAHoldIsAppliedWithinTheBound probes each credential on its own one-second slots from R, the
// moment the row's bound runs from, to the first slot after the bound. A request is admitted when
// its credential check passes, and the server records that moment for each probe: Dispatch's
// BrokerTokenAdmitted for the broker token, the broker's Admitted for introspection and the
// session route. The pass rule:
//  1. every scheduled probe starts;
//  2. no probe's credential check passes after the bound, at the moment the server records for it;
//  3. at least one probe that starts after the bound completes and is refused;
//  4. if any gap between consecutive probe starts after R exceeds 2 s, or no probe satisfies (3), the run reports INCONCLUSIVE with the gap: a distinct result (`t.Skip` is not acceptable; fail with a message beginning `INCONCLUSIVE:` and the gap, so CI shows it and nobody reads it as a pass).
//
// The first gap runs from the first slot to the first start. A recorded check is judged whether or
// not its answer came: a probe with no answer within its 8 seconds whose check the server recorded
// passing after the bound fails the row, and one with no recorded check is neither admitted nor
// refused. A probe answered 200 with no check the server recorded fails the row, and so do a probe
// answered with neither 200 nor the credential's MEMBERSHIP_HELD refusal and a probe that starts at
// or after the first refusal completed and is admitted. Every run logs each credential's jitter,
// largest gap and last recorded admission.
func TestAHoldIsAppliedWithinTheBound(t *testing.T) {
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
			r := newCredentialsRig(t, rigOptions{})
			p := boundCredentials(r, tc.email)
			reads := boundReads(r, p)
			r.google.DelayRefreshOf(p.email, tc.googleWait)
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
				if err := clock.Real().Sleep(t.Context(), 35*time.Second); err != nil {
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
			reportBoundInconclusive(t, pollBoundReads(t, r.admissions, p.email, start, start, tc.bound, reads))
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
// INCONCLUSIVE. Ada's probes follow TestAHoldIsAppliedWithinTheBound's pass rule.
func TestAHoldIsAppliedWithinTheBoundByThePass(t *testing.T) {
	t.Run("worst schedule", testHoldBoundWorstSchedule)
	t.Run("compiled default sweep", testHoldBoundCompiledDefaultSweep)
}

func testHoldBoundCompiledDefaultSweep(t *testing.T) {
	google := newProcessGoogle(t)
	broker := newBrokerStandIn(t)
	database := storetest.Open(t)
	first := startMembershipPassProcess(t, database, google, broker, sweepAfterADay)
	processSignIn(t, first, google, rigAda, googleSubject(rigAda))
	stopDispatch(t, first)
	google.RefuseRefreshOf(rigAda)
	setConfirmationAge(t, database.Pool, rigAda, 2*time.Hour)
	before := google.Refreshes()

	process := startDispatchProcessWith(t, databaseURLOf(t, database), domainSignInOptions(google,
		dispatchOptions{SigningKey: membershipPassSigningKey, Env: broker.env(t)}))
	process.waitHealthy(t)
	ready := time.Now()
	const limit = 90 * time.Second
	for time.Since(ready) < limit {
		if google.Refreshes() > before && readPassRow(t, database.Pool, rigAda).held() {
			t.Logf("compiled Dispatch refreshed and held idle %s %.3f seconds after readiness", rigAda, time.Since(ready).Seconds())
			return
		}
		select {
		case <-process.Exited:
			t.Fatalf("compiled Dispatch exited before the default sweep: %s", process.Output.String())
		case <-time.After(250 * time.Millisecond):
		}
	}
	t.Fatalf("default sweep did not refresh and hold idle %s within %s after readiness (refreshes=%d)",
		rigAda, limit, google.Refreshes()-before)
}

func testHoldBoundWorstSchedule(t *testing.T) {
	r := newCredentialsRig(t, rigOptions{})
	ada := boundCredentials(r, rigAda)
	var ahead, signedOut []string
	for i := range 17 {
		ahead = append(ahead, r.signIn(fmt.Sprintf("due-%02d@example.com", i)).email)
	}
	for i := range 3 {
		signedOut = append(signedOut, r.signIn(fmt.Sprintf("signed-out-%d@example.com", i)).email)
	}
	r.slowBroker(4500 * time.Millisecond)
	r.google.RefuseRefreshOf(ada.email)
	arrivals := make(chan time.Time, 32)
	r.google.DelayTokenOn(boundIssuerClock{Clock: clock.Real(), arrivals: arrivals}, time.Second)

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
	membership := &identity.Membership{
		People: r.people, Sessions: peoplestore.NewPgSessionStore(pool), SignIn: signInFlow(boot), Rule: signInRule(boot),
	}
	brokerTokenFile := writeFile(t, "pass-broker-account-token", r.broker.UIToken+"\n")
	outliving := dispatchcipher.PassOutlivingAsk(pool, dispatchcipher.New(r.brokerFront.url, brokerTokenFile))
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
	const sweepDelay = 29*time.Second + 500*time.Millisecond
	results := make(chan boundPassResult, 1)
	ctx, cancel := context.WithCancel(t.Context())
	finished := make(chan struct{})
	defer func() { cancel(); <-finished }()
	go func() {
		defer close(finished)
		api.RunMaintenanceSweep(ctx, pool, api.MaintenanceSweepInterval, leases, func(ctx context.Context) error {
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

	lap := receiveBound(t, lapsing, time.Now().Add(140*time.Second), "an empty refresh sweep")
	if lap.err != nil {
		t.Fatalf("set up the lapses after the empty sweep: %v", lap.err)
	}
	latest := lap.at.Add(210 * time.Second)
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
	const refusalBound = 55 * time.Second
	if !arrived.Before(claim.at.Add(refusalBound)) {
		t.Fatalf("%s's 55-second refusal deadline from the confirmation claim expired before Google received the refresh (%s after claim)",
			ada.email, arrived.Sub(claim.at))
	}
	delay := arrived.Sub(lap.at)
	t.Logf("the fake issuer received %s's refresh %s after the lapse", ada.email, delay.Round(time.Millisecond))
	if delay >= 125*time.Second {
		t.Fatalf("%s's refresh reached Google after %s, outside the 125-second bound", ada.email, delay)
	}
	if delay < 110*time.Second {
		t.Fatalf("%s's refresh reached Google after %s, short of 110 seconds: the schedule is not near the worst case", ada.email, delay)
	}
	asks := make([]int, len(signedOut))
	for i, email := range signedOut {
		asks[i] = r.personAccessAsks(email)
	}

	inconclusive := pollBoundReads(t, r.admissions, ada.email, claim.at, arrived.Add(time.Second), refusalBound, []boundRead{boundSessionRead(r, ada)})
	result := receiveBound(t, results, time.Now().Add(time.Second), "the membership pass result")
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
	reportBoundInconclusive(t, inconclusive)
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
	dispatch := &http.Client{Transport: cipherclient.NewDPoPTransport(p.machineKey, boundRouterTransport{r.handler})}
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
	}
}

type boundRouterTransport struct{ handler http.Handler }

func (r boundRouterTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	response := httptest.NewRecorder()
	r.handler.ServeHTTP(response, req)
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
	due, started, finished time.Time
	held                   bool
	err                    error
	admitted               time.Time
	recorded               bool
}

type boundProbeKey struct{}

const boundProbeHeader = "X-Bound-Probe"

type boundAdmissions struct {
	mu   sync.Mutex
	next int
	at   map[string]time.Time
}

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

func (a *boundAdmissions) dispatchAdmitted(ctx context.Context) {
	id, _ := ctx.Value(boundProbeKey{}).(string)
	a.note(id)
}

func (a *boundAdmissions) brokerAdmitted(r *http.Request) { a.note(r.Header.Get(boundProbeHeader)) }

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

func pollBoundReads(t *testing.T, admissions *boundAdmissions, email string, start, firstSlot time.Time, bound time.Duration, reads []boundRead) (inconclusive []string) {
	t.Helper()
	deadline := start.Add(bound)
	samples := make([][]boundSample, len(reads))
	var schedulers sync.WaitGroup
	for i, read := range reads {
		schedulers.Go(func() {
			samples[i] = sampleBoundRead(t.Context(), admissions, read, firstSlot, deadline)
		})
	}
	schedulers.Wait()
	for i, read := range reads {
		if reason := checkBoundSamples(t, email, read.name, start, deadline, samples[i]); reason != "" {
			inconclusive = append(inconclusive, reason)
		}
	}
	return inconclusive
}

func reportBoundInconclusive(t *testing.T, reasons []string) {
	t.Helper()
	failed := t.Failed()
	for _, reason := range reasons {
		if failed {
			t.Logf("the failed run also could not see: %s", reason)
		} else {
			t.Errorf("INCONCLUSIVE: %s", reason)
		}
	}
}

const (
	boundProbePeriod   = time.Second
	boundProbeTimeout  = 8 * time.Second
	boundProbeGapLimit = 2 * time.Second
)

var errBoundNoAnswer = errors.New("no answer within the probe's 8 seconds")

func sampleBoundRead(ctx context.Context, admissions *boundAdmissions, read boundRead, firstSlot, deadline time.Time) []boundSample {
	last := 0
	if !deadline.Before(firstSlot) {
		last = int(deadline.Sub(firstSlot)/boundProbePeriod) + 1
	}
	samples := make([]boundSample, last+1)
	var inFlight sync.WaitGroup
	for i := range samples {
		due := firstSlot.Add(time.Duration(i) * boundProbePeriod)
		samples[i].due = due
		if err := clock.Real().Sleep(ctx, time.Until(due)); err != nil {
			break
		}
		inFlight.Go(func() {
			request, cancel := context.WithTimeout(ctx, boundProbeTimeout)
			defer cancel()
			request, id := admissions.probe(request)
			sample := &samples[i]
			sample.started = time.Now()
			sample.held, sample.err = read.held(request)
			sample.finished = time.Now()
			sample.admitted, sample.recorded = admissions.of(id)
			if sample.err != nil && request.Err() != nil {
				sample.err = fmt.Errorf("%w: %w", errBoundNoAnswer, sample.err)
			}
		})
	}
	inFlight.Wait()
	return samples
}

func checkBoundSamples(t *testing.T, email, name string, start, deadline time.Time, samples []boundSample) (inconclusive string) {
	t.Helper()
	second := func(at time.Time) float64 { return at.Sub(start).Seconds() }
	failed := false
	var starts []time.Time
	var maxJitter, sumJitter time.Duration
	var maxJitterDue, firstRefusal time.Time
	unanswered := 0
	refusedAfterBound := false
	var lastAdmission time.Time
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
		case errors.Is(sample.err, errBoundNoAnswer):
			unanswered++
		case sample.err != nil:
			t.Errorf("%s's %s at second %.3f: %v", email, name, second(sample.started), sample.err)
			failed = true
		case sample.held:
			if firstRefusal.IsZero() || sample.finished.Before(firstRefusal) {
				firstRefusal = sample.finished
			}
			refusedAfterBound = refusedAfterBound || sample.started.After(deadline)
		}
		if sample.recorded && !(sample.err == nil && sample.held) && sample.admitted.After(lastAdmission) {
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
	t.Logf("%s's %s: %d of %d probes started; jitter max %.3fs (slot at second %.3f), mean %.3fs; largest gap between probe starts %.3fs, ending at second %.3f; %d without an answer",
		email, name, len(starts), len(samples), maxJitter.Seconds(), second(maxJitterDue), meanJitter.Seconds(), gap.Seconds(), second(gapEnd), unanswered)
	if !firstRefusal.IsZero() {
		t.Logf("%s's %s first refused at second %.3f", email, name, second(firstRefusal))
	}
	if !lastAdmission.IsZero() {
		t.Logf("%s's %s: the last credential check the server recorded passing was at second %.3f", email, name, second(lastAdmission))
	}
	for _, sample := range samples {
		noAnswer := errors.Is(sample.err, errBoundNoAnswer)
		if sample.started.IsZero() || (sample.err != nil && !noAnswer) || (sample.err == nil && sample.held) {
			continue
		}
		if !noAnswer && !sample.recorded {
			t.Errorf("%s's %s was admitted at second %.3f, and the server recorded no credential check for it",
				email, name, second(sample.started))
			failed = true
			break
		}
		if sample.recorded && sample.admitted.After(deadline) {
			unanswered := ""
			if noAnswer {
				unanswered = ", and its answer did not come within 8 seconds"
			}
			t.Errorf("%s's %s: a request that started at second %.3f passed its credential check at second %.3f, after the %s bound%s",
				email, name, second(sample.started), second(sample.admitted), deadline.Sub(start), unanswered)
			failed = true
			break
		}
		if !noAnswer && !firstRefusal.IsZero() && !sample.started.Before(firstRefusal) {
			t.Errorf("%s's %s is served at second %.3f, after its first refusal at second %.3f",
				email, name, second(sample.started), second(firstRefusal))
			failed = true
			break
		}
	}
	switch {
	case failed:
		return ""
	case gap > boundProbeGapLimit:
		return fmt.Sprintf("%s's %s: a gap of %.3fs between probe starts, ending at second %.3f, exceeds %s",
			email, name, gap.Seconds(), second(gapEnd), boundProbeGapLimit)
	case !refusedAfterBound:
		return fmt.Sprintf("%s's %s: no probe that started after the %s bound completed with a refusal; largest gap between probe starts %.3fs, ending at second %.3f",
			email, name, deadline.Sub(start), gap.Seconds(), second(gapEnd))
	}
	return ""
}
