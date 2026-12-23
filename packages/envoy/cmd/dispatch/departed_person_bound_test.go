package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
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

func TestAHoldIsAppliedWithinTheBound(t *testing.T) {
	// Not parallel: the assertions bound real cache and network waits.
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
				// Backdating the row does not age the broker's 30-second answer or the
				// Dispatch verifier's 5-second answer. Let both expire without asking again.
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
			pollBoundReads(t, p.email, start, start, tc.bound, reads)
		})
	}
}

func TestAHoldIsAppliedWithinTheBoundByThePass(t *testing.T) {
	// Not parallel: the assertions bound real ticks, PostgreSQL writes and network waits.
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
		// Stagger the lapses to put Ada last without relying on address sort order.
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
	pass := identity.MembershipPass{
		People: people, Membership: membership,
		Outliving: dispatchcipher.PassOutlivingAsk(pool, dispatchcipher.New(r.brokerFront.url, brokerTokenFile)),
	}
	leases := storetest.Leases(t, pool)
	const sweepDelay = 29*time.Second + 500*time.Millisecond
	counts := make(chan identity.PassCounts, 1)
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
			if n := pass.Run(ctx); n.Held != 0 || n.Confirmed != 0 || n.CouldNotAsk != 0 {
				select {
				case counts <- n:
				default:
				}
			}
		})
	}()

	lap := receiveBound(t, lapsing, time.Now().Add(140*time.Second), "an empty refresh sweep")
	if lap.err != nil {
		t.Fatalf("set up the lapses after the empty sweep: %v", lap.err)
	}
	// Wait beyond the bound so a late refresh is distinguished from a sweep that never runs.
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
	// The claim returns immediately before Membership.Confirm; its time includes
	// the confirmation's database reads before any request can reach Google.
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
	for _, email := range signedOut {
		if got := r.personAccessAsks(email); got != 1 {
			t.Errorf("the pass made %d person-access asks at the broker for %s, want 1", got, email)
		}
	}

	pollBoundReads(t, ada.email, claim.at, arrived.Add(time.Second), refusalBound, []boundRead{boundSessionRead(r, ada)})
	if n := receiveBound(t, counts, time.Now().Add(time.Second), "the membership pass result"); n != (identity.PassCounts{Confirmed: len(ahead), Held: 1, Forgot: len(signedOut)}) {
		t.Errorf("the membership pass counted %+v; want %d confirmations, one hold and %d forgotten tokens", n, len(ahead), len(signedOut))
	}
	if row := r.membership(ada.email); !row.Held || row.RefreshToken != "" {
		t.Errorf("%s's row after the pass: held=%v, refresh token kept=%v; want a recorded hold and no token", ada.email, row.Held, row.RefreshToken != "")
	}
}

type boundLapse struct {
	at  time.Time
	err error
}

type boundClaim struct {
	email string
	at    time.Time
}

// Bind the lapse to a real empty claim, rather than sleeping until a guessed point in the first tick.
type boundPassPeople struct {
	identity.PassPeople
	claimed    chan<- boundClaim
	afterEmpty func(context.Context)
}

func (p *boundPassPeople) ClaimOverdueConfirmation(ctx context.Context, age time.Duration) (auth.ConfirmationClaim, bool, error) {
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

// The issuer calls Sleep at the token endpoint, before replying even to a refused refresh.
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
}

func pollBoundReads(t *testing.T, email string, start, firstSlot time.Time, bound time.Duration, reads []boundRead) {
	t.Helper()
	deadline := start.Add(bound)
	samples := make([][]boundSample, len(reads))
	var schedulers sync.WaitGroup
	for i, read := range reads {
		schedulers.Go(func() {
			samples[i] = sampleBoundRead(t.Context(), read, firstSlot, deadline)
		})
	}
	schedulers.Wait()
	for i, read := range reads {
		checkBoundSamples(t, email, read.name, start, deadline, samples[i])
	}
}

func sampleBoundRead(ctx context.Context, read boundRead, firstSlot, deadline time.Time) []boundSample {
	const period = time.Second
	last := max(0, int((deadline.Sub(firstSlot)+period-1)/period))
	samples := make([]boundSample, last+1)
	var inFlight sync.WaitGroup
	for i := range samples {
		due := firstSlot.Add(time.Duration(i) * period)
		samples[i].due = due
		if err := clock.Real().Sleep(ctx, time.Until(due)); err != nil {
			break
		}
		// A pending response must not consume a later slot, even on this same credential.
		inFlight.Go(func() {
			request, cancel := context.WithTimeout(ctx, 8*time.Second)
			defer cancel()
			sample := &samples[i]
			sample.started = time.Now()
			sample.held, sample.err = read.held(request)
			sample.finished = time.Now()
		})
	}
	inFlight.Wait()
	return samples
}

func checkBoundSamples(t *testing.T, email, name string, start, deadline time.Time, samples []boundSample) {
	t.Helper()
	// A quarter-slot allows scheduler jitter without allowing a request in a later slot
	// to stand for one we missed.
	const startSlack = 250 * time.Millisecond
	var firstRefusal time.Time
	for _, sample := range samples {
		if sample.started.IsZero() || sample.started.Sub(sample.due) > startSlack {
			t.Errorf("%s's %s missed its one-second probe interval at second %.3f (probe start %v; tolerance %s)",
				email, name, sample.due.Sub(start).Seconds(), sample.started, startSlack)
			return
		}
		if sample.err != nil {
			t.Errorf("%s's %s at second %.3f: %v", email, name, sample.started.Sub(start).Seconds(), sample.err)
			return
		}
		if sample.held && (firstRefusal.IsZero() || sample.finished.Before(firstRefusal)) {
			firstRefusal = sample.finished
		}
	}
	if !firstRefusal.IsZero() {
		t.Logf("%s's %s first refused at second %.3f", email, name, firstRefusal.Sub(start).Seconds())
	}
	for _, sample := range samples {
		if !sample.held && (!sample.started.Before(deadline) || (!firstRefusal.IsZero() && !sample.started.Before(firstRefusal))) {
			t.Errorf("%s's %s is still served at second %.3f (bound %s)", email, name, sample.started.Sub(start).Seconds(), deadline.Sub(start))
			return
		}
	}
	if firstRefusal.IsZero() || firstRefusal.After(deadline) {
		t.Errorf("%s's %s had no refusal by the %s bound", email, name, deadline.Sub(start))
	}
}
