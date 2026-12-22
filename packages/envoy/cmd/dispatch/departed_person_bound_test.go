package main

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api"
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
			reads := boundReads(t, r, p)
			r.google.DelayRefreshOf(p.email, tc.googleWait)
			r.google.RefuseRefreshOf(p.email)

			setConfirmationAge(t, r.people.pool, p.email, time.Hour-time.Second)
			before := len(r.google.TokenRequests())
			for _, read := range reads {
				if held, err := read.held(); held || err != nil {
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
			pollBoundReads(t, p.email, start, tc.bound, reads)
		})
	}
}

func TestAHoldIsAppliedWithinTheBoundByThePass(t *testing.T) {
	// Not parallel: the assertions bound real ticks, PostgreSQL writes and network waits.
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
		Outliving: dispatchcipher.OutlivingAsk(pool, dispatchcipher.New(r.brokerFront.url, brokerTokenFile)),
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
	var arrived time.Time
	for _, email := range append(slices.Clone(ahead), ada.email) {
		claim := receiveBound(t, claimed, latest, "the pass to claim "+email)
		if claim.email != email {
			t.Fatalf("the pass claimed %s ahead of %s", claim.email, email)
		}
		arrived = receiveBound(t, arrivals, latest, "the fake issuer to receive the refresh of "+email)
		if arrived.Before(claim.at) {
			t.Fatalf("the fake issuer received an extra request before the pass claimed %s", email)
		}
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

	// The issuer's first second of waiting is also the interval before the first poll.
	if err := clock.Real().Sleep(t.Context(), time.Until(arrived.Add(time.Second))); err != nil {
		t.Fatal(err)
	}
	pollBoundReads(t, ada.email, arrived, 55*time.Second, []boundRead{boundSessionRead(t, r, ada)})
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

func (p *boundPassPeople) ClaimOverdueConfirmation(ctx context.Context, age time.Duration) (string, bool, error) {
	email, ok, err := p.PassPeople.ClaimOverdueConfirmation(ctx, age)
	if err == nil {
		if ok {
			select {
			case p.claimed <- boundClaim{email: email, at: time.Now()}:
			case <-ctx.Done():
			}
		} else if p.afterEmpty != nil {
			p.afterEmpty(ctx)
			p.afterEmpty = nil
		}
	}
	return email, ok, err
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
	held func() (bool, error)
}

func boundReads(t *testing.T, r *credentialsRig, p *rigPerson) []boundRead {
	return []boundRead{
		{"broker token at Dispatch", func() (bool, error) {
			return boundHeld(r.brokerTokenGet(p, p.brokerToken, "/api/v1/whoami"), http.StatusUnauthorized)
		}},
		{"broker introspection", func() (bool, error) {
			a := r.broker.Introspect(t, p.brokerToken)
			if !a.Active || a.Person != p.email {
				return false, fmt.Errorf("introspection returned active=%v and person=%q, want an active token of %s", a.Active, a.Person, p.email)
			}
			return a.Held, nil
		}},
		boundSessionRead(t, r, p),
	}
}

func boundSessionRead(t *testing.T, r *credentialsRig, p *rigPerson) boundRead {
	return boundRead{"session route at the broker", func() (bool, error) {
		status, body := r.client.Session(t, p.sessionKey, p.enrollment, http.MethodGet, "/v1/enrollments/self", nil)
		return boundHeld(answerOf(status, body), http.StatusForbidden)
	}}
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

func pollBoundReads(t *testing.T, email string, start time.Time, bound time.Duration, reads []boundRead) {
	t.Helper()
	ticks := time.NewTicker(time.Second)
	defer ticks.Stop()
	first := make([]time.Time, len(reads))
	deadline := start.Add(bound)
	for {
		round := time.Now()
		for i, read := range reads {
			held, err := read.held()
			at := time.Now()
			if err != nil {
				t.Fatalf("%s's %s at second %.3f: %v", email, read.name, at.Sub(start).Seconds(), err)
			}
			if held && first[i].IsZero() {
				first[i] = at
				t.Logf("%s's %s first refused at second %.3f", email, read.name, at.Sub(start).Seconds())
			}
			if !held && (!first[i].IsZero() || !round.Before(deadline)) {
				t.Fatalf("%s's %s is still served at second %.3f (bound %s, first refusal %v)", email, read.name, at.Sub(start).Seconds(), bound, !first[i].IsZero())
			}
		}
		if !round.Before(deadline) {
			break
		}
		select {
		case <-ticks.C:
		case <-t.Context().Done():
			t.Fatal(t.Context().Err())
		}
	}
	for i, at := range first {
		if at.After(deadline) {
			t.Errorf("%s's %s first refused at second %.3f, beyond the %s bound", email, reads[i].name, at.Sub(start).Seconds(), bound)
		}
	}
}
