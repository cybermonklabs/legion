package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/githubapptest"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/limitstate"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/redeliver"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Two Dispatch processes and the listener's pending App limit: the listener's sweep meets the limit
// and process B carries it into the rate limits and clears it from the bucket between process A's
// read of its App holds and its read of the rate limits. Main's Dispatch recorded the limit at the
// refusal, so A held. Here A's App holds answer from what A's watch of the hold keeps, the client
// reads the rate limits after them, and a carry commits the limit to the rate limits before it
// clears the bucket (redeliver.CarryAppHolds), so A finds it in one or the other and sends GitHub
// nothing. A's watch is current over an empty bucket, so its App holds admit the call with no slot
// before the limit exists; A runs no watch, so it applies no revision and cannot learn the limit
// from the bucket, and only its read of the rate limits can hold the call. Fails at 3fc727af, whose
// client read the rate limits first and the bucket only where they held nothing, and with the
// control that restores that order (controls/fb10/fb10-17-order.patch).
func TestADispatchAppCallSendsNothingWhileAnotherProcessCarriesTheListenersLimit(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := newHandoff(t, "")
	github := newAppJWTGitHub(t)
	// Each process has its own holds, which report what they record, as the server's do
	// (startup_services.go), so they clear it.
	report := func(limitstate.Limit) {}
	holdsA := newBucketAppHolds(func(context.Context) (bus.KeyValue, error) { return bus.KeyValue{}, errNATSNotConnected }, h.limits, h.hook, report)
	processB := newProcessAppHolds(connectSettingsBus(t, h.natsURL), h.limits, h.hook, report)
	kvB, err := openRedeliveryBucket(connectSettingsBus(t, h.natsURL))(ctx)
	if err != nil {
		t.Fatalf("UNKNOWN: process B opens the bucket: %v", err)
	}
	var errB error
	var admittedA githubapp.AppAdmission
	interleaved := false
	processA := h.dispatchClient(github.url, func(ctx context.Context) (githubapp.AppAdmission, error) {
		// A's watch confirmed the empty bucket a moment ago.
		holdsA.view.Lock()
		holdsA.confirmed = time.Now()
		holdsA.view.Unlock()
		admitted, err := holdsA.read(ctx)
		if !interleaved {
			interleaved, admittedA = true, admitted
			h.listenerLimitMetWith(http.Header{"Retry-After": {"600"}})
			errB = processB.carryWith(ctx, kvB)
		}
		return admitted, err
	})
	_, errA := processA.Installed(ctx, "acme", "widgets")
	if !interleaved || errB != nil || admittedA.Release != nil {
		t.Fatalf("UNKNOWN: process B's carry answered %v (ran %t; A took the slot: %t), want the carry between A's reads with A's watch current",
			errB, interleaved, admittedA.Release != nil)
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
// GitHub, and the two later calls must be held by the limit the first met. Fails at 3fc727af,
// whose calls went out together when the bucket could not be read, and with the control that lets
// them (controls/fb17/fb10-18-single-flight.patch). The cases with no bucket and with no NATS client
// fail at fc878f95, whose holds read no limit there and let every call go out at once, and with the
// control that does so again (controls/fb10/fb10-19-missing.patch).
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
			return newListenerAppHolds(t.Context(), connectSettingsBus(t, url), limits, "", nil)
		}},
		{"no NATS client", func(t *testing.T, limits *ratelimit.Store) githubapp.AppHolds {
			return newListenerAppHolds(t.Context(), nil, limits, "", nil)
		}},
	} {
		t.Run(unreadable.name, func(t *testing.T) {
			t.Parallel()
			limits := ratelimit.New(storetest.Open(t).Pool)
			checkOneAppCallAtATime(t, limits, unreadable.holds(t, limits))
		})
	}
}

func checkOneAppCallAtATime(t *testing.T, limits githubapp.Limits, holds githubapp.AppHolds) {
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
	return reads, func(ctx context.Context) (githubapp.AppAdmission, error) {
		reads.Add(1)
		if holds == nil {
			return githubapp.AppAdmission{}, nil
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
// until GitHub answers its last trip, redirects included. GitHub redirects the first App call (a
// same-origin 307), and answers its second trip with a ten-minute secondary limit only after a
// second App call has begun its read of the bucket and had two seconds to send. GitHub must get
// the first call's two trips and nothing of the second, which must be held by the limit the first
// met. Fails at fc878f95, whose client freed the slot once the first trip was answered, and with
// the control that frees it there again (controls/fb10/fb10-20-redirect.patch).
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
// get only the first call's request. Main's call also ended with its caller. Fails at fc878f95,
// whose holds answered the ended wait as a failed read that the call went past, and with the
// control that lets the call go past the ended wait again (controls/fb10/fb10-14-cancel.patch),
// whose call then answers its caller's own error, not githubapp.ErrAppCallNotAdmitted.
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

// A1: while Dispatch cannot read the bucket, its App calls go one at a time per process, and a call
// waits at most until the call ahead of it is answered; a call ahead that hangs still frees its
// slot by its own deadline and the record's (the slot's bound), so the calls queued behind it go
// then and are not stopped for good. Here the process cannot read the bucket, each client bounds
// its calls at one second (githubapp.WithRequestTimeout), and the first App call's request permit
// never answers, so it takes the slot and sends nothing. Two more App calls begin together: they
// must wait for the slot until the hung call's bound (one second and githubapp.LimitRecordTimeout
// from when it took the slot), and then both must reach GitHub and get the installation, within
// 3 s of that bound. This is the cost the named limit states: a caller whose deadline is shorter
// than that wait fails where main's call, sent at once, would succeed. Fails with the control that
// drops the slot's bound (controls/fb10/fb10-3-hung.patch), whose queued calls wait for good.
func TestAHungAppCallDoesNotStopTheCallsQueuedBehindIt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	limits := ratelimit.New(storetest.Open(t).Pool)
	_, holds := unreadableAppHolds(limits)
	github := newAppJWTGitHub(t)
	const timeout = time.Second
	var clients [3]*githubapp.Client
	for i := range clients {
		clients[i] = newAppClient(t, github.url, limits, holds, githubapp.WithRequestTimeout(timeout))
	}
	entered := make(chan struct{}, 1)
	hung := make(chan struct{})
	t.Cleanup(func() { close(hung) })
	permitted := githubapp.WithRESTRequestPermit(ctx, func(context.Context, githubapp.RequestAttempt, func() error) (func(bool), *githubrate.Ticket, error) {
		entered <- struct{}{}
		<-hung
		return nil, nil, errors.New("the test released the hung permit")
	})
	go func() { _, _ = clients[0].Installed(permitted, "acme", "widgets") }()
	testwait.Receive(t, "the first App call to take the slot and ask its permit", entered)
	bound := time.Now().Add(timeout + githubapp.LimitRecordTimeout)
	ended := make(chan error, 2)
	install := func(client *githubapp.Client) {
		installed, err := client.Installed(ctx, "acme", "widgets")
		if err == nil && !installed {
			err = errors.New("the App is not installed")
		}
		ended <- err
	}
	go install(clients[1])
	go install(clients[2])
	for range 2 {
		select {
		case err := <-ended:
			if err != nil {
				t.Fatalf("an App call queued behind the hung one answered %v after GitHub got %d requests, want the installation",
					err, github.requests.Load())
			}
		case <-time.After(time.Until(bound) + 3*time.Second):
			t.Fatalf("an App call queued behind the hung one did not end within 3 s of the hung call's slot bound")
		}
	}
	if got := github.requests.Load(); got != 2 {
		t.Fatalf("GitHub got %d requests from the two App calls queued behind the hung one, want 2", got)
	}
}

// A permit that answers after its call's slot was freed by the slot's bound must not let the call
// go out on that stale slot, where another App call of the process may hold the slot or have met a
// limit by then; nor may the call fail where main's, which went out after its permit, was sent. It
// is admitted again, as a new call is. Here the bucket cannot be read, the first client bounds its
// calls at one second, and its call's request permit answers only once the slot is past its bound
// (one second and githubapp.LimitRecordTimeout) and a second call has taken the slot and reached
// GitHub, which keeps its answer. The first call must then read the App holds again and wait for
// the second call's answer: it must not reach GitHub within a second of its permit. Once GitHub
// answers, the first call goes out: GitHub gets 2 requests, the App holds 3 reads, and the first
// call spends its budget, counts as sent and gets GitHub's answer. Fails with the control that lets
// the call go out on its stale slot (controls/fb10/fb10-4-stale-sent.patch).
func TestAnAppCallWhosePermitAnswersAfterItsSlotWasFreedIsAdmittedAgain(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	limits := ratelimit.New(storetest.Open(t).Pool)
	var requests atomic.Int64
	arrived := make(chan struct{}, 2)
	answer := make(chan struct{})
	answerAll := sync.OnceFunc(func() { close(answer) })
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		arrived <- struct{}{}
		select {
		case <-answer:
		case <-r.Context().Done():
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(server.Close)
	t.Cleanup(answerAll)
	reads, holds := unreadableAppHolds(limits)
	const timeout = time.Second
	first := newUnreadableAppClient(t, server.URL, limits, holds, githubapp.WithRequestTimeout(timeout))
	second := newUnreadableAppClient(t, server.URL, limits, holds, githubapp.WithRequestTimeout(30*time.Second))
	entered := make(chan struct{}, 1)
	late := make(chan struct{})
	budget := githubreads.WithBudget(ctx, 1)
	caller, attempt := githubreads.Begin(budget, githubreads.WebhookRedelivery)
	// The permit does not read the holds again (held): the transport admits a call whose slot was
	// freed again itself, and the reads below count that.
	permitted := githubapp.WithRESTRequestPermit(caller, func(context.Context, githubapp.RequestAttempt, func() error) (func(bool), *githubrate.Ticket, error) {
		entered <- struct{}{}
		<-late
		return func(bool) {}, nil, nil
	})
	ended := make(chan error, 1)
	go func() {
		_, err := first.Installed(permitted, "acme", "widgets")
		ended <- err
	}()
	testwait.Receive(t, "the first App call to take the slot and ask its permit", entered)
	// The slot's bound runs from before the permit was asked, so it has passed by then.
	time.Sleep(timeout + githubapp.LimitRecordTimeout + 500*time.Millisecond)
	go func() { _, _ = second.Installed(ctx, "acme", "widgets") }()
	testwait.Receive(t, "the second App call to take the freed slot and reach GitHub", arrived)
	if got := reads.Load(); got != 2 {
		t.Fatalf("UNKNOWN: the App holds were read %d times before the first call's permit answered, want 2", got)
	}
	close(late)
	select {
	case <-arrived:
		t.Fatal("the first App call reached GitHub on its stale slot while the second call held the slot and had no answer")
	case <-time.After(time.Second):
	}
	answerAll()
	testwait.Receive(t, "the first App call, admitted again, to reach GitHub once the second call was answered", arrived)
	err := testwait.Receive(t, "the first App call to end", ended)
	sent, _, _ := attempt.Outcome()
	if spent := githubreads.Spend(budget); err != nil || !sent || spent == nil || requests.Load() != 2 || reads.Load() != 3 {
		t.Fatalf("the App call whose permit answered after its slot was freed answered %v, counted sent %t, left its budget %v, "+
			"GitHub got %d requests and the App holds %d reads; want GitHub's answer, sent, its one request spent, 2 requests and 3 reads",
			err, sent, spent, requests.Load(), reads.Load())
	}
}

// refuseRateLimitWrites makes every write of the GitHub rate limits in pool fail, as a database
// that refuses them does, while reads of them still answer.
func refuseRateLimitWrites(t *testing.T, pool *store.Pool) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `
		create function refuse_rate_limit_writes() returns trigger language plpgsql as $$
		begin raise exception 'the test refuses writes of the GitHub rate limits'; end $$;
		create trigger refuse_rate_limit_writes before insert or update on github_rate_limits
		for each row execute function refuse_rate_limit_writes()`); err != nil {
		t.Fatalf("refuse writes of the GitHub rate limits: %v", err)
	}
}

// Main's sweep recorded its App limit in PostgreSQL before its refusal returned; a record that
// failed there held no other call. Here, while the bucket cannot be read, the process's App calls
// go one at a time, and a refusal whose record in the rate limits fails must still hold every App
// call of the process for GitHub's wait, not only the calls of the client that met it. Here the
// database refuses every write of the rate limits, and two clients of one process share its App
// holds: GitHub refuses the first client's call with a ten-minute secondary limit, and the second
// client's call must be held and send nothing. Fails at 565d02db, whose refusal was remembered by
// its own client alone, so the second client took the slot and GitHub refused it again, and with
// the control that drops the process's hold of the refusal (controls/fb10/fb10-5-no-refused.patch).
func TestARefusalWhoseRecordFailsHoldsEveryAppCallOfTheProcess(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	limits := ratelimit.New(database.Pool)
	refuseRateLimitWrites(t, database.Pool)
	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		writeSecondaryLimit(w)
	}))
	t.Cleanup(server.Close)
	_, holds := unreadableAppHolds(limits)
	first, second := newUnreadableAppClient(t, server.URL, limits, holds), newUnreadableAppClient(t, server.URL, limits, holds)
	var refused *githubapp.RateLimitError
	if _, err := first.Installed(ctx, "acme", "widgets"); !errors.As(err, &refused) || refused.Held || requests.Load() != 1 {
		t.Fatalf("UNKNOWN: the first App call answered %v after GitHub got %d requests, want GitHub's refusal of its one request", err, requests.Load())
	}
	if _, found, err := limits.InForce(ctx, githubapp.AppScope); err != nil || found {
		t.Fatalf("UNKNOWN: the App's ledger holds a limit (%t, %v) though the database refuses its writes", found, err)
	}
	var held *githubapp.RateLimitError
	if _, err := second.Installed(ctx, "acme", "widgets"); !errors.As(err, &held) || !held.Held || requests.Load() != 1 {
		t.Fatalf("the second client's App call answered %v after GitHub got %d requests, want the first call's refusal held and 1 request", err, requests.Load())
	}
}

