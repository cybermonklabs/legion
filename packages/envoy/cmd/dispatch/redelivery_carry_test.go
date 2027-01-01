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
	"sync"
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
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
	processA := h.dispatchClient(github.url, func(ctx context.Context) (githubapp.AppAdmission, error) {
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
// control that does so again (controls/round4/1b-missing.patch).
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
// until its last trip is answered and recorded, redirects included. GitHub redirects the first App
// call (a same-origin 307), and answers its second trip with a ten-minute secondary limit only
// after a second App call has begun its read of the bucket and had two seconds to send. GitHub must
// get the first call's two trips and nothing of the second, which must be held by the limit the
// first recorded. Fails at fc878f95, whose client freed the slot once the first trip was answered,
// and with the control that frees it there again (controls/round4/1a-redirect.patch).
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
// control that sends a call whose caller ended its wait as one whose admission deadline did
// (controls/round5/fb8-1d-cancel.patch).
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

// No App call may fail where main's would have gone: main sent each App call at once, so a call
// that waits for the slot of the App call in flight waits only until its admission deadline, half
// the time its own deadline and its caller leave it, and then goes out without the slot; a hung App
// call still frees its slot by its own deadline and the record's. Here each of the first three
// clients bounds its calls at one second (githubapp.WithRequestTimeout), so the admission deadline
// is half a second, and the first App call's request permit never answers, so it takes the slot
// and sends nothing. Two more App calls begin together, and both must reach GitHub and get the
// installation by their admission deadlines, which end together. A fourth, whose client bounds its
// calls at 30 s, begins once the first call's slot is past its bound (one second and
// githubapp.LimitRecordTimeout), and must take the freed slot and get the installation within
// 3 s, long before its own admission deadline. The process cannot read the bucket ("blind"), or its
// calls go one at a time past the end of an App hold in the rate limits ("past an end"). This is
// the cost of the rule: GitHub may refuse each App call that reaches its admission deadline while
// the call in flight has no answer. Fails at d383e057, whose waiting calls answered
// githubapp.ErrAppCallNotAdmitted and sent nothing, with the control that does so again
// (controls/round5/fb8-2-waiters-refused.patch), and with the control that drops the slot's bound
// (controls/round5/fb8-1c-hung.patch), whose fourth call waits for its admission deadline.
func TestAHungAppCallDoesNotStopTheCallsQueuedBehindIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		process func(t *testing.T) (githubapp.Limits, githubapp.AppHolds)
	}{
		{"blind", func(t *testing.T) (githubapp.Limits, githubapp.AppHolds) {
			limits := ratelimit.New(storetest.Open(t).Pool)
			_, holds := unreadableAppHolds(limits)
			return limits, holds
		}},
		{"past an end", func(t *testing.T) (githubapp.Limits, githubapp.AppHolds) {
			h := newHandoff(t, "")
			if _, err := h.limits.Record(t.Context(), githubapp.AppScope, time.Minute, githubrate.CauseSecondaryLimit); err != nil {
				t.Fatalf("UNKNOWN: record the App's hold: %v", err)
			}
			h.age(githubapp.AppScope, 61*time.Second)
			return h.limits, newProcessAppHolds(connectSettingsBus(t, h.natsURL), h.limits, h.hook, func(limitstate.Limit) {}).read
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			limits, holds := row.process(t)
			github := newAppJWTGitHub(t)
			const timeout = time.Second
			var clients [4]*githubapp.Client
			for i := range 3 {
				clients[i] = newAppClient(t, github.url, limits, holds, githubapp.WithRequestTimeout(timeout))
			}
			clients[3] = newAppClient(t, github.url, limits, holds, githubapp.WithRequestTimeout(30*time.Second))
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
			ended := make(chan error, 3)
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
				case <-time.After(timeout + 3*time.Second):
					t.Fatalf("an App call queued behind the hung one did not end within 3 s of its own %s deadline", timeout)
				}
			}
			if got := github.requests.Load(); got != 2 {
				t.Fatalf("GitHub got %d requests from the two App calls queued behind the hung one, want 2", got)
			}
			time.Sleep(time.Until(slotTaken.Add(timeout + githubapp.LimitRecordTimeout + 500*time.Millisecond)))
			go install(clients[3])
			select {
			case err := <-ended:
				if err != nil || github.requests.Load() != 3 {
					t.Fatalf("the fourth App call answered %v after GitHub got %d requests, want the installation and 3 requests", err, github.requests.Load())
				}
			case <-time.After(3 * time.Second):
				t.Fatal("the fourth App call did not end within 3 s of the hung call's slot bound: it waited for the slot")
			}
		})
	}
}

