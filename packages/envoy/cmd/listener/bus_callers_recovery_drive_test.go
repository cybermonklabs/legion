package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// holdAtThePassStart holds the replies to the stream reads of cfg's main client from the first time
// a takeover pass made with cfg reads the clock: a pass reads it at its start (runTakeoverPass) and
// sends nothing before its read of the end of the previous holder's subject
// (bus.Client.LastStoredSequence), so the hold takes that read and no read made before it.
func holdAtThePassStart(cfg *listenerDeliveryHandlerConfig, hold *testnats.ReplyHold) <-chan *testnats.HeldReplies {
	held := make(chan *testnats.HeldReplies, 1)
	arm := sync.OnceFunc(func() { held <- hold.Hold("$JS.API.STREAM.INFO." + bus.Stream) })
	now := cfg.now
	cfg.now = func() time.Time {
		arm()
		return now()
	}
	return held
}

// A takeover pass of a record whose life has passed first reads the end of the previous holder's
// subject (bus.Client.LastStoredSequence). A read whose STREAM.INFO reached the hub and whose reply
// the drop of the main connection lost ends the pass with the loss, and the handover that ran it
// lets the role's guard go, waits for the connection, takes the guard again and runs the pass again
// once it is back: the pass copies the previous holder's message to the role's kept lane and the
// handover hands that copy and the copy kept before it to the role's holder. Both handovers that
// run passes do so: the claim route's (runTakenRoleDrain, handOverTakenRole) and the sweep's
// (handOverSweptRole, sweptRoleHandover). The hold withholds the read's reply, then cuts the
// connection and refuses every reconnect until another caller has taken the guard while the
// connection was down. The handovers' bounds, their windows among them, run on a clock nothing
// moves (newHeldBounds), so nothing but the handover lets the guard go.
//
// The control is keptRoleGuard.awaitReconnect waiting for the connection (bus.Reconnected) before
// it lets the guard go: the handover keeps the guard through the outage, and each row fails at its
// take of the guard, at the test's give-up.
func TestATakeoverPassWhoseEndReadTheDropLostIsRunAgainOnceTheConnectionIsBack(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		run  func(ctx context.Context, rig *sweptGuardRig) error
	}{
		{"the claim route's handover (handOverTakenRole)", func(ctx context.Context, rig *sweptGuardRig) error {
			runTakenRoleDrain(ctx, rig.cfg, rig.role)
			return nil
		}},
		{"the sweep's handover (sweptRoleHandover)", func(ctx context.Context, rig *sweptGuardRig) error {
			records, err := rig.client.TakeoverRecords(ctx, rig.role)
			if err != nil || len(records) != 1 {
				return fmt.Errorf("read the takeover record: got %v, %v; want one record", records, err)
			}
			release, free := rig.cfg.roleKeepDrains.tryHold(rig.role)
			if !free {
				return fmt.Errorf("the role's guard was held before the sweep's handover began")
			}
			handOverSweptRole(ctx, rig.cfg, rig.role, records, []keptLane{{role: rig.role}}, release)
			return nil
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const previous = "ses_lost_end_read_previous"
			rig := newSweptGuardRig(t, testnats.URL(t), "lost-end-read-"+id.New(), "ses_lost_end_read_holder")
			rig.cfg.clock = newHeldBounds()
			kept := rig.keep(t, bus.Keep{}, "kept")
			ctx := testwait.Context(t)
			taken := listenerTestEnvelope(contracts.RoleTopicPrefix+rig.role, rig.role+"-taken")
			ack, err := rig.client.PublishStoredAck(ctx, contracts.LegacyAgentSubject(previous), taken, "")
			if err != nil {
				t.Fatalf("store the previous holder's message: %v", err)
			}
			claimed := time.Now().Add(-takeoverRecordLife - time.Hour)
			record := bus.TakeoverRecord{Role: rig.role, Previous: previous, ClaimedAt: claimed.UnixMilli(), Next: ack.Sequence}
			if err := rig.client.WriteTakeoverRecord(ctx, bus.TakeoverSubject(rig.role, previous, id.New()), record); err != nil {
				t.Fatalf("write the takeover record: %v", err)
			}
			held := holdAtThePassStart(&rig.cfg, rig.hold)
			ended := make(chan error, 1)
			go func() { ended <- row.run(ctx, rig) }()
			replies := testwait.Receive(t, "the pass to read the clock at its start", held)
			testwait.Receive(t, "the hold to withhold the reply to the pass's read of the end of the previous holder's subject", replies.Withheld())
			cutMainConnection(t, rig.hold, rig.client)
			requireGuardLetGoWhileDown(t, rig.cfg.roleKeepDrains, rig.client, rig.role, ended)
			rig.hold.Restore()
			if err := testwait.Receive(t, "the handover to return once the connection was back", ended); err != nil {
				t.Fatal(err)
			}
			rig.requireHanded(t, kept.DedupeKey, takenFrameDedupeKey(taken.DedupeKey, ack.Sequence))
		})
	}
}

