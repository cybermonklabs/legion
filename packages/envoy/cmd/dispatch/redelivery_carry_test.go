package main

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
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
	"github.com/sjawhar/envoy/internal/testnats"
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

// While Dispatch cannot read what the bucket owes, its App calls go out one at a time per process,
// and a later call waits for the call in flight and takes the limit GitHub answers it with. Dispatch
// cannot read it where NATS is not connected, where no bucket is there, and where the process has no
// NATS client; in each case here three clients of one process share its App holds. GitHub refuses
// the first call with a ten-minute secondary limit, and answers it only after the other two have
// begun their reads of the bucket and had two seconds to send. Exactly one request must reach
// GitHub, and the two later calls must be held by the limit the first recorded. Fails at 3fc727af,
// whose calls went out together when the bucket could not be read, and with the control that lets
// them (controls/round2/2-single-flight.patch). The cases with no bucket and with no NATS client
// fail at fc878f95, whose holds read no limit there and let every call go out at once, and with the
// control that does so again (controls/round3/1b-missing.patch).
func TestAtMostOneAppCallIsRefusedWhileTheBucketCannotBeRead(t *testing.T) {
	t.Parallel()
	for _, unreadable := range []struct {
		name  string
		holds func(t *testing.T, limits *ratelimit.Store) githubapp.AppHolds
	}{
		{"NATS not connected", func(_ *testing.T, limits *ratelimit.Store) githubapp.AppHolds {
			return newBucketAppHolds(func(context.Context) (bus.KeyValue, error) {
				return bus.KeyValue{}, errNATSNotConnected
			}, limits, "", nil).read
		}},
		{"no bucket", func(t *testing.T, limits *ratelimit.Store) githubapp.AppHolds {
			_, url := testnats.Start(t)
			return newListenerAppHolds(connectSettingsBus(t, url), limits, "", nil)
		}},
		{"no NATS client", func(_ *testing.T, limits *ratelimit.Store) githubapp.AppHolds {
			return newListenerAppHolds(nil, limits, "", nil)
		}},
	} {
		t.Run(unreadable.name, func(t *testing.T) {
			t.Parallel()
			limits := ratelimit.New(storetest.Open(t).Pool)
			checkOneAppCallAtATime(t, limits, unreadable.holds(t, limits))
		})
	}
}

