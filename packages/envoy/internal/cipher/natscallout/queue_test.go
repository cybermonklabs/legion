//go:build unix

package natscallout

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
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

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// slowIntrospect answers each session's token after wait, giving up when ctx ends, as a broker
// whose database is slow does.
func slowIntrospect(wait time.Duration, sessions ...*session) Deps {
	answer := introspector(sessions...)
	return Deps{Introspect: func(ctx context.Context, token string) (oauthwire.Introspection, error) {
		select {
		case <-ctx.Done():
			return oauthwire.Introspection{}, ctx.Err()
		case <-time.After(wait):
		}
		return answer(ctx, token)
	}}
}

// connectAll connects every session at once and answers each one's error and how long its connect
// took, in the order of sessions.
func connectAll(t *testing.T, url string, sessions []*session) ([]error, []time.Duration) {
	t.Helper()
	errs := make([]error, len(sessions))
	took := make([]time.Duration, len(sessions))
	var wait sync.WaitGroup
	for index, s := range sessions {
		wait.Add(1)
		go func() {
			defer wait.Done()
			began := time.Now()
			nc, err := connectSession(t, url, s, nil)
			took[index], errs[index] = time.Since(began), err
			if err == nil {
				nc.Close()
			}
		}()
	}
	wait.Wait()
	return errs, took
}

func sessionsNamed(t *testing.T, prefix string, n int) []*session {
	t.Helper()
	sessions := make([]*session, n)
	for index := range sessions {
		sessions[index] = newSession(t, fmt.Sprintf("%s_%d", prefix, index), 15*time.Minute)
	}
	return sessions
}

// The budget starts at delivery, not when a decision slot opens, and the histogram includes
// the wait. Two 710 ms introspections leave less than the minimum time to decide; two 700 ms
// introspections would leave exactly the minimum.
func TestTheBudgetCountsTheTimeARequestWaitsForASlot(t *testing.T) {
	t.Parallel()
	keys := testnats.NewCalloutKeys(t)
	url := testnats.StartWithCallout(t, keys)
	sessions := sessionsNamed(t, "ses_queued", 3)
	start := time.Now()
	fake := clocktest.New(start)
	const introspectionTime = 710 * time.Millisecond
	registry := metrics.New()
	introspect := introspector(sessions...)
	var asked atomic.Int32
	deps := Deps{
		Clock:   fake,
		Metrics: NewMetrics(registry),
		Introspect: func(ctx context.Context, token string) (oauthwire.Introspection, error) {
			asked.Add(1)
			if err := fake.Sleep(ctx, introspectionTime); err != nil {
				return oauthwire.Introspection{}, err
			}
			return introspect(ctx, token)
		},
	}
	service := startTuned(t, url, keys, deps, Decide, replicaSlots(1))
	// If an assertion fails, expire the requests before Close waits for their goroutines.
	t.Cleanup(func() { fake.Advance(decideBudget) })

	results := make(chan []error, 1)
	go func() {
		errs, _ := connectAll(t, url, sessions)
		results <- errs
	}()
	fake.AwaitArmedAt(t, "first introspection", start.Add(introspectionTime))
	testwait.Until(t, "two requests waiting for the slot", func() (int64, bool) {
		n := service.waiting.Load()
		return n, n == 2
	})
	fake.Advance(introspectionTime)
	fake.AwaitArmedAt(t, "second introspection", start.Add(2*introspectionTime))
	fake.Advance(introspectionTime)
	refused := testwait.Until(t, "a budget refusal or a third introspection", func() (int, bool) {
		n := refusedFor(t, registry, labelBudget)
		return n, n > 0 || asked.Load() >= 3
	})
	require.Equal(t, 1, refused, "the third request started introspection instead of being refused under budget")

	errs := testwait.Receive(t, "three client results", results)
	admitted, denied := 0, 0
	for _, err := range errs {
		if err == nil {
			admitted++
		} else {
			require.ErrorIs(t, err, nats.ErrAuthorization)
			denied++
		}
	}
	require.Equal(t, 2, admitted, "the requests that fit their budget were not admitted: %v", errs)
	require.Equal(t, 1, denied, "the request that spent its budget waiting was not refused: %v", errs)

	// The answer goes out before the histogram update. Close waits for all three updates.
	service.Close()
	text := scrape(t, registry)
	for line := range strings.Lines(text) {
		if value, ok := strings.CutPrefix(line, "broker_nats_callout_seconds_sum "); ok {
			sum, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
			require.NoError(t, err)
			require.InDelta(t, 3.55, sum, 1e-9, "total decision time from delivery on the replica clock")
			return
		}
	}
	t.Fatalf("scrape did not contain broker_nats_callout_seconds_sum:\n%s", text)
}

// holdingDecision holds the decision for holder's token until release, even if its budget ends.
func holdingDecision(holder *session) (decide DecideFunc, entered <-chan struct{}, release func()) {
	signal, gate := make(chan struct{}), make(chan struct{})
	decide = func(ctx context.Context, deps Deps, services []config.NATSService, req Request) (Decision, error) {
		if req.Token == holder.token {
			close(signal)
			<-gate
		}
		return Decide(ctx, deps, services, req)
	}
	return decide, signal, sync.OnceFunc(func() { close(gate) })
}