// A permit that answers after its call's slot was freed by the slot's bound must not let the call
// go out on that stale slot, where another App call of the process may hold the slot or have met a
// limit by then; nor may the call fail where main's, which went out after its permit, was sent. It
// is admitted again, as a new call is. Here the bucket cannot be read, the first client bounds its
// calls at one second, and its call's request permit answers only once the slot is past its bound
// (one second and githubapp.LimitRecordTimeout) and a second call has taken the slot and reached
// GitHub, which keeps its answer. The first call must then read the App holds again and, as the
// second call still has no answer, go out at its admission deadline: GitHub gets 2 requests, the
// App holds 3 reads, and the first call spends its budget, counts as sent and gets GitHub's answer.
// Fails at d383e057, whose late permit answered githubapp.ErrAppCallNotAdmitted and sent nothing,
// with the control that does so again (controls/round5/fb8-3-stale-refused.patch), and with the
// control that lets the call go out on its stale slot unread (controls/round5/fb8-3-stale-sent.patch).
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
	permitted := githubapp.WithRESTRequestPermit(caller, func(context.Context) error {
		entered <- struct{}{}
		<-late
		return nil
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
	testwait.Receive(t, "the first App call, admitted again, to reach GitHub at its admission deadline", arrived)
	answerAll()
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
// the control that drops the process's hold of the refusal (controls/round4/3a-unrecorded.patch).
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
// (controls/round4/3b-unstored-debt.patch).
func TestAnAppDebtReadFromTheBucketHoldsTheCallWhenItsRecordFails(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := newHandoff(t, "")
	h.listenerHoldAwaitingForwarding()
	refuseRateLimitWrites(t, h.pool)
	github := newAppJWTGitHub(t)
	holds := newListenerAppHolds(connectSettingsBus(t, h.natsURL), h.limits, h.hook, func(limitstate.Limit) {})
	var held *githubapp.RateLimitError
	if _, err := h.dispatchClient(github.url, holds).Installed(ctx, "acme", "widgets"); !errors.As(err, &held) || !held.Held || github.requests.Load() != 0 {
		t.Fatalf("Dispatch's App call answered %v after GitHub got %d requests, want the listener's limit held and none", err, github.requests.Load())
	}
	if held.Wait <= 9*time.Minute || held.Wait > 10*time.Minute {
		t.Errorf("Dispatch's App call is held for %s, want the listener's ten-minute limit it read", held.Wait)
	}
	if owed := h.owedAppLimits(); len(owed) != 1 {
		t.Errorf("the bucket owes Dispatch the App limits %v after a carry whose record failed, want the listener's limit still owed", owed)
	}
}

// B2: a carried App limit's end can come early. The carry measures GitHub's wait on the listener's
// clock, and allows for clocks up to a minute apart (redeliver's appHoldClockSkew); main's Dispatch
// ran the sweep and met the limit on its own clock. Here the listener's clock is 90 s behind and
// GitHub asks for 120 s, so the carried hold ends 30 s before GitHub's. The server's periodic carry
// records it with no App call in flight, and then the hold ends, early. Three App calls of the
// process queue at that end: the first must take the slot and the others wait for its answer, so
// GitHub's refusal of it holds them all, and GitHub must get exactly 1 request, not 3. The limit is
// then: on the carry path with skew over 1 min, at most 1 refused request per early end, on the App
// JWT. The calls read the rate limits as an earlier build did, with no end named once it has passed
// (waitOnly), so that the arm at an ended hold read there does not stand in for the carry's own arm,
// which still holds where the carry's record in the rate limits failed. Does not build at 565d02db,
// whose calls went out together at the early end, and fails with the control that drops the
// serialization after a carried end (controls/round5/fb6-early-end.patch, which replaces
// round4/6-early-end.patch).
func TestAppCallsAtTheEarlyEndOfACarriedLimitMeetAtMostOneRefusal(t *testing.T) {
	t.Parallel()
	h := newHandoff(t, "")
	h.clock.Set(time.Now().Add(-90 * time.Second))
	h.listenerLimitAwaitingForwarding("120")
	holds := newProcessAppHolds(connectSettingsBus(t, h.natsURL), h.limits, h.hook, func(limitstate.Limit) {})
	h.carry.carried = holds.carried
	h.carryOnce()
	if owed := h.owedAppLimits(); len(owed) != 0 {
		t.Fatalf("UNKNOWN: the bucket still owes Dispatch %v after the periodic carry reported it", owed)
	}
	carried, found, err := h.limits.InForce(t.Context(), githubapp.AppScope)
	if err != nil || !found || carried.Wait <= 80*time.Second || carried.Wait > 90*time.Second {
		t.Fatalf("UNKNOWN: the App's ledger holds %+v (present %t, %v), want the carried hold of about 90 s, 30 s short of GitHub's 120 s", carried, found, err)
	}
	// The carried hold ends, early: in the ledger, and on the process's clock, which reads 91 s on.
	h.age(githubapp.AppScope, 91*time.Second)
	holds.now = func() time.Time { return time.Now().Add(91 * time.Second) }
	checkOneAppCallAtATime(t, waitOnly{h.limits}, holds.read)
}

// waitOnly is the rate limits with no read that names a hold's end once it has passed
// (githubapp.LimitEnds), as an earlier build's were: a test of another mechanism reads them so that
// the App holds' arm at an ended hold (ledgerHeld) does not stand in for it.
type waitOnly struct{ githubapp.Limits }

// B2 in a process that did not carry the hold: the carried hold's early end is in the rate limits,
// where every Dispatch process reads it, and the bound is 1 refused request per early end in each
// process that carried the hold or read it there. Here process A, the server's periodic carry,
// carries GitHub's 120 s limit as 90 s (the listener's clock is 90 s behind) and clears it from the
// bucket. Process B carried nothing: one of its App calls reads the hold in the rate limits and is
// held. After the early end, three App calls of B queue: the first must take the slot and the
// others wait for its answer, so GitHub's refusal of it holds them all, and GitHub must get exactly
// 1 request, not 3. Fails at 93aa4698, whose process B let its calls go out together, since only a
// carry of its own or a refusal it met made them go one at a time, and with the control that arms
// only on those (controls/round5/fb7-1-ledger-end.patch, which replaces round5/1-ledger-end.patch).
func TestAppCallsAtTheEarlyEndOfALimitAnotherProcessCarriedMeetAtMostOneRefusal(t *testing.T) {
	t.Parallel()
	h := newHandoff(t, "")
	h.clock.Set(time.Now().Add(-90 * time.Second))
	h.listenerLimitAwaitingForwarding("120")
	h.carryOnce()
	if owed := h.owedAppLimits(); len(owed) != 0 {
		t.Fatalf("UNKNOWN: the bucket still owes Dispatch %v after process A's carry reported it", owed)
	}
	carried, found, err := h.limits.InForce(t.Context(), githubapp.AppScope)
	if err != nil || !found || carried.Wait <= 80*time.Second || carried.Wait > 90*time.Second {
		t.Fatalf("UNKNOWN: the App's ledger holds %+v (present %t, %v), want the carried hold of about 90 s, 30 s short of GitHub's 120 s", carried, found, err)
	}
	processB := newProcessAppHolds(connectSettingsBus(t, h.natsURL), h.limits, h.hook, func(limitstate.Limit) {})
	github := newAppJWTGitHub(t)
	var held *githubapp.RateLimitError
	if _, err := h.dispatchClient(github.url, processB.read).Installed(t.Context(), "acme", "widgets"); !errors.As(err, &held) || !held.Held || github.requests.Load() != 0 {
		t.Fatalf("UNKNOWN: process B's App call answered %v after GitHub got %d requests, want the carried hold read in the rate limits and none", err, github.requests.Load())
	}
	// The carried hold ends, early: in the ledger, and on process B's clock, which reads 91 s on.
	h.age(githubapp.AppScope, 91*time.Second)
	processB.now = func() time.Time { return time.Now().Add(91 * time.Second) }
	checkOneAppCallAtATime(t, h.limits, processB.read)
}

// B2 in a process that never read the hold: main's Dispatch held the App in the rate limits for
// GitHub's whole wait, where every process read it, so no process sent before GitHub's end. Here a
// carried hold's end can come early, and a process that never read the hold while it held learns
// of it only from the rate limits, which name a hold's end after it has passed too
// (githubapp.LimitEnds), in the read each App call makes anyway. Process A, the server's periodic
// carry, carries GitHub's 120 s limit as 90 s (the listener's clock is 90 s behind) and clears it
// from the bucket, and the hold ends, early, before process B makes any App call. Three App calls
// of B then queue: the first must go alone and the others wait for its answer, so GitHub's refusal
// of it holds them all, and GitHub must get exactly 1 request, not 3. That 1 refused request, where
// main's Dispatch sent none, is inside the accepted limit B2: at most 1 refused App-JWT request per
// early end per process. Fails at 96fc6c15, whose process B went one at a time only past an end it
// carried, met or read while the hold held, and with the control whose read of the rate limits
// names no hold that has ended (controls/round5/fb8-ended-unread.patch).
func TestAProcessThatNeverReadAnEarlyCarriedEndMeetsAtMostOneRefusal(t *testing.T) {
	t.Parallel()
	h := newHandoff(t, "")
	h.clock.Set(time.Now().Add(-90 * time.Second))
	h.listenerLimitAwaitingForwarding("120")
	h.carryOnce()
	if owed := h.owedAppLimits(); len(owed) != 0 {
		t.Fatalf("UNKNOWN: the bucket still owes Dispatch %v after process A's carry reported it", owed)
	}
	carried, found, err := h.limits.InForce(t.Context(), githubapp.AppScope)
	if err != nil || !found || carried.Wait <= 80*time.Second || carried.Wait > 90*time.Second {
		t.Fatalf("UNKNOWN: the App's ledger holds %+v (present %t, %v), want the carried hold of about 90 s, 30 s short of GitHub's 120 s", carried, found, err)
	}
	// The carried hold ends, early, in the ledger, before process B makes any App call. B's clock
	// agrees with the database's.
	h.age(githubapp.AppScope, 91*time.Second)
	if held, found, err := h.limits.InForce(t.Context(), githubapp.AppScope); err != nil || found {
		t.Fatalf("UNKNOWN: the App's ledger holds %+v (present %t, %v) after its end, want no hold in force", held, found, err)
	}
	processB := newProcessAppHolds(connectSettingsBus(t, h.natsURL), h.limits, h.hook, func(limitstate.Limit) {})
	checkOneAppCallAtATime(t, h.limits, processB.read)
}

// The cost of the rule above where GitHub answers: it adds no read (each App call reads the rate
// limits once, as before), and it makes a process's App calls wait at most once for each end, for
// one call's round trip. Here the App's hold in the rate limits has ended before process B makes
// any App call. Three App calls of B queue: the first goes alone, and GitHub answers it only once
// the other two wait for the slot; then those two go. Three more App calls of B then go with none
// waiting for the slot, since GitHub answered one past that end. Does not build at 96fc6c15, whose
// rate limits name no end (ratelimit.Store.WaitEnd), and fails with the control that arms an end
// again at each read of it (controls/round5/fb7-2-rearm.patch) and with the control that reads the
// rate limits twice for each App call (controls/round5/fb7-3-second-read.patch).
func TestAnEndedHoldCostsAProcessAtMostOneRoundTripAndNoRead(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := newHandoff(t, "")
	if _, err := h.limits.Record(ctx, githubapp.AppScope, time.Minute, githubrate.CauseSecondaryLimit); err != nil {
		t.Fatalf("UNKNOWN: record the App's hold: %v", err)
	}
	h.age(githubapp.AppScope, 61*time.Second)
	processB := newProcessAppHolds(connectSettingsBus(t, h.natsURL), h.limits, h.hook, func(limitstate.Limit) {})
	var waited atomic.Int64
	processB.queued = func() { waited.Add(1) }
	limits := &countedReads{Store: h.limits}
	var requests atomic.Int64
	firstAnswer := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 1 {
			select {
			case <-firstAnswer:
			case <-r.Context().Done():
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(installationAnswer))
	}))
	t.Cleanup(server.Close)
	const callers = 3
	ended := make(chan error, callers)
	call := func(client *githubapp.Client) {
		_, err := client.Installed(ctx, "acme", "widgets")
		ended <- err
	}
	endAll := func() {
		for range callers {
			if err := testwait.Receive(t, "an App call to end", ended); err != nil {
				t.Errorf("an App call answered %v, want GitHub's answer", err)
			}
		}
	}
	go call(newAppClient(t, server.URL, limits, processB.read))
	testwait.Until(t, "the first App call to reach GitHub", func() (int64, bool) {
		return requests.Load(), requests.Load() == 1
	})
	for range callers - 1 {
		go call(newAppClient(t, server.URL, limits, processB.read))
	}
	testwait.Until(t, "the two later App calls to wait for the slot", func() (int64, bool) {
		return waited.Load(), waited.Load() == callers
	})
	if got := requests.Load(); got != 1 {
		t.Fatalf("GitHub got %d requests before it answered the first App call past the end, want 1: the first goes alone", got)
	}
	close(firstAnswer)
	endAll()
	for range callers {
		go call(newAppClient(t, server.URL, limits, processB.read))
	}
	endAll()
	if got, slotWaits := requests.Load(), waited.Load(); got != 2*callers || slotWaits != callers {
		t.Fatalf("GitHub got %d requests and App calls waited for the slot %d times, want %d requests and %d waits: the first call past the end and the two queued behind it, and none after GitHub answered",
			got, slotWaits, 2*callers, callers)
	}
	if reads, got := limits.reads.Load(), requests.Load(); reads != got {
		t.Fatalf("the App calls read the rate limits %d times for %d requests, want one read for each, as before", reads, got)
	}
}