func checkOneAppCallAtATime(t *testing.T, limits *ratelimit.Store, holds githubapp.AppHolds) {
	t.Helper()
	ctx := t.Context()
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
		writeSecondaryLimit(w)
	}))
	t.Cleanup(server.Close)
	reads, counted := countedAppHolds(holds)
	_, pemText := githubtest.Key(t)
	ended := make(chan error, callers)
	call := func() {
		client, err := githubapp.New(&auth.AppConfig{ClientID: handoffClientID, PEM: pemText}, server.URL,
			githubapp.WithLimits(limits), githubapp.WithAppHolds(counted))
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
	testwait.Until(t, "every later App call to begin its read of the bucket", func() (int64, bool) {
		return reads.Load(), reads.Load() == callers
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

// countedAppHolds answers holds, which may be nil and then holds nothing, counting each read of it.
func countedAppHolds(holds githubapp.AppHolds) (*atomic.Int64, githubapp.AppHolds) {
	reads := &atomic.Int64{}
	return reads, func(ctx context.Context) (func(), error) {
		reads.Add(1)
		if holds == nil {
			return nil, nil
		}
		return holds(ctx)
	}
}

// writeSecondaryLimit answers GitHub's ten-minute secondary rate limit.
func writeSecondaryLimit(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Retry-After", "600")
	w.WriteHeader(http.StatusForbidden)
	_, _ = w.Write([]byte(`{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}`))
}

// unreadableAppHolds answers the App holds of a process that cannot read the bucket because NATS
// is not connected, so its App calls go out one at a time.
func unreadableAppHolds(limits *ratelimit.Store) (*atomic.Int64, githubapp.AppHolds) {
	return countedAppHolds(newBucketAppHolds(func(context.Context) (bus.KeyValue, error) {
		return bus.KeyValue{}, errNATSNotConnected
	}, limits, "", nil).read)
}

// newUnreadableAppClient answers an App client at base over limits and holds, with options.
func newUnreadableAppClient(t *testing.T, base string, limits *ratelimit.Store, holds githubapp.AppHolds, options ...githubapp.Option) *githubapp.Client {
	t.Helper()
	_, pemText := githubtest.Key(t)
	client, err := githubapp.New(&auth.AppConfig{ClientID: handoffClientID, PEM: pemText}, base,
		append([]githubapp.Option{githubapp.WithLimits(limits), githubapp.WithAppHolds(holds)}, options...)...)
	if err != nil {
		t.Fatalf("the App client: %v", err)
	}
	return client
}

// Main's sweep recorded its App limit before its refusal returned, so no other App call of
// Dispatch went out inside it. Here, while the bucket cannot be read, an App call keeps its slot
// until its last trip is answered and recorded, redirects included. GitHub redirects the first App
// call (a same-origin 307), and answers its second trip with a ten-minute secondary limit only
// after a second App call has begun its read of the bucket and had two seconds to send. GitHub must
// get the first call's two trips and nothing of the second, which must be held by the limit the
// first recorded. Fails at fc878f95, whose client freed the slot once the first trip was answered,
// and with the control that frees it there again (controls/round3/1a-redirect.patch).
func TestARedirectedAppCallKeepsTheSlotUntilItsLastTrip(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	limits := ratelimit.New(storetest.Open(t).Pool)
	var requests atomic.Int64
	moved := make(chan struct{}, 2)
	answer := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if !strings.HasPrefix(r.URL.Path, "/moved/") {
			http.Redirect(w, r, "/moved"+r.URL.Path, http.StatusTemporaryRedirect)
			return
		}
		moved <- struct{}{}
		select {
		case <-answer:
		case <-r.Context().Done():
			return
		}
		writeSecondaryLimit(w)
	}))
	t.Cleanup(server.Close)
	reads, holds := unreadableAppHolds(limits)
	ended := make(chan error, 2)
	call := func(client *githubapp.Client) {
		_, err := client.Installed(ctx, "acme", "widgets")
		ended <- err
	}
	first, second := newUnreadableAppClient(t, server.URL, limits, holds), newUnreadableAppClient(t, server.URL, limits, holds)
	go call(first)
	testwait.Receive(t, "the first App call's redirected trip to reach GitHub", moved)
	go call(second)
	testwait.Until(t, "the second App call to begin its read of the bucket", func() (int64, bool) {
		return reads.Load(), reads.Load() == 2
	})
	for deadline := time.Now().Add(2 * time.Second); requests.Load() < 3 && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	close(answer)
	refused, held := 0, 0
	for range 2 {
		var limited *githubapp.RateLimitError
		switch err := testwait.Receive(t, "an App call to end", ended); {
		case !errors.As(err, &limited):
			t.Errorf("an App call answered %v, want GitHub's limit or the hold it recorded", err)
		case limited.Held:
			held++
		default:
			refused++
		}
	}
	if got := requests.Load(); got != 2 || refused != 1 || held != 1 {
		t.Fatalf("GitHub got %d requests, refused %d calls and %d were held; want the first call's 2 trips, it refused, and the second call held",
			got, refused, held)
	}
}