// Main wrote an App limit to PostgreSQL before its sweep's refusal returned. Here Dispatch reads the
// limit the listener's bucket owes before an App call, and a read whose record in the rate limits
// fails must still hold the call for the limit it read. The listener's sweep meets GitHub's
// ten-minute secondary limit while Dispatch's hold service is down, the database refuses every
// write of the rate limits, and Dispatch's App call must be held and send nothing. Fails at
// 565d02db, whose failed carry let the call go out blind, one at a time, with nothing in the ledger
// to hold it, and with the control that drops the hold of the limit read
// (controls/fb17/fb10-6-unstored-debt.patch). The hold lasts the wait the sweep's client read, no
// longer than GitHub's wait as GitHub's clock reads it, from when the carry measured it.
func TestAnAppDebtReadFromTheBucketHoldsTheCallWhenItsRecordFails(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := newHandoff(t, "")
	h.listenerHoldAwaitingForwarding()
	refuseRateLimitWrites(t, h.pool)
	github := newAppJWTGitHub(t)
	holds := h.currentAppHolds(func(limitstate.Limit) {}).read
	var held *githubapp.RateLimitError
	if _, err := h.dispatchClient(github.url, holds).Installed(ctx, "acme", "widgets"); !errors.As(err, &held) || !held.Held || github.requests.Load() != 0 {
		t.Fatalf("Dispatch's App call answered %v after GitHub got %d requests, want the listener's limit held and none", err, github.requests.Load())
	}
	if held.Wait <= 9*time.Minute || held.Wait > 10*time.Minute+redeliver.StatedEndMargin {
		t.Errorf("Dispatch's App call is held for %s, want the listener's ten-minute limit it read", held.Wait)
	}
	if owed := h.owedAppLimits(); len(owed) != 1 {
		t.Errorf("the bucket owes Dispatch the App limits %v after a carry whose record failed, want the listener's limit still owed", owed)
	}
}

// While Dispatch's watch of the bucket's hold is current, its App calls go out together, as main's
// did: the App holds give no call the slot, and each call reads the rate limits once, main's one
// read. Here the process's watch is current over a bucket that owes nothing, the App's hold in the
// rate limits ended a second ago, and three App calls of one process begin together; GitHub keeps
// each answer until all three have come (or 3 s has passed, which marks them apart). GitHub must
// get all three together, no call may wait for the slot, and the process must read the rate limits
// once for each call. Fails with the control that gives every App call the slot
// (controls/fb17/fb10-13-readable-slot.patch).
func TestAppCallsGoTogetherAsOnMainWhileTheWatchIsCurrent(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := newHandoff(t, "")
	if _, err := h.limits.Record(ctx, githubapp.AppScope, time.Minute, githubrate.CauseSecondaryLimit); err != nil {
		t.Fatalf("UNKNOWN: record the App's hold: %v", err)
	}
	h.age(githubapp.AppScope, time.Minute+time.Second)
	processB := newProcessAppHolds(connectSettingsBus(t, h.natsURL), h.limits, h.hook, func(limitstate.Limit) {})
	var waited atomic.Int64
	processB.queued = func() { waited.Add(1) }
	processB.watch(ctx)
	awaitCurrent(t, processB)
	limits := &countedReads{Store: h.limits}
	const callers = 3
	github, apart := togetherGitHub(t, callers, func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(installationAnswer))
	})
	var clients [callers]*githubapp.Client
	for i := range clients {
		clients[i] = newAppClient(t, github.url, limits, processB.read)
	}
	ended := make(chan error, callers)
	for _, client := range clients {
		go func() {
			_, err := client.Installed(ctx, "acme", "widgets")
			ended <- err
		}()
	}
	for range callers {
		if err := testwait.Receive(t, "an App call to end", ended); err != nil {
			t.Errorf("an App call answered %v, want GitHub's answer", err)
		}
	}
	if got, slotWaits := github.count.Load(), waited.Load(); got != callers || slotWaits != 0 || apart.Load() {
		t.Fatalf("GitHub got %d requests, apart %t, and App calls waited for the slot %d times; want %d together and no wait, as main sent them",
			got, apart.Load(), slotWaits, callers)
	}
	if reads := limits.reads.Load(); reads != callers {
		t.Fatalf("the App calls read the rate limits %d times for %d calls, want one read for each, as main's did", reads, callers)
	}
}

// togetherServer is togetherGitHub's GitHub at url, which counts every request it gets.
type togetherServer struct {
	url   string
	count atomic.Int64
}

// togetherGitHub answers a GitHub that keeps each answer until n requests have come, or 3 s has
// passed (apart), and then answers each with answer.
func togetherGitHub(t *testing.T, n int64, answer func(http.ResponseWriter)) (*togetherServer, *atomic.Bool) {
	t.Helper()
	g := &togetherServer{}
	var apart atomic.Bool
	together := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if g.count.Add(1) == n {
			close(together)
		}
		select {
		case <-together:
		case <-time.After(3 * time.Second):
			apart.Store(true)
		case <-r.Context().Done():
			return
		}
		answer(w)
	}))
	t.Cleanup(server.Close)
	g.url = server.URL
	return g, &apart
}

// countedReads counts each read of the rate limits an App call makes (Limits.Wait).
type countedReads struct {
	*ratelimit.Store
	reads atomic.Int64
}

func (l *countedReads) Wait(ctx context.Context, scope string) (time.Duration, time.Time, error) {
	l.reads.Add(1)
	return l.Store.Wait(ctx, scope)
}