// Past the horizon an ended hold costs nothing: main's Dispatch sent its App calls together once
// GitHub's wait had passed, and a process whose first App call comes more than
// githubapp.AppEndHorizon after the end of the App's hold in the rate limits, on their clock, must
// do the same, with no call waiting for the slot. Here the App's hold ended 62 minutes ago before
// process B makes any App call; three App calls of B begin together, and GitHub keeps each answer
// until all three have come (or 3 s has passed, which marks them apart). GitHub must get all three
// together, no call may wait for the slot, and B must read the rate limits once for each call. Does
// not build at d383e057, whose WaitEnd takes no horizon and names every end however old, so the
// first went alone and the others waited for it; fails with the control that names every end again
// (controls/round5/fb8-1-no-horizon.patch).
func TestAProcessThatStartsLongAfterAnEndSendsAsMainDid(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := newHandoff(t, "")
	if _, err := h.limits.Record(ctx, githubapp.AppScope, time.Minute, githubrate.CauseSecondaryLimit); err != nil {
		t.Fatalf("UNKNOWN: record the App's hold: %v", err)
	}
	h.age(githubapp.AppScope, time.Minute+62*time.Minute)
	processB := newProcessAppHolds(connectSettingsBus(t, h.natsURL), h.limits, h.hook, func(limitstate.Limit) {})
	var waited atomic.Int64
	processB.queued = func() { waited.Add(1) }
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
		t.Fatalf("the App calls read the rate limits %d times for %d calls, want one read for each, as before", reads, callers)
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

// The exact limit past the horizon (githubapp.AppEndHorizon). A carried hold's end comes early by
// more than the horizon where the sweep's clock is far enough behind, and past the horizon a
// process's App calls go as main's did, with no slot. This is the case astra gave: GitHub asks for
// 7,200 s, the listener's clock is 4,200 s behind, and the periodic carry holds the App for 3,060 s;
// 6,700 s on, the hold's end is 3,640 s old on the database's clock while GitHub still refuses for
// 500 s. A fresh process B then sends three App calls together, and GitHub refuses each: GitHub can
// refuse every App call a process sends before its first refusal of one is recorded in the rate
// limits, 3 here where main's Dispatch sent none, so the limit is not 1 per process where a process
// sends several App calls at once. A fourth call reads that record and is held. 100 s earlier the
// end is 3,540 s old, inside the horizon: the first call goes alone, GitHub refuses it, and the
// others are held. Fails, in the row past the horizon, with the control that names every end
// (controls/round5/fb8-1-no-horizon.patch), and, in the row inside it, with the control that names
// no end that has passed (controls/round5/fb8-ended-unread.patch).
func TestPastTheHorizonGitHubCanRefuseEachAppCallSentBeforeItsFirstRefusalIsRecorded(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		passed time.Duration
		past   bool
	}{
		{"end 3,540 s old", 6600 * time.Second, false},
		{"end 3,640 s old", 6700 * time.Second, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			h := newHandoff(t, "")
			h.clock.Set(time.Now().Add(-4200 * time.Second))
			h.listenerLimitAwaitingForwarding("7200")
			h.carryOnce()
			if owed := h.owedAppLimits(); len(owed) != 0 {
				t.Fatalf("UNKNOWN: the bucket still owes Dispatch %v after the periodic carry reported it", owed)
			}
			carried, found, err := h.limits.InForce(ctx, githubapp.AppScope)
			if err != nil || !found || carried.Wait <= 3000*time.Second || carried.Wait > 3060*time.Second {
				t.Fatalf("UNKNOWN: the App's ledger holds %+v (present %t, %v), want the carried hold of about 3,060 s", carried, found, err)
			}
			h.age(githubapp.AppScope, row.passed)
			processB := newProcessAppHolds(connectSettingsBus(t, h.natsURL), h.limits, h.hook, func(limitstate.Limit) {})
			if !row.past {
				checkOneAppCallAtATime(t, h.limits, processB.read)
				return
			}
			const callers = 3
			github, _ := togetherGitHub(t, callers, writeSecondaryLimit)
			var clients [callers + 1]*githubapp.Client
			for i := range clients {
				clients[i] = newAppClient(t, github.url, h.limits, processB.read)
			}
			ended := make(chan error, callers)
			for _, client := range clients[:callers] {
				go func() {
					_, err := client.Installed(ctx, "acme", "widgets")
					ended <- err
				}()
			}
			refused := 0
			for range callers {
				var limited *githubapp.RateLimitError
				if err := testwait.Receive(t, "an App call to end", ended); errors.As(err, &limited) && !limited.Held {
					refused++
				}
			}
			var held *githubapp.RateLimitError
			_, err = clients[callers].Installed(ctx, "acme", "widgets")
			if got := github.count.Load(); got != callers || refused != callers || !errors.As(err, &held) || !held.Held {
				t.Fatalf("GitHub got %d requests and refused %d of %d App calls, and a later call answered %v; "+
					"want each of the %d calls GitHub refused before its first refusal was recorded, and the later call held",
					got, refused, callers, err, callers)
			}
		})
	}
}