// relayLostRestartLine begins the INFO line a relay writes for a restart whose call lost its
// connection (sessionRelays.restartFailed, connectionLost): the relay waits for the connection and
// restarts the session's consumer once it is back.
const relayLostRestartLine = "session relay lost its NATS connection to restart the session's consumer"

// relayRetryRestartLine begins the WARN line a relay writes for a restart that failed otherwise,
// which it retries after its backoff (sessionRelays.restartFailed).
const relayRetryRestartLine = "session relay could not restart the session's consumer; retrying"

// deliveryHeldRelayRig is a relay rig whose listener's main connection goes straight to the hub and
// whose session-consumer connection goes through a hold, which it returns. Its relays run on a fake
// clock the row never moves, so no backoff of theirs restarts a relay, and they hold no durable
// binding, so none starts, until the row gives it (sessionRelays.setOwned).
func deliveryHeldRelayRig(t *testing.T) (*relayRig, *testnats.ReplyHold) {
	t.Helper()
	url := testnats.URL(t)
	hold := testnats.StartReplyHold(t, url)
	t.Cleanup(hold.Restore)
	rig := relayRigOver(t, newSessionConsumerRigWithConnections(t, relayRigClient(t, url), url, hold.URL(), nil, nil), url, relayPauseFirst, relayPauseMax, nil)
	rig.relays.clock = clocktest.New(time.Unix(0, 0))
	holdRouteBounds(rig.deps)
	return rig, hold
}

// registerForRelay registers a session in consumer mode on rig, starts its stand-in, which answers
// every frame done, and waits for the session cache to hold the session on rig's consumer
// delivery, so gaining the binding starts its relay. It returns the session and its stand-in.
func registerForRelay(t *testing.T, rig *relayRig) (string, *sessionStandIn) {
	t.Helper()
	sessionID := "ses_lost_relay_call_" + id.New()
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	testwait.Until(t, "the session cache to hold "+sessionID+" on consumer delivery", func() (string, bool) {
		entry, err := rig.harness.sessions.Get(sessionID)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("delivery %q, machine %q", entry.Delivery, entry.MachineID),
			entry.Delivery == session.DeliveryConsumer && entry.MachineID == rig.relays.machineID
	})
	return sessionID, standIn
}

// registrationCallRig is a listener's /v1 routes whose main connection goes straight to the hub and
// whose session-consumer connection goes through a hold, which it returns.
func registrationCallRig(t *testing.T) (*sessionConsumerRig, *testnats.ReplyHold) {
	t.Helper()
	url := testnats.URL(t)
	hold := testnats.StartReplyHold(t, url)
	t.Cleanup(hold.Restore)
	client, err := bus.ConnectOwningStream([]string{url}, heldClient(t, bus.WithReplicas(1))...)
	if err != nil {
		t.Fatalf("connect the listener: %v", err)
	}
	t.Cleanup(client.Close)
	return newSessionConsumerRigWithConnections(t, client, url, hold.URL(), nil, nil), hold
}