// A waiting request is refused when its budget ends, even if the holder ignores cancellation.
// The client error alone could be the hub's own timeout, so its log must show the replica's
// budget refusal before the gate opens.
func TestAWaitingRequestIsRefusedWhenItsBudgetIsSpent(t *testing.T) {
	t.Parallel()
	keys := testnats.NewCalloutKeys(t)
	server, url := startPatientDebugCalloutServer(t, keys)
	holder, waiter := newSession(t, "ses_stuck", 15*time.Minute), newSession(t, "ses_waiting", 15*time.Minute)
	start := time.Now()
	fake := clocktest.New(start)
	deps := Deps{Clock: fake, Introspect: introspector(holder, waiter)}
	decide, entered, release := holdingDecision(holder)
	service := startTuned(t, url, keys, deps, decide, replicaSlots(1))
	releaseHolderAtCleanup(t, service, release)

	held := connectSessionInBackgroundWithin(t, url, holder, patientTimeout(t))
	testwait.Receive(t, "holder entered the decision slot", entered)
	waited := connectSessionInBackgroundWithin(t, url, waiter, patientTimeout(t))
	testwait.Until(t, "one request waiting for the slot", func() (int64, bool) {
		n := service.waiting.Load()
		return n, n == 1
	})
	fake.AwaitArmedCountAt(t, "holder and waiter budgets", start.Add(decideBudget), 2)
	fake.Advance(decideBudget)
	require.ErrorIs(t, testwait.Receive(t, "waiter's client result", waited), nats.ErrAuthorization,
		"the request behind a stuck slot was not refused")
	reason := budgetRefusal("the wait for a decision slot").Reason
	read := testwait.Until(t, "the hub reads the budget refusal or gives up", func() (int, bool) {
		n := hubReadRefusals(server, reason)
		return n, n > 0 || hubGaveUps(server) > 0
	})
	require.Equal(t, 1, read, "the hub gave up instead of reading the replica's budget refusal")
	release()
	testwait.Receive(t, "holder's client result after release", held)
}

// A request that spends its budget waiting for a slot is refused naming the wait, without
// introspecting its token. Keep the holder blocked until that refusal is counted so the
// waiter's reason is the first recorded; Close writes it if no tick did.
func TestABudgetSpentWaitingForASlotNamesTheWait(t *testing.T) {
	t.Parallel()
	keys := testnats.NewCalloutKeys(t)
	url := testnats.StartWithCallout(t, keys)
	holder, waiter := newSession(t, "ses_holder", 15*time.Minute), newSession(t, "ses_waiter", 15*time.Minute)
	start := time.Now()
	fake := clocktest.New(start)
	var asked atomic.Int32
	introspect := introspector(holder, waiter)
	log := &logtest.Buffer{}
	registry := metrics.New()
	deps := Deps{
		Clock:   fake,
		Log:     slog.New(slog.NewTextHandler(log, nil)),
		Metrics: NewMetrics(registry),
		Introspect: func(ctx context.Context, token string) (oauthwire.Introspection, error) {
			if token == waiter.token {
				asked.Add(1)
			}
			return introspect(ctx, token)
		},
	}
	decide, entered, release := holdingDecision(holder)
	service := startTuned(t, url, keys, deps, decide, replicaSlots(1))
	t.Cleanup(release)

	held := connectSessionInBackground(t, url, holder)
	testwait.Receive(t, "holder entered the decision slot", entered)
	waited := connectSessionInBackground(t, url, waiter)
	testwait.Until(t, "one request waiting for the slot", func() (int64, bool) {
		n := service.waiting.Load()
		return n, n == 1
	})
	fake.AwaitArmedCountAt(t, "holder and waiter budgets", start.Add(decideBudget), 2)
	fake.Advance(decideBudget)
	require.ErrorIs(t, testwait.Receive(t, "waiter's client result", waited), nats.ErrAuthorization)
	testwait.Until(t, "the waiter's refusal counted for metrics and reporting", func() (int, bool) {
		n := refusedFor(t, registry, labelBudget)
		// The metric updates first. Wait for the tally too, so the holder's later budget
		// refusal cannot take the first detail in the report.
		counted := service.answer.refusals.count(labelBudget)
		return n, n == 1 && (counted == 1 || strings.Contains(log.String(), "budget="))
	})
	release()
	testwait.Receive(t, "holder's client result after release", held)
	service.Close()
	require.Contains(t, log.String(), "budget=")
	require.Contains(t, log.String(), "budget at the wait for a decision slot", "no refusal named the wait:\n%s", log.String())
	require.Zero(t, asked.Load(), "the broker was asked about a token whose wait had spent its budget:\n%s", log.String())
}