// 4a: a process's hold for a refusal ends a second after GitHub's end, not past its record. The App
// holds take the refusal as GitHub's answer comes (githubapp.AppAdmission.Refused), before the
// client records it in the rate limits, and that record can be slow; main's database held the App
// from the refusal for GitHub's wait (ratelimit.Store.Record runs on the database's clock when the
// write begins), and its other clients sent again at GitHub's end. Here the process cannot read the
// bucket, so each App call takes the slot and a refusal holds for GitHub's wait from its Date plus a
// second (refusedBlind); GitHub refuses the first for one second, and its record in the rate limits
// answers three seconds late. A second App call made after that must go out (2 requests in all), as
// main's did. Fails at 2b2065ae, which held the process for GitHub's wait from the slot's release,
// until second four, and with the control that hands the App holds the refusal only after its
// record (controls/fb10/fb10-7-refused-after-record.patch).
func TestARefusalHoldsTheProcessUntilGitHubsEndNotPastItsRecord(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	limits := ratelimit.New(storetest.Open(t).Pool)
	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if requests.Add(1) == 1 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}`))
			return
		}
		_, _ = w.Write([]byte(installationAnswer))
	}))
	t.Cleanup(server.Close)
	holds := newBucketAppHolds(func(context.Context) (bus.KeyValue, error) { return bus.KeyValue{}, errNATSNotConnected }, limits, "", nil)
	first := newAppClient(t, server.URL, slowRecords{Store: limits, late: 3 * time.Second}, holds.read)
	began := time.Now()
	var limited *githubapp.RateLimitError
	if _, err := first.Installed(ctx, "acme", "widgets"); !errors.As(err, &limited) || limited.Held {
		t.Fatalf("UNKNOWN: the first App call answered %v, want GitHub's one-second limit", err)
	}
	if took := time.Since(began); took < 3*time.Second {
		t.Fatalf("UNKNOWN: the first App call ended %s after it began, want its record of the limit to take 3 s", took)
	}
	second := newAppClient(t, server.URL, limits, holds.read)
	if _, err := second.Installed(ctx, "acme", "widgets"); err != nil || requests.Load() != 2 {
		t.Fatalf("a second App call past GitHub's end answered %v after GitHub got %d requests, want it sent: 2 requests", err, requests.Load())
	}
}

// 4b: a refusal reaches the App holds as GitHub's answer comes, so no release of the slot, at
// GitHub's answer or at its bound, comes before the process holds for it. Here the process cannot
// read the bucket, so each App call takes the slot. GitHub answers the first with its ten-minute
// secondary limit near the end of the request's deadline, and the record of the limit in the rate
// limits takes longer than githubapp.LimitRecordTimeout and then fails. A second App call must still
// be held, and GitHub must get 1 request. Fails at 2b2065ae, whose bound freed the slot before the
// client noted the refusal, so the second call went out, and with the control that drops the App
// holds' hold of the refusal (controls/fb10/fb10-5-no-refused.patch).
func TestARefusalNearItsDeadlineHoldsTheProcessWhenItsRecordIsSlowAndFails(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	limits := ratelimit.New(storetest.Open(t).Pool)
	const deadline = 2 * time.Second
	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 1 {
			time.Sleep(deadline - 300*time.Millisecond)
			writeSecondaryLimit(w)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(installationAnswer))
	}))
	t.Cleanup(server.Close)
	holds := newBucketAppHolds(func(context.Context) (bus.KeyValue, error) { return bus.KeyValue{}, errNATSNotConnected }, limits, "", nil)
	first := newAppClient(t, server.URL, slowRecords{Store: limits, late: githubapp.LimitRecordTimeout + time.Second, fail: true}, holds.read,
		githubapp.WithRequestTimeout(deadline))
	var limited *githubapp.RateLimitError
	if _, err := first.Installed(ctx, "acme", "widgets"); !errors.As(err, &limited) || limited.Held {
		t.Fatalf("UNKNOWN: the first App call answered %v, want GitHub's ten-minute limit", err)
	}
	if _, found, err := limits.InForce(ctx, githubapp.AppScope); err != nil || found {
		t.Fatalf("UNKNOWN: the App's ledger holds a limit (%t, %v), want none: its record failed", found, err)
	}
	var held *githubapp.RateLimitError
	if _, err := newAppClient(t, server.URL, limits, holds.read).Installed(ctx, "acme", "widgets"); !errors.As(err, &held) || !held.Held || requests.Load() != 1 {
		t.Fatalf("a second App call answered %v after GitHub got %d requests, want the process held for GitHub's limit and 1 request", err, requests.Load())
	}
}

// installationAnswer is GitHub's answer to GET /repos/acme/widgets/installation.
const installationAnswer = `{"id":7,"account":{"login":"acme","type":"Organization"},"repository_selection":"all","suspended_at":null,` +
	`"permissions":{"actions":"read","checks":"read","contents":"read","metadata":"read","pull_requests":"read","statuses":"read"}}`

// newAppClient answers an App client at base over limits and holds, with options.
func newAppClient(t *testing.T, base string, limits githubapp.Limits, holds githubapp.AppHolds, options ...githubapp.Option) *githubapp.Client {
	t.Helper()
	_, pemText := githubtest.Key(t)
	client, err := githubapp.New(&auth.AppConfig{ClientID: handoffClientID, PEM: pemText}, base,
		append([]githubapp.Option{githubapp.WithLimits(limits), githubapp.WithAppHolds(holds)}, options...)...)
	if err != nil {
		t.Fatalf("an App client: %v", err)
	}
	return client
}

// slowRecords answers each record of a limit in the rate limits late, whatever its context: the
// write runs at once on the database's clock, as main's did, and its answer takes late to come
// back. Where fail is true, it writes nothing and answers an error.
type slowRecords struct {
	*ratelimit.Store
	late time.Duration
	fail bool
}

func (l slowRecords) Record(ctx context.Context, scope string, wait time.Duration, cause githubrate.Cause) (limitstate.Limit, error) {
	return l.slowly(ctx, l.Store.Record, scope, wait, cause)
}

func (l slowRecords) RecordRESTPrimary(ctx context.Context, scope string, wait time.Duration, cause githubrate.Cause) (limitstate.Limit, error) {
	return l.slowly(ctx, l.Store.RecordRESTPrimary, scope, wait, cause)
}

func (l slowRecords) slowly(ctx context.Context, write func(context.Context, string, time.Duration, githubrate.Cause) (limitstate.Limit, error),
	scope string, wait time.Duration, cause githubrate.Cause) (limitstate.Limit, error) {
	defer time.Sleep(l.late)
	if l.fail {
		return limitstate.Limit{}, errors.New("the rate limits refused the write")
	}
	return write(ctx, scope, wait, cause)
}

// Main's sweep's client reported each App limit it recorded in the App's github_rate message at the
// refusal, however short (githubapp's recordRESTLimit and reportHold). Here a limit the listener's
// sweep owes Dispatch may reach it by the carry after the limit has run out, and it must still be
// reported, with its start and its end, before the carry clears it from the bucket. GitHub's Date is
// two minutes old, as for a refusal met two minutes ago, the listener's clock is two minutes behind,
// the limit was written to the bucket two minutes before the carry (ageOwedLimit), and GitHub asks
// for one second; the carrying process read the limit first right after the write
// (sightOwedLimits) and carries it more than a second later, so the carried limit has run out.
// Fails at 565d02db, whose carry recorded nothing for a limit that had run out and cleared it
// unreported, and with the control that drops that report
// (controls/fb10/fb10-22-expired-report.patch).
func TestAnAppLimitCarriedAfterItRanOutIsReportedBeforeItIsCleared(t *testing.T) {
	t.Parallel()
	h := newHandoff(t, "")
	h.clock.Set(time.Now().Add(-2 * time.Minute))
	h.listenerLimitAwaitingForwardingWith(twoMinutesOld("1"))
	h.ageOwedLimit(githubrate.CauseSecondaryLimit, 2*time.Minute)
	h.sightOwedLimits()
	time.Sleep(1500 * time.Millisecond)
	var reported []limitstate.Limit
	h.carry.report = func(limit limitstate.Limit) { reported = append(reported, limit) }
	h.carryOnce()
	if owed := h.owedAppLimits(); len(owed) != 0 {
		t.Fatalf("UNKNOWN: the bucket still owes Dispatch %v after the carry, want the limit cleared", owed)
	}
	if len(reported) != 1 || reported[0].Scope != githubapp.AppScope || reported[0].Cause != githubrate.CauseSecondaryLimit ||
		!reported[0].Until.Before(time.Now()) || reported[0].Until.Sub(reported[0].StartedAt) != time.Second {
		t.Fatalf("the carry reported %+v, want the App's one-second secondary limit, ended, with its start", reported)
	}
	if _, found, err := h.limits.InForce(t.Context(), githubapp.AppScope); err != nil || found {
		t.Errorf("the App's ledger holds a limit (%t, %v) for a limit that ran out, want none", found, err)
	}
}

// Finding 7: main's Dispatch reported each App limit its sweep met at the refusal, with the
// refusal's start and GitHub's end, and named the hold by its start (limitstate.HoldOf). Here a
// limit the listener's sweep met can reach Dispatch after it has run out, by the sweep's next
// forward or by the carry, and Dispatch must report the limit the sweep met: its start, its end and
// so its hold ID. GitHub asks for one second, under a Date two minutes old; the listener's sweep
// meets the limit while Dispatch's hold service is down, and Dispatch learns of it two minutes
// later. Fails at 2b2065ae, which
// reported a forwarded limit as begun at its end and a carried one about a minute late, and with
// the controls that report from Dispatch's clock again (controls/fb10/fb10-23-report-now.patch)
// and that drop the start the listener hands on (controls/fb10/fb10-24-no-start.patch).
func TestAnAppLimitThatRanOutIsReportedWithTheStartEndAndIDItHad(t *testing.T) {
	t.Parallel()
	t.Run("forward", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		h := newHandoff(t, "")
		h.clock.Set(time.Now().Add(-2 * time.Minute))
		reported := make(chan limitstate.Limit, 4)
		authority := redeliveryAuthority{hook: h.hook, limits: h.limits, attempts: githubreads.NewAttempts(h.pool),
			report: func(limit limitstate.Limit) { reported <- limit }}
		var down atomic.Bool
		down.Store(true)
		stop, err := bus.ServeDispatchRedelivery(ctx, connectSettingsBus(t, h.natsURL), func(ctx context.Context, request bus.DispatchRedeliveryRequest) (bus.DispatchRedeliveryAnswer, error) {
			if request.Operation == bus.RedeliveryHold && down.Load() {
				return bus.DispatchRedeliveryAnswer{}, errors.New("Dispatch's hold service is down")
			}
			return authority.handle(ctx, request)
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(stop)
		h.listener.Dispatch = connectSettingsBus(t, h.natsURL)
		h.webhook.Limit(http.MethodGet, http.StatusTooManyRequests, twoMinutesOld("1"))
		report, listings, _ := h.sweep()
		h.webhook.Limit(http.MethodGet, 0, nil)
		if report.RateLimitedUntil.IsZero() || listings != 1 {
			t.Fatalf("UNKNOWN: the sweep returned %+v after %d GETs, want one limited GET", report, listings)
		}
		start, until := h.owedAppLimit(githubrate.CauseSecondaryLimit)
		// Two minutes on, on a clock that agrees with Dispatch's, the next sweep forwards the limit.
		down.Store(false)
		h.clock.Set(time.Now())
		if _, err := h.listener.Sweep(context.Background()); err != nil {
			t.Logf("the next sweep: %v", err)
		}
		checkReportedAsMet(t, testwait.Receive(t, "Dispatch's report of the forwarded limit", reported), start, until)
		if owed := h.owedAppLimits(); len(owed) != 0 {
			t.Errorf("the bucket still owes Dispatch %v after the forward, want the limit acknowledged", owed)
		}
	})
	t.Run("carry", func(t *testing.T) {
		t.Parallel()
		h := newHandoff(t, "")
		h.clock.Set(time.Now().Add(-2 * time.Minute))
		h.listenerLimitAwaitingForwardingWith(twoMinutesOld("1"))
		start, until := h.owedAppLimit(githubrate.CauseSecondaryLimit)
		// The carry measures the limit's age no longer than from its write to the bucket, nor than
		// from the process's first read of it (sightOwedLimits), not from GitHub's Date.
		h.ageOwedLimit(githubrate.CauseSecondaryLimit, 2*time.Minute)
		h.sightOwedLimits()
		time.Sleep(1500 * time.Millisecond)
		var reported []limitstate.Limit
		h.carry.report = func(limit limitstate.Limit) { reported = append(reported, limit) }
		h.carryOnce()
		if len(reported) != 1 {
			t.Fatalf("the carry reported %+v, want the one limit the sweep met", reported)
		}
		checkReportedAsMet(t, reported[0], start, until)
	})
}

// sightOwedLimits has the handoff's carry (h.carry) read the App limits the bucket's hold owes
// Dispatch and store none, so that its process keeps when it first read each (redeliver.Sightings),
// as a Dispatch process whose watch read the limit as it landed does.
func (h *handoff) sightOwedLimits() {
	h.t.Helper()
	errUnstored := errors.New("the read stores nothing")
	err := redeliver.CarryAppHolds(h.t.Context(), h.state, h.hook, h.carry.sightings, func(redeliver.CarriedAppHold) (time.Time, error) {
		return time.Time{}, errUnstored
	}, false)
	if !errors.Is(err, errUnstored) {
		h.t.Fatalf("UNKNOWN: the read of the App limits the bucket owes answered %v, want each limit read and none stored", err)
	}
}

// twoMinutesOld is a refusal's header with Retry-After retryAfter, in seconds, under a Date two
// minutes old: GitHub's answer to a request the listener's sweep sent two minutes ago.
func twoMinutesOld(retryAfter string) http.Header {
	return http.Header{"Retry-After": {retryAfter}, "Date": {time.Now().Add(-2 * time.Minute).UTC().Format(http.TimeFormat)}}
}

// checkReportedAsMet checks that Dispatch reported the App's secondary limit from start to until,
// and so as the hold main named by that start.
func checkReportedAsMet(t *testing.T, got limitstate.Limit, start, until time.Time) {
	t.Helper()
	want := githubrate.HoldID(githubapp.AppScope, start)
	id := limitstate.HoldOf(got, limitstate.Held{}, 1).HoldID
	if got.Scope != githubapp.AppScope || got.Cause != githubrate.CauseSecondaryLimit || !got.StartedAt.Equal(start) || !got.Until.Equal(until) || id != want {
		t.Fatalf("Dispatch reported %s's %s limit from %s to %s as hold %s, want the limit the sweep met, from %s to %s, as hold %s",
			got.Scope, got.Cause, got.StartedAt.Format(time.RFC3339Nano), got.Until.Format(time.RFC3339Nano), id,
			start.Format(time.RFC3339Nano), until.Format(time.RFC3339Nano), want)
	}
}

// Main kept every App limit on the database's clock (ratelimit.Store.Record: now() plus GitHub's
// wait; internal/dispatch/githubapp/ratelimit/ratelimit.go:1-12 at
// 7b9822673f0c1614eae1e2dd56df22ebb6d3e3fa), so no two hosts' clocks met. Here the listener owes a
// limit with its own clock's Until, and Dispatch's carry must hold the App for GitHub's wait (its
// stated end less its Date) and a second, not until the Until on Dispatch's clock. The
// listener's clock is 30 s behind Dispatch's, and GitHub asks for 20 s, so the Until is 10 s past on
// Dispatch's clock. Fails at 3fc727af, whose carry read the Until on Dispatch's clock (time.Until)
// and recorded nothing, so Dispatch's App call went out inside GitHub's limit, and with the control
// that holds until the sweep's Until again (controls/fb17/fb10-10-sweep-clock-end.patch).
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
	holds := h.currentAppHolds(func(limitstate.Limit) {}).read
	_, err = h.dispatchClient(github.url, holds).Installed(ctx, "acme", "widgets")
	var limited *githubapp.RateLimitError
	if !errors.As(err, &limited) || !limited.Held || github.requests.Load() != 0 {
		t.Fatalf("Dispatch's App call answered %v after %d requests, want the listener's 20 s limit and none", err, github.requests.Load())
	}
	held, found, err := h.limits.InForce(ctx, githubapp.AppScope)
	if err != nil || !found || held.Wait <= 19*time.Second || held.Wait > 20*time.Second+redeliver.StatedEndMargin {
		t.Errorf("the App's ledger holds %+v (present %t, %v), want GitHub's 20 s wait from its Date, and a second", held, found, err)
	}
}

// Main's Dispatch ran the sweep and read GitHub's X-RateLimit-Reset on its own clock, so it held the
// App until the reset (githubrate.LimitWait, recorded by ratelimit.Store.RecordRESTPrimary at
// 7b9822673f0c1614eae1e2dd56df22ebb6d3e3fa). Here the listener's sweep meets GitHub's primary limit
// and hands it to Dispatch, by its forward, or by the carry while Dispatch's hold service is down.
// Dispatch holds the App for the wait the listener read, the reset less the listener's clock at
// the refusal, no longer than GitHub's wait as GitHub's clock reads it, its stated end less its
// Date and a second (redeliver's appLimitWait), from when it records it; with no Date, until the
// reset itself and a second (redeliver.AppHoldEnd). With Dispatch's clock and GitHub's Date right,
// Dispatch must hold the App at least until the reset, which is both main's end on Dispatch's clock
// and the end GitHub's Date gives, where the listener's clock is right or behind; where it is 30 s
// ahead with a Date, at least until 30 s before the reset, the clock limit (redeliver.AppHoldEnd),
// as main's Dispatch, whose clock was 30 s ahead, held it; and where it is 30 s behind, no more than
// GitHub's wait and a second after the reset. The listener must hold its own sweep at least until
// the reset on its own clock, as main's Dispatch held its sweep on its own clock. The subtests with
// no Date fail with the control that drops the end GitHub named where it sent no Date
// (controls/fb10/fb10-15-no-named-end.patch); the subtests with the listener's clock behind fail
// with the control that drops the cap of GitHub's wait (controls/fb17/fb17-3-no-cap.patch).
func TestDispatchHoldsTheAppNoShorterThanMainForAResetWhateverTheListenersClock(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"forward", "carry"} {
		for _, row := range []struct {
			name  string
			skew  time.Duration
			dated bool
		}{
			{"listener's clock right", 0, true},
			{"listener 30 s ahead", 30 * time.Second, true},
			{"listener 30 s behind", -30 * time.Second, true},
			{"listener 30 s ahead, no Date", 30 * time.Second, false},
		} {
			t.Run(path+"/"+row.name, func(t *testing.T) {
				t.Parallel()
				checkEndHold(t, path == "carry", row.skew, row.dated, http.StatusForbidden, func(date, end time.Time) http.Header {
					return http.Header{"X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Reset": {strconv.FormatInt(end.Unix(), 10)}, "Date": {date.Format(http.TimeFormat)}}
				})
			})
		}
	}
}

// A Retry-After HTTP date names the end of GitHub's wait as X-RateLimit-Reset does. Main's Dispatch,
// which ran the sweep, read the date on its own clock (githubrate/limits.go:153-154 at 7b982267);
// here the listener reads it, and with its clock 30 s ahead its relative wait ends 30 s before the
// date. The listener must hand the date on where GitHub sent no Date, and Dispatch must hold the App
// as for a reset (checkEndHold), by the forward or by the carry while Dispatch's hold service is
// down; the listener must hold its own sweep at least until the date on its own clock, as main's
// Dispatch did. Fails at 565d02db for a listener ahead with no Date, whose LimitReset named no end
// for a date, so Dispatch held the App 30 s short, and with the control that drops the date from
// LimitEnd (controls/round4/2-retry-after-date.patch).
func TestDispatchHoldsTheAppNoShorterThanMainForARetryAfterDateWhateverTheListenersClock(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"forward", "carry"} {
		for _, row := range []struct {
			name  string
			skew  time.Duration
			dated bool
		}{
			{"listener's clock right", 0, true},
			{"listener 30 s ahead", 30 * time.Second, true},
			{"listener 30 s behind", -30 * time.Second, true},
			{"listener 30 s ahead, no Date", 30 * time.Second, false},
		} {
			t.Run(path+"/"+row.name, func(t *testing.T) {
				t.Parallel()
				checkEndHold(t, path == "carry", row.skew, row.dated, http.StatusTooManyRequests, func(date, end time.Time) http.Header {
					return http.Header{"Retry-After": {end.Format(http.TimeFormat)}, "Date": {date.Format(http.TimeFormat)}}
				})
			})
		}
	}
}

// checkEndHold has the listener's sweep meet a refusal with status whose header names an end 10
// minutes past GitHub's Date, date, with the listener's clock skew from now, and checks that
// Dispatch holds the App at least until the end, or, with a Date and the listener's clock ahead,
// until skew before it (the clock limit); and, with a Date and the listener's clock behind, no more
// than GitHub's wait and a second after the end, plus the sweep's and the record's own time.
func checkEndHold(t *testing.T, carry bool, skew time.Duration, dated bool, status int, named func(date, end time.Time) http.Header) {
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
	header := named(date, reset)
	if !dated {
		// A nil value stops the server writing its own Date.
		header["Date"] = nil
	}
	h.webhook.Limit(http.MethodGet, status, header)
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
	earliest := reset
	if dated && skew > 0 {
		// The clock limit (redeliver.AppHoldEnd): the listener reads the end on its own clock.
		earliest = reset.Add(-skew)
	}
	if until.Before(earliest) {
		t.Errorf("Dispatch holds the App until %s, %s before %s, where main's Dispatch, which read the end GitHub named at %s on a clock %s off, held it until then",
			until.Format(time.RFC3339Nano), earliest.Sub(until), earliest.Format(time.RFC3339Nano), reset.Format(time.RFC3339), skew)
	}
	if latest := reset.Add(redeliver.StatedEndMargin + 4*time.Second); dated && skew < 0 && until.After(latest) {
		t.Errorf("Dispatch holds the App until %s, %s past the end GitHub named at %s, want no more than GitHub's wait and a second past it, by %s",
			until.Format(time.RFC3339Nano), until.Sub(reset), reset.Format(time.RFC3339), latest.Format(time.RFC3339Nano))
	}
	if report.RateLimitedUntil.Before(reset) {
		t.Errorf("the listener holds its sweep until %s, %s before the end GitHub named at %s, where main's Dispatch, which read the end on its own clock, held its sweep until the end",
			report.RateLimitedUntil.Format(time.RFC3339Nano), reset.Sub(report.RateLimitedUntil), reset.Format(time.RFC3339))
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
// a hold of its own there. The test waits, within passReportBound, only for Dispatch to answer the
// report of the pass's calls, which the pass sends with or without its holds, and then reads the
// App's message once: a missing hold fails an assertion on that message, not a wait. Fails with the
// control that drops the pass's report of its holds (controls/round4/5-combined.patch).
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
	// The pass sends the report of its holds before the report of its calls, and each only once
	// Dispatch has answered the one before it (redeliver's reportQueue.send), so once Dispatch has
	// answered a report of calls, the App's message holds every hold the pass reported.
	passReported := make(chan struct{}, 1)
	stop, err := bus.ServeDispatchRedelivery(ctx, connectSettingsBus(t, h.natsURL), func(ctx context.Context, request bus.DispatchRedeliveryRequest) (bus.DispatchRedeliveryAnswer, error) {
		answer, err := authority.handle(ctx, request)
		if request.Operation == bus.RedeliveryCalls && len(request.Calls) > 0 {
			select {
			case passReported <- struct{}{}:
			default:
			}
		}
		return answer, err
	})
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
	if _, reported := testwait.Within(passReported, passReportBound); !reported {
		t.Fatalf("UNKNOWN: Dispatch answered no report of the listener's pass's calls within %s", passReportBound)
	}
	// Take clears what it answers, so what it answers now is the App's one message after the pass.
	_, taken := holds.Take(appKey)
	messages := [][]githubrate.Hold{taken}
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
		switch {
		case latest[id].IsZero():
			t.Errorf("the App's message after the pass carries no hold %s on %s, want it ending at %v", id, want.scope, want.until)
		case latest[id].UnixMilli() != want.until.UnixMilli():
			t.Errorf("the latest end the messages give the hold %s on %s is %v, want %v", id, want.scope, latest[id], want.until)
		}
	}
}

// passReportBound bounds a listener's first pass from its start to Dispatch's answer to the report
// of its calls: one GitHub refusal, the forward of the App limit, the sweep's backoff in the
// bucket, and two reports, each a NATS request and a write; under the default case cap of 60 s.
const passReportBound = 30 * time.Second

// Main's CI backfill counted its calls on a counter with no accumulator
// (cmd/dispatch/ci_backfill.go:103-111 at 7b9822673f0c1614eae1e2dd56df22ebb6d3e3fa), and main's
// redeliver-webhooks gave its sweep no counter (cmd/dispatch/redeliver.go:177), so neither reported
// a hold in a github_rate message; that much is main's. But main's server reported the App limit
// its sweep met. Here a process with no reporter that carries the listener's pending limit first
// must hold its own calls for it and leave it owed, so that the server's carry still reports it
// and clears it. Fails at 3fc727af, whose carry cleared the limit in a process with no reporter, and
// with the control that clears it again (controls/fb10/fb10-25-keep-owed.patch).
func TestAProcessThatCannotReportAPendingAppLimitLeavesItForTheServer(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := newHandoff(t, "")
	h.listenerHoldAwaitingForwarding()
	github := newAppJWTGitHub(t)
	backfill := h.dispatchClient(github.url, h.currentAppHolds(nil).read)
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

// B2: Dispatch holds the App for the wait the listener's sweep read at the refusal, no longer than
// GitHub's wait as GitHub's clock reads it, its stated end less its Date and a second (redeliver's
// appLimitWait), less the time since the listener's sweep met the limit, from when it records the
// limit on the database's clock, as main's Dispatch recorded the wait at the refusal. So no offset
// between GitHub's clock, the database's and the listener's moves the hold, however late the
// forward or the carry. The named limit (B2): on a correct listener's clock the hold ends never
// before GitHub's end, and at most githubapp.LimitRecordTimeout (5 s) before main's end, while
// GitHub accepts calls: 0 refused App-JWT requests an hour. Here GitHub asks for 120 s, and the row
// of the App's GitHub rate limit must end 120 s after the limit was met, with no margin: no earlier
// than 120 s after the sweep began, and no later than 120 s after the limit reached Dispatch (plus
// the carry's probe, 2 s). That holds with GitHub's Date 30 s behind or ahead of the database's
// clock, and with the listener's clock 210 s behind or 30 s ahead. For a refusal the sweep met 90 s
// before Dispatch learns of it, a listener's clock that moves 90 s on before it forwards holds 90 s
// less; a limit written to the bucket 90 s before a carry in a process that had not read it holds
// the whole 120 s from the carry, since the stream's stamp alone gives no lower bound on the
// limit's age on one clock (the late limit F1b, redeliver.CarriedAppHold.Wait). Each is checked by
// the forward and by the carry while Dispatch's hold service is down, and a Dispatch App call made
// then must be held and send nothing. Fails in the rows with GitHub's Date off with the control
// that holds until GitHub's stated end on the database's clock, as fb14 did
// (controls/fb17/fb15-3-absolute-end.patch); in the rows with the listener's clock off, with the
// control that holds until the sweep's Until (controls/fb17/fb10-10-sweep-clock-end.patch); and in
// every row, with the control that ends the hold 5 s early (controls/fb17/fb17-q1-early.patch).
func TestDispatchHoldsTheAppForTheListenersWaitWhateverTheClocks(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"forward", "carry"} {
		for _, row := range []struct {
			name       string
			dateOffset time.Duration
			skew       time.Duration
			metAgo     time.Duration
		}{
			{"database 30 s ahead of GitHub", -30 * time.Second, 0, 0},
			{"database 30 s behind GitHub", 30 * time.Second, 0, 0},
			{"listener 210 s behind", 0, -210 * time.Second, 0},
			{"listener 30 s ahead", 0, 30 * time.Second, 0},
			{"met 90 s before Dispatch learns of it", -90 * time.Second, -90 * time.Second, 90 * time.Second},
		} {
			t.Run(path+"/"+row.name, func(t *testing.T) {
				t.Parallel()
				checkStatedEnd(t, path == "carry", row.dateOffset, row.skew, row.metAgo)
			})
		}
	}
}

// checkStatedEnd has the listener's sweep meet GitHub's 120 s secondary limit under a Date
// dateOffset from now, with the listener's clock skew from now, and checks that Dispatch holds the
// App for 120 s from when the sweep met it, by the forward or, where carry is true, by the carry;
// the forward's less metAgo, by which the listener's clock moves on before its next pass forwards
// the limit. The carry, in a process that had not read the limit, takes no age from the stream's
// stamp metAgo older (F1b).
func checkStatedEnd(t *testing.T, carry bool, dateOffset, skew, metAgo time.Duration) {
	t.Helper()
	ctx := t.Context()
	h := newHandoff(t, "")
	authority := redeliveryAuthority{hook: h.hook, limits: h.limits}
	var down atomic.Bool
	down.Store(carry || metAgo > 0)
	stop, err := bus.ServeDispatchRedelivery(ctx, connectSettingsBus(t, h.natsURL), func(ctx context.Context, request bus.DispatchRedeliveryRequest) (bus.DispatchRedeliveryAnswer, error) {
		switch {
		case request.Operation != bus.RedeliveryHold:
			return bus.DispatchRedeliveryAnswer{}, nil
		case down.Load():
			return bus.DispatchRedeliveryAnswer{}, errors.New("Dispatch's hold service is down")
		}
		return authority.handle(ctx, request)
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	h.listener.Dispatch = connectSettingsBus(t, h.natsURL)
	date := time.Now().UTC().Truncate(time.Second).Add(dateOffset)
	h.clock.Set(time.Now().Add(skew))
	before := time.Now()
	h.webhook.Limit(http.MethodGet, http.StatusTooManyRequests, http.Header{"Retry-After": {"120"}, "Date": {date.Format(http.TimeFormat)}})
	report, listings, _ := h.sweep()
	h.webhook.Limit(http.MethodGet, 0, nil)
	after := time.Now()
	if report.RateLimitedUntil.IsZero() || listings != 1 {
		t.Fatalf("UNKNOWN: the sweep returned %+v after %d GETs, want one limited GET", report, listings)
	}
	switch {
	case carry:
		if owed := h.owedAppLimits(); len(owed) != 1 {
			t.Fatalf("UNKNOWN: the bucket owes Dispatch the App limits %v, want the one GitHub answered", owed)
		}
		if metAgo > 0 {
			h.ageOwedLimit(githubrate.CauseSecondaryLimit, metAgo)
		}
		h.carryOnce()
		// The carry measures the limit's age to its probe of the NATS server's clock, whose write
		// and read take up to 2 s (redeliver's bucketClockProbeBound).
		after = time.Now().Add(2 * time.Second)
	case metAgo > 0:
		// The listener's clock moves metAgo on, and its next pass forwards what is left of the
		// wait, from when Dispatch records it.
		h.clock.Advance(metAgo)
		down.Store(false)
		before = time.Now()
		if _, err := h.listener.Sweep(context.Background()); err != nil {
			t.Logf("the next sweep: %v", err)
		}
		after = time.Now()
		if owed := h.owedAppLimits(); len(owed) != 0 {
			t.Fatalf("UNKNOWN: the bucket still owes Dispatch %v after the next pass's forward", owed)
		}
	}
	var until time.Time
	if err := h.pool.QueryRow(ctx, `select until from github_rate_limits where scope = $1`, githubapp.AppScope).Scan(&until); err != nil {
		t.Fatalf("read the App's row of the GitHub rate limits: %v", err)
	}
	// The database keeps microseconds, so the earliest end allows for that rounding. A carry in a
	// process that had not read the limit before takes an age no longer than the time since its own
	// read, so the stream's older stamp moves nothing (F1b).
	wait := 120*time.Second - metAgo
	if carry {
		wait = 120 * time.Second
	}
	earliest, latest := before.Add(wait-time.Millisecond), after.Add(wait)
	if until.Before(earliest) || until.After(latest) {
		t.Errorf("Dispatch holds the App until %s, want the listener's 120 s wait, less the %s since the sweep met it by the forward, from then: between %s and %s",
			until.Format(time.RFC3339Nano), metAgo, earliest.Format(time.RFC3339Nano), latest.Format(time.RFC3339Nano))
	}
	github := newAppJWTGitHub(t)
	holds := h.currentAppHolds(func(limitstate.Limit) {}).read
	var held *githubapp.RateLimitError
	if _, err := h.dispatchClient(github.url, holds).Installed(ctx, "acme", "widgets"); !errors.As(err, &held) || !held.Held || github.requests.Load() != 0 {
		t.Errorf("Dispatch's App call answered %v after %d requests, want the listener's limit held and none", err, github.requests.Load())
	}
}

// ageOwedLimit makes the App limit of cause that the bucket's hold owes Dispatch d older, as if
// the listener's sweep had written it d before it did: it writes the moment of that write
// (dispatch_written) d before the moment the stream's leader stored the revision that put it there.
func (h *handoff) ageOwedLimit(cause githubrate.Cause, d time.Duration) {
	h.t.Helper()
	key := redeliver.HoldKey(h.hook)
	entry, err := h.state.Get(key)
	if err != nil {
		h.t.Fatalf("UNKNOWN: read the bucket's %s: %v", key, err)
	}
	var stored map[string]json.RawMessage
	if err := json.Unmarshal(entry.Value(), &stored); err != nil {
		h.t.Fatalf("UNKNOWN: decode the bucket's %s (%q): %v", key, entry.Value(), err)
	}
	written := map[githubrate.Cause]time.Time{}
	if raw, ok := stored["dispatch_written"]; ok {
		if err := json.Unmarshal(raw, &written); err != nil {
			h.t.Fatalf("UNKNOWN: decode the write moments in the bucket's %s (%s): %v", key, raw, err)
		}
	}
	if written[cause].IsZero() {
		written[cause] = entry.Created()
	}
	written[cause] = written[cause].Add(-d)
	raw, err := json.Marshal(written)
	if err != nil {
		h.t.Fatal(err)
	}
	stored["dispatch_written"] = raw
	value, err := json.Marshal(stored)
	if err != nil {
		h.t.Fatal(err)
	}
	if _, err := h.state.Update(key, value, entry.Revision()); err != nil {
		h.t.Fatalf("UNKNOWN: write the bucket's %s with the limit %s older: %v", key, d, err)
	}
}

// Main wrote a limit GitHub stated no end for (no Date, and a wait in seconds) once, at the refusal:
// now() plus GitHub's wait, on the database's clock. Here such a limit can reach Dispatch's rate
// limits several times: each Dispatch process carries it while the bucket still owes it, and a
// process that cannot report it (report nil: ci_backfill.go and redeliver_webhooks.go) leaves it
// owed for the server. The end must be computed once, at the first record, and every later record
// must hold until that end, not until its own now() plus the wait, which would hold an App call past
// main's end where main sent it. Here GitHub asks for 120 s with no Date, process A, which cannot
// report, carries the limit first, and the server's carry records it again 2 s later and clears it,
// reading the limit 2 s younger, as a write moment stamped on another leader's clock can read:
// the row must end where A's record put it. Fails at 0e25112f, whose server carry moved the end 2 s
// later, and with the control that drops the end kept in the bucket
// (controls/fb17/fb10-16-recorded-once.patch), whose server carry records its own end 2 s later.
func TestALimitWithNoStatedEndEndsWhereItsFirstRecordPutIt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := newHandoff(t, "")
	// A nil Date stops the server writing its own.
	h.listenerLimitAwaitingForwardingWith(http.Header{"Retry-After": {"120"}, "Date": nil})
	processA := h.currentAppHolds(nil)
	var held *githubapp.RateLimitError
	if _, err := processA.read(ctx); !errors.As(err, &held) || !held.Held {
		t.Fatalf("UNKNOWN: process A's App holds answered %v, want the listener's limit held", err)
	}
	if owed := h.owedAppLimits(); len(owed) != 1 {
		t.Fatalf("UNKNOWN: the bucket owes Dispatch the App limits %v after process A's carry, want the one it left owed", owed)
	}
	var first time.Time
	if err := h.pool.QueryRow(ctx, `select until from github_rate_limits where scope = $1`, githubapp.AppScope).Scan(&first); err != nil {
		t.Fatalf("UNKNOWN: read the App's row after process A's carry: %v", err)
	}
	time.Sleep(2 * time.Second)
	h.ageOwedLimit(githubrate.CauseSecondaryLimit, -2*time.Second)
	h.carryOnce()
	if owed := h.owedAppLimits(); len(owed) != 0 {
		t.Fatalf("UNKNOWN: the bucket still owes Dispatch %v after the server's carry", owed)
	}
	var second time.Time
	if err := h.pool.QueryRow(ctx, `select until from github_rate_limits where scope = $1`, githubapp.AppScope).Scan(&second); err != nil {
		t.Fatalf("read the App's row after the server's carry: %v", err)
	}
	if !second.Equal(first) {
		t.Errorf("the server's carry moved the App's hold from %s to %s, want the end process A's first record put",
			first.Format(time.RFC3339Nano), second.Format(time.RFC3339Nano))
	}
}

// A1: the App holds take a refusal as GitHub's answer comes (githubapp.AppAdmission.Refused), so
// every App call of the process holds at once, while the refusal's record in the rate limits is
// still under way; main's Dispatch, which ran the sweep, held its other calls from the record,
// which it wrote before the refusal returned. Here the bucket can be read, so App calls go
// together; GitHub refuses the first client's call with its ten-minute secondary limit, and the
// record of that limit in the rate limits waits until the test ends it and then fails. A second
// client's App call, made while the record waits, must be held and send nothing: 1 request. Fails
// with the control that hands the App holds the refusal only after its record
// (controls/fb10/fb10-7-refused-after-record.patch).
func TestARefusalHoldsTheProcessAsGitHubAnswersWhileItsRecordIsUnderWay(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := newHandoff(t, "")
	holds := h.currentAppHolds(func(limitstate.Limit) {})
	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		writeSecondaryLimit(w)
	}))
	t.Cleanup(server.Close)
	records := &blockedRecords{Store: h.limits, entered: make(chan struct{}, 1), release: make(chan struct{})}
	release := sync.OnceFunc(func() { close(records.release) })
	t.Cleanup(release)
	first := newAppClient(t, server.URL, records, holds.read)
	second := newAppClient(t, server.URL, h.limits, holds.read)
	ended := make(chan error, 1)
	go func() {
		_, err := first.Installed(ctx, "acme", "widgets")
		ended <- err
	}()
	testwait.Receive(t, "the first App call's refusal to reach its record in the rate limits", records.entered)
	var held *githubapp.RateLimitError
	if _, err := second.Installed(ctx, "acme", "widgets"); !errors.As(err, &held) || !held.Held || requests.Load() != 1 {
		t.Fatalf("the second client's App call answered %v after GitHub got %d requests, want the refusal held and 1 request", err, requests.Load())
	}
	release()
	var refused *githubapp.RateLimitError
	if err := testwait.Receive(t, "the first App call to end", ended); !errors.As(err, &refused) || refused.Held {
		t.Errorf("the first App call answered %v, want GitHub's refusal", err)
	}
}

// blockedRecords is the rate limits whose every record of a limit waits until release closes, as a
// slow write does, and then fails and writes nothing; entered gets a signal as each record begins.
type blockedRecords struct {
	*ratelimit.Store
	entered chan struct{}
	release chan struct{}
}

func (l *blockedRecords) Record(context.Context, string, time.Duration, githubrate.Cause) (limitstate.Limit, error) {
	return l.blocked()
}

func (l *blockedRecords) RecordRESTPrimary(context.Context, string, time.Duration, githubrate.Cause) (limitstate.Limit, error) {
	return l.blocked()
}

func (l *blockedRecords) blocked() (limitstate.Limit, error) {
	select {
	case l.entered <- struct{}{}:
	default:
	}
	<-l.release
	return limitstate.Limit{}, errors.New("the rate limits refused the write")
}

// A1: an App call's slot is freed only for that call. The client frees a call's slot as GitHub
// answers its last trip, at its bound (the call's deadline and githubapp.LimitRecordTimeout), and
// again as the call ends (appSlot), so a release can come after a later call took the slot; it must
// free nothing then, or a third call would go out beside the second while the bucket cannot be
// read. Here call A takes the slot and its bound frees it, call B takes it, and A then ends and
// releases again: call C must still wait for B (its caller's half-second end answers
// githubapp.ErrAppCallNotAdmitted), and take the slot once B releases it.
// Fails with the control that frees the slot whichever call releases it
// (controls/fb10/fb10-9-no-generation.patch).
func TestALateReleaseOfAnAppCallsSlotFreesNoSlotALaterCallTook(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	holds := newBucketAppHolds(func(context.Context) (bus.KeyValue, error) { return bus.KeyValue{}, errNATSNotConnected },
		ratelimit.New(storetest.Open(t).Pool), "", nil)
	a, err := holds.read(ctx)
	if err != nil || a.Release == nil {
		t.Fatalf("UNKNOWN: call A was admitted with %+v, %v, want the slot", a, err)
	}
	a.Release()
	b, err := holds.read(ctx)
	if err != nil || b.Release == nil {
		t.Fatalf("UNKNOWN: call B was admitted with %+v, %v, want the slot A's bound freed", b, err)
	}
	a.Release()
	short, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	if c, err := holds.read(short); !errors.Is(err, githubapp.ErrAppCallNotAdmitted) {
		if c.Release != nil {
			c.Release()
		}
		t.Fatalf("call C was admitted with %v while call B held the slot, want githubapp.ErrAppCallNotAdmitted: A's late release freed B's slot", err)
	}
	b.Release()
	c, err := holds.read(ctx)
	if err != nil || c.Release == nil {
		t.Fatalf("call C was admitted with %+v, %v after B released the slot, want the slot", c, err)
	}
	c.Release()
}

// fb12 F2a: a Dispatch process holds a carried App limit in its memory until the database's end,
// not until the limit's end read on its own clock; main's Dispatch held its App calls only by the
// row in the rate limits, on the database's clock. Here GitHub gives the listener's sweep a
// ten-second secondary limit with its Date, whose forward Dispatch refuses, so it waits in the
// bucket, and the process's clock is 30 s behind the database's and GitHub's. The process carries
// the limit and is held; once the App's row in the rate limits has ended, the process must admit an
// App call with no hold. Fails at bc018dd4, which compared the limit's end with the process's clock
// and held 30 s longer, and with the control that holds a dated limit until GitHub's stated end
// read on the process's clock, also after its record (controls/fb17/fb15-4-process-clock-end.patch).
func TestACarriedLimitEndsInTheProcessAtTheDatabasesEndWhenTheProcessClockIsBehind(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := newHandoff(t, "")
	h.listenerLimitAwaitingForwarding("10")
	process := newProcessAppHolds(connectSettingsBus(t, h.natsURL), h.limits, h.hook, func(limitstate.Limit) {})
	process.now = func() time.Time { return time.Now().Add(-30 * time.Second) }
	process.watch(ctx)
	awaitCurrent(t, process)
	var held *githubapp.RateLimitError
	if _, err := process.read(ctx); !errors.As(err, &held) || !held.Held {
		t.Fatalf("UNKNOWN: the process's App holds answered %v, want the listener's limit held", err)
	}
	if held.Wait > 15*time.Second {
		t.Errorf("the process holds the listener's ten-second limit for %s, want at most its end on the database's clock", held.Wait)
	}
	testwait.Until(t, "the App's row in the rate limits to end", func() (bool, bool) {
		_, found, err := h.limits.InForce(ctx, githubapp.AppScope)
		return found, err == nil && !found
	})
	if admitted, err := process.read(ctx); err != nil || admitted.Release != nil {
		t.Fatalf("an App call after the App's row in the rate limits ended was answered %v (slot taken: %t), want it admitted with no hold and no slot, as main's call went out",
			err, admitted.Release != nil)
	}
}

// fb12 F3 (A1): while the bucket cannot be read, a refusal holds the process for GitHub's wait as
// GitHub's clock reads it, its stated end less its Date plus a second, from GitHub's answer, so a
// process whose clock is ahead of GitHub's is refused at most once per wait GitHub states. Here the
// process's clock is 30 s ahead, and GitHub refuses App calls with its primary limit until a reset
// 4 to 5 s away, with its Date; the process's clock reads that reset as past (a wait of 0). A second
// App call must be held, and GitHub must get 1 request; the hold must end within 2.5 s of GitHub's
// reset, and a call past it must go out: 2 requests. Fails at bc018dd4, which held the process for
// the wait on the process's clock (0), so the second call was refused too, and with the control that
// holds for that wait again (controls/fb12/fb12-2-blind-wait.patch).
func TestABlindRefusalHoldsForGitHubsWaitWhenTheProcessClockIsAhead(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	limits := ratelimit.New(storetest.Open(t).Pool)
	reset := time.Now().Add(4 * time.Second).Truncate(time.Second).Add(time.Second)
	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		if now := time.Now(); now.Before(reset) {
			w.Header().Set("Date", now.UTC().Format(http.TimeFormat))
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"API rate limit exceeded for app ID 1."}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(installationAnswer))
	}))
	t.Cleanup(server.Close)
	holds := newBucketAppHolds(func(context.Context) (bus.KeyValue, error) { return bus.KeyValue{}, errNATSNotConnected }, limits, "", nil)
	ahead := githubapptest.WithRateLimitClock(clocktest.WithNow(clock.Real(), func() time.Time { return time.Now().Add(30 * time.Second) }))
	var limited *githubapp.RateLimitError
	if _, err := newUnreadableAppClient(t, server.URL, limits, holds.read, ahead).Installed(ctx, "acme", "widgets"); !errors.As(err, &limited) || limited.Held || requests.Load() != 1 {
		t.Fatalf("UNKNOWN: the first App call answered %v after GitHub got %d requests, want GitHub's primary limit and 1 request", err, requests.Load())
	}
	if limited.Wait != 0 {
		t.Fatalf("UNKNOWN: the first App call's limit waits %s on the process's clock, want 0: a clock 30 s ahead reads GitHub's reset as past", limited.Wait)
	}
	var held *githubapp.RateLimitError
	if _, err := newUnreadableAppClient(t, server.URL, limits, holds.read, ahead).Installed(ctx, "acme", "widgets"); !errors.As(err, &held) || !held.Held || requests.Load() != 1 {
		t.Fatalf("a second App call before GitHub's reset answered %v after GitHub got %d requests, want it held and 1 request", err, requests.Load())
	}
	if left := time.Until(reset); held.Wait > left+2500*time.Millisecond {
		t.Errorf("the process holds for %s, %s before GitHub's reset, want at most 2.5 s past the reset", held.Wait, left)
	}
	time.Sleep(held.Wait + 100*time.Millisecond)
	if _, err := newUnreadableAppClient(t, server.URL, limits, holds.read, ahead).Installed(ctx, "acme", "widgets"); err != nil || requests.Load() != 2 {
		t.Fatalf("an App call past the process's hold answered %v after GitHub got %d requests, want the installation and 2 requests", err, requests.Load())
	}
}

// fb20 High 1 (fb17 Q2): while the watch of the hold is current, the first App call GitHub refuses
// holds its process for GitHub's wait as GitHub's clock reads it, where the answer has GitHub's
// Date, as a blind refusal does, so a process whose clock is ahead of GitHub's sends no App call
// before GitHub's end, as main, which recorded the refusal and held the next call, sent none. Here
// the process's client reads time 30 s ahead, GitHub refuses App calls with its primary limit until
// a reset 4 to 5 s away, with its Date, every record of the refusal in the rate limits fails, and
// the client reads the wait as 0. A second App call of the process must be held: 1 request. Fails
// with the control that holds for the wait on the process's clock
// (controls/wait/fb20-h1-current-wait.patch): the second call goes out, 2 requests.
func TestARefusalWhileTheWatchIsCurrentHoldsForGitHubsWaitWhenTheProcessClockIsAhead(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	limits := ratelimit.New(storetest.Open(t).Pool)
	reset := time.Now().Add(4 * time.Second).Truncate(time.Second).Add(time.Second)
	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		if now := time.Now(); now.Before(reset) {
			w.Header().Set("Date", now.UTC().Format(http.TimeFormat))
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"API rate limit exceeded for app ID 1."}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(installationAnswer))
	}))
	t.Cleanup(server.Close)
	holds := newBucketAppHolds(func(context.Context) (bus.KeyValue, error) { return bus.KeyValue{}, errNATSNotConnected }, limits, "", nil)
	// A beat that confirmed the watch a moment ago, with no watch that could end it.
	holds.view.Lock()
	holds.confirmed = time.Now()
	holds.view.Unlock()
	ahead := githubapptest.WithRateLimitClock(clocktest.WithNow(clock.Real(), func() time.Time { return time.Now().Add(30 * time.Second) }))
	first := newAppClient(t, server.URL, slowRecords{Store: limits, fail: true}, holds.read, ahead)
	var limited *githubapp.RateLimitError
	if _, err := first.Installed(ctx, "acme", "widgets"); !errors.As(err, &limited) || limited.Held || requests.Load() != 1 {
		t.Fatalf("UNKNOWN: the first App call answered %v after GitHub got %d requests, want GitHub's primary limit and 1 request", err, requests.Load())
	}
	if limited.Wait != 0 {
		t.Fatalf("UNKNOWN: the first App call's limit waits %s on the process's clock, want 0: a clock 30 s ahead reads GitHub's reset as past", limited.Wait)
	}
	if _, found, err := limits.InForce(ctx, githubapp.AppScope); err != nil || found {
		t.Fatalf("UNKNOWN: the App's ledger holds a limit (%t, %v), want none: its record failed", found, err)
	}
	var held *githubapp.RateLimitError
	if _, err := newAppClient(t, server.URL, limits, holds.read, ahead).Installed(ctx, "acme", "widgets"); !errors.As(err, &held) || !held.Held || requests.Load() != 1 {
		t.Fatalf("a second App call before GitHub's reset answered %v after GitHub got %d requests, want it held and 1 request", err, requests.Load())
	}
	if left := time.Until(reset); held.Wait > left+2500*time.Millisecond {
		t.Errorf("the process holds for %s, %s before GitHub's reset, want at most 2.5 s past the reset", held.Wait, left)
	}
}

// fb12 F4a (A1): while the bucket cannot be read, an App call frees the process's slot as GitHub
// answers it, after the App holds take a refusal in the answer and before the client records it in
// the rate limits, so the call queued behind it waits only for GitHub's answer, as the named limit
// states. Here GitHub keeps the first call's answer until the test lets it go, and then refuses it
// with a 429 that asks for no wait and carries no Date, so it holds nothing; the record of that
// refusal waits until the test ends it. A second App call, which began to wait for the slot while
// the first was in flight, and whose caller ends a second after GitHub's answer, must go out and
// get the installation: 2 requests. Fails at bc018dd4, whose slot stayed taken through the record
// (up to githubapp.LimitRecordTimeout), so the second call's caller ended first with
// githubapp.ErrAppCallNotAdmitted, and with the control that frees the slot only as the call ends
// (controls/fb12/fb12-3-slot-through-record.patch).
func TestAQueuedAppCallGoesOnceGitHubAnswersTheCallAheadWhileItsRecordIsUnderWay(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	limits := ratelimit.New(storetest.Open(t).Pool)
	var requests atomic.Int64
	arrived := make(chan struct{}, 1)
	answer := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 1 {
			arrived <- struct{}{}
			select {
			case <-answer:
			case <-r.Context().Done():
				return
			}
			// A nil Date stops the server writing its own.
			w.Header()["Date"] = nil
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(installationAnswer))
	}))
	t.Cleanup(server.Close)
	holds := newBucketAppHolds(func(context.Context) (bus.KeyValue, error) { return bus.KeyValue{}, errNATSNotConnected }, limits, "", nil)
	queued := make(chan struct{}, 2)
	holds.queued = func() {
		select {
		case queued <- struct{}{}:
		default:
		}
	}
	records := &blockedRecords{Store: limits, entered: make(chan struct{}, 1), release: make(chan struct{})}
	release := sync.OnceFunc(func() { close(records.release) })
	t.Cleanup(release)
	first := newAppClient(t, server.URL, records, holds.read)
	second := newAppClient(t, server.URL, limits, holds.read)
	firstEnded := make(chan error, 1)
	go func() {
		_, err := first.Installed(ctx, "acme", "widgets")
		firstEnded <- err
	}()
	testwait.Receive(t, "the first App call to ask for the slot", queued)
	testwait.Receive(t, "the first App call to reach GitHub", arrived)
	caller, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	secondEnded := make(chan error, 1)
	go func() {
		_, err := second.Installed(caller, "acme", "widgets")
		secondEnded <- err
	}()
	testwait.Receive(t, "the second App call to wait for the slot", queued)
	close(answer)
	testwait.Receive(t, "the first App call's refusal to reach its record in the rate limits", records.entered)
	ends := time.AfterFunc(time.Second, func() {
		cancel(errors.New("the second App call's caller ended a second after GitHub answered the first call"))
	})
	defer ends.Stop()
	if err := testwait.Receive(t, "the second App call to end", secondEnded); err != nil || requests.Load() != 2 {
		t.Fatalf("the second App call answered %v after GitHub got %d requests, want the installation and 2 requests: it waited past GitHub's answer to the first call",
			err, requests.Load())
	}
	release()
	var refused *githubapp.RateLimitError
	if err := testwait.Receive(t, "the first App call to end", firstEnded); !errors.As(err, &refused) || refused.Held {
		t.Errorf("the first App call answered %v, want GitHub's refusal", err)
	}
}

// fb13 F1: main's Dispatch ran the sweep and recorded a limit GitHub stated no end for (no Date,
// and a wait in seconds) at the refusal, for GitHub's wait from then on the database's clock. Here
// the limit waits in the bucket, and a carry made long after the refusal holds for the wait less
// the limit's age, a lower bound: the shorter of the time from the write that put the limit in the
// bucket to a probe write of the carry, both on the NATS server's clock, and the time from the
// process's first read of the limit to the probe's answer (redeliver.CarriedAppHold.Wait). The
// named limit (F1): a no-Date App limit ends at most the probe's round trip plus the sweep's write
// latency and the first read's lag after main's end, and never before GitHub's end. Here GitHub asks
// the listener's sweep for 20 s with no Date while Dispatch's hold service is down, the server's
// process reads the limit right after the write (sightOwedLimits), as its watch does, and the
// server's carry comes 8 s later: the App's row must end 20 s after the refusal's write, within
// the probe's 2 s (redeliver's bucketClockProbeBound), not 20 s after the carry. Fails at 25fe88c2,
// whose carry held for the whole wait from its own record, and with the control that drops the age
// (controls/fb17/fb13-1-age-from-carry.patch).
func TestACarryLongAfterANoDateRefusalEndsAtTheRefusalsWritePlusItsWait(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := newHandoff(t, "")
	before := time.Now()
	// A nil Date stops the server writing its own.
	h.listenerLimitAwaitingForwardingWith(http.Header{"Retry-After": {"20"}, "Date": nil})
	h.sightOwedLimits()
	after := time.Now()
	time.Sleep(8 * time.Second)
	h.carryOnce()
	if owed := h.owedAppLimits(); len(owed) != 0 {
		t.Fatalf("UNKNOWN: the bucket still owes Dispatch %v after the server's carry", owed)
	}
	var until time.Time
	if err := h.pool.QueryRow(ctx, `select until from github_rate_limits where scope = $1`, githubapp.AppScope).Scan(&until); err != nil {
		t.Fatalf("read the App's row of the GitHub rate limits: %v", err)
	}
	// The database keeps microseconds, so the earliest end allows for that rounding.
	earliest, latest := before.Add(20*time.Second-time.Millisecond), after.Add(20*time.Second+2*time.Second)
	if until.Before(earliest) || until.After(latest) {
		t.Errorf("Dispatch holds the App until %s, want the refusal's 20 s from its write, between %s and %s, not 20 s from the carry %s after it",
			until.Format(time.RFC3339Nano), earliest.Format(time.RFC3339Nano), latest.Format(time.RFC3339Nano), 8*time.Second)
	}
}

// fb13 F4b (A1): an App call reads only what its process keeps, with no read of NATS on the call
// path; while the process's watch of the hold is not current, the call goes out blind, one at a
// time, and does not wait on NATS. Here the process reaches NATS through a proxy, its watch is
// current, and then the proxy freezes, so NATS answers nothing while the connection stays up. Once
// the watch is not current (no beat confirmation within holdWatchCurrent), an App call must take
// the process's slot and reach GitHub within a second, under githubapp.AppHoldsTimeout (2 s), which
// bounds one read of NATS. Fails with the control that reads NATS on the call path
// (controls/fb17/fb13-2-nats-read-on-call-path.patch).
func TestAStalledWatchSendsTheAppCallBlindAndDoesNotWaitOnNATS(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := newHandoff(t, "")
	proxy := testnats.StartProxy(t, h.natsURL)
	holds := newProcessAppHolds(connectSettingsBus(t, proxy.URL()), h.limits, h.hook, func(limitstate.Limit) {})
	var queued atomic.Int64
	holds.queued = func() { queued.Add(1) }
	holds.watch(ctx)
	awaitCurrent(t, holds)
	proxy.Freeze()
	t.Cleanup(proxy.Restore)
	testwait.Until(t, "the watch to stop being current while NATS answers nothing", func() (struct{}, bool) {
		return struct{}{}, !holds.current()
	})
	github := newAppJWTGitHub(t)
	began := time.Now()
	_, err := h.dispatchClient(github.url, holds.read).Installed(ctx, "acme", "widgets")
	took := time.Since(began)
	if err != nil || queued.Load() == 0 || github.requests.Load() != 1 || took >= time.Second {
		t.Fatalf("Dispatch's App call answered %v after %s, with %d waits for the slot and %d requests; want GitHub's answer within a second, blind: the slot and 1 request",
			err, took, queued.Load(), github.requests.Load())
	}
}

// fb13 F4b: a limit the listener's sweep writes to the bucket while Dispatch's hold service is down
// reaches a Dispatch process's App calls through its watch of the hold, which carries it into the
// ends the process keeps. Here the process's watch is current over an empty bucket; then the sweep
// meets GitHub's ten-minute secondary limit. The watch applies a revision only once it has carried
// what the revision owes (listenerAppHolds.apply), so once it has applied the sweep's revision, the
// process's App holds must hold the limit at once, and Dispatch's App call must send GitHub
// nothing. The test waits only for the watch to apply the revision, which it does with or without
// a carry, and then checks the App holds once: a missing hold fails an assertion, not a wait. Fails
// with the control whose watch carries nothing (controls/fb17/fb13-3-watch-carries-nothing.patch).
func TestALimitWrittenToTheBucketReachesADispatchCallThroughTheWatch(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := newHandoff(t, "")
	holds := h.currentAppHolds(func(limitstate.Limit) {})
	h.listenerLimitMetWith(http.Header{"Retry-After": {"600"}})
	entry, err := h.state.Get(redeliver.HoldKey(h.hook))
	if err != nil {
		t.Fatalf("UNKNOWN: read the hold the listener's sweep wrote: %v", err)
	}
	written := entry.Revision()
	testwait.Until(t, "the process's watch to apply the revision of the hold the sweep wrote", func() (uint64, bool) {
		holds.view.Lock()
		defer holds.view.Unlock()
		return holds.applied, holds.applied >= written
	})
	if held := holds.held(); held == nil {
		t.Fatalf("the process's watch applied revision %d of the hold, which owes GitHub's ten-minute limit, and its App holds hold nothing", written)
	}
	github := newAppJWTGitHub(t)
	var held *githubapp.RateLimitError
	if _, err := h.dispatchClient(github.url, holds.read).Installed(ctx, "acme", "widgets"); !errors.As(err, &held) || !held.Held || github.requests.Load() != 0 {
		t.Fatalf("Dispatch's App call answered %v after GitHub got %d requests, want the listener's limit held and none", err, github.requests.Load())
	}
}

// fb15 item 1 (F4b): an App call admitted with no slot while the process's watch of the hold was
// current can wait after that, at its read of the rate limits and at its request permit, while the
// process learns a limit or the watch stops being current. The client asks the App holds again
// immediately before the trip goes out (githubapp.AppAdmission.Confirm), from what the process
// keeps, with no read of NATS. Here a beat confirmed the process's watch a moment ago, an App call
// is admitted with no slot, and its request permit waits. In "a limit meanwhile", the App holds
// then take GitHub's ten-minute refusal of another App call of the process; the waiting call must
// be held and send GitHub nothing. In "the watch no longer current", the watch lapses and another
// App call takes the slot; the waiting call must wait for the slot, within 5 s, and reach GitHub
// only once that call frees it: 1 request. Both fail with the control that drops the check before
// the send (controls/fb15/fb15-1-no-confirm.patch), under which the call goes out at once.
func TestAnAppCallAdmittedWhileTheWatchWasCurrentIsCheckedAgainBeforeItGoesOut(t *testing.T) {
	t.Parallel()
	for _, row := range []string{"a limit meanwhile", "the watch no longer current"} {
		t.Run(row, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			limits := ratelimit.New(storetest.Open(t).Pool)
			holds := newBucketAppHolds(func(context.Context) (bus.KeyValue, error) { return bus.KeyValue{}, errNATSNotConnected }, limits, "", nil)
			// A beat that confirmed the watch a moment ago, with no watch that could end it.
			holds.view.Lock()
			holds.confirmed = time.Now()
			holds.view.Unlock()
			github := newAppJWTGitHub(t)
			entered, release := make(chan struct{}, 1), make(chan struct{})
			permitted := githubapp.WithRESTRequestPermit(ctx, func(context.Context, githubapp.RequestAttempt, func() error) (func(bool), *githubrate.Ticket, error) {
				select {
				case entered <- struct{}{}:
				default:
				}
				<-release
				return func(bool) {}, nil, nil
			})
			client := newAppClient(t, github.url, limits, holds.read)
			ended := make(chan error, 1)
			go func() {
				_, err := client.Installed(permitted, "acme", "widgets")
				ended <- err
			}()
			testwait.Receive(t, "the App call, admitted with no slot, to ask its permit", entered)
			if row == "a limit meanwhile" {
				holds.refusedFor(10 * time.Minute)
				close(release)
				err := testwait.Receive(t, "the App call to end", ended)
				var held *githubapp.RateLimitError
				if !errors.As(err, &held) || !held.Held || github.requests.Load() != 0 {
					t.Fatalf("the App call answered %v after GitHub got %d requests, want the limit the process took while it waited held and none",
						err, github.requests.Load())
				}
				return
			}
			holds.lapse()
			other, err := holds.take(ctx, 0, false)
			if err != nil || other.Release == nil {
				t.Fatalf("UNKNOWN: another App call's admission answered %v (slot taken: %t), want the slot", err, other.Release != nil)
			}
			queued := make(chan struct{}, 1)
			holds.queued = func() {
				select {
				case queued <- struct{}{}:
				default:
				}
			}
			close(release)
			select {
			case <-queued:
			case err := <-ended:
				t.Fatalf("the App call answered %v after GitHub got %d requests without waiting for the slot, where the watch was no longer current and another call held the slot",
					err, github.requests.Load())
			case <-time.After(5 * time.Second):
				t.Fatal("the App call neither waited for the slot nor ended within 5 s of its permit")
			}
			if got := github.requests.Load(); got != 0 {
				t.Fatalf("GitHub got %d requests while the other App call held the slot, want none", got)
			}
			other.Release()
			if err := testwait.Receive(t, "the App call to end once the slot was free", ended); err != nil || github.requests.Load() != 1 {
				t.Fatalf("the App call answered %v after GitHub got %d requests, want the installation and 1 request", err, github.requests.Load())
			}
		})
	}
}

// High 2: main's repair permit granted a call its turn and a place of the pass, and main's call
// went out at that turn. An App call of the head admitted with no slot while the watch was current
// must take the slot where the watch lapsed meanwhile, and that wait must come before the permit
// decides, not after it: the permit here is a fake of the CI repair permit's order (awaitTurn,
// then takePlace): its turn comes, it asks held, then checks the pass deadline, then takes a
// place. The watch lapses and another App call holds the slot before the turn comes. While the
// call waits for the slot, the permit must have taken no place; the pass deadline passes before
// the slot is free, so the call must end unsent, with no place taken. Fails with the control that
// drops the check in the permit (controls/fd1/fd1-h2-confirm-after-permit.patch): the permit takes
// a place at once, and the call waits after it.
func TestAnAppCallWaitsForTheSlotBeforeItsRepairPermitTakesAPlace(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	limits := ratelimit.New(storetest.Open(t).Pool)
	holds := newBucketAppHolds(func(context.Context) (bus.KeyValue, error) { return bus.KeyValue{}, errNATSNotConnected }, limits, "", nil)
	holds.view.Lock()
	holds.confirmed = time.Now()
	holds.view.Unlock()
	github := newAppJWTGitHub(t)
	errPassOver := errors.New("the repair pass's deadline has passed")
	var places atomic.Int64
	var passOver atomic.Bool
	entered, turn := make(chan struct{}, 1), make(chan struct{})
	permitted := githubapp.WithRESTRequestPermit(ctx, func(ctx context.Context, _ githubapp.RequestAttempt, held func() error) (func(bool), *githubrate.Ticket, error) {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-turn
		if err := held(); err != nil {
			return nil, nil, err
		}
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		if passOver.Load() {
			return nil, nil, errPassOver
		}
		places.Add(1)
		return func(bool) {}, nil, nil
	})
	client := newAppClient(t, github.url, limits, holds.read)
	ended := make(chan error, 1)
	go func() {
		_, err := client.Installed(permitted, "acme", "widgets")
		ended <- err
	}()
	testwait.Receive(t, "the App call, admitted with no slot, to ask its permit", entered)
	holds.lapse()
	other, err := holds.take(ctx, 0, false)
	if err != nil || other.Release == nil {
		t.Fatalf("UNKNOWN: another App call's admission answered %v (slot taken: %t), want the slot", err, other.Release != nil)
	}
	queued := make(chan struct{}, 1)
	holds.queued = func() {
		select {
		case queued <- struct{}{}:
		default:
		}
	}
	close(turn)
	select {
	case <-queued:
	case err := <-ended:
		t.Fatalf("the App call answered %v after GitHub got %d requests without waiting for the slot", err, github.requests.Load())
	case <-time.After(5 * time.Second):
		t.Fatal("the App call neither waited for the slot nor ended within 5 s of its turn")
	}
	if got := places.Load(); got != 0 {
		t.Fatalf("the repair permit took %d places while the App call waited for the slot, want none before the wait ends", got)
	}
	passOver.Store(true)
	other.Release()
	err = testwait.Receive(t, "the App call to end once the slot was free", ended)
	if err == nil || github.requests.Load() != 0 || places.Load() != 0 {
		t.Fatalf("the App call answered %v after GitHub got %d requests and the permit took %d places, want the pass's end, none and none",
			err, github.requests.Load(), places.Load())
	}
}

// fb15 item 1: a beat that finds a revision of the hold the process has not carried ends the
// watch's currency at once, not when its last confirmation ages past holdWatchCurrent (5 s): the
// ends the process keeps may lack a limit that revision owes. Here a beat confirmed the process's
// watch a moment ago with no revision carried; the listener's sweep has written a limit to the
// hold, and a beat finds its revision. The watch must not be current after that beat. Fails with
// the control that keeps the confirmation (controls/fb15/fb15-2-keep-confirmation.patch).
func TestABeatThatFindsARevisionNotCarriedEndsTheWatchsCurrencyAtOnce(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := newHandoff(t, "")
	holds := newProcessAppHolds(connectSettingsBus(t, h.natsURL), h.limits, h.hook, func(limitstate.Limit) {})
	kv, err := holds.bucket(ctx)
	if err != nil {
		t.Fatalf("UNKNOWN: the process opens the bucket: %v", err)
	}
	h.listenerHoldAwaitingForwarding()
	holds.view.Lock()
	holds.confirmed = time.Now()
	holds.view.Unlock()
	if !holds.current() {
		t.Fatal("UNKNOWN: the watch is not current a moment after a beat confirmed it")
	}
	if confirmed, err := holds.beat(ctx, kv, redeliver.HoldKey(h.hook)); confirmed || err != nil {
		t.Fatalf("UNKNOWN: the beat answered %t, %v, want no confirmation of a revision the process has not carried", confirmed, err)
	}
	if holds.current() {
		t.Fatal("the watch is current after a beat found a revision of the hold that the process has not carried, whose limit its ends lack")
	}
}

// fb15 item 2: a Dispatch process holds a carried App limit for its wait, on its monotonic clock
// from when the carry measured it, not until an end read on its wall clock. Here the listener's
// sweep meets GitHub's ten-minute secondary limit with its Date while Dispatch's hold service is
// down. Process A, whose wall clock is 30 s ahead of GitHub's and the database's, carries it while
// the database refuses every write of the rate limits, so A holds it in its memory alone; then the
// database takes writes again, and the server's carry records the limit and clears it from the
// bucket. A must hold its App calls for at least the listener's 600 s less the time since the
// refusal (3 s of slack), not 30 s less, and the App's row in the rate limits must end 600 s after
// the refusal or later. Fails with the control that holds a dated limit until GitHub's stated end
// read on the reader's clock, as fb14 did (controls/fb17/fb15-3-absolute-end.patch).
func TestACarriedAppLimitHoldsItsWaitInAProcessWhoseRecordFailedWhateverItsClock(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := newHandoff(t, "")
	before := time.Now()
	h.listenerHoldAwaitingForwarding()
	refuseRateLimitWrites(t, h.pool)
	processA := newProcessAppHolds(connectSettingsBus(t, h.natsURL), h.limits, h.hook, func(limitstate.Limit) {})
	processA.now = func() time.Time { return time.Now().Add(30 * time.Second) }
	processA.watch(ctx)
	awaitCurrent(t, processA)
	if _, found, err := h.limits.InForce(ctx, githubapp.AppScope); err != nil || found {
		t.Fatalf("UNKNOWN: the App's ledger holds a limit (%t, %v) though the database refuses its writes", found, err)
	}
	if _, err := h.pool.Exec(ctx, `drop trigger refuse_rate_limit_writes on github_rate_limits`); err != nil {
		t.Fatalf("UNKNOWN: let the database take writes of the rate limits again: %v", err)
	}
	h.carryOnce()
	if owed := h.owedAppLimits(); len(owed) != 0 {
		t.Fatalf("UNKNOWN: the bucket still owes Dispatch %v after the server's carry", owed)
	}
	const wait = 10 * time.Minute
	held := processA.held()
	if left := wait - time.Since(before); held == nil || held.Wait < left-3*time.Second {
		t.Errorf("process A holds its App calls as %+v, want at least GitHub's wait less the time since the refusal, %s, whatever its clock", held, left)
	}
	var until time.Time
	if err := h.pool.QueryRow(ctx, `select until from github_rate_limits where scope = $1`, githubapp.AppScope).Scan(&until); err != nil {
		t.Fatalf("read the App's row of the GitHub rate limits: %v", err)
	}
	if earliest, latest := before.Add(wait-time.Millisecond), time.Now().Add(wait); until.Before(earliest) || until.After(latest) {
		t.Errorf("Dispatch holds the App until %s, want the listener's wait from the refusal, between %s and %s",
			until.Format(time.RFC3339Nano), earliest.Format(time.RFC3339Nano), latest.Format(time.RFC3339Nano))
	}
}

// fb15 item 2: Dispatch records a carried App limit for what is left of its wait when the record
// begins: the wait less the time since the carry measured it (redeliver.CarriedAppHold.Measured),
// so a record that begins late ends no later. Here the listener's sweep meets GitHub's ten-minute
// secondary limit with its Date while Dispatch's hold service is down, and a process's watch
// carries it with a record that begins 4 s after the carry measured the wait. The App's row in the
// rate limits must end 600 s after the refusal's write, within the carry's probe and the watch's
// first read (2 s), not 4 s later. Fails with the control that records the wait as the carry
// measured it (controls/fb15/fb15-5-no-measured.patch).
func TestACarriedLimitsRecordEndsNoLaterForBeginningLate(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := newHandoff(t, "")
	before := time.Now()
	h.listenerHoldAwaitingForwarding()
	after := time.Now()
	process := newProcessAppHolds(connectSettingsBus(t, h.natsURL), h.limits, h.hook, func(limitstate.Limit) {})
	process.recording = func() { time.Sleep(4 * time.Second) }
	process.watch(ctx)
	testwait.Until(t, "the process's carry to record the listener's limit", func() (bool, bool) {
		_, found, err := h.limits.InForce(ctx, githubapp.AppScope)
		return found, err == nil && found
	})
	var until time.Time
	if err := h.pool.QueryRow(ctx, `select until from github_rate_limits where scope = $1`, githubapp.AppScope).Scan(&until); err != nil {
		t.Fatalf("read the App's row of the GitHub rate limits: %v", err)
	}
	const wait = 10 * time.Minute
	// The database keeps microseconds, so the earliest end allows for that rounding.
	if earliest, latest := before.Add(wait-time.Millisecond), after.Add(wait+2*time.Second); until.Before(earliest) || until.After(latest) {
		t.Errorf("Dispatch holds the App until %s, want the listener's wait from the refusal's write, between %s and %s, whenever its record began",
			until.Format(time.RFC3339Nano), earliest.Format(time.RFC3339Nano), latest.Format(time.RFC3339Nano))
	}
}

// fb17 item 2 (F1b): a carry measures a limit's age as a lower bound: the shorter of the time the
// stream's leaders stamped, from the write that put the limit in the bucket to the carry's probe,
// and the time from the first read of the limit in the carrier's process (redeliver.Sightings) to
// the probe's answer. The stamps are two servers' clocks where leadership moved, so they alone can
// make the age too long, and the hold end before GitHub's end. Here the carrier's process carries
// the empty hold before the write, as a beat or a carry before it does, and 3 s later the listener's
// sweep writes GitHub's ten-minute limit; the hold is then rewritten to say that the write was 10 s
// older, as a leader whose clock ran 10 s ahead would stamp it, and the carry comes 4 s later. A
// process that first reads the limit at that carry must hand on at least the listener's 600 s less
// 4 s and a second; one that read it right after the write must hand on no more than 600 s less the
// 4 s since. Fails in the first row with the control that measures the age from the stamps alone
// (controls/fb17/fb17-2-stamp-age.patch), under which the carry takes the leader's 14 s; and in the
// second with the control that takes no age (controls/fb17/fb13-1-age-from-carry.patch).
func TestACarrysAgeIsALowerBoundWhateverTheLeadersClock(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		sight bool
	}{
		{"first read at the carry", false},
		{"first read right after the write", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			h := newHandoff(t, "")
			sightings := &redeliver.Sightings{}
			carry := func() []redeliver.CarriedAppHold {
				t.Helper()
				var carried []redeliver.CarriedAppHold
				if err := redeliver.CarryAppHolds(ctx, h.state, h.hook, sightings, func(c redeliver.CarriedAppHold) (time.Time, error) {
					carried = append(carried, c)
					return time.Time{}, nil
				}, false); err != nil {
					t.Fatalf("UNKNOWN: the carry answered %v, want the limits the hold owes", err)
				}
				return carried
			}
			if carried := carry(); len(carried) != 0 {
				t.Fatalf("UNKNOWN: the carry before the write handed on %+v, want nothing", carried)
			}
			time.Sleep(3 * time.Second)
			h.listenerHoldAwaitingForwarding()
			if row.sight {
				if carried := carry(); len(carried) != 1 {
					t.Fatalf("UNKNOWN: the read right after the write handed on %+v, want the listener's one limit", carried)
				}
			}
			h.ageOwedLimit(githubrate.CauseSecondaryLimit, 10*time.Second)
			time.Sleep(4 * time.Second)
			carried := carry()
			if len(carried) != 1 {
				t.Fatalf("UNKNOWN: the carry handed on %+v, want the listener's one limit", carried)
			}
			const wait = 10 * time.Minute
			switch got := carried[0].Wait; {
			case !row.sight && got < wait-4*time.Second-time.Second:
				t.Errorf("a carry with no earlier read of the limit handed on %s, want at least %s less 4 s and a second: the stamps alone gave the age", got, wait)
			case row.sight && got > wait-4*time.Second:
				t.Errorf("a carry 4 s after its process first read the limit handed on %s, want no more than %s less those 4 s", got, wait)
			}
		})
	}
}

// readThen answers the rate limits as the store reads them, and runs then once, after the first
// read of scope and before that read's answer returns.
type readThen struct {
	*ratelimit.Store
	scope string
	once  sync.Once
	then  func()
}

func (l *readThen) Wait(ctx context.Context, scope string) (time.Duration, time.Time, error) {
	wait, recorded, err := l.Store.Wait(ctx, scope)
	if scope == l.scope {
		l.once.Do(l.then)
	}
	return wait, recorded, err
}

// fb17 item 1 (D1): main's Dispatch recorded the listener's App limit in PostgreSQL before the
// refusal returned, so each App call that read the rate limits after that held. Here process B
// carries the limit into the rate limits and clears it from the bucket after process A's App call
// read its App holds and the rate limits, and before the call's trip goes out; A's watch then
// applies the revision that cleared the limit, which owes A nothing, and a beat confirms the watch
// current. A's check before the trip sees that the watch applied a revision since the call read
// the ends (listenerAppHolds.applies) and reads the rate limits once more (ledgerHeld), which hold
// B's record, so A's call must be held and GitHub must get 0 requests. That read sends GitHub
// nothing. Fails with the control that drops the read (controls/fb17/fb17-1-no-generation.patch),
// under which the trip goes out.
func TestAnAppCallReadsTheRateLimitsAgainWhereTheWatchAppliedARevisionSinceItsRead(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := newHandoff(t, "")
	github := newAppJWTGitHub(t)
	report := func(limitstate.Limit) {}
	holdsA := newProcessAppHolds(connectSettingsBus(t, h.natsURL), h.limits, h.hook, report)
	kvA, err := holdsA.bucket(ctx)
	if err != nil {
		t.Fatalf("UNKNOWN: process A opens the bucket: %v", err)
	}
	processB := newProcessAppHolds(connectSettingsBus(t, h.natsURL), h.limits, h.hook, report)
	kvB, err := processB.bucket(ctx)
	if err != nil {
		t.Fatalf("UNKNOWN: process B opens the bucket: %v", err)
	}
	h.listenerHoldAwaitingForwarding()
	key := redeliver.HoldKey(h.hook)
	var steps []string
	limits := &readThen{Store: h.limits, scope: githubapp.AppScope, then: func() {
		if err := processB.carryWith(ctx, kvB); err != nil {
			steps = append(steps, fmt.Sprintf("process B's carry: %v", err))
			return
		}
		entry, err := h.state.Get(key)
		if err != nil {
			steps = append(steps, fmt.Sprintf("the read of the hold B's carry cleared: %v", err))
			return
		}
		holdsA.apply(ctx, kvA, entry.Revision(), len(h.owedAppLimits()) > 0)
		if confirmed, err := holdsA.beat(ctx, kvA, key); !confirmed || err != nil {
			steps = append(steps, fmt.Sprintf("A's beat after the revision: confirmed %t, %v", confirmed, err))
		}
	}}
	var admittedA githubapp.AppAdmission
	read := false
	client := newAppClient(t, github.url, limits, func(ctx context.Context) (githubapp.AppAdmission, error) {
		if !read {
			// A's watch confirmed the bucket a moment ago.
			holdsA.view.Lock()
			holdsA.confirmed = time.Now()
			holdsA.view.Unlock()
		}
		admitted, err := holdsA.read(ctx)
		if !read {
			read, admittedA = true, admitted
		}
		return admitted, err
	})
	_, errA := client.Installed(ctx, "acme", "widgets")
	if len(steps) != 0 || !read || admittedA.Release != nil || admittedA.Confirm == nil {
		t.Fatalf("UNKNOWN: the interleaving failed (%q), or A's call was not admitted with no slot and a check (read %t, slot %t)",
			steps, read, admittedA.Release != nil)
	}
	if owed := h.owedAppLimits(); len(owed) != 0 {
		t.Fatalf("UNKNOWN: the bucket still owes Dispatch %v after process B carried it", owed)
	}
	if !holdsA.current() || holdsA.held() != nil {
		t.Fatalf("UNKNOWN: A's watch is current %t and its ends hold %v, want a current watch whose ends hold nothing", holdsA.current(), holdsA.held())
	}
	var heldA *githubapp.RateLimitError
	if !errors.As(errA, &heldA) || !heldA.Held || github.requests.Load() != 0 {
		t.Fatalf("process A's App call answered %v after GitHub got %d requests, want the limit process B recorded and none", errA, github.requests.Load())
	}
}

// fb17 High 2 (astra, 2027-01-02): a check before a trip that reads the rate limits again
// (ledgerHeld) must also hold the trip for a limit the watch carries while that read is out. Main
// recorded the sweep's refusal before it returned, so a call that began after it held. Here
// process A's App call reads its App holds and the rate limits, which hold nothing, while the
// bucket owes the listener's limit; during the client's read of the rate limits the watch applies
// an unrelated revision, which owes nothing (applies moves). The check before the trip therefore
// reads the rate limits again; that read takes an empty snapshot, and before its answer returns
// the watch carries the bucket's limit into A's ends and applies its revision. The check must hold
// the trip, with the call admitted with no slot (watch current) and with the slot (not current),
// so GitHub gets 0 requests. Fails with the control that answers the read alone
// (controls/confirm/fb17-h2-confirm-read.patch), under which GitHub gets 1.
func TestAnAppCallHoldsForALimitTheWatchCarriesDuringItsConfirmationRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		current bool
	}{
		{"admitted with no slot while the watch is current", true},
		{"admitted with the slot while the watch is not current", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			h := newHandoff(t, "")
			github := newAppJWTGitHub(t)
			holdsA := newProcessAppHolds(connectSettingsBus(t, h.natsURL), h.limits, h.hook, func(limitstate.Limit) {})
			kvA, err := holdsA.bucket(ctx)
			if err != nil {
				t.Fatalf("UNKNOWN: process A opens the bucket: %v", err)
			}
			h.listenerHoldAwaitingForwarding()
			key := redeliver.HoldKey(h.hook)
			var steps []string
			revision := func(what string) uint64 {
				entry, err := h.state.Get(key)
				if err != nil {
					steps = append(steps, fmt.Sprintf("the read of the hold before %s: %v", what, err))
					return 0
				}
				return entry.Revision()
			}
			var carriedDuringRead atomic.Bool
			var once sync.Once
			holdsA.ledgerRead = func() {
				once.Do(func() {
					holdsA.apply(ctx, kvA, revision("the carry"), true)
					carriedDuringRead.Store(holdsA.held() != nil)
				})
			}
			limits := &readThen{Store: h.limits, scope: githubapp.AppScope, then: func() {
				holdsA.apply(ctx, kvA, revision("the unrelated revision"), false)
			}}
			var admittedA githubapp.AppAdmission
			read := false
			client := newAppClient(t, github.url, limits, func(ctx context.Context) (githubapp.AppAdmission, error) {
				if !read && row.current {
					// A's watch confirmed the bucket a moment ago.
					holdsA.view.Lock()
					holdsA.confirmed = time.Now()
					holdsA.view.Unlock()
				}
				admitted, err := holdsA.read(ctx)
				if !read {
					read, admittedA = true, admitted
				}
				return admitted, err
			})
			_, errA := client.Installed(ctx, "acme", "widgets")
			if len(steps) != 0 || !read || (admittedA.Release == nil) != row.current || admittedA.Confirm == nil {
				t.Fatalf("UNKNOWN: the interleaving failed (%q), or A's call was not admitted as the row needs (read %t, slot %t, current %t)",
					steps, read, admittedA.Release != nil, row.current)
			}
			if !carriedDuringRead.Load() {
				t.Fatalf("UNKNOWN: the watch's carry during the confirmation read left A's ends holding nothing: it did not carry the listener's limit")
			}
			var heldA *githubapp.RateLimitError
			if !errors.As(errA, &heldA) || github.requests.Load() != 0 {
				t.Fatalf("process A's App call answered %v after GitHub got %d requests, want the limit the watch carried and none",
					errA, github.requests.Load())
			}
		})
	}
}

// oweAppLimit rewrites the bucket's hold to owe Dispatch one App limit of cause, met at at and
// ending at until on the sweep's clock, with GitHub's stated end and Date unknown, named id.
func (h *handoff) oweAppLimit(cause githubrate.Cause, at, until time.Time, id uint64) {
	h.t.Helper()
	key := redeliver.HoldKey(h.hook)
	entry, err := h.state.Get(key)
	if err != nil {
		h.t.Fatalf("UNKNOWN: read the bucket's %s: %v", key, err)
	}
	var stored map[string]json.RawMessage
	if err := json.Unmarshal(entry.Value(), &stored); err != nil {
		h.t.Fatalf("UNKNOWN: decode the bucket's %s (%q): %v", key, entry.Value(), err)
	}
	for _, field := range []string{"dispatch_stated", "dispatch_date", "dispatch_recorded", "dispatch_written"} {
		delete(stored, field)
	}
	for field, value := range map[string]any{
		"dispatch":    map[githubrate.Cause]time.Time{cause: until},
		"dispatch_at": map[githubrate.Cause]time.Time{cause: at},
		"dispatch_id": map[githubrate.Cause]uint64{cause: id},
	} {
		raw, err := json.Marshal(value)
		if err != nil {
			h.t.Fatal(err)
		}
		stored[field] = raw
	}
	value, err := json.Marshal(stored)
	if err != nil {
		h.t.Fatal(err)
	}
	if _, err := h.state.Update(key, value, entry.Revision()); err != nil {
		h.t.Fatalf("UNKNOWN: write the bucket's %s owing the limit %d: %v", key, id, err)
	}
}

// fb17 item 4: each App limit the listener's sweep owes Dispatch carries an ID (dispatch_id), which
// names it where its Until cannot: a step of the sweep's wall clock can give a later limit an
// earlier Until. Here a process carries and records GitHub's 60 s limit and clears it from the
// bucket; then the listener's clock steps back an hour, and the sweep owes a second limit of the
// same cause whose Until is an hour before the first's, with a 20-minute wait and a new ID. The
// process's next carry must record it and hold for it: the App's limit in the rate limits and the
// process's own hold must last more than 19 minutes. Fails with the control that names a carried
// limit by its Until alone (controls/fb17/fb17-4-until-names.patch), under which the process takes
// the second limit for the first, records nothing and holds for under a minute.
func TestALaterAppLimitWithAnEarlierUntilIsCarriedByItsID(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := newHandoff(t, "")
	process := newProcessAppHolds(connectSettingsBus(t, h.natsURL), h.limits, h.hook, func(limitstate.Limit) {})
	kv, err := process.bucket(ctx)
	if err != nil {
		t.Fatalf("UNKNOWN: the process opens the bucket: %v", err)
	}
	h.listenerLimitAwaitingForwarding("60")
	_, first := h.owedAppLimit(githubrate.CauseSecondaryLimit)
	if err := process.carryWith(ctx, kv); err != nil {
		t.Fatalf("UNKNOWN: the process's carry of the first limit: %v", err)
	}
	if owed := h.owedAppLimits(); len(owed) != 0 {
		t.Fatalf("UNKNOWN: the bucket still owes Dispatch %v after the process carried the first limit", owed)
	}
	if held, found, err := h.limits.InForce(ctx, githubapp.AppScope); err != nil || !found || held.Wait > time.Minute {
		t.Fatalf("UNKNOWN: the App's ledger holds %+v (present %t, %v), want the first limit's minute", held, found, err)
	}
	second := first.Add(-time.Hour)
	h.oweAppLimit(githubrate.CauseSecondaryLimit, second.Add(-20*time.Minute), second, 7777)
	if err := process.carryWith(ctx, kv); err != nil {
		t.Fatalf("the process's carry of the second limit: %v", err)
	}
	if held, found, err := h.limits.InForce(ctx, githubapp.AppScope); err != nil || !found || held.Wait <= 19*time.Minute {
		t.Errorf("the App's ledger holds %+v (present %t, %v), want the second limit's 20 minutes", held, found, err)
	}
	if own := process.held(); own == nil || own.Wait <= 19*time.Minute {
		t.Errorf("the process holds its App calls as %+v, want the second limit's 20 minutes", own)
	}
}

// fb17 Q1: a carried or forwarded App limit holds Dispatch never before GitHub's end on a correct
// listener's clock, on every path: it holds for the wait the listener's client read at GitHub's
// answer, which came after GitHub's, less an age no longer than the limit's own (redeliver's
// appLimitWait, redeliver.CarriedAppHold.Wait). Main's end came its record latency after GitHub's
// answer, so a hold here may end up to githubapp.LimitRecordTimeout (5 s) earlier than main's, and
// an accepted call goes out up to 5 s earlier than main; none goes out before GitHub's end. Here
// GitHub asks the listener's sweep for 600 s under its Date, and each path's end must be no earlier
// than 600 s after the sweep began: the forward; the carry of a process whose watch read the limit
// as it landed; the server's carry, with no earlier read; a process whose record failed, which
// holds the limit in its memory; and a record that began 4 s after the carry measured the wait.
// Fails in every subtest with the control that ends the hold 5 s early
// (controls/fb17/fb17-q1-early.patch).
func TestACarriedOrForwardedAppLimitEndsNeverBeforeGitHubsEnd(t *testing.T) {
	t.Parallel()
	const wait = 10 * time.Minute
	check := func(t *testing.T, what string, before, end time.Time) {
		t.Helper()
		// The database keeps microseconds, so the earliest end allows for that rounding.
		if earliest := before.Add(wait - time.Millisecond); end.Before(earliest) {
			t.Errorf("%s ends at %s, %s before the earliest end of GitHub's limit, %s", what, end.Format(time.RFC3339Nano), earliest.Sub(end),
				earliest.Format(time.RFC3339Nano))
		}
	}
	ledgerEnd := func(t *testing.T, h *handoff) time.Time {
		t.Helper()
		return testwait.Until(t, "the App's row of the GitHub rate limits", func() (time.Time, bool) {
			var until time.Time
			err := h.pool.QueryRow(t.Context(), `select until from github_rate_limits where scope = $1`, githubapp.AppScope).Scan(&until)
			return until, err == nil
		})
	}
	held := func(t *testing.T, holds *listenerAppHolds) time.Time {
		t.Helper()
		limit := testwait.Until(t, "the process to hold the listener's limit", func() (*githubapp.RateLimitError, bool) {
			limit := holds.held()
			return limit, limit != nil
		})
		return time.Now().Add(limit.Wait)
	}
	retryAfter := http.Header{"Retry-After": {"600"}}
	t.Run("forward", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		h := newHandoff(t, "")
		authority := redeliveryAuthority{hook: h.hook, limits: h.limits}
		stop, err := bus.ServeDispatchRedelivery(ctx, connectSettingsBus(t, h.natsURL), func(ctx context.Context, request bus.DispatchRedeliveryRequest) (bus.DispatchRedeliveryAnswer, error) {
			if request.Operation != bus.RedeliveryHold {
				return bus.DispatchRedeliveryAnswer{}, nil
			}
			return authority.handle(ctx, request)
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(stop)
		h.listener.Dispatch = connectSettingsBus(t, h.natsURL)
		before := time.Now()
		h.webhook.Limit(http.MethodGet, http.StatusTooManyRequests, retryAfter)
		report, listings, _ := h.sweep()
		h.webhook.Limit(http.MethodGet, 0, nil)
		if report.RateLimitedUntil.IsZero() || listings != 1 {
			t.Fatalf("UNKNOWN: the sweep returned %+v after %d GETs, want one limited GET", report, listings)
		}
		check(t, "the row of the forwarded limit", before, ledgerEnd(t, h))
	})
	t.Run("carry by a watch that read the limit as it landed", func(t *testing.T) {
		t.Parallel()
		h := newHandoff(t, "")
		holds := h.currentAppHolds(func(limitstate.Limit) {})
		before := time.Now()
		h.listenerLimitMetWith(retryAfter)
		check(t, "the row the watch's carry recorded", before, ledgerEnd(t, h))
		check(t, "the process's hold", before, held(t, holds))
	})
	t.Run("carry with no earlier read", func(t *testing.T) {
		t.Parallel()
		h := newHandoff(t, "")
		before := time.Now()
		h.listenerHoldAwaitingForwarding()
		h.carryOnce()
		check(t, "the row the server's carry recorded", before, ledgerEnd(t, h))
	})
	t.Run("memory of a process whose record failed", func(t *testing.T) {
		t.Parallel()
		h := newHandoff(t, "")
		refuseRateLimitWrites(t, h.pool)
		holds := h.currentAppHolds(func(limitstate.Limit) {})
		before := time.Now()
		h.listenerLimitMetWith(retryAfter)
		end := held(t, holds)
		if _, found, err := h.limits.InForce(t.Context(), githubapp.AppScope); err != nil || found {
			t.Fatalf("UNKNOWN: the App's ledger holds a limit (%t, %v) though the database refuses its writes", found, err)
		}
		check(t, "the process's hold", before, end)
	})
	t.Run("record that began late", func(t *testing.T) {
		t.Parallel()
		h := newHandoff(t, "")
		process := newProcessAppHolds(connectSettingsBus(t, h.natsURL), h.limits, h.hook, func(limitstate.Limit) {})
		process.recording = func() { time.Sleep(4 * time.Second) }
		process.watch(t.Context())
		awaitCurrent(t, process)
		before := time.Now()
		h.listenerLimitMetWith(retryAfter)
		check(t, "the row of a record that began 4 s after the carry measured the wait", before, ledgerEnd(t, h))
		check(t, "the process's hold", before, held(t, process))
	})
}

// fb17 Q2: main's Dispatch recorded an App refusal in PostgreSQL at the refusal, so its next App
// call held. Here the first App call GitHub refuses holds every App call of its process at once, in
// the process's memory, with no read of NATS or of the database, whatever admitted the call: the
// process's watch while it is current (refused), the slot while it is not (refusedBlind), a check
// before the trip that took the slot when the watch stopped being current (confirmUnslotted), and a
// second admission where the call's bound freed its slot while its permit waited. Every record of
// the refusal in the rate limits fails, GitHub refuses the first call with its ten-minute secondary
// limit, and a second App call of the process must be held: 1 request. Fails in every subtest with
// the control that takes no refusal (controls/fb17/fb17-q2-no-rehold.patch).
func TestTheFirstRefusedAppCallHoldsItsProcessAtOnceFromMemory(t *testing.T) {
	t.Parallel()
	for _, row := range []string{"watch current", "blind", "admitted by the check before the trip", "slot freed by its bound"} {
		t.Run(row, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			limits := ratelimit.New(storetest.Open(t).Pool)
			var requests atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if requests.Add(1) == 1 {
					writeSecondaryLimit(w)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(installationAnswer))
			}))
			t.Cleanup(server.Close)
			holds := newBucketAppHolds(func(context.Context) (bus.KeyValue, error) { return bus.KeyValue{}, errNATSNotConnected }, limits, "", nil)
			confirm := func() {
				// A beat that confirmed the watch a moment ago, with no watch that could end it.
				holds.view.Lock()
				holds.confirmed = time.Now()
				holds.view.Unlock()
			}
			callCtx := ctx
			var options []githubapp.Option
			switch row {
			case "watch current":
				confirm()
			case "admitted by the check before the trip":
				confirm()
				callCtx = githubapp.WithRESTRequestPermit(ctx, func(context.Context, githubapp.RequestAttempt, func() error) (func(bool), *githubrate.Ticket, error) {
					holds.lapse()
					return func(bool) {}, nil, nil
				})
			case "slot freed by its bound":
				const deadline = 500 * time.Millisecond
				options = append(options, githubapp.WithRequestTimeout(deadline))
				callCtx = githubapp.WithRESTRequestPermit(ctx, func(context.Context, githubapp.RequestAttempt, func() error) (func(bool), *githubrate.Ticket, error) {
					time.Sleep(deadline + githubapp.LimitRecordTimeout + time.Second)
					return func(bool) {}, nil, nil
				})
			}
			first := newAppClient(t, server.URL, slowRecords{Store: limits, fail: true}, holds.read, options...)
			var refused *githubapp.RateLimitError
			if _, err := first.Installed(callCtx, "acme", "widgets"); !errors.As(err, &refused) || refused.Held || requests.Load() != 1 {
				t.Fatalf("UNKNOWN: the first App call answered %v after GitHub got %d requests, want GitHub's refusal of its one request", err, requests.Load())
			}
			if _, found, err := limits.InForce(ctx, githubapp.AppScope); err != nil || found {
				t.Fatalf("UNKNOWN: the App's ledger holds a limit (%t, %v), want none: its record failed", found, err)
			}
			var held *githubapp.RateLimitError
			if _, err := newAppClient(t, server.URL, limits, holds.read).Installed(ctx, "acme", "widgets"); !errors.As(err, &held) || !held.Held || requests.Load() != 1 {
				t.Fatalf("a second App call answered %v after GitHub got %d requests, want the first call's refusal held from the process's memory and 1 request",
					err, requests.Load())
			}
		})
	}
}