// requireRegistrationCallMadeAgain registers a new session in consumer mode on a registration
// rig, has the hold withhold the reply to the registration's call on the subject prefix names for
// the session's consumer, and cuts the session-consumer connection, refusing every reconnect. It
// requires the registration not to answer while the connection is down, to let the session's lock
// go meanwhile where locked, and to answer 200 with the session's consumer created once the
// connection is back.
func requireRegistrationCallMadeAgain(t *testing.T, prefix func(consumer string) string, locked bool) {
	t.Helper()
	rig, hold := registrationCallRig(t)
	sessionID := "ses_lost_registration_call_" + id.New()
	consumer, ok := bus.SessionConsumerName(sessionID)
	if !ok {
		t.Fatalf("%s names no session consumer", sessionID)
	}
	held := hold.Hold(prefix(consumer))
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorder := httptest.NewRecorder()
		rig.mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(consumerRegistration(sessionID, "epoch-1"))))
		answered <- recorder
	}()
	testwait.Receive(t, "the hold to withhold the reply to the registration's call", held.Withheld())
	testwait.Receive(t, "the hold to forward the PONG of the call's flush", held.Flushed())
	hold.Cut()
	delivery := sessionConsumersConnection{ctx: testwait.Context(t), consumers: rig.deps.consumers.consumers}
	testwait.Until(t, "the session-consumer connection to read down once the hold was cut", func() (bool, bool) {
		up := delivery.Connected()
		return up, !up
	})
	if locked {
		testwait.Until(t, "the registration to let the session's lock go while the connection is down (the last read is how many callers hold or wait for it)", func() (int, bool) {
			users := lockUsers(&rig.deps.consumers.locks, sessionID)
			return users, users == 0
		})
	}
	select {
	case recorder := <-answered:
		t.Fatalf("the registration whose call the drop lost answered %d %s while the connection was down, want it to make the call again once the connection is back", recorder.Code, recorder.Body.String())
	default:
	}
	if delivery.Connected() {
		t.Fatal("the session-consumer connection read up again while the hold still refused every reconnect")
	}
	hold.Restore()
	recorder := testwait.Receive(t, "the registration's answer once the connection was back", answered)
	if recorder.Code != http.StatusOK {
		t.Fatalf("the registration whose call the drop lost answered %d %s once the connection was back, want 200", recorder.Code, recorder.Body.String())
	}
	if _, err := rig.consumers.Info(testwait.Context(t), sessionID); err != nil {
		t.Fatalf("read the consumer of %s once the registration answered 200: %v", sessionID, err)
	}
}

// requireRelayRestartMadeAgain registers a new session for a relay rig whose relays hold no
// binding yet, leaves its consumer past the stream's end where pastEnd, has the hold withhold the
// reply to the relay's first restart's call on the subject prefix names for the session's
// consumer, and cuts the session-consumer connection, refusing every reconnect. It requires the
// relay to read the restart as one whose call lost its connection (restartFailed,
// connectionLost), and, once the connection is back, to restart the session's consumer, created
// again at the stream's first sequence where pastEnd, and to deliver a message stored after that
// to the session.
func requireRelayRestartMadeAgain(t *testing.T, prefix func(consumer string) string, pastEnd bool) {
	t.Helper()
	rig, hold := deliveryHeldRelayRig(t)
	sessionID, standIn := registerForRelay(t, rig)
	consumer, _ := bus.SessionConsumerName(sessionID)
	var first uint64
	if pastEnd {
		first = leavePastTheEnd(t, testnats.Connect(t, rig.url), rig.consumers, sessionID)
	}
	held := hold.Hold(prefix(consumer))
	rig.relays.setOwned(true)
	testwait.Receive(t, "the hold to withhold the reply to the restart's call", held.Withheld())
	testwait.Receive(t, "the hold to forward the PONG of the call's flush", held.Flushed())
	hold.Cut()
	logged := testwait.Until(t, "the relay to read the end of its restart", func() (string, bool) {
		logs := rig.harness.logs.String()
		for _, line := range []string{relayLostRestartLine, relayRetryRestartLine} {
			if strings.Contains(logs, line) {
				return line, true
			}
		}
		return "", false
	})
	if logged != relayLostRestartLine {
		t.Fatalf("the relay whose restart's call the drop lost logged %q, want %q: a restart it makes again once the connection is back; log:\n%s", logged, relayLostRestartLine, rig.harness.logs.String())
	}
	hold.Restore()
	if pastEnd {
		testwait.Until(t, "the relay's restart once the connection was back to create the consumer again at the stream's first sequence", func() (string, bool) {
			info, err := rig.consumers.Info(testwait.Context(t), sessionID)
			if err != nil {
				return err.Error(), false
			}
			return fmt.Sprintf("starts at %d", info.Config.OptStartSeq), info.Config.OptStartSeq == first
		})
	}
	item, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	requireFrames(t, standIn.receive(t, 1), item)
}