// A request past the waiting bound is refused while the slot's holder still holds it and the
// queue is full, naming the bound. The hub must read the replica's refusal before the release;
// its own timeout would not prove that the replica refused the request. The test holds the
// holder's and the waiters' requests across its own steps, so their hub and clients wait until
// just before the test binary's deadline (startPatientDebugCalloutServer, patientTimeout).
func TestARequestPastTheWaitingBoundIsRefusedAtOnce(t *testing.T) {
	t.Parallel()
	keys := testnats.NewCalloutKeys(t)
	server, url := startPatientDebugCalloutServer(t, keys)
	holder, extra := newSession(t, "ses_holder", 15*time.Minute), newSession(t, "ses_extra", 15*time.Minute)
	waiters := sessionsNamed(t, "ses_waiting", 2)
	log := &logtest.Buffer{}
	registry := metrics.New()
	start := time.Now()
	fake := clocktest.New(start)
	deps := Deps{
		Clock:      fake,
		Introspect: introspector(append([]*session{holder, extra}, waiters...)...),
		Log:        slog.New(slog.NewTextHandler(log, nil)),
		Metrics:    NewMetrics(registry),
	}
	decide, entered, release := holdingDecision(holder)
	service := startTuned(t, url, keys, deps, decide, replicaSlots(1), replicaWaitingBound(2))
	releaseHolderAtCleanup(t, service, release)

	held := connectSessionInBackgroundWithin(t, url, holder, patientTimeout(t))
	testwait.Receive(t, "holder entered the decision slot", entered)
	var waited []<-chan error
	for _, waiter := range waiters {
		waited = append(waited, connectSessionInBackgroundWithin(t, url, waiter, patientTimeout(t)))
	}
	testwait.Until(t, "both waiters waiting for the slot", func() (int64, bool) {
		n := service.waiting.Load()
		return n, n == int64(len(waiters))
	})
	// Each request the replica queues for the slot arms its decision budget on the fake clock,
	// which never moves here, and one it refuses at the waiting bound arms none.
	budget := start.Add(decideBudget)
	queued := 1 + len(waiters)
	fake.AwaitArmedCountAt(t, "the holder's and the waiters' decision budgets", budget, queued)

	refused := connectSessionInBackground(t, url, extra)
	// The wait ends on any refusal the hub reads, on its give-up, on another decision budget, or on
	// an extra client's result that is no refusal, so a request that waited for the slot, or that
	// the replica admitted without queueing it, fails at once. A refusal can reach the client before
	// the hub logs its read (hubReadRefusals), so on a refusal the wait goes on to the hub's read.
	reason := waitingRefusal(2).Reason
	var extraResult error
	extraEnded := false
	read := testwait.Until(t, "the hub reads a refusal or gives up, the replica queues the request, or the extra client ends unrefused", func() (int, bool) {
		if !extraEnded {
			select {
			case extraResult = <-refused:
				extraEnded = true
			default:
			}
		}
		unrefused := extraEnded && !errors.Is(extraResult, nats.ErrAuthorization)
		log := server.Log()
		return hubReadRefusalsIn(log, reason), unrefused || hubReadRefusalsIn(log, "") > 0 || hubGaveUpsIn(log) > 0 || armedAt(fake, budget) > queued
	})
	armed := armedAt(fake, budget)
	require.Equal(t, queued, armed, "the request past the waiting bound was queued for the slot instead of refused: %d decision budgets armed at %s, want %d", armed, budget.Format(time.RFC3339Nano), queued)
	if !extraEnded {
		extraResult = testwait.Receive(t, "extra client's refusal", refused)
	}
	require.ErrorIs(t, extraResult, nats.ErrAuthorization, "the request past the waiting bound was not refused")
	var readLines []string
	for line := range strings.Lines(server.Log()) {
		if strings.HasPrefix(line, hubReadLine) {
			readLines = append(readLines, strings.TrimSuffix(line, "\n"))
		}
	}
	require.Equal(t, 1, read, "the hub did not read exactly one refusal with the waiting bound's reason %q: it read %q and gave up %d times", reason, readLines, hubGaveUps(server))
	require.EqualValues(t, len(waiters), service.waiting.Load(), "the queued requests stopped waiting before release")
	release()
	require.NoError(t, testwait.Receive(t, "holder's client result", held), "the slot's holder was refused")
	for index, result := range waited {
		require.NoError(t, testwait.Receive(t, "a waiter's client result", result), "waiter %d of the bound was refused", index)
	}
	service.Close()
	require.Equal(t, 1, refusedFor(t, registry, labelWaitingBound), "the refusal was not counted under its label")
	require.Contains(t, log.String(), labelWaitingBound+"=1", "the refusal was not in the broker's log:\n%s", log.String())
	require.Contains(t, log.String(), "2 requests already wait for a decision slot", "the refusal did not name the bound:\n%s", log.String())
}

// A request past both bounds goes unanswered and is counted immediately, but logged at most
// once a minute. The hub's give-up lines distinguish drops from replica refusals. The metric
// and tally must count the second drop before the clock advances to test the log interval.
func TestARequestPastBothBoundsIsDroppedCountedAndLoggedOnceAMinute(t *testing.T) {
	t.Parallel()
	keys := testnats.NewCalloutKeys(t)
	server, url := startQuickDebugCalloutServer(t, keys)
	start := time.Now()
	fake := clocktest.New(start)
	dropped := newSession(t, "ses_dropped", 15*time.Minute)
	var asked atomic.Int32
	introspect := introspector(dropped)
	log := &logtest.Buffer{}
	registry := metrics.New()
	deps := Deps{
		Introspect: func(ctx context.Context, token string) (oauthwire.Introspection, error) {
			asked.Add(1)
			return introspect(ctx, token)
		},
		Log:     slog.New(slog.NewTextHandler(log, nil)),
		Clock:   fake,
		Metrics: NewMetrics(registry),
	}
	service := startTuned(t, url, keys, deps, Decide, replicaWaitingBound(0), replicaRefusingBound(0), replicaLiveness(20*time.Millisecond, 10*time.Second))

	const dropLine = "dropped authorization requests"
	countLines := func() int { return strings.Count(log.String(), dropLine) }
	countHeld := func() int64 {
		return service.answer.dropped.count(dropLabels[dropPastBounds])
	}
	first := connectSessionInBackground(t, url, dropped)
	testwait.Until(t, "first drop counted and logged", func() ([2]int, bool) {
		drops, lines := droppedFor(t, registry, dropPastBounds), countLines()
		return [2]int{drops, lines}, drops == 1 && lines == 1
	})
	require.Contains(t, log.Lines(dropLine), "past_bounds=1")
	second := connectSessionInBackground(t, url, dropped)
	testwait.Until(t, "second drop counted and held for the next report", func() ([2]int64, bool) {
		drops, held := droppedFor(t, registry, dropPastBounds), countHeld()
		return [2]int64{int64(drops), held}, drops == 2 && held == 1
	})
	for _, result := range []<-chan error{first, second} {
		require.ErrorIs(t, testwait.Receive(t, "dropped client's result", result), nats.ErrAuthorization,
			"the hub admitted a client whose request was dropped")
	}
	gaveUp := testwait.Until(t, "the hub gives up on both drops", func() (int, bool) {
		n := hubGaveUps(server)
		return n, n >= 2
	})
	require.Equal(t, 2, gaveUp)

	fake.Advance(59 * time.Second)
	service.report(false)
	require.Equal(t, 1, countLines(), "the reporter logged a second drop line before a minute passed:\n%s", log.String())
	require.EqualValues(t, 1, countHeld(), "the second drop left the tally before a minute passed")
	fake.Advance(2 * time.Second)
	testwait.Until(t, "the second drop reported after a minute", func() (string, bool) {
		lines := log.Lines(dropLine)
		return lines, strings.Count(lines, dropLine) == 2 && strings.Count(lines, "past_bounds=1") == 2
	})
	require.Zero(t, asked.Load(), "the broker was asked about a dropped request")
	require.Zero(t, service.waiting.Load(), "a dropped request is still counted waiting")
	require.Zero(t, service.refusing.Load(), "a dropped request is still counted being refused")
}

