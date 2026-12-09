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

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// sessionConsumerReapRig is the listener's /v1 routes over the in-process server, with the
// session-consumer connection main opens (connectSessionDelivery), the session windows these
// tests cross - a minute live, a two-minute gone horizon, and a bucket whose maximum age outlives
// both, which is the deployed shape - and a clock the test moves rather than waits out. consumers
// is the test's own view of the session consumers, so what it reads of them is what the server
// holds and not what the listener believes.
type sessionConsumerReapRig struct {
	sessions  *session.SessionRegistry
	delivery  *sessionDelivery
	deps      *listenerDeps
	consumers *bus.SessionConsumers
	mux       *http.ServeMux
	now       *stateClock
}

func newSessionConsumerReapRig(t *testing.T) *sessionConsumerReapRig {
	t.Helper()
	url := testnats.URL(t)
	client, err := bus.ConnectOwningStream([]string{url}, heldClient(t, bus.WithReplicas(1))...)
	if err != nil {
		t.Fatalf("connect the listener: %v", err)
	}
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
	consumers, err := bus.ConnectSessionConsumers([]string{url}, 0, nil, heldClient(t)...)
	if err != nil {
		t.Fatalf("connect the test's view of the session consumers: %v", err)
	}
	t.Cleanup(consumers.Close)
	mux := http.NewServeMux()
	deps := &listenerDeps{client: client, registry: registry, sessions: sessions, consumers: delivery}
	registerV1Routes(mux, deps, "test-machine", logger)
	return &sessionConsumerReapRig{sessions: sessions, delivery: delivery, deps: deps, consumers: consumers, mux: mux, now: now}
}

// register posts sessionID's registration as its plugin's heartbeat does, so the listener creates
// the session's consumer and writes its record, and returns the answer the session reads, whose
// delivery field names what it is delivered to through.
func (rig *sessionConsumerReapRig) register(t *testing.T, sessionID string) listenerwire.SubscribeResponse {
	t.Helper()
	return requireReapRegistration(t, sessionID, rig.postRegistration(testwait.Context(t), sessionID))
}

