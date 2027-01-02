//go:build unix

package natscallout

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natslevel"
)

func connectAll(t *testing.T, url string, sessions []*session) []error {
	t.Helper()
	errs := make([]error, len(sessions))
	var wait sync.WaitGroup
	for index, s := range sessions {
		wait.Add(1)
		go func() {
			defer wait.Done()
			nc, err := connectSession(t, url, s, nil)
			errs[index] = err
			if err == nil {
				nc.Close()
			}
		}()
	}
	wait.Wait()
	return errs
}

func sessionsNamed(t *testing.T, prefix string, n int) []*session {
	t.Helper()
	sessions := make([]*session, n)
	for index := range sessions {
		sessions[index] = newSession(t, fmt.Sprintf("%s_%d", prefix, index), 15*time.Minute)
	}
	return sessions
}

func TestTheBudgetCountsTheTimeARequestWaitsForASlot(t *testing.T) {
	t.Parallel()
	keys := testnats.NewCalloutKeys(t)
	_, url := startPatientDebugCalloutServer(t, keys)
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
	t.Cleanup(func() { fake.Advance(decideBudget) })

	results := make(chan []error, 1)
	go func() {
		results <- connectAll(t, url, sessions)
	}()
	fake.AwaitArmedAt(t, "first introspection", start.Add(introspectionTime))
	testwait.Until(t, "two requests waiting for the slot", func() (int64, bool) {
		n := service.sessions.waiting.Load()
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

	held := connectSessionInBackground(t, url, holder)
	testwait.Receive(t, "holder entered the decision slot", entered)
	waited := connectSessionInBackground(t, url, waiter)
	testwait.Until(t, "one request waiting for the slot", func() (int64, bool) {
		n := service.sessions.waiting.Load()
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
		n := service.sessions.waiting.Load()
		return n, n == 1
	})
	fake.AwaitArmedCountAt(t, "holder and waiter budgets", start.Add(decideBudget), 2)
	fake.Advance(decideBudget)
	require.ErrorIs(t, testwait.Receive(t, "waiter's client result", waited), nats.ErrAuthorization)
	testwait.Until(t, "the waiter's refusal counted for metrics and reporting", func() (int, bool) {
		n := refusedFor(t, registry, labelBudget)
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

	held := connectSessionInBackground(t, url, holder)
	testwait.Receive(t, "holder entered the decision slot", entered)
	var waited []<-chan error
	for _, waiter := range waiters {
		waited = append(waited, connectSessionInBackground(t, url, waiter))
	}
	testwait.Until(t, "both waiters waiting for the slot", func() (int64, bool) {
		n := service.sessions.waiting.Load()
		return n, n == int64(len(waiters))
	})
	budget := start.Add(decideBudget)
	queued := 1 + len(waiters)
	fake.AwaitArmedCountAt(t, "the holder's and the waiters' decision budgets", budget, queued)

	refused := connectSessionInBackground(t, url, extra)
	reason := waitingRefusal("sessions", 2).Reason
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
	require.EqualValues(t, len(waiters), service.sessions.waiting.Load(), "the queued requests stopped waiting before release")
	release()
	require.NoError(t, testwait.Receive(t, "holder's client result", held), "the slot's holder was refused")
	for index, result := range waited {
		require.NoError(t, testwait.Receive(t, "a waiter's client result", result), "waiter %d of the bound was refused", index)
	}
	service.Close()
	require.Equal(t, 1, refusedFor(t, registry, labelWaitingBound), "the refusal was not counted under its label")
	require.Contains(t, log.String(), labelWaitingBound+"=1", "the refusal was not in the broker's log:\n%s", log.String())
	require.Contains(t, log.String(), "2 requests already wait in the sessions' room for a decision slot", "the refusal did not name the bound and the room:\n%s", log.String())
}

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
	require.Zero(t, service.sessions.waiting.Load(), "a dropped request is still counted waiting")
	require.Zero(t, service.sessions.refusing.Load(), "a dropped request is still counted being refused")
}

const floodHost = "192.0.2.7"

type floodedStand struct {
	service  *Service
	clock    *clocktest.Fake
	url      string
	live     *session
	flooding *session
	requests *signInStand
	registry *metrics.Registry
	hanging  atomic.Int64
}

func startFlooded(t *testing.T, options ...replicaOption) *floodedStand {
	t.Helper()
	keys := testnats.NewCalloutKeys(t)
	now := time.Now()
	s := &floodedStand{
		clock: clocktest.New(now), url: testnats.StartWithCallout(t, keys), requests: newSignInStand(t), registry: metrics.New(),
		live: newSession(t, "ses_live", 15*time.Minute), flooding: newSession(t, "ses_flood", 15*time.Minute),
	}
	s.requests.xkeyPublic = keys.XKeyPublic
	deps := Deps{
		Clock: s.clock, Introspect: introspector(s.live), Metrics: NewMetrics(s.registry),
		ServiceToken: serviceTokens(map[string]platformToken{"daemon-token": {account: daemonAccount, issued: now, expiry: now.Add(time.Hour)}}),
	}
	released := make(chan struct{})
	s.service = startTuned(t, s.url, keys, deps, func(ctx context.Context, deps Deps, services []config.NATSService, req Request) (Decision, error) {
		if req.Host == floodHost || req.Token == s.flooding.token {
			s.hanging.Add(1)
			<-released
		}
		return Decide(ctx, deps, services, req)
	}, options...)
	t.Cleanup(func() { close(released) })
	return s
}

func (s *floodedStand) deliver(t *testing.T, kind, host string, n int) {
	t.Helper()
	req := map[string]Request{
		credentialSession: {Token: "flood", Sig: "flood"},
		credentialService: {User: natscred.ServiceUser, Password: "flood"},
		credentialNone:    {},
	}[kind]
	req.Host = host
	require.Equal(t, kind, credentialKind(req))
	_, userKey := testnats.User(t)
	msg := s.requests.message(t, userKey, signInRow{req: req})
	for range n {
		s.service.deliver(&nats.Msg{Sub: msg.Sub, Reply: msg.Reply, Header: msg.Header, Data: msg.Data})
	}
}

func (s *floodedStand) fill(t *testing.T, kind string) {
	t.Helper()
	slots, waiting := cap(s.service.sessions.slots), s.service.settings.maxWaiting
	s.deliver(t, kind, floodHost, slots)
	testwait.Until(t, "every decision slot taken by the flood", func() (int64, bool) {
		n := s.hanging.Load()
		return n, n == int64(slots)
	})
	s.deliver(t, kind, floodHost, waiting)
	testwait.Until(t, "the flood waiting up to the bound", func() (int64, bool) {
		n := s.service.sessions.waiting.Load() + s.service.services.waiting.Load()
		return n, n == int64(waiting)
	})
}

func (s *floodedStand) signIn(t *testing.T, kind string) error {
	t.Helper()
	if kind == credentialService {
		_, err := connectWithServiceToken(t, s.url, "daemon-token")
		return err
	}
	_, err := connectSession(t, s.url, s.live, nil)
	return err
}

func TestAFullRoomRefusesItsOwnAlone(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ room, own, other string }{
		{"sessions", credentialSession, credentialService},
		{"services", credentialService, credentialSession},
	} {
		t.Run(row.room, func(t *testing.T) {
			t.Parallel()
			s := startFlooded(t, replicaSlots(1), replicaWaitingBound(1))
			s.fill(t, row.own)
			s.deliver(t, row.own, "198.51.100.7", 1)
			require.Contains(t, s.requests.reply(t).Error, waitingRefusal(row.room, 1).Reason)
			require.NoError(t, s.signIn(t, row.other), "the full room of the %s kept out a %s", row.room, row.other)
		})
	}
}

func TestAQuestionWithoutACredentialTakesNoServicesSlot(t *testing.T) {
	t.Parallel()
	s := startFlooded(t, replicaSlots(1), replicaWaitingBound(1))
	s.fill(t, credentialNone)
	require.NoError(t, s.signIn(t, credentialService), "requests without a credential kept out a service")
}

func TestAServiceComesInBehindAFloodOfTheSubscription(t *testing.T) {
	t.Parallel()
	const flood = 50
	s := startFlooded(t, replicaOpenings(1), replicaSlots(1), replicaWaitingBound(1))
	var results []<-chan error
	for range flood {
		results = append(results, connectSessionInBackground(t, s.url, s.flooding))
	}
	testwait.Until(t, "the sessions' room full and the rest of the flood refused", func() (int, bool) {
		n := refusedFor(t, s.registry, labelWaitingBound)
		return n, n == flood-2
	})
	require.NoError(t, s.signIn(t, credentialService), "a flood of %d sessions kept out a service", flood)
	for _, result := range results {
		require.ErrorIs(t, testwait.Receive(t, "a session of the flood", result), nats.ErrAuthorization)
	}
}

type heldKey struct {
	nkeys.KeyPair
	opening  atomic.Int64
	released chan struct{}
}

func (k *heldKey) Open(sealed []byte, sender string) ([]byte, error) {
	k.opening.Add(1)
	<-k.released
	return k.KeyPair.Open(sealed, sender)
}

func TestTheOpeningIsBoundedAndHoldsUpNoDelivery(t *testing.T) {
	t.Parallel()
	const places, waiting, past = 2, 3, 4
	s := startFlooded(t, replicaOpenings(places), replicaOpeningBound(waiting))
	key := &heldKey{KeyPair: s.service.answer.xkey, released: make(chan struct{})}
	s.service.answer.xkey = key
	release := sync.OnceFunc(func() { close(key.released) })
	t.Cleanup(release)
	s.deliver(t, credentialSession, floodHost, places)
	testwait.Until(t, "every place for an opening taken", func() (int64, bool) {
		n := key.opening.Load()
		return n, n == places
	})
	s.deliver(t, credentialSession, floodHost, waiting+past)
	testwait.Until(t, "the requests past the bound dropped", func() (int, bool) {
		n := droppedFor(t, s.registry, dropPastBounds)
		return n, n == past
	})
	require.EqualValues(t, waiting, s.service.opening.waiting.Load(), "the requests that wait to be opened")
	require.EqualValues(t, places, key.opening.Load(), "the requests that are opened at once")
	release()
	testwait.Until(t, "each request that waited opened", func() (int64, bool) {
		n := s.hanging.Load()
		return n, n == places+waiting
	})
}

func TestTheWaitForTheOpeningCountsAgainstTheBudget(t *testing.T) {
	t.Parallel()
	s := startFlooded(t, replicaOpenings(1))
	s.service.opening.slots <- struct{}{}
	t.Cleanup(func() { <-s.service.opening.slots })
	s.deliver(t, credentialSession, "198.51.100.7", 1)
	s.clock.Advance(decideBudget)
	require.Equal(t, budgetRefusal("the wait for a decision slot").Reason, s.requests.reply(t).Error)
}

func TestTheCheckedRequestDecidesWhateverItsRoom(t *testing.T) {
	t.Parallel()
	s := startFlooded(t)
	_, userKey := testnats.User(t)
	service := Request{User: natscred.ServiceUser, Password: "daemon-token", Host: "198.51.100.7"}
	queue := func(req Request, room *room, spoil func(opened []byte)) {
		msg := s.requests.message(t, userKey, signInRow{req: req})
		_, opened := s.service.answer.open(msg)
		require.True(t, opened)
		spoil(msg.Data)
		received := receipt{at: s.clock.Now(), now: time.Now()}
		turn := &turn{committing: s.service.commits, ends: received.at.Add(decideBudget)}
		defer turn.leave()
		s.service.queue(turn, room, msg, received)
	}
	asItIs := func([]byte) {}

	queue(service, s.service.sessions, asItIs)
	require.Empty(t, s.requests.reply(t).Error, "a service in the sessions' room was refused")
	queue(Request{Host: service.Host}, s.service.services, asItIs)
	require.Equal(t, noCredentialReason, s.requests.reply(t).Error, "a request without a credential in the services' room")

	queue(service, s.service.services, func(opened []byte) {
		signature := opened[bytes.LastIndexByte(opened, '.')+1:]
		other := map[bool]byte{true: 'B', false: 'A'}
		signature[0] = other[signature[0] == 'A']
	})
	testwait.Until(t, "the request with a wrong signature dropped", func() (int, bool) {
		n := droppedFor(t, s.registry, dropUnreadable)
		return n, n == 1
	})
}

func TestADeployedReplicaQueuesAHubRestartAndRefusesTheFloodPastIt(t *testing.T) {
	t.Parallel()
	const (
		restart = 500
		flood   = 10 * restart
	)
	released := make(chan struct{})
	s := startFlooded(t, replicaRefusalWork(func() { <-released }))
	t.Cleanup(func() { close(released) })
	s.deliver(t, credentialSession, floodHost, concurrentDecisions)
	testwait.Until(t, "every decision slot taken", func() (int64, bool) {
		n := s.hanging.Load()
		return n, n == concurrentDecisions
	})

	room := s.service.sessions
	s.deliver(t, credentialSession, floodHost, restart)
	testwait.Until(t, fmt.Sprintf("the %d connections that a hub restart brings back at once to wait, with every decision slot taken", restart), func() (int64, bool) {
		n := room.waiting.Load()
		return n, n == restart
	})

	s.deliver(t, credentialSession, floodHost, flood-restart)
	testwait.Until(t, "each request of the flood to wait, be refused or be dropped", func() (int64, bool) {
		n := room.waiting.Load() + room.refusing.Load() + int64(droppedFor(t, s.registry, dropPastBounds))
		return n, n == flood
	})
	waiting, refusing := room.waiting.Load(), room.refusing.Load()
	require.GreaterOrEqual(t, refusing, int64(restart), "with %d requests queued, the replica refuses too few at once to answer another restart's %d connections", waiting, restart)
	require.Less(t, waiting+refusing, int64(flood), "the replica holds every request of a flood of %d", flood)
}

func connectSessionInBackground(t *testing.T, url string, s *session) <-chan error {
	t.Helper()
	result := make(chan error, 1)
	go func() {
		nc, err := connectSession(t, url, s, nil)
		if err == nil {
			nc.Close()
		}
		result <- err
	}()
	return result
}

func releaseHolderAtCleanup(t *testing.T, service *Service, release func()) {
	t.Helper()
	t.Cleanup(func() {
		release()
		if hubConn(t, service).IsClosed() {
			return
		}
		held := heldQueue(t, service)
		if err := held.sub.Drain(); err != nil {
			t.Errorf("the replica's subscription did not drain: %v", err)
			return
		}
		testwait.Receive(t, "the replica's last delivery to return", held.ended)
		answered := make(chan struct{})
		go func() {
			service.wait.Wait()
			close(answered)
		}()
		testwait.Receive(t, "the replica to write every answer it started", answered)
		if err := hubConn(t, service).FlushWithContext(testnats.Context(t)); err != nil {
			t.Errorf("the replica's connection did not flush its answers to the hub: %v", err)
		}
	})
}

func startPatientDebugCalloutServer(t *testing.T, keys testnats.CalloutKeys) (*testnats.Server, string) {
	t.Helper()
	server, url := testnats.StartWithCalloutServer(t, keys)
	restartPatientCalloutServer(t, server, keys)
	return server, url
}

func restartPatientCalloutServer(t *testing.T, server *testnats.Server, keys testnats.CalloutKeys) {
	t.Helper()
	timeout := patientTimeout(t)
	server.Restart(t, withDebug(calloutConfigWithTimeout(t, keys, timeout)))
	require.Equal(t, timeout.Seconds(), hubAuthTimeout(t, server), "the patient hub's /varz auth_timeout")
}

func startPatientCallout(t *testing.T, keys testnats.CalloutKeys, static ...testnats.StaticUser) (url string) {
	t.Helper()
	_, url = testnats.StartConfig(t, calloutConfigWithTimeout(t, keys, patientTimeout(t), static...), []string{"-js"}, false, testnats.AwaitSeed(keys.ServiceSeed))
	return url
}

const hubOutlastsItsClients = 2 * time.Second

func patientTimeout(t *testing.T) time.Duration {
	t.Helper()
	giveUp := testwait.UntilGiveUp(t).Truncate(time.Second)
	if deployed := testnats.CalloutAuthTimeout * time.Second; giveUp <= deployed {
		t.Fatalf("the test's give-up in %s leaves a patient hub no longer than the deployed %s", giveUp, deployed)
	}
	return giveUp + hubOutlastsItsClients
}

func armedAt(fake *clocktest.Fake, at time.Time) int {
	n := 0
	for _, due := range fake.Armed() {
		if due.Equal(at) {
			n++
		}
	}
	return n
}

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

func (h *deliveryHold) release() { h.once.Do(func() { close(h.gate) }) }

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

func TestAClosingReplicaAnswersTheRequestsItHolds(t *testing.T) {
	t.Parallel()
	hold := newDeliveryHold()
	keys := testnats.NewCalloutKeys(t)
	_, url := startPatientDebugCalloutServer(t, keys)
	sessions := sessionsNamed(t, "ses_held", 3)
	service := startTuned(t, url, keys, Deps{Clock: clocktest.New(time.Now()), Introspect: introspector(sessions...)}, Decide, replicaHoldDelivery(hold))
	t.Cleanup(hold.release)
	hold.arm()

	results := make(chan []error, 1)
	go func() {
		results <- connectAll(t, url, sessions)
	}()
	testwait.Receive(t, "first delivery held", hold.entered)
	held := heldQueue(t, service)
	testwait.Until(t, "the two other requests to reach the replica behind the held one", func() (int, bool) {
		return len(held.requests), len(held.requests) == len(sessions)-1
	})
	closed := make(chan struct{})
	go func() {
		service.Close()
		close(closed)
	}()
	awaitLeft(t, held)
	hold.release()
	testwait.Receive(t, "the replica's Close to return", closed)
	errs := testwait.Receive(t, "three client results", results)
	for index, err := range errs {
		require.NoError(t, err, "session %d was refused: the closing replica dropped the request it held", index)
	}
}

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
	held := heldQueue(t, closing)
	holdOneProbe(t, url, probes, hold)

	server.Stop(t)
	awaitStatus(t, "both replicas reconnecting", nats.RECONNECTING, hubConn(t, closing), hubConn(t, staying))
	closed := make(chan struct{})
	go func() {
		closing.Close()
		close(closed)
	}()
	testwait.Until(t, "the closing replica to end its subscription while the hub is away", func() (bool, bool) {
		valid := held.sub.IsValid()
		return valid, !valid
	})
	server.Start(t)
	require.NoError(t, staying.Ready(testwait.Context(t)))
	awaitStatus(t, "the closing replica reconnected", nats.CONNECTED, hubConn(t, closing))
	require.NoError(t, hubConn(t, closing).FlushWithContext(testnats.Context(t)))
	require.False(t, held.sub.IsValid(), "the closing replica retained its authorization subscription across reconnect")
	watch.connected(t, hubConn(t, closing))
	hold.release()
	testwait.Receive(t, "the released request entered its decision", deciding)

	requireEachAdmittedAwayFrom(t, url, watch, "after the hub returned", "the closing replica took its request")
	release()
	testwait.Receive(t, "the closing replica's Close to return", closed)
}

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
	connectSessionInBackground(t, url, long)
	testwait.Receive(t, "the closing replica entered the first decision", deciding)
	staying := startTuned(t, url, keys, deps, Decide, replicaRedialWait(recorder.take))
	hold.arm()

	held := heldQueue(t, closing)
	holdOneProbe(t, url, probes, hold)

	closed := make(chan struct{})
	go func() {
		closing.Close()
		close(closed)
	}()
	awaitLeft(t, held)
	server.Stop(t)
	awaitStatus(t, "both replicas reconnecting", nats.RECONNECTING, hubConn(t, closing), hubConn(t, staying))
	server.Start(t)
	require.NoError(t, staying.Ready(testwait.Context(t)))
	awaitStatus(t, "the closing replica reconnected", nats.CONNECTED, hubConn(t, closing))
	require.NoError(t, hubConn(t, closing).FlushWithContext(testnats.Context(t)))
	watch.connected(t, hubConn(t, closing))
	hold.release()
	testwait.Until(t, "the closing replica's drain to end", func() (bool, bool) {
		valid := held.sub.IsValid()
		return valid, !valid
	})
	testwait.Until(t, fmt.Sprintf("the closing connection (cid %d) to close while its first decision is held, on the client and in the hub's /connz", watch.cid), func() (string, bool) {
		status, closedOnHub := hubConn(t, closing).Status(), len(watch.listed(t, "closed")) == 1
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

type closingWatch struct {
	server   *testnats.Server
	sessions []*session
	ids      map[string]string
	cid      uint64
	mu       sync.Mutex
	decided  []string
}

func newClosingWatch(server *testnats.Server, sessions []*session) *closingWatch {
	ids := make(map[string]string, len(sessions))
	for _, s := range sessions {
		ids[s.token] = s.id
	}
	return &closingWatch{server: server, sessions: sessions, ids: ids}
}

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

func (w *closingWatch) decisions() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.decided)
}

func (w *closingWatch) connected(t *testing.T, conn *nats.Conn) {
	t.Helper()
	cid, err := conn.GetClientID()
	require.NoError(t, err, "the closing replica's client id on the hub")
	w.cid = cid
}

type connzConnection struct {
	CID           uint64            `json:"cid"`
	Subscriptions []hubSubscription `json:"subscriptions_list_detail"`
}

type hubSubscription struct {
	Subject string `json:"subject"`
	Queue   string `json:"qgroup"`
	Sid     string `json:"sid"`
	Msgs    int64  `json:"msgs"`
}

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

func holdOneProbe(t *testing.T, url string, probes []*session, hold *deliveryHold) {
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
			return
		}
	}
	t.Fatal("the closing replica was routed no request to hold")
}