// connectSessionInBackground lets the test act on the request before the client gets its answer.
func connectSessionInBackground(t *testing.T, url string, s *session) <-chan error {
	t.Helper()
	return connectSessionInBackgroundWithin(t, url, s, 10*time.Second)
}

// connectSessionInBackgroundWithin is connectSessionInBackground with the client's connect deadline
// at timeout (connectSessionWithin).
func connectSessionInBackgroundWithin(t *testing.T, url string, s *session, timeout time.Duration) <-chan error {
	t.Helper()
	result := make(chan error, 1)
	go func() {
		nc, err := connectSessionWithin(t, url, s, nil, timeout)
		if err == nil {
			nc.Close()
		}
		result <- err
	}()
	return result
}

// releaseHolderAtCleanup releases the held decision when t's cleanups run, before the replica
// closes, and has the hub read every answer the replica writes before the hub stops: its stop waits
// for each callout it has no answer to until its authorization timeout (nats-server v2.15.4
// auth_callout.go:616-623), which the patient hub (startPatientDebugCalloutServer) ends only just
// before the test binary's alarm. A replica that the test closed itself was closed after every
// client had its result, so the hub had read every answer. Otherwise the cleanup drains the
// replica's subscription, as Close does, and waits until its last delivery has returned
// (delivered): no request is delivered after that, so none adds to service.wait while the cleanup
// waits on it. Once every answer is written it flushes the replica's connection: the hub reads an
// answer in that connection's read loop (processReply, auth_callout.go:399, :507), so when the
// flush's PONG returns it has read every answer written before the PING. The flush needs a deadline,
// since nats.go refuses a context with none (ErrNoDeadlineContext): testwait's, or under -timeout 0,
// where testwait's context has none, patientTimeout's day. A request still on its way after the
// drain gets no answer, and the hub waits for it until the patient timeout. Close then finds the
// subscription already drained, and goes on as after a drain of its own.
func releaseHolderAtCleanup(t *testing.T, service *Service, release func()) {
	t.Helper()
	t.Cleanup(func() {
		release()
		if service.conn.IsClosed() {
			return
		}
		if err := service.sub.Drain(); err != nil {
			t.Errorf("the replica's subscription did not drain: %v", err)
			return
		}
		testwait.Receive(t, "the replica's last delivery to return", service.delivered)
		answered := make(chan struct{})
		go func() {
			service.wait.Wait()
			close(answered)
		}()
		testwait.Receive(t, "the replica to write every answer it started", answered)
		ctx := testwait.Context(t)
		if _, bounded := ctx.Deadline(); !bounded {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, patientTimeout(t))
			defer cancel()
		}
		if err := service.conn.FlushWithContext(ctx); err != nil {
			t.Errorf("the replica's connection did not flush its answers to the hub: %v", err)
		}
	})
}

// startPatientDebugCalloutServer is startDebugCalloutServer with the hub's authorization timeout at
// patientTimeout, for a test that holds callout requests across steps of its own: the hub then
// times none of them out while the test runs, where the deployed two seconds would race those steps
// against the machine's load. It fails the test unless the hub's /varz reports that timeout.
func startPatientDebugCalloutServer(t *testing.T, keys testnats.CalloutKeys) (*testnats.Server, string) {
	t.Helper()
	server, url := testnats.StartWithCalloutServer(t, keys)
	timeout := patientTimeout(t)
	server.Restart(t, withDebug(calloutConfigWithTimeout(t, keys, timeout)))
	require.Equal(t, timeout.Seconds(), hubAuthTimeout(t, server), "the patient hub's /varz auth_timeout")
	return server, url
}

// patientTimeout is the time left before the test binary's deadline less 15 s, in whole seconds:
// past testwait's give-up, 30 s before the deadline, so the hub times out no request that a wait of
// the test still waits on, and before the binary's alarm, so a callout that no answer reaches ends
// before it and the run ends at its own failure; in a failing run, a callout that starts more than
// 15 s after the hub can outlast the alarm, and the run then still ends failed, at the alarm. It
// fails the test at once when that is not above the deployed hub's timeout
// (testnats.CalloutAuthTimeout). Under -timeout 0 there is no deadline, as testwait's doc says of
// its own waits, so it is a day.
func patientTimeout(t *testing.T) time.Duration {
	t.Helper()
	deadline, ok := t.Deadline()
	if !ok {
		return 24 * time.Hour
	}
	timeout := (time.Until(deadline) - 15*time.Second).Truncate(time.Second)
	if deployed := testnats.CalloutAuthTimeout * time.Second; timeout <= deployed {
		t.Fatalf("the test binary's deadline %s leaves a patient hub %s, not above the deployed %s", deadline.Format(time.RFC3339Nano), timeout, deployed)
	}
	return timeout
}

// armedAt is how many of fake's pending timers are due at at.
func armedAt(fake *clocktest.Fake, at time.Time) int {
	n := 0
	for _, due := range fake.Armed() {
		if due.Equal(at) {
			n++
		}
	}
	return n
}

// deliveryHold is one replica's delivery hold (replicaHoldDelivery): made before the replica and
// handed to it, so a hold reaches no other replica. Until the test arms it every delivery passes;
// once armed, each delivery of a request reports on entered and waits there, before the request's
// budget starts, until release, which lets every held delivery and every later one through. A test
// registers release with t.Cleanup after it starts the service, so the release runs before the
// service's own Close, which waits for the held delivery, on every path, a failed assertion's
// included.
type deliveryHold struct {
	armed   atomic.Bool
	entered chan struct{}
	gate    chan struct{}
	once    sync.Once
}