// An App call that waits for the slot and whose caller ends first sends nothing and spends nothing:
// it takes no request from its caller's budget (githubreads.Spend) and does not count as sent
// (githubreads.NoteSent). Here the bucket cannot be read, the first App call keeps the slot while
// GitHub keeps its answer, and the second call's caller ends while it waits. It must answer
// githubapp.ErrAppCallNotAdmitted with its budget whole and its attempt not sent, and GitHub must
// get only the first call's request. Fails at fc878f95, whose holds answered the ended wait as a
// failed read that the call went past, and with the control that does so again
// (controls/round3/1d-cancel.patch).
func TestACancelledAppCallWaitingForTheSlotSendsNothing(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	limits := ratelimit.New(storetest.Open(t).Pool)
	var requests atomic.Int64
	arrived := make(chan struct{}, 2)
	answer := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		arrived <- struct{}{}
		select {
		case <-answer:
		case <-r.Context().Done():
		}
		writeSecondaryLimit(w)
	}))
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(answer) })
	reads, holds := unreadableAppHolds(limits)
	first, second := newUnreadableAppClient(t, server.URL, limits, holds), newUnreadableAppClient(t, server.URL, limits, holds)
	go func() { _, _ = first.Installed(ctx, "acme", "widgets") }()
	testwait.Receive(t, "the first App call to reach GitHub", arrived)
	budget := githubreads.WithBudget(ctx, 1)
	waiting, cancel := context.WithCancel(budget)
	defer cancel()
	caller, attempt := githubreads.Begin(waiting, githubreads.WebhookRedelivery)
	ended := make(chan error, 1)
	go func() {
		_, err := second.Installed(caller, "acme", "widgets")
		ended <- err
	}()
	testwait.Until(t, "the second App call to begin its read of the bucket", func() (int64, bool) {
		return reads.Load(), reads.Load() == 2
	})
	cancel()
	var err error
	select {
	case err = <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("the second App call did not end within 5 s of its caller's end")
	}
	sent, _, _ := attempt.Outcome()
	if spent := githubreads.Spend(budget); !errors.Is(err, githubapp.ErrAppCallNotAdmitted) || sent || spent != nil || requests.Load() != 1 {
		t.Fatalf("the cancelled App call answered %v, counted sent %t, left its budget %v, and GitHub got %d requests; "+
			"want ErrAppCallNotAdmitted, not sent, its budget whole, and only the first call's request", err, sent, spent, requests.Load())
	}
}