func heldQueue(t *testing.T, service *Service) *natsSub {
	t.Helper()
	level := service.LoginState().Level
	for _, sub := range service.hub.left() {
		if sub.sub.Queue == natslevel.Queue(level) {
			return sub
		}
	}
	t.Fatalf("the service holds no queue of level %d", level)
	return nil
}

func awaitLeft(t *testing.T, sub *natsSub) {
	t.Helper()
	testwait.Until(t, "the closing replica to leave its queue", func() (bool, bool) {
		left := !sub.sub.IsValid() || sub.sub.IsDraining()
		return left, left
	})
}

func TestCloseWaitsForTheRequestItWasDeliveringWhenItUnsubscribed(t *testing.T) {
	t.Parallel()
	hold := newDeliveryHold()
	keys := testnats.NewCalloutKeys(t)
	server, url := startQuickCalloutServer(t, keys)
	held := newSession(t, "ses_held", 15*time.Minute)
	start := time.Now()
	fake := clocktest.New(start)
	deciding, decided := make(chan struct{}), make(chan struct{})
	gate := make(chan struct{})
	release := sync.OnceFunc(func() { close(gate) })
	deps := Deps{Clock: fake, Introspect: introspector(held)}
	service := startTuned(t, url, keys, deps, func(ctx context.Context, deps Deps, services []config.NATSService, req Request) (Decision, error) {
		close(deciding)
		<-gate
		defer close(decided)
		return Decide(ctx, deps, services, req)
	}, replicaHoldDelivery(hold))
	t.Cleanup(hold.release)
	t.Cleanup(release)
	hold.arm()
	queue := heldQueue(t, service)
	connectSessionInBackground(t, url, held)
	testwait.Receive(t, "the request held in delivery", hold.entered)

	server.Stop(t)
	awaitStatus(t, "the replica reconnecting", nats.RECONNECTING, hubConn(t, service))
	closed := make(chan bool, 1)
	go func() {
		service.Close()
		select {
		case <-decided:
			closed <- true
		default:
			closed <- false
		}
	}()
	waiting := testwait.Until(t, "Close to wait for delivery or return without it", func() (bool, bool) {
		select {
		case <-closed:
			return false, true
		default:
			return true, armedAt(fake, start.Add(drainBound)) == 1
		}
	})
	require.True(t, waiting, "Close returned without waiting for delivery")
	require.False(t, queue.sub.IsValid(), "Close was not waiting after unsubscribing")
	hold.release()
	testwait.Receive(t, "the decision for the released delivery to start", deciding)
	select {
	case <-closed:
		t.Fatal("Close returned while the decision was held")
	default:
	}
	release()
	require.True(t, testwait.Receive(t, "Close to return", closed), "Close returned before the decision ended")
}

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