// An armed end lasts githubapp.AppEndHorizon past it, on the rate limits' clock, and no longer,
// also where no call past it got an answer: past the horizon a process's App calls go as main's did.
// Here process B's first App call past the end of the App's hold in the rate limits takes the slot,
// but its request permit refuses it, so it sends nothing and GitHub answers nothing past the end:
// B's calls still go one at a time. Then B's clock moves on past the horizon (the row still names
// the same end, which B armed once already), and three App calls of B begin together, with GitHub
// keeping each answer until all three have come (or 3 s has passed, which marks them apart). GitHub
// must get all three together, and no call may wait for the slot. The hold ended a second before
// B's first call, and B's clock moves an hour and a minute on; or it ended 59 minutes before, and
// B's clock moves two minutes on, so the horizon counts from the end on the rate limits' clock,
// not from when B read it. Fails at d383e057, whose armed end lasted until GitHub answered a call
// past it, with the control that keeps it so again (controls/round5/fb8-1b-armed-forever.patch),
// and, in the row of the end 59 minutes old, with the control that arms an ended hold where B read
// it (controls/round5/fb8-1e-armed-from-read.patch).
func TestAnArmedEndLastsTheHorizonPastItAndNoLonger(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name         string
		ended, moved time.Duration
	}{
		{"end a second old, an hour and a minute on", time.Second, githubapp.AppEndHorizon + time.Minute},
		{"end 59 minutes old, two minutes on", 59 * time.Minute, 2 * time.Minute},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			h := newHandoff(t, "")
			if _, err := h.limits.Record(ctx, githubapp.AppScope, time.Minute, githubrate.CauseSecondaryLimit); err != nil {
				t.Fatalf("UNKNOWN: record the App's hold: %v", err)
			}
			h.age(githubapp.AppScope, time.Minute+row.ended)
			processB := newProcessAppHolds(connectSettingsBus(t, h.natsURL), h.limits, h.hook, func(limitstate.Limit) {})
			var waited atomic.Int64
			processB.queued = func() { waited.Add(1) }
			github := newAppJWTGitHub(t)
			refusedPermit := githubapp.WithRESTRequestPermit(ctx, func(context.Context) error {
				return errors.New("the test refuses the first call's permit")
			})
			if _, err := newAppClient(t, github.url, h.limits, processB.read).Installed(refusedPermit, "acme", "widgets"); err == nil || github.requests.Load() != 0 {
				t.Fatalf("UNKNOWN: the App call whose permit was refused answered %v after GitHub got %d requests, want the refusal and none",
					err, github.requests.Load())
			}
			if serial, _ := processB.serial(false); !serial || waited.Load() != 1 {
				t.Fatalf("UNKNOWN: process B's App calls go one at a time: %t, after %d takes of the slot; want one at a time, after the first call took the slot past the end",
					serial, waited.Load())
			}
			waited.Store(0)
			processB.now = func() time.Time { return time.Now().Add(row.moved) }
			const callers = 3
			together, apart := togetherGitHub(t, callers, func(w http.ResponseWriter) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(installationAnswer))
			})
			var clients [callers]*githubapp.Client
			for i := range clients {
				clients[i] = newAppClient(t, together.url, h.limits, processB.read)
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
			if got, slotWaits := together.count.Load(), waited.Load(); got != callers || slotWaits != 0 || apart.Load() {
				t.Fatalf("GitHub got %d requests, apart %t, and App calls waited for the slot %d times past the horizon; want %d together and no wait",
					got, apart.Load(), slotWaits, callers)
			}
		})
	}
}