func newDeliveryHold() *deliveryHold {
	return &deliveryHold{entered: make(chan struct{}, 64), gate: make(chan struct{})}
}

func (h *deliveryHold) arm() { h.armed.Store(true) }

// release lets every held delivery through, and every later one; a second call does nothing.
func (h *deliveryHold) release() { h.once.Do(func() { close(h.gate) }) }

// hold is the replica's hook (replicaSettings.holdDelivery), run at the start of each delivery.
func (h *deliveryHold) hold() {
	if !h.armed.Load() {
		return
	}
	select {
	case <-h.gate:
		return
	default:
	}
	select {
	case <-h.gate:
		return
	case h.entered <- struct{}{}:
	}
	<-h.gate
}

// A connected replica drains its subscription so it can answer every request already routed
// to it. Keep delivery held until the drain starts: unsubscribing instead would drop the two
// buffered requests.
func TestAClosingReplicaAnswersTheRequestsItHolds(t *testing.T) {
	t.Parallel()
	hold := newDeliveryHold()
	keys := testnats.NewCalloutKeys(t)
	url := testnats.StartWithCallout(t, keys)
	sessions := sessionsNamed(t, "ses_held", 3)
	service := startTuned(t, url, keys, Deps{Introspect: introspector(sessions...)}, Decide, replicaHoldDelivery(hold))
	t.Cleanup(hold.release)
	hold.arm()

	results := make(chan []error, 1)
	go func() {
		errs, _ := connectAll(t, url, sessions)
		results <- errs
	}()
	testwait.Receive(t, "first delivery held", hold.entered)
	// Pending counts the request at the hold too: nats.go takes a message off the subscription's
	// pending count only once its callback returns.
	testwait.Until(t, "all three requests held by the subscription", func() (int, bool) {
		pending, _, err := service.sub.Pending()
		require.NoError(t, err)
		return pending, pending == len(sessions)
	})
	closed := make(chan struct{})
	go func() {
		service.Close()
		close(closed)
	}()
	testwait.Until(t, "the closing replica draining", func() (bool, bool) {
		draining := service.sub.IsDraining()
		return draining, draining
	})
	hold.release()
	testwait.Receive(t, "the replica's Close to return", closed)
	errs := testwait.Receive(t, "three client results", results)
	for index, err := range errs {
		require.NoError(t, err, "session %d was refused: the closing replica dropped the request it held", index)
	}
}

// A replica closed while reconnecting must unsubscribe, not drain. A drain keeps the subscription
// in the connection so nats.go sends it again on reconnect; when the drain ends, it removes the
// subscription only on the client side. The hub would then route requests to a replica with no
// subscriber while its decisions finish. Keep the first decision held while new clients connect
// so they prove the closing replica left the group before its decisions finished.
func TestAReplicaClosedWhileReconnectingStaysOutOfTheGroup(t *testing.T) {
	t.Parallel()
	hold := newDeliveryHold()
	keys := testnats.NewCalloutKeys(t)
	server, url := testnats.StartWithCalloutServer(t, keys)
	recorder := newRedialRecorder()
	probes := sessionsNamed(t, "ses_probe", 20)
	sessions := sessionsNamed(t, "ses_after", 20)
	deps := Deps{Introspect: introspector(append(probes, sessions...)...)}
	deciding, gate := make(chan struct{}), make(chan struct{})
	entered := sync.OnceFunc(func() { close(deciding) })
	release := sync.OnceFunc(func() { close(gate) })
	watch := newClosingWatch(server, sessions)
	closing := startTuned(t, url, keys, deps, watch.wrap(func(ctx context.Context, deps Deps, services []config.NATSService, req Request) (Decision, error) {
		entered()
		<-gate
		return Decide(ctx, deps, services, req)
	}), replicaHoldDelivery(hold), replicaRedialWait(recorder.take))
	t.Cleanup(hold.release)
	t.Cleanup(release)
	hold.arm()

	staying := startTuned(t, url, keys, deps, Decide, replicaRedialWait(recorder.take))
	holdOneProbe(t, url, probes, closing.sub, hold)

	server.Stop(t)
	awaitStatus(t, "both replicas reconnecting", nats.RECONNECTING, closing.conn, staying.conn)
	closed := make(chan struct{})
	go func() {
		closing.Close()
		close(closed)
	}()
	valid := testwait.Until(t, "the closing replica unsubscribed or draining", func() (bool, bool) {
		valid := closing.sub.IsValid()
		return valid, !valid || closing.sub.IsDraining()
	})
	require.False(t, valid, "the closing replica drained its subscription while reconnecting instead of unsubscribing")
	server.Start(t)
	require.NoError(t, staying.Ready(testwait.Context(t)))
	awaitStatus(t, "the closing replica reconnected", nats.CONNECTED, closing.conn)
	require.NoError(t, closing.conn.FlushWithContext(testnats.Context(t)))
	require.False(t, closing.sub.IsValid(), "the closing replica retained its authorization subscription across reconnect")
	watch.connected(t, closing.conn)
	hold.release()
	testwait.Receive(t, "the released request entered its decision", deciding)

	requireEachAdmittedAwayFrom(t, url, watch, "after the hub returned", "the closing replica took its request")
	release()
	testwait.Receive(t, "the closing replica's Close to return", closed)
}