func scrape(t *testing.T, registry *metrics.Registry) string {
	t.Helper()
	recorder := httptest.NewRecorder()
	registry.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	return recorder.Body.String()
}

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

	giveUp := testwait.UntilGiveUp(t)
	connect := func() { _, _ = nats.Connect(url, nats.NoReconnect(), nats.Timeout(giveUp)) }
	go connect()
	testwait.Receive(t, "the first delivery held outside the subscription", hold.entered)
	for range 3 {
		go connect()
	}
	testwait.Until(t, "the two requests past the one that the subscription holds counted", func() (int, bool) {
		drops := droppedFor(t, registry, dropPendingLimit)
		return drops, drops == 2
	})
	hold.release()
}

func TestTheOpeningOfABurstIsMeasured(t *testing.T) {
	s := startFlooded(t)
	a := s.service.answer
	_, userKey := testnats.User(t)
	token := strings.Repeat("t", 900)
	const n = 7200
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(2))
	for name, req := range map[string]Request{
		"a session": {Token: token, Sig: "flood", Nonce: "nonce", Host: floodHost},
		"a service": {User: natscred.ServiceUser, Password: token, Nonce: "nonce", Host: floodHost},
	} {
		msg := s.requests.message(t, userKey, signInRow{req: req})
		key := msg.Header.Get(serverXKeyHeader)
		plain, err := a.xkey.Open(msg.Data, key)
		require.NoError(t, err)
		for _, step := range []struct {
			name string
			do   func()
		}{
			{"before, unsealed and checked", func() {
				data, _ := a.xkey.Open(msg.Data, key)
				_, _ = jwt.DecodeAuthorizationRequestClaims(string(data))
			}},
			{"now, unsealed and read", func() { a.open(&nats.Msg{Header: msg.Header, Data: msg.Data}) }},
			{"the check in the room", func() { _, _ = jwt.DecodeAuthorizationRequestClaims(string(plain)) }},
		} {
			work := make(chan struct{}, 2)
			var wait sync.WaitGroup
			began := time.Now()
			for range n {
				wait.Add(1)
				work <- struct{}{}
				go func() {
					defer wait.Done()
					step.do()
					<-work
				}()
			}
			wait.Wait()
			t.Errorf("MEASURED %s, %d bytes sealed, 2 at a time: %s: %d in %s", name, len(msg.Data), step.name, n, time.Since(began).Round(time.Millisecond))
		}
	}
}