// A consumer call (bus.Client.consumerRequest, which sends every call of the session consumers but
// their stream read) whose reply the drop of the session-consumer connection lost answers
// bus.ErrRequestLostWithConnection at the drop, while the connection is still down, and each of its
// callers that acts on the loss makes its call again once the connection is back, holding nothing
// of the session's while it waits. The listener's main connection goes straight to the hub, and the
// session-consumer connection through a hold that withholds the call's reply, then cuts the
// connection and refuses every reconnect until the row has read what the caller did while it was
// down.
//
//   - The call itself (bus.SessionConsumers.Info) answers the loss at the drop, under a context of
//     its own that ends five seconds before the row's waits give up, so a call that waits out its
//     own bound answers that bound and fails the row.
//   - A registration's read of the session's consumer (bus.SessionConsumers.Prepare) is made under
//     the session's lock, which it lets go while it waits for the connection and takes again before
//     it makes the read again (relockAfterReconnect); it answers 200 with the consumer created.
//   - A relay's restart whose read of the session's consumer (RestartAtFloor's, for a consumer that
//     stands past the stream's end, which the relays' keep does not keep) lost its connection is read
//     as such (restartFailed, connectionLost): the relay waits for the connection and restarts the
//     consumer once it is back, created again at the stream's first sequence, and delivers a message
//     stored after that. The relays run on a fake clock the row never moves, so no backoff of theirs
//     restarts the relay: only its wait for the connection does.
//   - A sweep pass's consumer list (bus.SessionConsumers.SessionConsumerSets) is made again once the
//     connection is back (the pass's bus.Reconnected loop), and the pass deletes the consumer of a
//     session that ended without deregistering, as a pass whose list answered does.
//   - The relays' list at gaining the durable binding (sessionRelays.listConsumers) is made again
//     once the connection is back: it holds the session's consumer, so the relay that listing starts
//     keeps that consumer with no call of its own (bus.SessionConsumers.KeepListed) and pulls it,
//     rather than restarting it at the ack floor (RestartAtFloor), and the consumer keeps its
//     creation time. This row drops the connection and lets it reconnect (testnats.ReplyHold.Drop),
//     as the list's own budget, sessionConsumerCallTimeout, bounds its wait for the reconnect.
func TestAConsumerCallLostWithItsConnectionIsMadeAgainByItsCaller(t *testing.T) {
	t.Parallel()
	t.Run("the call answers the loss at the drop (bus.SessionConsumers.Info)", func(t *testing.T) {
		t.Parallel()
		rig, hold := registrationCallRig(t)
		sessionID := "ses_lost_consumer_call_" + id.New()
		consumer, ok := bus.SessionConsumerName(sessionID)
		if !ok {
			t.Fatalf("%s names no session consumer", sessionID)
		}
		own, cancel := context.WithTimeout(context.Background(), testwait.Remaining(t, testwait.Margin+5*time.Second))
		defer cancel()
		held := hold.Hold("$JS.API.CONSUMER.INFO." + bus.Stream + "." + consumer)
		answered := make(chan error, 1)
		go func() {
			_, err := rig.deps.consumers.consumers.Info(own, sessionID)
			answered <- err
		}()
		testwait.Receive(t, "the hold to withhold the reply to the consumer call", held.Withheld())
		testwait.Receive(t, "the hold to forward the PONG of the call's flush", held.Flushed())
		hold.Cut()
		err := testwait.Receive(t, "the consumer call's answer after the cut", answered)
		delivery := sessionConsumersConnection{ctx: testwait.Context(t), consumers: rig.deps.consumers.consumers}
		if !errors.Is(err, bus.ErrRequestLostWithConnection) || own.Err() != nil {
			t.Fatalf("the consumer call whose reply the drop lost answered %v (its own context: %v), want bus.ErrRequestLostWithConnection before its own deadline", err, own.Err())
		}
		if delivery.Connected() {
			t.Fatalf("the consumer call answered %v only once the connection was back, want it answered while the connection was down", err)
		}
	})
	t.Run("a registration's consumer read (relockAfterReconnect)", func(t *testing.T) {
		t.Parallel()
		requireRegistrationCallMadeAgain(t, func(consumer string) string { return "$JS.API.CONSUMER.INFO." + bus.Stream + "." + consumer }, true)
	})
	t.Run("a relay restart's consumer read (restartFailed, connectionLost)", func(t *testing.T) {
		t.Parallel()
		requireRelayRestartMadeAgain(t, func(consumer string) string { return "$JS.API.CONSUMER.INFO." + bus.Stream + "." + consumer }, true)
	})
	t.Run("a sweep pass's consumer list (the pass's bus.Reconnected loop)", func(t *testing.T) {
		t.Parallel()
		url := testnats.URL(t)
		hold := testnats.StartReplyHold(t, url)
		t.Cleanup(hold.Restore)
		client, err := bus.ConnectOwningStream([]string{url}, heldClient(t, bus.WithReplicas(1))...)
		if err != nil {
			t.Fatalf("connect the listener: %v", err)
		}
		t.Cleanup(client.Close)
		now := &stateClock{}
		rig := sweepOver(newSessionConsumerRigWithConnectionsAt(t, client, url, hold.URL(), nil, nil, now.Now, sweepSessionOptions(sweepRecordTTL)...), now)
		sessionID := "ses_lost_sweep_list_" + id.New()
		rig.register(t, sessionID)
		rig.now.advance(sweepLapse)
		rig.requireState(t, sessionID, session.Gone)
		held := hold.Hold(consumerListPrefix)
		passed := make(chan struct{})
		go func() {
			defer close(passed)
			rig.sweep.pass(context.Background())
		}()
		awaitHeldList(t, held)
		hold.Cut()
		delivery := sessionConsumersConnection{ctx: testwait.Context(t), consumers: rig.deps.consumers.consumers}
		testwait.Until(t, "the session-consumer connection to read down once the hold was cut", func() (bool, bool) {
			up := delivery.Connected()
			return up, !up
		})
		select {
		case <-passed:
			t.Fatalf("the sweep's pass whose list the drop lost ended while the connection was down; log:\n%s", rig.harness.logs.String())
		default:
		}
		hold.Restore()
		testwait.Receive(t, "the end of the sweep's pass once the connection was back", passed)
		if logs := rig.harness.logs.String(); strings.Contains(logs, "session consumer sweep could not list the session consumers") {
			t.Fatalf("the sweep's pass gave its list up at the drop rather than list again once the connection was back:\n%s", logs)
		}
		name, _ := bus.SessionConsumerName(sessionID)
		js, err := testnats.Connect(t, url).JetStream(testnats.MaxWait(t))
		if err != nil {
			t.Fatalf("open JetStream on the server: %v", err)
		}
		if _, err := js.ConsumerInfo(bus.Stream, name); !errors.Is(err, natsgo.ErrConsumerNotFound) {
			t.Fatalf("read the consumer %s after the sweep's pass: %v, want nats.ErrConsumerNotFound", name, err)
		}
	})
	t.Run("the relays' list at gaining the binding (sessionRelays.listConsumers)", func(t *testing.T) {
		t.Parallel()
		rig, hold, url, client := heldReplyListener(t)
		relays, err := startSessionRelays(rig.deps.consumers, rig.harness.config)
		if err != nil {
			t.Fatalf("start the session relays: %v", err)
		}
		t.Cleanup(func() { relays.stop(testwait.Context(t)) })
		const sessionID = "ses_relay_lost_list"
		rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
		name, _ := bus.SessionConsumerName(sessionID)
		js, err := testnats.Connect(t, url).JetStream(testnats.MaxWait(t))
		if err != nil {
			t.Fatalf("open JetStream on the server: %v", err)
		}
		before, err := js.ConsumerInfo(bus.Stream, name)
		if err != nil {
			t.Fatalf("read the session's consumer: %v", err)
		}

		held := hold.Hold(consumerListPrefix)
		listedAt := rig.deps.consumers.mark()
		answered := make(chan int, 1)
		var listedRun *relayRun
		go func() {
			listed := relays.listConsumers()
			if info := listed[sessionID]; info != nil {
				listedRun = &relayRun{sessionID: sessionID, done: make(chan struct{}), resume: make(chan uint64, 1), listed: info, listedAt: listedAt}
			}
			answered <- len(listed)
		}()
		awaitHeldList(t, held)
		cut := client.Connection()
		cutLife, cutReconnects := bus.CurrentLife(cut), cut.Stats().Reconnects
		hold.Drop()
		if n := testwait.Receive(t, "an answer of the relays' list", answered); listedRun == nil {
			t.Fatalf("the relays' list whose connection the drop cut off came back with %d consumers and not the session's, want it listed again on the new connection", n)
		}

		// The restart reads the session's interest row through the listener's own client, which
		// reconnects on its own one-second wait, apart from the session consumers' client the list
		// went through. The relay loop would wait for it (relayReconnected); this row makes one
		// restart, so it waits for that client first, up to testwait's give-up, on nats.go's own
		// state: the connection's life before the drop has ended (bus.CurrentLife), so the read goes
		// out on a later one, and the connection has reconnected since and is connected.
		// client.Connected's flag is no such state: only the connection's callbacks move it, after
		// nats.go's report of the drop, so it can still read the connection up from before the drop.
		testwait.Until(t, "the listener's own client to read its connection back (the last read is nats.go's state of it)", func() (string, bool) {
			select {
			case <-cutLife:
			default:
				return "the connection's life before the drop has not ended", false
			}
			now := client.Connection()
			reconnects := now.Stats().Reconnects
			status := now.Status()
			return fmt.Sprintf("status %v, %d reconnect(s) where the connection before the drop had %d", status, reconnects, cutReconnects),
				status == natsgo.CONNECTED && (now != cut || reconnects > cutReconnects)
		})
		ctx := testwait.Context(t)
		_, pull, outcome := relays.restart(ctx, listedRun)
		if pull == nil {
			t.Fatalf("the relay started from the list did not pull the session's consumer (outcome %d)", outcome)
		}
		pull.Stop()
		after, err := js.ConsumerInfo(bus.Stream, name)
		if err != nil {
			t.Fatalf("read the session's consumer after the relay started: %v", err)
		}
		if !after.Created.Equal(before.Created) {
			t.Fatalf("the relay created the session's consumer again (created %s, was %s), want it kept from the list with no call", after.Created, before.Created)
		}
	})
}