// If a replica reconnects during a drain, nats.go sends the draining subscription again. When
// the drain ends, nats.go removes it only on the client side. Close must close the connection
// before waiting for decisions, or the hub keeps routing to a replica with no subscriber.
// Keep delivery held until the reconnect and flush confirm the hub saw the subscription again.
// Once the drain ends, the connection must close, on the client and in the hub's own listing,
// while the first decision remains held; new clients must then be admitted.
func TestAReplicaThatReconnectsWhileItDrainsLeavesTheGroup(t *testing.T) {
	t.Parallel()
	hold := newDeliveryHold()
	keys := testnats.NewCalloutKeys(t)
	server, url := testnats.StartWithCalloutServer(t, keys)
	recorder := newRedialRecorder()
	long := newSession(t, "ses_long", 15*time.Minute)
	probes := sessionsNamed(t, "ses_probe", 20)
	sessions := sessionsNamed(t, "ses_after", 20)
	deps := Deps{Introspect: introspector(append(append(probes, sessions...), long)...)}
	decide, deciding, release := holdingDecision(long)
	watch := newClosingWatch(server, sessions)
	closing := startTuned(t, url, keys, deps, watch.wrap(decide), replicaHoldDelivery(hold), replicaRedialWait(recorder.take))
	t.Cleanup(hold.release)
	t.Cleanup(release)
	// The closing replica is the only one in the group yet, so it takes this request.
	connectSessionInBackground(t, url, long)
	testwait.Receive(t, "the closing replica entered the first decision", deciding)
	staying := startTuned(t, url, keys, deps, Decide, replicaRedialWait(recorder.take))
	hold.arm()

	holdOneProbe(t, url, probes, closing.sub, hold)

	closed := make(chan struct{})
	go func() {
		closing.Close()
		close(closed)
	}()
	testwait.Until(t, "the closing replica draining", func() (bool, bool) {
		draining := closing.sub.IsDraining()
		return draining, draining
	})
	server.Stop(t)
	awaitStatus(t, "both replicas reconnecting", nats.RECONNECTING, closing.conn, staying.conn)
	server.Start(t)
	require.NoError(t, staying.Ready(testwait.Context(t)))
	awaitStatus(t, "the closing replica reconnected", nats.CONNECTED, closing.conn)
	require.NoError(t, closing.conn.FlushWithContext(testnats.Context(t)))
	// Read before the hold's release lets the drain end, after which Close closes this connection.
	watch.connected(t, closing.conn)
	hold.release()
	testwait.Until(t, "the closing replica's drain to end", func() (bool, bool) {
		valid := closing.sub.IsValid()
		return valid, !valid
	})
	testwait.Until(t, fmt.Sprintf("the closing connection (cid %d) to close while its first decision is held, on the client and in the hub's /connz", watch.cid), func() (string, bool) {
		status, closedOnHub := closing.conn.Status(), len(watch.listed(t, "closed")) == 1
		return fmt.Sprintf("the client reads it %s, and the hub lists it closed: %t", status, closedOnHub), status == nats.CLOSED && closedOnHub
	})

	requireEachAdmittedAwayFrom(t, url, watch, "after the drain ended", "the hub routed its request to the closing replica")
	release()
	testwait.Receive(t, "the closing replica's Close to return", closed)
}

func awaitStatus(t *testing.T, what string, want nats.Status, conns ...*nats.Conn) {
	t.Helper()
	states := make([]nats.Status, len(conns))
	testwait.Until(t, what, func() ([]nats.Status, bool) {
		all := true
		for i, conn := range conns {
			states[i] = conn.Status()
			all = all && states[i] == want
		}
		return states, all
	})
}

// closingWatch watches a closing replica the hub must send none of sessions' requests to, two
// ways: the replica's decisions record each of those requests that reaches them (wrap), and the
// hub's own count of what it delivered on the replica's connection (deliveries) is read before the
// first of sessions connects and after each (requireEachAdmittedAwayFrom). A request sent there
// then fails the test by name, and not only as the refusal its client gets once the hub's
// authorization timeout passes, which a slow answer from the staying replica gets alike.
type closingWatch struct {
	server   *testnats.Server
	sessions []*session
	// ids is each session's id, by its token.
	ids map[string]string
	// cid is the client id the hub gave the replica's connection (connected).
	cid     uint64
	mu      sync.Mutex
	decided []string
}

func newClosingWatch(server *testnats.Server, sessions []*session) *closingWatch {
	ids := make(map[string]string, len(sessions))
	for _, s := range sessions {
		ids[s.token] = s.id
	}
	return &closingWatch{server: server, sessions: sessions, ids: ids}
}

// wrap is decide, first recording each of the sessions' requests that reaches it. It records no
// other request, so the request the replica holds from before the sessions connect is not counted.
func (w *closingWatch) wrap(decide DecideFunc) DecideFunc {
	return func(ctx context.Context, deps Deps, services []config.NATSService, req Request) (Decision, error) {
		if id, ok := w.ids[req.Token]; ok {
			w.mu.Lock()
			w.decided = append(w.decided, id)
			w.mu.Unlock()
		}
		return decide(ctx, deps, services, req)
	}
}

// decisions is the id of each of the sessions whose request reached wrap so far, in the order
// they reached it.
func (w *closingWatch) decisions() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.decided)
}

// connected reads the client id the hub gave the replica's connection, conn. A reconnect gives it
// a new one, so a test calls this once conn has reconnected, while conn is still open.
func (w *closingWatch) connected(t *testing.T, conn *nats.Conn) {
	t.Helper()
	cid, err := conn.GetClientID()
	require.NoError(t, err, "the closing replica's client id on the hub")
	w.cid = cid
}

// connzConnection is a connection as the hub's /connz lists it with subs=detail.
type connzConnection struct {
	CID           uint64            `json:"cid"`
	Subscriptions []hubSubscription `json:"subscriptions_list_detail"`
}

// hubSubscription is one subscription of a connection as the hub's /connz lists it with
// subs=detail. Msgs is how many messages the hub has delivered to it: nats-server adds one for each
// message it delivers to the subscription.
type hubSubscription struct {
	Subject string `json:"subject"`
	Queue   string `json:"qgroup"`
	Sid     string `json:"sid"`
	Msgs    int64  `json:"msgs"`
}

