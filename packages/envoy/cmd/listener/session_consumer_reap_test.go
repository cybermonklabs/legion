package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/internal/logging"
	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/nats-io/nats.go"
)

type sessionConsumerReapRig struct {
	sessions  *session.SessionRegistry
	delivery  *sessionDelivery
	deps      *listenerDeps
	consumers *bus.SessionConsumers
	relays    *sessionRelays
	mux       *http.ServeMux
	now       *stateClock
}

func newSessionConsumerReapRig(t *testing.T) *sessionConsumerReapRig {
	t.Helper()
	url := testnats.URL(t)
	client, err := bus.ConnectOwningStream([]string{url}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect the listener: %v", err)
	}
	bustest.Fixture(client.Conn)
	t.Cleanup(client.Close)
	registry, err := store.Open(t.Context(), client.Conn, store.WithReplicas(1))
	if err != nil {
		t.Fatalf("open the interest registry: %v", err)
	}
	t.Cleanup(registry.StopWatch)
	waitForRegistry(t, registry)
	now := streamCreatedClock(t, client)
	sessions, err := session.OpenSessionRegistry(t.Context(), client.Conn,
		session.WithSessionReplicas(1),
		session.WithSessionTTL(time.Hour),
		session.WithSessionClock(now.Now),
		session.WithSessionLiveWindow(time.Minute),
		session.WithSessionGoneHorizon(2*time.Minute))
	if err != nil {
		t.Fatalf("open the session registry: %v", err)
	}
	t.Cleanup(sessions.StopWatch)
	waitForSessions(t, sessions)
	logger := logging.NewWithWriter("test", io.Discard)
	delivery, err := connectSessionDelivery([]string{url},
		inactiveThresholdFor(sessions, defaultSessionReapInterval, defaultSessionConsumerSweepInterval), client, logger, heldClient(t)...)
	if err != nil {
		t.Fatalf("the session-consumer connection did not open: %v", err)
	}
	t.Cleanup(delivery.close)
	awaitConsumerDeletesAtEnd(t, delivery)
	delivery.relay = &recordingRelay{}
	consumers, err := bus.ConnectSessionConsumers([]string{url}, 0, nil)
	if err != nil {
		t.Fatalf("connect the test's view of the session consumers: %v", err)
	}
	t.Cleanup(consumers.Close)
	mux := http.NewServeMux()
	deps := holdRouteBounds(&listenerDeps{client: client, registry: registry, sessions: sessions, consumers: delivery})
	registerV1Routes(mux, deps, "test-machine", logger)
	return &sessionConsumerReapRig{sessions: sessions, delivery: delivery, deps: deps, consumers: consumers, relays: &sessionRelays{term: endlessTerm()}, mux: mux, now: now}
}

func (rig *sessionConsumerReapRig) register(t *testing.T, sessionID string) listenerwire.SubscribeResponse {
	t.Helper()
	return requireReapRegistration(t, sessionID, rig.postRegistration(sessionID))
}

func (rig *sessionConsumerReapRig) postRegistration(sessionID string) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	body := strings.NewReader(consumerRegistration(sessionID, "e"))
	rig.mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", body))
	return recorder
}

func requireReapRegistration(t *testing.T, sessionID string, recorder *httptest.ResponseRecorder) listenerwire.SubscribeResponse {
	t.Helper()
	if recorder.Code != http.StatusOK {
		t.Fatalf("register %s: status %d: %s", sessionID, recorder.Code, recorder.Body.String())
	}
	var answer listenerwire.SubscribeResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode the answer to %s's registration: %v: %s", sessionID, err, recorder.Body.String())
	}
	return answer
}

func (rig *sessionConsumerReapRig) waitForRecordDeleted(t *testing.T, sessionID string) {
	t.Helper()
	ctx := testwait.Context(t)
	testwait.Until(t, "the session bucket to have no record of "+sessionID, func() (error, bool) {
		_, err := rig.sessions.Refresh(ctx, sessionID)
		return err, errors.Is(err, nats.ErrKeyNotFound)
	})
}

func (rig *sessionConsumerReapRig) requireConsumer(t *testing.T, sessionID, when string) {
	t.Helper()
	if _, err := rig.consumers.Info(testwait.Context(t), sessionID); err != nil {
		t.Fatalf("the consumer of %s %s: %v; want the stream holding it", sessionID, when, err)
	}
}

func (rig *sessionConsumerReapRig) reap(t *testing.T) int {
	t.Helper()
	return rig.sessions.ReapSessions(testwait.Context(t), session.SessionReaper{
		DeleteConsumer: rig.delivery.deleteReaped(rig.deps, rig.relays.termContext),
	})
}

