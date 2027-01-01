package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/limitstate"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Two Dispatch processes read the listener's pending App limit at once: process B carries it into
// the rate limits and clears it from the bucket between process A's two reads. Main's Dispatch
// recorded the limit at the refusal, so A held. Here A reads the bucket before the rate limits,
// and a carry commits the limit to the rate limits before it clears the bucket
// (redeliver.CarryAppHolds), so A finds it in one or the other and sends GitHub nothing. Fails at
// 3fc727af, whose client read the rate limits first and the bucket only where they held nothing,
// and with the control that restores that order (controls/round2/1-order.patch).
func TestADispatchAppCallSendsNothingWhileAnotherProcessCarriesTheListenersLimit(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := newHandoff(t, "")
	h.listenerHoldAwaitingForwarding()
	github := newAppJWTGitHub(t)
	// Each process has its own holds, which report what they record, as the server's do
	// (startup_services.go), so they clear it.
	report := func(limitstate.Limit) {}
	processB := h.dispatchClient(github.url, newListenerAppHolds(connectSettingsBus(t, h.natsURL), h.limits, h.hook, report))
	holdsA := newListenerAppHolds(connectSettingsBus(t, h.natsURL), h.limits, h.hook, report)
	var errB error
	interleaved := false
	processA := h.dispatchClient(github.url, func(ctx context.Context) (func(), error) {
		if !interleaved {
			interleaved = true
			_, errB = processB.Installed(ctx, "acme", "widgets")
		}
		return holdsA(ctx)
	})
	_, errA := processA.Installed(ctx, "acme", "widgets")
	var heldB *githubapp.RateLimitError
	if !interleaved || !errors.As(errB, &heldB) || !heldB.Held {
		t.Fatalf("UNKNOWN: process B answered %v (ran %t), want the listener's limit it carried", errB, interleaved)
	}
	if owed := h.owedAppLimits(); len(owed) != 0 {
		t.Fatalf("UNKNOWN: the bucket still owes Dispatch %v after process B carried it", owed)
	}
	var heldA *githubapp.RateLimitError
	if !errors.As(errA, &heldA) || !heldA.Held || github.requests.Load() != 0 {
		t.Fatalf("process A answered %v after GitHub got %d requests, want the limit process B carried and none", errA, github.requests.Load())
	}
}

// While Dispatch cannot read the bucket, its App calls go out one at a time per process, and a
// later call waits for the call in flight and takes the limit GitHub answers it with. Here three
// clients of one process share its App holds, whose bucket cannot be read; GitHub refuses the
// first call with a ten-minute secondary limit, and answers it only after the other two have read
// the bucket and had two seconds to send. Exactly one request must reach GitHub, and the two later
// calls must be held by the limit the first recorded. Fails at 3fc727af, whose calls went out
// together when the bucket could not be read, and with the control that lets them
// (controls/round2/2-single-flight.patch).
func TestAtMostOneAppCallIsRefusedWhileTheBucketCannotBeRead(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	limits := ratelimit.New(storetest.Open(t).Pool)
	const callers = 3
	var requests atomic.Int64
	arrived := make(chan struct{}, callers)
	answer := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		arrived <- struct{}{}
		select {
		case <-answer:
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Retry-After", "600")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}`))
	}))
	t.Cleanup(server.Close)
	var opens atomic.Int64
	holds := newBucketAppHolds(func(context.Context) (bus.KeyValue, error) {
		opens.Add(1)
		return bus.KeyValue{}, errNATSNotConnected
	}, limits, "", nil)
	_, pemText := githubtest.Key(t)
	ended := make(chan error, callers)
	call := func() {
		client, err := githubapp.New(&auth.AppConfig{ClientID: handoffClientID, PEM: pemText}, server.URL,
			githubapp.WithLimits(limits), githubapp.WithAppHolds(holds.read))
		if err == nil {
			_, err = client.Installed(ctx, "acme", "widgets")
		}
		ended <- err
	}
	go call()
	testwait.Receive(t, "the first App call to reach GitHub", arrived)
	for range callers - 1 {
		go call()
	}
	testwait.Until(t, "every later App call to find the bucket unreadable", func() (int64, bool) {
		return opens.Load(), opens.Load() == callers
	})
	for deadline := time.Now().Add(2 * time.Second); requests.Load() < callers && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	close(answer)
	held := 0
	for range callers {
		err := testwait.Receive(t, "an App call to end", ended)
		var limited *githubapp.RateLimitError
		if !errors.As(err, &limited) {
			t.Errorf("an App call answered %v, want GitHub's limit or the hold it recorded", err)
			continue
		}
		if limited.Held {
			held++
		}
	}
	if got := requests.Load(); got != 1 || held != callers-1 {
		t.Fatalf("GitHub got %d requests and %d of %d calls were held, want 1 request and every later call held", got, held, callers)
	}
}