// listed is the replica's connection as the hub's /connz lists it among its connections in state
// (open, closed or all), or none where the hub lists no such connection there. The hub keeps a
// closed connection's subscriptions as they stood when it closed. The monitoring URL is read each
// time, since a restart gives the hub a new monitoring port.
func (w *closingWatch) listed(t *testing.T, state string) []connzConnection {
	t.Helper()
	response, err := http.Get(w.server.MonitorURL() + "/connz?subs=detail&state=" + state + "&cid=" + strconv.FormatUint(w.cid, 10))
	require.NoError(t, err)
	defer response.Body.Close()
	require.Equal(t, http.StatusOK, response.StatusCode, "the hub's /connz")
	var connz struct {
		Connections []connzConnection `json:"connections"`
	}
	require.NoError(t, json.NewDecoder(response.Body).Decode(&connz))
	for _, connection := range connz.Connections {
		require.Equal(t, w.cid, connection.CID, "the hub's /connz answered another connection than %d", w.cid)
	}
	return connz.Connections
}

// deliveries is each subscription to authSubject of the replica's connection, by sid, as the hub
// lists it now, open or closed, so a connection that closed before the read keeps its count.
func (w *closingWatch) deliveries(t *testing.T) map[string]hubSubscription {
	t.Helper()
	subs := map[string]hubSubscription{}
	for _, connection := range w.listed(t, "all") {
		for _, sub := range connection.Subscriptions {
			if sub.Subject == authSubject {
				subs[sub.Sid] = sub
			}
		}
	}
	return subs
}

// requireEachAdmittedAwayFrom connects each of watch's sessions in turn. After each connect, and
// before it requires that session admitted, it requires that the hub sent its request nowhere on
// the closing replica's connection: neither a delivery there that the hub counted since the
// connect before, nor a decision of the closing replica's for it.
func requireEachAdmittedAwayFrom(t *testing.T, url string, watch *closingWatch, when, why string) {
	t.Helper()
	before := watch.deliveries(t)
	for _, s := range watch.sessions {
		var err error
		testwait.Returns(t, s.id+"'s admission "+when, func() {
			_, err = connectSession(t, url, s, nil)
		})
		after := watch.deliveries(t)
		var delivered []string
		for _, sid := range slices.Sorted(maps.Keys(after)) {
			if sub := after[sid]; sub.Msgs > before[sid].Msgs {
				delivered = append(delivered, fmt.Sprintf("%s in queue %s (sid %s): %d before the connect, %d after", sub.Subject, sub.Queue, sid, before[sid].Msgs, sub.Msgs))
			}
		}
		decided := watch.decisions()
		if len(delivered) > 0 || len(decided) > 0 {
			t.Fatalf("%s's request was delivered to the closing replica's connection %s. The hub's deliveries on that connection (cid %d): %v. The sessions whose requests the closing replica decided: %v. %s's connect returned: %v",
				s.id, when, watch.cid, delivered, decided, s.id, err)
		}
		require.NoError(t, err, "%s was refused %s: %s", s.id, when, why)
		maps.Copy(before, after)
	}
}

// holdOneProbe connects one client at a time until the hub routes one to the closing replica,
// whose hold reports it on entered before any decision can start. A probe whose connect ends
// without reaching the hold went to the staying replica, and the loop goes on to the next one,
// whether that replica admitted it or the hub refused it first: what the test needs here is one
// request held, and the sessions after the hub returns are what it asserts admitted. Each reading
// takes the hold's report first, since a held probe's client is refused by the hub's own timeout
// once it has waited that long, and a reading that comes late can find both.
func holdOneProbe(t *testing.T, url string, probes []*session, sub *nats.Subscription, hold *deliveryHold) {
	t.Helper()
	for _, probe := range probes {
		result := connectSessionInBackground(t, url, probe)
		held := testwait.Until(t, probe.id+" held by the closing replica or answered without it", func() (bool, bool) {
			select {
			case <-hold.entered:
				return true, true
			default:
			}
			select {
			case <-result:
				return false, true
			default:
				return false, false
			}
		})
		if held {
			break
		}
	}
	pending, _, err := sub.Pending()
	require.NoError(t, err)
	require.Positive(t, pending, "the closing replica was routed no request to hold")
}

// Close must wait for the delivery callback to return before waiting for its decisions, or it
// could miss the decision the callback is about to start. This is the replica's first request,
// so no earlier hub clock reading can make it drop the request as late.
func TestCloseWaitsForTheRequestItWasDeliveringWhenItUnsubscribed(t *testing.T) {
	t.Parallel()
	hold := newDeliveryHold()
	keys := testnats.NewCalloutKeys(t)
	server, url := startQuickCalloutServer(t, keys)
	held := newSession(t, "ses_held", 15*time.Minute)
	var started, finished atomic.Int32
	// No event shows Close waiting on its wait group. A Close that skips waiting for delivery
	// can return before the test releases it; give the decision a second of its own latency so
	// the decision still cannot finish first if Close returns just after release.
	const closeWaitsMargin = time.Second
	deps := Deps{Introspect: introspector(held)}
	service := startTuned(t, url, keys, deps, func(ctx context.Context, deps Deps, services []config.NATSService, req Request) (Decision, error) {
		started.Add(1)
		defer finished.Add(1)
		testwait.Pause(closeWaitsMargin)
		return Decide(ctx, deps, services, req)
	}, replicaHoldDelivery(hold))
	t.Cleanup(hold.release)
	hold.arm()
	connectSessionInBackground(t, url, held)
	testwait.Receive(t, "the request held in delivery", hold.entered)

	server.Stop(t)
	awaitStatus(t, "the replica reconnecting", nats.RECONNECTING, service.conn)
	closed := make(chan int32, 1)
	go func() {
		service.Close()
		closed <- finished.Load()
	}()
	testwait.Until(t, "the closing replica unsubscribed", func() (bool, bool) {
		valid := service.sub.IsValid()
		return valid, !valid
	})
	hold.release()
	require.EqualValues(t, 1, testwait.Receive(t, "Close to return", closed),
		"Close returned before the decision of the request it was delivering ended (%d started)", started.Load())
}