func TestAReaperPassDeletesTheReapedSessionsConsumerAndKeepsTheOthers(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerReapRig(t)
	rig.register(t, "ses_reaped")
	rig.now.advance(90 * time.Second)
	rig.register(t, "ses_stalled")
	rig.now.advance(61 * time.Second)
	rig.register(t, "ses_live")
	if _, state := rig.sessions.Lookup("ses_stalled"); state != session.Unresponsive {
		t.Fatalf("ses_stalled = %s, want %s", state, session.Unresponsive)
	}
	for _, sessionID := range []string{"ses_reaped", "ses_stalled", "ses_live"} {
		rig.requireConsumer(t, sessionID, "after its registration")
	}

	if reaped := rig.reap(t); reaped != 1 {
		t.Fatalf("the pass reaped %d records, want the one past the gone horizon", reaped)
	}

	if info, err := rig.consumers.Info(testwait.Context(t), "ses_reaped"); !errors.Is(err, bus.ErrSessionConsumerNotFound) {
		t.Fatalf("the consumer of ses_reaped after the pass: %+v, %v; want it deleted with the session's record", info, err)
	}
	rig.requireConsumer(t, "ses_stalled", "after the pass that reaped ses_reaped")
	rig.requireConsumer(t, "ses_live", "after the pass that reaped ses_reaped")
}

func TestARegistrationThatRacesTheReapOfItsRecordKeepsItsConsumer(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerReapRig(t)
	rig.register(t, "ses_back")
	rig.now.advance(3 * time.Minute)
	rig.requireConsumer(t, "ses_back", "after its first registration")

	filterWritten, release := make(chan struct{}), make(chan struct{})
	releaseRegistration := sync.OnceFunc(func() { close(release) })
	defer releaseRegistration()
	var raced sync.Once
	rig.delivery.afterRegisterFilter = func() {
		raced.Do(func() {
			close(filterWritten)
			<-release
		})
	}
	registered := make(chan *httptest.ResponseRecorder, 1)
	go func() { registered <- rig.postRegistration("ses_back") }()
	testwait.Receive(t, "the registration to write the consumer filter", filterWritten)
	reaped := make(chan int, 1)
	reaps := testwait.Context(t)
	go func() {
		if records := rig.reap(t); records == 1 || !testwait.PastGiveUp(reaps) {
			reaped <- records
		}
	}()
	rig.waitForRecordDeleted(t, "ses_back")
	releaseRegistration()
	answer := requireReapRegistration(t, "ses_back", testwait.Receive(t, "the racing registration to answer", registered))

	if answer.Delivery == nil || answer.Delivery.Mode != deliveryModeConsumer {
		t.Fatalf("the registration that raced the pass was answered delivery %+v, want %s",
			answer.Delivery, deliveryModeConsumer)
	}
	if records := testwait.Receive(t, "the reaper pass to finish", reaped); records != 1 {
		t.Fatalf("the pass deleted %d records, want the one it judged gone", records)
	}
	rig.requireConsumer(t, "ses_back", "after the pass that deleted the record it was registering over")
	if _, state := rig.sessions.Lookup("ses_back"); state != session.Live {
		t.Fatalf("ses_back is %s after the registration that raced the pass, want %s", state, session.Live)
	}
}

// A reaper pass whose consumer delete comes after this pod's lease stepped down sends nothing,
// so the session's consumer stands, the pod that holds the lease next being the one to act on
// it. The reaper runs on the lease holder alone (holderLoops, holder_loops.go), under the context
// the receive loop cancels once it hears the term has ended, and the lease ends the term a moment
// before that: here the step-down lands between the pass's delete of the record and its delete
// of the consumer, with that context still live. The delete checks the term just before it is
// sent (sessionDelivery.deleteConsumer, sessionRelays.termContext). The lease is on a fake clock
// and stepped by hand, as the relay's rows step theirs (relay_ownership_test.go).
func TestAReaperDeleteReachedAfterTheLeaseSteppedDownLeavesTheConsumer(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerReapRig(t)
	kv := leaseBucket(t)
	clock := newFakeLeaseClock()
	held := testLease(kv, "pod-a", productionLeaseConfig(), clock.now)
	held.step()
	status := held.Status()
	if !status.Holding {
		t.Fatalf("pod-a did not take the lease: %+v", status)
	}
	rig.relays.term = &relayTerm{ctx: context.Background(), untilLoss: func() time.Duration { return held.UntilLoss(status.Term) }}
	const sessionID = "ses_reaped_after_step_down"
	rig.register(t, sessionID)
	rig.now.advance(3 * time.Minute)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	before, err := rig.consumers.Info(ctx, sessionID)
	if err != nil {
		t.Fatalf("the consumer of %s after its registration: %v", sessionID, err)
	}

	deleteReaped := rig.delivery.deleteReaped(rig.deps, rig.relays.termContext)
	steppedDown := false
	reaped := rig.sessions.ReapSessions(ctx, session.SessionReaper{
		DeleteConsumer: func(passCtx context.Context, reapedID string) {
			steppedDown = stepLeaseDown(t, kv, held)
			deleteReaped(passCtx, reapedID)
		},
	})
	if reaped != 1 {
		t.Fatalf("the pass reaped %d records, want the one past the gone horizon", reaped)
	}
	if !steppedDown {
		t.Fatal("pod-a's lease did not step down between the pass's record delete and its consumer delete")
	}
	after, err := rig.consumers.Info(ctx, sessionID)
	if err != nil {
		t.Fatalf("a reaper pass whose consumer delete came after pod-a's lease stepped down deleted the consumer of %s (%v): two pods act on one session's consumer at once", sessionID, err)
	}
	if !after.Created.Equal(before.Created) {
		t.Fatalf("the consumer of %s was created again at %s after the pass, want the one created at %s standing untouched", sessionID, after.Created, before.Created)
	}
}