// The carry's case astra gave: a carried App limit whose end has passed on the carry's clock holds
// nothing, but a process that never read it must still learn of its end, which may have come early.
// GitHub asks for 120 s, the listener's clock is 210 s behind, and the periodic carry finds the
// limit ended 30 s ago on Dispatch's clock, reports it and clears it from the bucket. It writes the
// end to the App's row in the one write it makes for a limit that holds. A fresh process B, with
// nothing owed in the bucket, then sends three App calls: the first must go alone and the others
// wait for its answer, so GitHub's refusal of it holds them all, and GitHub must get exactly 1
// request, not 3. Main's Dispatch sent none; the 1 is inside the accepted limit B2, at most 1
// refused App-JWT request per early end per process. Fails at d383e057, whose carry wrote nothing
// for a limit that had ended, and with the control that writes nothing again
// (controls/round5/fb8-4-ended-carry-unwritten.patch).
func TestACarriedLimitThatHasEndedStillMakesAFreshProcessGoOneAtATime(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := newHandoff(t, "")
	h.clock.Set(time.Now().Add(-210 * time.Second))
	h.listenerLimitAwaitingForwarding("120")
	h.carryOnce()
	if owed := h.owedAppLimits(); len(owed) != 0 {
		t.Fatalf("UNKNOWN: the bucket still owes Dispatch %v after the periodic carry reported it", owed)
	}
	if held, found, err := h.limits.InForce(ctx, githubapp.AppScope); err != nil || found {
		t.Fatalf("UNKNOWN: the App's ledger holds %+v (present %t, %v), want no hold in force for a limit that has ended", held, found, err)
	}
	row, found, err := h.limits.Get(ctx, githubapp.AppScope)
	if err != nil || !found || row.Until.After(time.Now()) || row.Until.Before(time.Now().Add(-time.Minute)) {
		t.Fatalf("the App's row is %+v (present %t, %v), want the end of the carried limit, about 30 s ago", row, found, err)
	}
	processB := newProcessAppHolds(connectSettingsBus(t, h.natsURL), h.limits, h.hook, func(limitstate.Limit) {})
	checkOneAppCallAtATime(t, h.limits, processB.read)
}