// A request the hub has already given up on is dropped without a decision, and the broker is never
// asked about its token, whatever this broker's wall clock reads against the hub's: the drop reads
// how long the hub has waited from the hub's own clock (hubClock), never from the broker's. In each
// row a live request is decided and admitted, and a request held past its lifetime is dropped. The
// held one is held before it reaches the subscription, as a replica whose delivery goroutine fell
// behind holds what it has not reached; an earlier request from the same hub shows the replica the
// hub's clock, which is how it sees the hold. The replica times both requests on a fake clock that
// reads the wall clock plus what the test adds (clocktest.Held), and Deps.Now reads that plus the
// row's skew, so the hold's seven seconds pass on the replica's clock by an advance, not a sleep.
// Each row's hub has the short authorization timeout (startQuickCalloutServer), since the late
// client is refused by the hub's own timeout by design. The drop is counted under its reason, and
// logged.
//
// Each row fails a drop that reads the broker's wall clock against the hub's expiry, each on one of
// its two requests. Three seconds ahead, that drop reads the live request as given up on, refuses
// it and fails the first step. Thirty seconds behind, it reads the request held seven seconds as
// live, asks the broker about it and admits it. Three seconds behind would fail nothing: seven
// seconds on the hub is past the expiry even read three seconds late, and a hold short enough to
// read as live then is one the hub's clock reads inside the two seconds the drop allows
// (hubWholeSeconds), within a second of either side by where the hub's seconds fall, so no hold
// separates the two every run. Thirty seconds is inside the minute a connection proof's issue time
// may be off this broker's clock (ciphertoken.ProofClockSkew), so the live request's proof is
// accepted.
func TestARequestTheHubHasGivenUpOnIsDroppedWhateverTheBrokersClockReads(t *testing.T) {
	t.Parallel()
	for name, skew := range map[string]time.Duration{
		"the broker 3 s ahead of the hub": 3 * time.Second,
		"the broker 30 s behind the hub":  -30 * time.Second,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			hold := newDeliveryHold()
			keys := testnats.NewCalloutKeys(t)
			_, url := startQuickCalloutServer(t, keys)
			fake := clocktest.Held()
			live, late := newSession(t, "ses_live", 15*time.Minute), newSession(t, "ses_late", 15*time.Minute)
			var asked atomic.Int32
			introspect := introspector(live, late)
			log := &logtest.Buffer{}
			registry := metrics.New()
			deps := Deps{
				Introspect: func(ctx context.Context, token string) (oauthwire.Introspection, error) {
					asked.Add(1)
					return introspect(ctx, token)
				},
				Log:     slog.New(slog.NewTextHandler(log, nil)),
				Metrics: NewMetrics(registry),
				Clock:   fake,
				Now:     func() time.Time { return fake.Now().Add(skew) },
			}
			service := startTuned(t, url, keys, deps, Decide, replicaHoldDelivery(hold))
			t.Cleanup(hold.release)

			admitted := connectSessionInBackground(t, url, live)
			require.NoError(t, testwait.Receive(t, "the live client's admission", admitted),
				"a live request was not admitted with the broker's clock %s off the hub's:\n%s", skew, log.String())
			require.EqualValues(t, 1, asked.Load(), "the live request was not decided")

			hold.arm()
			refused := connectSessionInBackground(t, url, late)
			testwait.Receive(t, "the late request held in delivery", hold.entered)
			// Advance beyond the hub's authorization timeout and its whole-second allowance.
			fake.Advance(7 * time.Second)
			hold.release()
			testwait.Returns(t, "the replica's Close to return", service.Close)
			testwait.Receive(t, "the reporter to finish its final report", service.reported)
			require.Contains(t, scrape(t, registry), `broker_nats_callout_dropped_total{reason="hub_gave_up"} 1`,
				"the drop was not counted under its reason:\n%s", log.String())
			require.Contains(t, log.String(), "hub_gave_up=1", "the drop was not logged")
			require.EqualValues(t, 1, asked.Load(), "the broker was asked about a request the hub had given up on:\n%s", log.String())
			require.ErrorIs(t, testwait.Receive(t, "the late client's refusal", refused), nats.ErrAuthorization,
				"the hub admitted a client whose request it had given up on")
		})
	}
}

// scrape is registry's whole Prometheus text, as the broker's metrics port serves it.
func scrape(t *testing.T, registry *metrics.Registry) string {
	t.Helper()
	recorder := httptest.NewRecorder()
	registry.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	return recorder.Body.String()
}

// nats.go drops requests past the pending limit before the replica can deliver them. The
// pending_limit metric must count those drops while delivery is still held, proving the
// running replica reads the subscription's own drop count.
func TestARequestDroppedPastThePendingLimitIsCounted(t *testing.T) {
	t.Parallel()
	hold := newDeliveryHold()
	keys := testnats.NewCalloutKeys(t)
	_, url := startQuickCalloutServer(t, keys)
	registry := metrics.New()
	startTuned(t, url, keys, Deps{Metrics: NewMetrics(registry)}, Decide,
		replicaWaitingBound(0), replicaRefusingBound(0), replicaLiveness(20*time.Millisecond, 10*time.Second), replicaHoldDelivery(hold))
	t.Cleanup(hold.release)
	hold.arm()

	connect := func() { _, _ = nats.Connect(url, nats.NoReconnect(), nats.Timeout(5*time.Second)) }
	go connect()
	testwait.Receive(t, "the first delivery occupying the pending limit", hold.entered)
	go connect()
	go connect()
	testwait.Until(t, "both requests past the pending limit counted", func() (int, bool) {
		drops := droppedFor(t, registry, dropPendingLimit)
		return drops, drops == 2
	})
	hold.release()
}