func (rig *sessionConsumerReapRig) postRegistration(ctx context.Context, sessionID string) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	body := strings.NewReader(consumerRegistration(sessionID, "e"))
	rig.mux.ServeHTTP(recorder, httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/interests/subscribe", body))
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

// waitForRecordDeleted reads the bucket, not the cache, until it has no record of the session.
func (rig *sessionConsumerReapRig) waitForRecordDeleted(t *testing.T, sessionID string) {
	t.Helper()
	ctx := testwait.Context(t)
	testwait.Until(t, "the session bucket to have no record of "+sessionID, func() (error, bool) {
		_, err := rig.sessions.Refresh(ctx, sessionID)
		return err, errors.Is(err, nats.ErrKeyNotFound)
	})
}

// requireConsumer fails the test unless the stream holds sessionID's consumer, when saying when it
// was read.
func (rig *sessionConsumerReapRig) requireConsumer(t *testing.T, sessionID, when string) {
	t.Helper()
	if _, err := rig.consumers.Info(testwait.Context(t), sessionID); err != nil {
		t.Fatalf("the consumer of %s %s: %v; want the stream holding it", sessionID, when, err)
	}
}

// reap runs one pass of the session reaper wired as main wires it (main.go hands the pass a
// delete over the listener's own session consumers and stores) and returns the records it
// deleted.
func (rig *sessionConsumerReapRig) reap(t *testing.T, ctx context.Context) int {
	t.Helper()
	return rig.sessions.ReapSessions(ctx, session.SessionReaper{
		DeleteConsumer: func(ctx context.Context, sessionID string) {
			rig.delivery.deleteConsumer(ctx, rig.deps, sessionID, nil)
		},
	})
}

// A session's consumer dies with its session: the pass that deletes the record of a session past
// the gone horizon deletes that session's consumer too, on the listener's own connection and by
// the name the listener created it under, so the stream holds a consumer for each session the
// deployment has rather than for each it has ever relayed. A session inside the horizon keeps its
// consumer and the position that consumer holds, whether it is live or has stopped answering: its
// record stands, so it is receiving through that consumer the moment it answers again.
func TestAReaperPassDeletesTheReapedSessionsConsumerAndKeepsTheOthers(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerReapRig(t)
	rig.register(t, "ses_reaped")
	rig.now.advance(90 * time.Second)
	rig.register(t, "ses_stalled")
	rig.now.advance(61 * time.Second)
	rig.register(t, "ses_live")
	// ses_reaped is 2m31s old (past the 2m horizon), ses_stalled 61s (past the 1m live window,
	// inside the horizon) and ses_live has just registered. The clock holds still between steps,
	// so an age exactly at the window would read live: the advance passes it by a second.
	if _, state := rig.sessions.Lookup("ses_stalled"); state != session.Unresponsive {
		t.Fatalf("ses_stalled = %s, want %s", state, session.Unresponsive)
	}
	for _, sessionID := range []string{"ses_reaped", "ses_stalled", "ses_live"} {
		rig.requireConsumer(t, sessionID, "after its registration")
	}

	if reaped := rig.reap(t, testwait.Context(t)); reaped != 1 {
		t.Fatalf("the pass reaped %d records, want the one past the gone horizon", reaped)
	}

	if info, err := rig.consumers.Info(testwait.Context(t), "ses_reaped"); !errors.Is(err, bus.ErrSessionConsumerNotFound) {
		t.Fatalf("the consumer of ses_reaped after the pass: %+v, %v; want it deleted with the session's record", info, err)
	}
	rig.requireConsumer(t, "ses_stalled", "after the pass that reaped ses_reaped")
	rig.requireConsumer(t, "ses_live", "after the pass that reaped ses_reaped")
}

// A registration that lands while the reaper deletes its session's record keeps the consumer it
// is answered with. The pass judged the record the session left behind, not the one its
// registration writes, so the consumer it deletes afterwards is the one that registration just
// created, and a session told it is delivered to through a consumer that no longer exists
// receives nothing until its next heartbeat recreates one at its resume point, a pause of up to
// the heartbeat's own period with the position the consumer held lost.
//
// The interleaving is built rather than waited for: afterRegisterFilter runs under the session's
// lock, after the registration's consumer call and before the row and the entry it writes, and
// from there the test runs the pass and waits for its record delete. So the pass deletes the
// record of a session that is registering again, and goes on to delete that session's consumer
// with the registration already holding one.
func TestARegistrationThatRacesTheReapOfItsRecordKeepsItsConsumer(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerReapRig(t)
	rig.register(t, "ses_back")
	// Past the two-minute gone horizon, so the pass below judges the record this session's next
	// registration replaces.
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
	ctx, cancel := context.WithCancel(testwait.Context(t))
	registered := make(chan *httptest.ResponseRecorder, 1)
	registrationReturned := make(chan struct{})
	var reaperReturned chan struct{}
	t.Cleanup(func() {
		cancel()
		releaseRegistration()
		bound := testwait.UntilGiveUp(t)
		if t.Failed() {
			bound = testwait.CleanupShare
		}
		if _, ok := testwait.Within(registrationReturned, bound); !ok {
			t.Error("the racing registration did not return after release and cancellation")
		}
		if reaperReturned != nil {
			bound = testwait.UntilGiveUp(t)
			if t.Failed() {
				bound = testwait.CleanupShare
			}
			if _, ok := testwait.Within(reaperReturned, bound); !ok {
				t.Error("the racing reaper did not return after release and cancellation")
			}
		}
	})
	go func() {
		defer close(registrationReturned)
		registered <- rig.postRegistration(ctx, "ses_back")
	}()
	testwait.Receive(t, "the registration to write the consumer filter", filterWritten)
	reaped := make(chan int, 1)
	reaperReturned = make(chan struct{})
	go func() {
		defer close(reaperReturned)
		reaped <- rig.reap(t, ctx)
	}()
	// Wait outside the hook so a failed wait still releases the held registration.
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