// Only the last trip of an App call tells the App holds that GitHub answered it: a redirect GitHub
// answered, followed by a trip with no answer, must leave the process's calls one at a time past an
// early end. Here the App's hold in the rate limits ended a second ago, and process B's first App
// call past it takes the slot; GitHub redirects it (a same-origin 307) and never answers its second
// trip, which ends at the call's one-second deadline. B's calls must still go one at a time: of
// three more App calls, the first must go alone and the others wait for its answer, so GitHub's
// refusal of it holds them all, and GitHub must get exactly 1 request from them, not 3. Fails at
// d383e057, whose slot counted the answered redirect as the call's answer and let B's calls go
// freely, and with the control that does so again (controls/round5/fb8-6-redirect-answer.patch).
func TestARedirectWhoseLastTripHasNoAnswerKeepsTheProcessOneAtATime(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := newHandoff(t, "")
	if _, err := h.limits.Record(ctx, githubapp.AppScope, time.Minute, githubrate.CauseSecondaryLimit); err != nil {
		t.Fatalf("UNKNOWN: record the App's hold: %v", err)
	}
	h.age(githubapp.AppScope, 61*time.Second)
	processB := newProcessAppHolds(connectSettingsBus(t, h.natsURL), h.limits, h.hook, func(limitstate.Limit) {})
	var trips atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		trips.Add(1)
		if !strings.HasPrefix(r.URL.Path, "/moved/") {
			http.Redirect(w, r, "/moved"+r.URL.Path, http.StatusTemporaryRedirect)
			return
		}
		<-r.Context().Done()
	}))
	t.Cleanup(server.Close)
	redirected := newAppClient(t, server.URL, h.limits, processB.read, githubapp.WithRequestTimeout(time.Second))
	if _, err := redirected.Installed(ctx, "acme", "widgets"); err == nil || trips.Load() < 2 {
		t.Fatalf("UNKNOWN: the redirected App call answered %v after %d trips, want no answer to its redirected trip", err, trips.Load())
	}
	if serial, _ := processB.serial(false); !serial {
		t.Fatal("process B's App calls go freely after a call whose redirect GitHub answered and whose last trip it did not; want one at a time")
	}
	checkOneAppCallAtATime(t, h.limits, processB.read)
}

// countedReads counts each read of the rate limits an App call makes (githubapp.LimitEnds, or
// Limits.Wait).
type countedReads struct {
	*ratelimit.Store
	reads atomic.Int64
}

func (l *countedReads) Wait(ctx context.Context, scope string) (time.Duration, time.Time, error) {
	l.reads.Add(1)
	return l.Store.Wait(ctx, scope)
}

func (l *countedReads) WaitEnd(ctx context.Context, scope string, within time.Duration) (time.Duration, time.Time, time.Time, error) {
	l.reads.Add(1)
	return l.Store.WaitEnd(ctx, scope, within)
}

// B2 at the early end itself: a call reads the bucket and then the rate limits, and the end can come
// between the two. Process A carries GitHub's 120 s limit as 90 s (the listener's clock is 90 s
// behind), and one App call of process B reads the carried hold in the rate limits. Two more App
// calls of B then read the bucket just before the hold's end, while B's calls still go freely, and
// read the rate limits just after it, which hold nothing (a hook between the two reads orders them).
// Main's Dispatch held the App for GitHub's 120 s and sent GitHub nothing there. Each call must
// check B's armed end again after its last read of a hold, just before it goes out, so the first
// takes the slot, the other waits for its answer, and GitHub's refusal of the first holds the
// other: GitHub must get exactly 1 request before its first answer and 1 in all, not 2. Fails at
// 2b2065ae, whose calls went out together after the read of the rate limits, and with the control
// that checks B's end only at the read of the bucket (controls/round5/fb6-1-send-boundary.patch).
func TestAppCallsThatReadTheBucketJustBeforeAnEarlyEndGoOutOneAtATime(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := newHandoff(t, "")
	h.clock.Set(time.Now().Add(-90 * time.Second))
	h.listenerLimitAwaitingForwarding("120")
	h.carryOnce()
	if owed := h.owedAppLimits(); len(owed) != 0 {
		t.Fatalf("UNKNOWN: the bucket still owes Dispatch %v after process A's carry reported it", owed)
	}
	processB := newProcessAppHolds(connectSettingsBus(t, h.natsURL), h.limits, h.hook, func(limitstate.Limit) {})
	first := newAppJWTGitHub(t)
	var held *githubapp.RateLimitError
	if _, err := h.dispatchClient(first.url, processB.read).Installed(ctx, "acme", "widgets"); !errors.As(err, &held) || !held.Held || first.requests.Load() != 0 {
		t.Fatalf("UNKNOWN: process B's App call answered %v after GitHub got %d requests, want the carried hold read in the rate limits and none", err, first.requests.Load())
	}
	const callers = 2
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
	// The hook between a call's read of the bucket and its read of the rate limits: it notes whether
	// the read of the bucket gave the call the slot, and holds the call there until the end has come.
	atBucket := make(chan bool, callers)
	pastEnd := make(chan struct{})
	hooked := func(ctx context.Context) (githubapp.AppAdmission, error) {
		admitted, err := processB.read(ctx)
		atBucket <- admitted.Release != nil
		select {
		case <-pastEnd:
		case <-ctx.Done():
		}
		return admitted, err
	}
	ended := make(chan error, callers)
	for range callers {
		client := h.dispatchClient(server.URL, hooked)
		go func() {
			_, err := client.Installed(ctx, "acme", "widgets")
			ended <- err
		}()
	}
	for range callers {
		if slotted := testwait.Receive(t, "an App call to read the bucket", atBucket); slotted {
			t.Fatalf("UNKNOWN: an App call took the slot at its read of the bucket before the end, want it to go freely there")
		}
	}
	// The carried hold ends, early: in the ledger, and on process B's clock, which reads 91 s on.
	h.age(githubapp.AppScope, 91*time.Second)
	processB.now = func() time.Time { return time.Now().Add(91 * time.Second) }
	close(pastEnd)
	testwait.Receive(t, "the first App call to reach GitHub", arrived)
	for deadline := time.Now().Add(2 * time.Second); requests.Load() < callers && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	beforeAnswer := requests.Load()
	close(answer)
	heldCalls := 0
	for range callers {
		err := testwait.Receive(t, "an App call to end", ended)
		var limited *githubapp.RateLimitError
		if !errors.As(err, &limited) {
			t.Errorf("an App call answered %v, want GitHub's limit or the hold it recorded", err)
			continue
		}
		if limited.Held {
			heldCalls++
		}
	}
	if got := requests.Load(); beforeAnswer != 1 || got != 1 || heldCalls != callers-1 {
		t.Fatalf("GitHub got %d requests before its first answer and %d in all, and %d of %d calls were held, want 1, 1 and every later call held", beforeAnswer, got, heldCalls, callers)
	}
}