// A session-consumer stream read or repair call whose reply the drop of the session-consumer
// connection lost is made again by its caller once that connection is back, with nothing of the
// session's held while it waits. The listener's main connection goes straight to the hub, and the
// session-consumer connection through a hold that withholds the call's reply, then cuts the
// connection and refuses every reconnect until the row has read the caller waiting for it.
//
//   - A registration's read of the stream's identity and last sequence
//     (bus.SessionConsumers.StreamIDAndLastSequence, the shared read bus.Client.readStreamState
//     makes) is made again once the connection is back (consumerFor's callAgainOnceBack with
//     bus.Reconnected); the registration answers 200 with the session's consumer created.
//   - A relay's restart (sessionRelays.restart) whose call lost its connection is read as such
//     (restartFailed, connectionLost): the relay waits for the connection and restarts the
//     session's consumer once it is back, and delivers a message stored after that to the session.
//     The relays run on a fake clock the row never moves, so no backoff of theirs restarts the
//     relay: only its wait for the connection does. The rows lose the restart's read of the
//     stream's state (readStreamState, which the keep of the consumer the relays' list found makes,
//     KeepListed, or RestartAtFloor), and each call of the repair bucket the restart's repair of a
//     consumer that stands past the stream's end makes (repairStore.api: the bucket's create;
//     repairStore.message: the claim's read; repairStore.write: the claim's write), which end the
//     repair with ErrRepairStoreFailed over the loss. The restart made again once the connection is
//     back repairs such a consumer, created again at the stream's first sequence.
func TestASessionConsumerCallTheDropLostIsMadeAgainByItsCaller(t *testing.T) {
	t.Parallel()
	t.Run("a registration's stream read (readStreamState)", func(t *testing.T) {
		t.Parallel()
		requireRegistrationCallMadeAgain(t, func(string) string { return "$JS.API.STREAM.INFO." + bus.Stream }, false)
	})
	for _, row := range []struct {
		name   string
		prefix func(consumer string) string
		// pastEnd is whether the session's consumer stands past the stream's end, so the relay's
		// first restart repairs it.
		pastEnd bool
	}{
		{"a relay restart's stream read (readStreamState)", func(string) string { return "$JS.API.STREAM.INFO." + bus.Stream }, false},
		{"a relay restart's repair bucket create (repairStore.api)", func(string) string { return "$JS.API.STREAM.CREATE.KV_" + bus.ConsumerRepairsBucket }, true},
		{"a relay restart's repair claim read (repairStore.message)", func(string) string { return "$JS.API.STREAM.MSG.GET.KV_" + bus.ConsumerRepairsBucket }, true},
		{"a relay restart's repair claim write (repairStore.write)", func(string) string { return "$KV." + bus.ConsumerRepairsBucket + "." }, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			requireRelayRestartMadeAgain(t, row.prefix, row.pastEnd)
		})
	}
}