// Main kept every App limit on the database's clock (ratelimit.Store.Record: now() plus GitHub's
// wait; internal/dispatch/githubapp/ratelimit/ratelimit.go:1-12 at
// 7b9822673f0c1614eae1e2dd56df22ebb6d3e3fa), so no two hosts' clocks met. Here the listener owes a
// limit with its own clock's Until, and Dispatch's carry must hold the App for GitHub's wait, not
// for what is left of it on Dispatch's clock. The listener's clock is 30 s behind Dispatch's, and
// GitHub asks for 20 s, so the Until is 10 s past on Dispatch's clock. Fails at 3fc727af, whose
// carry read the Until on Dispatch's clock (time.Until) and recorded nothing, so Dispatch's App call
// went out inside GitHub's limit, and with the control that restores that reading
// (controls/round2/3-skew.patch).
func TestACarriedAppLimitLastsGitHubsWaitWhateverTheListenersClock(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := newHandoff(t, "")
	h.clock.Set(time.Now().Add(-30 * time.Second))
	stop, err := bus.ServeDispatchRedelivery(ctx, connectSettingsBus(t, h.natsURL), func(_ context.Context, request bus.DispatchRedeliveryRequest) (bus.DispatchRedeliveryAnswer, error) {
		if request.Operation == bus.RedeliveryHold {
			return bus.DispatchRedeliveryAnswer{}, errors.New("Dispatch's hold service is down")
		}
		return bus.DispatchRedeliveryAnswer{}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	h.listener.Dispatch = connectSettingsBus(t, h.natsURL)
	h.webhook.Limit(http.MethodGet, http.StatusTooManyRequests, http.Header{"Retry-After": {"20"}})
	report, listings, _ := h.sweep()
	h.webhook.Limit(http.MethodGet, 0, nil)
	if report.RateLimitedUntil.IsZero() || listings != 1 {
		t.Fatalf("UNKNOWN: the sweep returned %+v after %d GETs, want one limited GET", report, listings)
	}
	if owed := h.owedAppLimits(); len(owed) != 1 {
		t.Fatalf("UNKNOWN: the bucket owes Dispatch the App limits %v, want the one GitHub answered", owed)
	}
	github := newAppJWTGitHub(t)
	holds := newListenerAppHolds(connectSettingsBus(t, h.natsURL), h.limits, h.hook, func(limitstate.Limit) {})
	_, err = h.dispatchClient(github.url, holds).Installed(ctx, "acme", "widgets")
	var limited *githubapp.RateLimitError
	if !errors.As(err, &limited) || !limited.Held || github.requests.Load() != 0 {
		t.Fatalf("Dispatch's App call answered %v after %d requests, want the listener's 20 s limit and none", err, github.requests.Load())
	}
	held, found, err := h.limits.InForce(ctx, githubapp.AppScope)
	if err != nil || !found || held.Wait <= 10*time.Second || held.Wait > 20*time.Second {
		t.Errorf("the App's ledger holds %+v (present %t, %v), want GitHub's 20 s wait from the carry", held, found, err)
	}
}

// Main's TestTheSweepsOwnBackoffHoldsItsCallsAloneForItsOwnCause
// (internal/dispatch/redeliver/holds_test.go:246-333 at 7b9822673f0c1614eae1e2dd56df22ebb6d3e3fa)
// read, after a sweep GitHub refused, both of its holds in the App's one github_rate message: the
// App's secondary limit, which holds every call, and the sweep's own backoff, which holds its
// caller's calls alone. Here the two reach Dispatch by two paths of the listener's production sweep
// (Sweeper.Run, whose passes report to Dispatch): the forwarded App limit, which Dispatch records
// and reports (recordAppHold), and the backoff, which the pass reports with its calls
// (bus.RedeliveryCalls). Both must be in the App's message, as main's test read them (lines
// 305-331); the backoff's Until and start are the listener's, in its bucket, where main's were a
// row of the database. Fails with the control that drops the pass's report of its holds
// (controls/round2/5-combined.patch).
func TestTheListenersSweepPutsBothItsHoldsInTheAppsGitHubRateMessage(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const appID = 4242
	h := newHandoff(t, "")
	holds := githubrate.NewAccumulator()
	counter := githubrate.NewCounter()
	counter.SetAccumulator(holds, false)
	limits := ratelimit.New(h.pool)
	limits.SetBy = "dispatch-backoff/1"
	app := &auth.AppConfig{ID: appID, ClientID: handoffClientID}
	authority := redeliveryAuthority{hook: h.hook, appID: appID, limits: limits, attempts: githubreads.NewAttempts(h.pool),
		calls: newRedeliveryCallCounter(counter, app), report: githubapp.AppLimitReport(app, counter)}
	stop, err := bus.ServeDispatchRedelivery(ctx, connectSettingsBus(t, h.natsURL), authority.handle)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	h.listener.Dispatch = connectSettingsBus(t, h.natsURL)
	h.webhook.Limit(http.MethodGet, http.StatusForbidden, http.Header{"Retry-After": {"60"}})
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.listener.Run(runCtx, time.Hour)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	appKey := githubrate.AppKey(strconv.Itoa(appID))
	backoff := ratelimit.RedeliveryScope(h.hook)
	held := map[string]githubrate.Hold{}
	testwait.Until(t, "the App's message to carry the App's limit and the sweep's backoff", func() (map[string]githubrate.Hold, bool) {
		_, got := holds.Take(appKey)
		for _, hold := range got {
			scope, _, _ := strings.Cut(hold.HoldID, "@")
			held[scope] = hold
		}
		_, appHeld := held[githubapp.AppScope]
		_, backoffHeld := held[backoff]
		return held, appHeld && backoffHeld
	})
	var until, started time.Time
	var cause, setBy *string
	if err := h.pool.QueryRow(ctx, `select until, started_at, cause, set_by from github_rate_limits where scope = $1`, githubapp.AppScope).
		Scan(&until, &started, &cause, &setBy); err != nil {
		t.Fatalf("read the row of %s: %v", githubapp.AppScope, err)
	}
	if forwardedNullable(cause) != string(githubrate.CauseSecondaryLimit) || forwardedNullable(setBy) != "dispatch-backoff/1" {
		t.Errorf("the row of %s holds cause %s set by %s, want %s set by dispatch-backoff/1", githubapp.AppScope, forwardedNullable(cause), forwardedNullable(setBy), githubrate.CauseSecondaryLimit)
	}
	bucket := h.bucketHold()
	for _, want := range []struct {
		scope     string
		stops     githubrate.Stops
		stopsName string
		cause     githubrate.Cause
		id        string
		until     time.Time
	}{
		{githubapp.AppScope, githubrate.StopsAll, "", githubrate.CauseSecondaryLimit, githubrate.HoldID(githubapp.AppScope, started), until},
		{backoff, githubrate.StopsCaller, string(githubreads.WebhookRedelivery), githubrate.CauseOwnBackoff, githubrate.HoldID(backoff, bucket.StruckAt), bucket.Until},
	} {
		hold := held[want.scope]
		if hold.HoldID != want.id || hold.Until.UnixMilli() != want.until.UnixMilli() || hold.ScopeKind != githubrate.ScopeApp ||
			hold.ScopeID != strconv.Itoa(appID) || hold.Stops != want.stops || hold.StopsName != want.stopsName || hold.Cause != want.cause || hold.Detail == "" {
			t.Errorf("the hold on %s is %+v; want id %s ending at %v, scope app %d, stops %s %q, cause %s, and a line of detail",
				want.scope, hold, want.id, want.until, appID, want.stops, want.stopsName, want.cause)
		}
	}
}

// Main's CI backfill counted its calls on a counter with no accumulator
// (cmd/dispatch/ci_backfill.go:103-111 at 7b9822673f0c1614eae1e2dd56df22ebb6d3e3fa), and main's
// redeliver-webhooks gave its sweep no counter (cmd/dispatch/redeliver.go:177), so neither reported
// a hold in a github_rate message; that much is main's. But main's server reported the App limit
// its sweep met. Here a process with no reporter that carries the listener's pending limit first
// must hold its own calls for it and leave it owed, so that the server's carry still reports it
// and clears it. Fails at 3fc727af, whose carry cleared the limit in a process with no reporter, and
// with the control that clears it again (controls/round2/6-keep-owed.patch).
func TestAProcessThatCannotReportAPendingAppLimitLeavesItForTheServer(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := newHandoff(t, "")
	h.listenerHoldAwaitingForwarding()
	github := newAppJWTGitHub(t)
	backfill := h.dispatchClient(github.url, newListenerAppHolds(connectSettingsBus(t, h.natsURL), h.limits, h.hook, nil))
	var limited *githubapp.RateLimitError
	if _, err := backfill.Installed(ctx, "acme", "widgets"); !errors.As(err, &limited) || !limited.Held || github.requests.Load() != 0 {
		t.Fatalf("the backfill's App call answered %v after %d requests, want the listener's limit and none", err, github.requests.Load())
	}
	if owed := h.owedAppLimits(); len(owed) != 1 {
		t.Fatalf("after the backfill's carry the bucket owes Dispatch %v, want the listener's limit still owed for the server", owed)
	}
	var reported []limitstate.Limit
	h.carry.report = func(limit limitstate.Limit) { reported = append(reported, limit) }
	h.carryOnce()
	if owed := h.owedAppLimits(); len(reported) != 1 || reported[0].Cause != githubrate.CauseSecondaryLimit || len(owed) != 0 {
		t.Errorf("the server's carry reported %+v and left %v owed, want the listener's secondary limit reported and none owed", reported, owed)
	}
}