// The rate limits measure an App hold's wait on their own clock as they run the read, and their
// answer takes time to come back. A process that reads the hold must arm its end no later than the
// rate limits' own end, not a read's latency past it. Here the read of the rate limits answers one
// second late. Fails at 2b2065ae, which counted the wait from when the answer came, a second past
// the end, and with the control that does so again (controls/round5/fb7-2-read-began.patch, which
// replaces round5/fb6-2-read-began.patch).
func TestALedgerHoldArmsItsEndFromWhenItsReadBegan(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := newHandoff(t, "")
	// The hold's end on this process's clock, taken before the write: the rate limits' own end
	// comes after it by the write's latency, as they begin the two-minute wait as the write runs.
	end := time.Now().Add(2 * time.Minute)
	if _, err := h.limits.Record(ctx, githubapp.AppScope, 2*time.Minute, githubrate.CauseSecondaryLimit); err != nil {
		t.Fatalf("UNKNOWN: record the App's hold: %v", err)
	}
	processB := newProcessAppHolds(connectSettingsBus(t, h.natsURL), h.limits, h.hook, func(limitstate.Limit) {})
	github := newAppJWTGitHub(t)
	client, err := githubapp.New(&auth.AppConfig{ClientID: handoffClientID, PEM: h.pem}, github.url,
		githubapp.WithLimits(slowLimits{Store: h.limits, late: time.Second}), githubapp.WithAppHolds(processB.read))
	if err != nil {
		t.Fatalf("Dispatch's App client: %v", err)
	}
	var held *githubapp.RateLimitError
	if _, err := client.Installed(ctx, "acme", "widgets"); !errors.As(err, &held) || !held.Held || github.requests.Load() != 0 {
		t.Fatalf("UNKNOWN: process B's App call answered %v after GitHub got %d requests, want the hold in the rate limits and none", err, github.requests.Load())
	}
	processB.ends.Lock()
	armed := processB.serialAfter
	processB.ends.Unlock()
	if armed.IsZero() || armed.After(end.Add(250*time.Millisecond)) {
		t.Fatalf("process B arms the hold's end at %s, want no later than the rate limits' end, about %s; their answer came a second late",
			armed.Format(time.RFC3339Nano), end.Format(time.RFC3339Nano))
	}
}

// 4a: a process's hold for a refusal ends at GitHub's end. The client records the refusal in the
// rate limits before it hands it to the process's App holds, and that record can be slow; main's
// database held the App from the refusal for GitHub's wait (ratelimit.Store.Record runs on the
// database's clock when the write begins), and its other clients sent again at GitHub's end. Here
// the process cannot read the bucket, so each App call takes the slot; GitHub refuses the first
// for one second, and its record in the rate limits answers three seconds late. A second App call
// made after that must go out (2 requests in all), as main's did. Fails at 2b2065ae, which held the
// process for GitHub's wait from the slot's release, until second four, and with the control that
// does so again (controls/round5/fb6-3-release-wait.patch).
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

// 4b: the slot's bound must not free it before the refusal its call met reaches the process. Here
// the process cannot read the bucket, so each App call takes the slot. GitHub answers the first
// with its ten-minute secondary limit near the end of the request's deadline, and the record of the
// limit in the rate limits takes longer than the bound's LimitRecordTimeout and then fails, so the
// bound runs out while the client records it. A second App call must still be held, and GitHub
// must get 1 request. Fails at 2b2065ae, whose bound freed the slot before the client noted the
// refusal and released it with no refusal, so the second call went out, and with the control that
// notes the refusal only after its record again (controls/round5/fb6-4-late-note.patch).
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