// A hung App call frees its slot by its own deadline and the record's, so it holds a later App call
// no longer; a call that waits for the slot waits no longer than its own deadline. Here the bucket
// cannot be read, each client bounds its calls at one second (githubapp.WithRequestTimeout), and the
// first App call's request permit never answers, so it takes the slot and sends nothing. A second
// call must end by its own deadline with githubapp.ErrAppCallNotAdmitted and send nothing; a third,
// begun once the first call's slot is past its bound (one second and
// githubapp.LimitRecordTimeout), must go out. Fails at fc878f95, whose second call waited as long
// as its caller allowed, and with the control that drops the slot's bound
// (controls/round3/1c-hung.patch), whose third call never gets the slot.
func TestAHungAppCallFreesTheSlotByItsDeadline(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	limits := ratelimit.New(storetest.Open(t).Pool)
	github := newAppJWTGitHub(t)
	_, holds := unreadableAppHolds(limits)
	const timeout = time.Second
	var clients [3]*githubapp.Client
	for i := range clients {
		clients[i] = newUnreadableAppClient(t, github.url, limits, holds, githubapp.WithRequestTimeout(timeout))
	}
	entered := make(chan struct{}, 1)
	hung := make(chan struct{})
	t.Cleanup(func() { close(hung) })
	permitted := githubapp.WithRESTRequestPermit(ctx, func(context.Context) error {
		entered <- struct{}{}
		<-hung
		return errors.New("the test released the hung permit")
	})
	go func() { _, _ = clients[0].Installed(permitted, "acme", "widgets") }()
	testwait.Receive(t, "the first App call to take the slot and ask its permit", entered)
	slotTaken := time.Now()
	ended := make(chan error, 1)
	go func() {
		_, err := clients[1].Installed(ctx, "acme", "widgets")
		ended <- err
	}()
	select {
	case err := <-ended:
		if !errors.Is(err, githubapp.ErrAppCallNotAdmitted) || github.requests.Load() != 0 {
			t.Fatalf("the second App call answered %v after GitHub got %d requests, want ErrAppCallNotAdmitted and none", err, github.requests.Load())
		}
	case <-time.After(timeout + 3*time.Second):
		t.Fatalf("the second App call did not end within 3 s of its own %s deadline", timeout)
	}
	time.Sleep(time.Until(slotTaken.Add(timeout + githubapp.LimitRecordTimeout + 500*time.Millisecond)))
	third := make(chan error, 1)
	go func() {
		installed, err := clients[2].Installed(ctx, "acme", "widgets")
		if err == nil && !installed {
			err = errors.New("the App is not installed")
		}
		third <- err
	}()
	select {
	case err := <-third:
		if err != nil || github.requests.Load() != 1 {
			t.Fatalf("the third App call answered %v after GitHub got %d requests, want the installation and 1 request", err, github.requests.Load())
		}
	case <-time.After(timeout + 3*time.Second):
		t.Fatalf("the third App call did not end within 3 s of its own %s deadline", timeout)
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

// Main's Dispatch ran the sweep and read GitHub's X-RateLimit-Reset on its own clock, so it held the
// App until the reset (githubrate.LimitWait, recorded by ratelimit.Store.RecordRESTPrimary at
// 7b9822673f0c1614eae1e2dd56df22ebb6d3e3fa). Here the listener's sweep meets GitHub's primary limit
// and hands it to Dispatch, by its forward, or by the carry while Dispatch's hold service is down.
// With Dispatch's clock and GitHub's Date right and the listener's clock 30 s ahead or behind,
// Dispatch must hold the App at least until the reset, which is both main's end on Dispatch's clock
// and the end GitHub's Date gives, and the listener must hold its own sweep for GitHub's wait by its
// Date. With no Date, only the reset the listener hands on, read on Dispatch's clock, keeps
// Dispatch's hold to main's. Fails at fc878f95 for a listener ahead, whose Dispatch held the App
// 30 s short; the subtests with no Date fail with the control that drops Dispatch's reading of the
// reset (controls/round3/2a-receipt-max.patch); the listener's own hold fails with the control that
// drops GitHub's Date (2b-date.patch); and Dispatch's hold with a Date fails with the control that
// drops both (2c-both.patch), since with a Date either keeps it to main's. A listener behind holds
// longer under each of them: those subtests show the fix shortens no hold.
func TestDispatchHoldsTheAppNoShorterThanMainForAResetWhateverTheListenersClock(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"forward", "carry"} {
		for _, row := range []struct {
			name  string
			skew  time.Duration
			dated bool
		}{
			{"listener 30 s ahead", 30 * time.Second, true},
			{"listener 30 s behind", -30 * time.Second, true},
			{"listener 30 s ahead, no Date", 30 * time.Second, false},
		} {
			t.Run(path+"/"+row.name, func(t *testing.T) {
				t.Parallel()
				checkResetHold(t, path == "carry", row.skew, row.dated)
			})
		}
	}
}

func checkResetHold(t *testing.T, carry bool, skew time.Duration, dated bool) {
	t.Helper()
	ctx := t.Context()
	h := newHandoff(t, "")
	authority := redeliveryAuthority{hook: h.hook, limits: h.limits}
	stop, err := bus.ServeDispatchRedelivery(ctx, connectSettingsBus(t, h.natsURL), func(ctx context.Context, request bus.DispatchRedeliveryRequest) (bus.DispatchRedeliveryAnswer, error) {
		switch {
		case request.Operation != bus.RedeliveryHold:
			return bus.DispatchRedeliveryAnswer{}, nil
		case carry:
			return bus.DispatchRedeliveryAnswer{}, errors.New("Dispatch's hold service is down")
		}
		return authority.handle(ctx, request)
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	h.listener.Dispatch = connectSettingsBus(t, h.natsURL)
	date := time.Now().UTC().Truncate(time.Second)
	reset := date.Add(10 * time.Minute)
	h.clock.Set(time.Now().Add(skew))
	header := http.Header{"X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Reset": {strconv.FormatInt(reset.Unix(), 10)}, "Date": {date.Format(http.TimeFormat)}}
	if !dated {
		// A nil value stops the server writing its own Date.
		header["Date"] = nil
	}
	h.webhook.Limit(http.MethodGet, http.StatusForbidden, header)
	report, listings, _ := h.sweep()
	h.webhook.Limit(http.MethodGet, 0, nil)
	if report.RateLimitedUntil.IsZero() || listings != 1 {
		t.Fatalf("UNKNOWN: the sweep returned %+v after %d GETs, want one limited GET", report, listings)
	}
	if carry {
		if owed := h.owedAppLimits(); len(owed) != 1 {
			t.Fatalf("UNKNOWN: the bucket owes Dispatch the App limits %v, want the one GitHub answered", owed)
		}
		h.carryOnce()
	}
	var until time.Time
	if err := h.pool.QueryRow(ctx, `select until from github_rate_limits where scope = $1`, githubapp.AppScope).Scan(&until); err != nil {
		t.Fatalf("read the App's row of the GitHub rate limits: %v", err)
	}
	if until.Before(reset) {
		t.Errorf("Dispatch holds the App until %s, %s before GitHub's reset at %s, where main's Dispatch, which read the reset on its own clock, held it until the reset",
			until.Format(time.RFC3339Nano), reset.Sub(until), reset.Format(time.RFC3339))
	}
	if listenerWait, githubWait := report.RateLimitedUntil.Sub(h.clock.Now()), reset.Sub(date); dated && listenerWait < githubWait {
		t.Errorf("the listener holds its sweep for %s, less than GitHub's wait of %s by its Date", listenerWait, githubWait)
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
// row of the database. Main's consumers of the messages merge holds across messages and processes
// by hold ID alone (events.github_holds: one row for each program and hold_id, with its latest end;
// internal/dispatch/telemetry/schema/20261219041748_github_use_views.up.sql:71-73 and 257-297 at
// 7b9822673f0c1614eae1e2dd56df22ebb6d3e3fa), so each message is read as it came, and every hold in
// it must be one of the two, by its ID, with their content; a second hold of either scope would be
// a hold of its own there. Fails with the control that drops the pass's report of its holds
// (controls/round3/5-combined.patch).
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
		calls: newRedeliveryCallCounter(counter, app, func(context.Context) (bus.KeyValue, error) { return h.state, nil }), report: githubapp.AppLimitReport(app, counter)}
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
	// Each Take is one message's holds; Take clears what it answers, so each is kept as it came.
	var messages [][]githubrate.Hold
	carried := map[string]bool{}
	testwait.Until(t, "the App's messages to carry the App's limit and the sweep's backoff", func() ([][]githubrate.Hold, bool) {
		if _, got := holds.Take(appKey); len(got) > 0 {
			messages = append(messages, got)
			for _, hold := range got {
				scope, _, _ := strings.Cut(hold.HoldID, "@")
				carried[scope] = true
			}
		}
		return messages, carried[githubapp.AppScope] && carried[backoff]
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
	type wanted struct {
		scope     string
		stops     githubrate.Stops
		stopsName string
		cause     githubrate.Cause
		until     time.Time
	}
	wants := map[string]wanted{
		githubrate.HoldID(githubapp.AppScope, started): {githubapp.AppScope, githubrate.StopsAll, "", githubrate.CauseSecondaryLimit, until},
		githubrate.HoldID(backoff, bucket.StruckAt): {backoff, githubrate.StopsCaller, string(githubreads.WebhookRedelivery),
			githubrate.CauseOwnBackoff, bucket.Until},
	}
	latest := map[string]time.Time{}
	for i, message := range messages {
		for _, hold := range message {
			want, known := wants[hold.HoldID]
			if !known {
				t.Errorf("message %d carries the hold %+v, whose id is neither the App's limit's nor the sweep's backoff's %v; "+
					"main's consumers would show it as a hold of its own", i, hold, slices.Collect(maps.Keys(wants)))
				continue
			}
			if hold.Until.UnixMilli() > want.until.UnixMilli() || hold.ScopeKind != githubrate.ScopeApp || hold.ScopeID != strconv.Itoa(appID) ||
				hold.Stops != want.stops || hold.StopsName != want.stopsName || hold.Cause != want.cause || hold.Detail == "" {
				t.Errorf("message %d carries the hold on %s as %+v; want it ending by %v, scope app %d, stops %s %q, cause %s, and a line of detail",
					i, want.scope, hold, want.until, appID, want.stops, want.stopsName, want.cause)
			}
			if hold.Until.After(latest[hold.HoldID]) {
				latest[hold.HoldID] = hold.Until
			}
		}
	}
	for id, want := range wants {
		if latest[id].UnixMilli() != want.until.UnixMilli() {
			t.Errorf("the latest end the messages give the hold %s on %s is %v, want %v", id, want.scope, latest[id], want.until)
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