// 4c: past an early end, the process's App calls go one at a time until GitHub answers one without
// a refusal, and then every call that waits for the slot for that alone must go at once. Main's
// Dispatch sent such calls together, and a call that waited its turn behind two slow ones could run
// out of its deadline before it went. Here the process carried a limit whose end came early, and
// three healthy App calls meet past it: the first takes the slot, and the other two queue for it
// (a hook marks each as it starts to wait). GitHub answers the first, and the other two must then
// reach GitHub together, each before GitHub answers the other, and all three must succeed. Does not
// build at 2b2065ae, which has no hook for a call's wait (queued) and whose queued calls went one
// at a time until the slot reached each; fails with the control that does so again
// (controls/round5/fb6-5-no-wake.patch).
func TestAppCallsQueuedAtAnEarlyEndGoTogetherOnceGitHubAnswersTheFirst(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := newHandoff(t, "")
	h.clock.Set(time.Now().Add(-90 * time.Second))
	h.listenerLimitAwaitingForwarding("120")
	holds := newProcessAppHolds(connectSettingsBus(t, h.natsURL), h.limits, h.hook, func(limitstate.Limit) {})
	h.carry.carried = holds.carried
	h.carryOnce()
	if owed := h.owedAppLimits(); len(owed) != 0 {
		t.Fatalf("UNKNOWN: the bucket still owes Dispatch %v after the periodic carry reported it", owed)
	}
	h.age(githubapp.AppScope, 91*time.Second)
	holds.now = func() time.Time { return time.Now().Add(91 * time.Second) }
	const callers = 3
	queued := make(chan struct{}, callers)
	holds.queued = func() {
		select {
		case queued <- struct{}{}:
		default:
		}
	}
	var requests atomic.Int64
	var apart atomic.Bool
	arrived := make(chan struct{}, callers)
	answerFirst, laterTogether := make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := requests.Add(1)
		if n == callers {
			close(laterTogether)
		}
		arrived <- struct{}{}
		if n == 1 {
			select {
			case <-answerFirst:
			case <-r.Context().Done():
				return
			}
		} else {
			select {
			case <-laterTogether:
			case <-time.After(3 * time.Second):
				apart.Store(true)
			case <-r.Context().Done():
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(installationAnswer))
	}))
	t.Cleanup(server.Close)
	ended := make(chan error, callers)
	call := func(client *githubapp.Client) {
		_, err := client.Installed(ctx, "acme", "widgets")
		ended <- err
	}
	go call(h.dispatchClient(server.URL, holds.read))
	testwait.Receive(t, "the first App call to reach GitHub", arrived)
	for range callers - 1 {
		go call(h.dispatchClient(server.URL, holds.read))
	}
	for range callers {
		testwait.Receive(t, "an App call to wait for the slot", queued)
	}
	close(answerFirst)
	for range callers {
		if err := testwait.Receive(t, "an App call to end", ended); err != nil {
			t.Errorf("an App call answered %v, want GitHub's answer", err)
		}
	}
	if got := requests.Load(); got != callers || apart.Load() {
		t.Fatalf("GitHub got %d requests, and the later calls came apart (%t), want %d and the two later calls together", got, apart.Load(), callers)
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

// slowLimits answers each read of the rate limits late: the read runs at once, and its answer takes
// late to come back. It slows both reads an App call may make (githubapp.LimitEnds).
type slowLimits struct {
	*ratelimit.Store
	late time.Duration
}

func (l slowLimits) Wait(ctx context.Context, scope string) (time.Duration, time.Time, error) {
	wait, recorded, err := l.Store.Wait(ctx, scope)
	time.Sleep(l.late)
	return wait, recorded, err
}

func (l slowLimits) WaitEnd(ctx context.Context, scope string, within time.Duration) (time.Duration, time.Time, time.Time, error) {
	wait, recorded, end, err := l.Store.WaitEnd(ctx, scope, within)
	time.Sleep(l.late)
	return wait, recorded, end, err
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
// reported, with its start and its end, before the carry clears it from the bucket. The listener's
// clock is two minutes behind and GitHub asks for one second, so the carried limit has run out on
// Dispatch's clock. Fails at 565d02db, whose carry recorded nothing for a limit that had run out and
// cleared it unreported, and with the control that drops that report
// (controls/round5/fb8-4-expired-report.patch).
func TestAnAppLimitCarriedAfterItRanOutIsReportedBeforeItIsCleared(t *testing.T) {
	t.Parallel()
	h := newHandoff(t, "")
	h.clock.Set(time.Now().Add(-2 * time.Minute))
	h.listenerLimitAwaitingForwarding("1")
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
// so its hold ID. GitHub asks for one second; the listener's sweep meets the limit while Dispatch's
// hold service is down, and Dispatch learns of it two minutes later. Fails at 2b2065ae, which
// reported a forwarded limit as begun at its end and a carried one about a minute late, and with
// the controls that report from Dispatch's clock again (controls/round5/fb8-6a-report-now.patch)
// and that drop the start the listener hands on (controls/round5/fb6-6b-no-start.patch).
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
		h.webhook.Limit(http.MethodGet, http.StatusTooManyRequests, http.Header{"Retry-After": {"1"}})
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
		h.listenerLimitAwaitingForwarding("1")
		start, until := h.owedAppLimit(githubrate.CauseSecondaryLimit)
		var reported []limitstate.Limit
		h.carry.report = func(limit limitstate.Limit) { reported = append(reported, limit) }
		h.carryOnce()
		if len(reported) != 1 {
			t.Fatalf("the carry reported %+v, want the one limit the sweep met", reported)
		}
		checkReportedAsMet(t, reported[0], start, until)
	})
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
// reset (controls/round4/2a-receipt-max.patch); the listener's own hold fails with the control that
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
// date. The listener must hand the date on, and Dispatch must hold the App at least until it on
// Dispatch's clock, by the forward or by the carry while Dispatch's hold service is down; with a
// Date, the listener must hold its own sweep for GitHub's wait by its Date. Fails at 565d02db for a
// listener ahead, whose LimitReset named no end for a date, so Dispatch held the App 30 s short,
// and with the control that drops the date from LimitEnd
// (controls/round4/2-retry-after-date.patch). A listener behind holds longer at 565d02db and here.
func TestDispatchHoldsTheAppNoShorterThanMainForARetryAfterDateWhateverTheListenersClock(t *testing.T) {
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
				checkEndHold(t, path == "carry", row.skew, row.dated, http.StatusTooManyRequests, func(date, end time.Time) http.Header {
					return http.Header{"Retry-After": {end.Format(http.TimeFormat)}, "Date": {date.Format(http.TimeFormat)}}
				})
			})
		}
	}
}

// checkEndHold has the listener's sweep meet a refusal with status whose header names an end 10
// minutes past GitHub's Date, date, and checks that Dispatch holds the App at least until the end.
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
	if until.Before(reset) {
		t.Errorf("Dispatch holds the App until %s, %s before the end GitHub named at %s, where main's Dispatch, which read the end on its own clock, held it until the end",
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
// (controls/round4/5-combined.patch).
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
