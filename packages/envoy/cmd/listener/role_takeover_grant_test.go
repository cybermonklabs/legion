package main

// A listener whose NATS user holds none of the session consumers' calls - Dispatch's, a host's - runs
// no takeover pass: the server says so, and the listeners that hold the calls copy what the previous
// holder did not read.

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

// grantHub is a server with JetStream whose one account holds two users: listener, which may
// publish and subscribe to every subject, as a shared listener's user may for all a row does; and
// dispatch, which may do the same but publish none of the calls natsgrant.Listener holds and
// natsgrant.Dispatch does not - the session consumers' calls - as Dispatch's user. It returns the
// server and its URL as each user.
func grantHub(t *testing.T) (server *testnats.Server, listenerURL, dispatchURL string) {
	t.Helper()
	const machine = "grant-hub"
	dispatch := natsgrant.Dispatch(machine).Publish
	var denied []string
	for _, subject := range natsgrant.Listener(machine).Publish {
		if !slices.Contains(dispatch, subject) {
			denied = append(denied, strconv.Quote(subject))
		}
	}
	if len(denied) == 0 {
		t.Fatal("natsgrant.Listener holds no call natsgrant.Dispatch does not: the session consumers' calls are gone from the one or in the other")
	}
	config := fmt.Sprintf(`jetstream {}
authorization {
  users = [
    { user: listener, password: listener, permissions: { publish: { allow: [">"] }, subscribe: { allow: [">"] } } },
    { user: dispatch, password: dispatch, permissions: { publish: { allow: [">"], deny: [%s] }, subscribe: { allow: [">"] } } }
  ]
}
`, strings.Join(denied, ", "))
	server, uri := testnats.StartConfig(t, config, []string{"-js"}, false)
	return server, asUser(t, uri, "listener"), asUser(t, uri, "dispatch")
}

// answeredBy is a consumerGrantAnswer that answers with holds, for a test that builds a
// configuration (listenerDeliveryHandlerConfig.consumerGrant).
func answeredBy(holds func(context.Context) (bool, error)) *consumerGrantAnswer {
	a := &consumerGrantAnswer{}
	a.set(holds)
	return a
}

// dispatchListener is a listener of the rig's deployment that connects as the grant hub's dispatch
// user, on the row's clock and with the rig's takeover seams (depsOn), its own bounds held on a
// clock of its own that nothing moves (holdDeliveryBounds). Its takeover grant's answer is a session
// delivery of its own, on that user, as main.go wires it.
func (rig *crashRig) dispatchListener(dispatchURL string) listenerDeliveryHandlerConfig {
	rig.t.Helper()
	cfg := *rig.depsOn(dispatchURL, rig.cfg().machineID).delivery
	// Held after depsOn wired the forwarder, so the forward is built again on the held clock
	// (holdDeliveryBounds) and the forwarder wired with it, as holdHarnessDeliveryBounds does.
	holdDeliveryBounds(&cfg)
	return wireTestRoleForwarder(rig.t, cfg)
}

// refusedProbes counts the dispatch user's consumer list requests the server refused.
func refusedProbes(server *testnats.Server) int {
	refused := 0
	for line := range strings.SplitSeq(server.Log(), "\n") {
		if strings.Contains(line, "Publish Violation") && strings.Contains(line, "$JS.API.CONSUMER.LIST."+bus.Stream) {
			refused++
		}
	}
	return refused
}

// Dispatch's listener connects as a user that holds none of the session consumers' calls
// (natsgrant.Dispatch), so it cannot run a record's first copy, or the first after the previous
// holder came back: each begins with a read of the previous holder's floor, which it may not make.
// The listeners that hold the calls run each record's first copy, which sets its Next. At
// every sweep pass, Dispatch's listener still read every record, and every previous holder past
// Next: a 404 each, the third of the burst. Its claim route's handover did the same for the role it
// granted. Now neither reads a record nor a previous holder: each asks the server whether its user
// may make the calls, with one read the server refuses.
//
// The control is the same records swept by a listener whose user holds the calls: it reads each
// record and each previous holder, so the wire reading sees those reads when they are made.
func TestAListenerWithoutTheSessionConsumerGrantRunsNoTakeoverPass(t *testing.T) {
	t.Parallel()
	server, listenerURL, dispatchURL := grantHub(t)
	rig := newCrashRigOn(t, listenerURL)
	const records, roles = 20, 5
	names := rig.burstRecords("nogrant", records, roles, 10*time.Minute, false)
	dispatch := rig.dispatchListener(dispatchURL)
	wire := watchTakeoverWire(t, listenerURL)

	sweepOnce(rig.ctx, dispatch)
	if reads := wire.count(dispatch.client); reads.records != 0 || reads.previous != 0 {
		t.Fatalf("the sweep of the listener without the grant read %d takeover records and %d previous holders' subjects, want none", reads.records, reads.previous)
	}
	runTakenRoleDrain(rig.ctx, dispatch, names[0])
	if reads := wire.count(dispatch.client); reads.records != 0 || reads.previous != 0 {
		t.Fatalf("the claim handover of the listener without the grant read %d takeover records and %d previous holders' subjects, want none", reads.records, reads.previous)
	}
	if refused := refusedProbes(server); refused == 0 {
		t.Fatalf("the server refused no consumer list of the dispatch user, so no row asked it for the grant:\n%s", server.Log())
	}

	sweepOnce(rig.ctx, rig.cfg())
	if reads := wire.count(rig.cfg().client); reads.records < records || reads.previous < records {
		t.Fatalf("control: the sweep of the listener with the grant read %d takeover records and %d previous holders' subjects, want at least %d of each", reads.records, reads.previous, records)
	}
}

// The copy still happens: the role's next holder receives what the previous holder did not read,
// from the pass of the listener whose user holds the session consumers' calls, while the claim's own
// handover and the sweep of Dispatch's listener, which holds none of them, copy nothing and read no
// record. The claim here starts no handover of its own (skipClaimHandover), as a claim through
// Dispatch's listener runs no pass, so the copy is the sweep's. The holder receives it once,
// counted up to a marker on its own subject once no handover runs (crashRig.heardThroughHandover).
func TestATakeoverCopyCompletesOnTheListenerThatHoldsTheGrant(t *testing.T) {
	t.Parallel()
	_, listenerURL, dispatchURL := grantHub(t)
	rig := newCrashRigOn(t, listenerURL)
	const a, b, role = "ses_grant_a", "ses_grant_b", "grant"
	setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{skipClaimHandover: func(r string) bool { return r == role }})
	rig.gone(a)
	rig.claim(rig.away, a, role)
	unread := rig.sendTo(a, role, 1, "before the takeover")
	next := rig.relayed(b, answerDone)
	heard := hear(t, next)
	rig.claim(rig.mux, b, role)
	dispatch := rig.dispatchListener(dispatchURL)
	wire := watchTakeoverWire(t, listenerURL)

	runTakenRoleDrain(rig.ctx, dispatch, role)
	rig.sweep(dispatch, role)
	if reads := wire.count(dispatch.client); reads.records != 0 || reads.previous != 0 {
		t.Fatalf("the listener without the grant read %d takeover records and %d previous holders' subjects, want none", reads.records, reads.previous)
	}
	if record := rig.onlyRecord(role, a); record.Next != 0 || record.Finished {
		t.Fatalf("the listener without the grant moved the takeover record: %+v", record)
	}
	if kept := rig.kept(role); len(kept) != 0 {
		t.Fatalf("the listener without the grant copied %v to the role's kept lane, want nothing", kept)
	}
	requireNoneHeard(t, heard, b, unread...)

	rig.sweep(rig.cfg(), role)
	heard.awaitEach(t, "the new holder to receive the message the previous holder did not read", unread...)
	rig.heardThroughHandover(heard, b, role)
	if n := heard.count(unread[0]); n != 1 {
		t.Fatalf("the new holder received the unread message %d times, want once", n)
	}
}

// main.go hands the claim route and the sweep their answer from the listener's session delivery
// (holdsConsumerGrant), which remembers it as every consumer call's refusal is remembered: Dispatch's
// listener is refused one read per refusal episode (noGrantBackoff), however many passes ask, and asks
// the server again once the episode is over; a listener whose user holds the calls is answered yes
// with no read while a consumer call it made succeeded less than that long ago.
func TestTheTakeoverGrantIsAskedOncePerEpisode(t *testing.T) {
	t.Parallel()
	server, listenerURL, dispatchURL := grantHub(t)
	var clock stateClock
	delivery := func(url string) *sessionDelivery {
		t.Helper()
		client, err := bus.ConnectOwningStream([]string{url}, heldClient(t, bus.WithReplicas(1))...)
		if err != nil {
			t.Fatalf("connect: %v", err)
		}
		t.Cleanup(client.Close)
		m, err := connectSessionDelivery([]string{url}, 0, client, newListenerDeliveryHarnessOn(t, client).config.logger, heldClient(t)...)
		if err != nil {
			t.Fatalf("open the session delivery: %v", err)
		}
		t.Cleanup(m.close)
		awaitConsumerDeletesAtEnd(t, m)
		m.now = clock.Now
		return m
	}
	ctx := testwait.Context(t)

	dispatch := delivery(dispatchURL)
	for range 3 {
		if holds, err := dispatch.holdsConsumerGrant(ctx); err != nil || holds {
			t.Fatalf("the dispatch user's delivery answered %t, %v; want no grant", holds, err)
		}
	}
	if refused := refusedProbes(server); refused != 1 {
		t.Fatalf("three asks inside one episode were refused %d times by the server, want once:\n%s", refused, server.Log())
	}
	clock.advance(noGrantBackoff)
	if holds, err := dispatch.holdsConsumerGrant(ctx); err != nil || holds {
		t.Fatalf("the dispatch user's delivery after its episode answered %t, %v; want no grant", holds, err)
	}
	if refused := refusedProbes(server); refused != 2 {
		t.Fatalf("the ask after the episode was refused %d times in all, want twice: it asks the server again", refused)
	}

	listener := delivery(listenerURL)
	wire := watchTakeoverWire(t, listenerURL)
	for range 3 {
		if holds, err := listener.holdsConsumerGrant(ctx); err != nil || !holds {
			t.Fatalf("the listener user's delivery answered %t, %v; want the grant", holds, err)
		}
	}
	// The reads go out on the delivery's own connection, so the mark does too.
	reads := wire.countAfter(func() error { return listener.consumers.Publish(ctx, &natsgo.Msg{Subject: wire.mark}, nil) })
	if reads.consumerLists != 1 || reads.consumers != 0 {
		t.Fatalf("three asks of the listener user's delivery sent %d consumer lists and %d consumer info reads, want one list and no info: the first answer counts as a call that succeeded", reads.consumerLists, reads.consumers)
	}
}

// A claim's handover whose context ends while it waits for the grant probe's one slot behind
// another caller's probe (sessionDelivery.holdsConsumerGrant), as the listener's stop or the
// handover's window ends it, logs nothing of the takeover records it did not read: the context's
// end is no failure of the read, and the sweep's own read of the records says nothing of it
// either (takenRoles). The control is the same handover with its context live and the grant's
// read failing, which logs that failure at WARN.
func TestAClaimHandoverThatEndsBehindTheGrantProbeLogsNoFailedRead(t *testing.T) {
	t.Parallel()
	const role, failedRead = "probe-slot-ended", "listener takeover copy could not read the role's takeover records"
	rig := newCrashRig(t)
	delivery, err := connectSessionDelivery([]string{rig.url}, 0, rig.cfg().client, rig.cfg().logger, heldClient(t)...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(delivery.close)
	awaitConsumerDeletesAtEnd(t, delivery)
	// handover runs the claim's handover of role under ctx with grant as the configuration's
	// answer, and returns what it logged.
	handover := func(ctx context.Context, grant *consumerGrantAnswer) string {
		t.Helper()
		var logs logtest.Buffer
		cfg := rig.cfg()
		cfg.logger = logging.NewWithWriter("test", &logs)
		cfg.consumerGrant = grant
		guard := heldKeptRoleGuard(t, cfg.roleKeepDrains, role)
		defer guard.letGo()
		handOverTakenRole(ctx, cfg, role, guard)
		return logs.String()
	}

	delivery.grantProbe <- struct{}{}
	ended, end := context.WithCancel(rig.ctx)
	end()
	output := handover(ended, answeredBy(delivery.holdsConsumerGrant))
	<-delivery.grantProbe
	if lines := linesIn(output, failedRead, nil); len(lines) != 0 {
		t.Fatalf("the handover whose context ended behind the grant probe logged %v", lines)
	}

	failing := answeredBy(func(context.Context) (bool, error) { return false, errors.New("the grant's read drew no answer") })
	if lines := linesIn(handover(rig.ctx, failing), failedRead, map[string]any{"level": "WARN", "role": role}); len(lines) != 1 {
		t.Fatalf("control: the handover whose grant read failed with its context live logged %d WARN %q, want one", len(lines), failedRead)
	}
}

// grantCacheRig keeps the stores and observer on the permitted user while deliveryURL chooses
// the real grant of the listener's consumer connection. Only the grant-cache clock advances.
func grantCacheRig(t *testing.T, listenerURL, deliveryURL string) (*sessionConsumerRig, *stateClock) {
	t.Helper()
	client, err := bus.ConnectOwningStream([]string{listenerURL}, heldClient(t, bus.WithReplicas(1))...)
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(client.Close)
	rig := newSessionConsumerRigWithConnections(t, client, listenerURL, deliveryURL, nil, nil)
	holdRouteBounds(rig.deps)
	now := &stateClock{at: time.Now()}
	rig.deps.consumers.now = now.Now
	return rig, now
}

type grantCacheState struct {
	grantedAt, noGrantUntil time.Time
	noGrantLogged           bool
}

func readGrantCache(m *sessionDelivery) grantCacheState {
	m.grantMu.Lock()
	defer m.grantMu.Unlock()
	return grantCacheState{m.grantedAt, m.noGrantUntil, m.noGrantLogged}
}

// countDelivery puts the wire's mark on the connection whose consumer requests it counts.
func (w *takeoverWire) countDelivery(m *sessionDelivery) takeoverReads {
	return w.countAfter(func() error {
		return m.consumers.Publish(testwait.Context(w.t), &natsgo.Msg{Subject: w.mark}, nil)
	})
}

func TestNoCallCleanupPreservesTheConsumerGrantAnswer(t *testing.T) {
	t.Parallel()
	t.Run("unknown answer", func(t *testing.T) {
		server, listenerURL, dispatchURL := grantHub(t)
		rig, _ := grantCacheRig(t, listenerURL, dispatchURL)
		m := rig.deps.consumers
		wire := watchTakeoverWire(t, listenerURL)
		rig.deregister(t, "ses.no.consumer", "")
		if got := readGrantCache(m); got != (grantCacheState{}) {
			t.Fatalf("no-call cleanup changed an unknown answer: %+v", got)
		}
		if reads := wire.countDelivery(m); reads.consumers != 0 || reads.consumerLists != 0 {
			t.Fatalf("no-call cleanup sent %d info reads and %d lists", reads.consumers, reads.consumerLists)
		}
		if holds, err := m.holdsConsumerGrant(testwait.Context(t)); err != nil || holds {
			t.Fatalf("no-call cleanup's grant answer = %t, %v; want no grant", holds, err)
		}
		if refused := refusedProbes(server); refused != 1 {
			t.Fatalf("the ordinary grant check made %d refused LIST requests, want one:\n%s", refused, server.Log())
		}
	})
	t.Run("existing positive keeps its original expiry", func(t *testing.T) {
		_, listenerURL, _ := grantHub(t)
		rig, now := grantCacheRig(t, listenerURL, listenerURL)
		m := rig.deps.consumers
		wire := watchTakeoverWire(t, listenerURL)
		if holds, err := m.holdsConsumerGrant(testwait.Context(t)); err != nil || !holds || !m.consumerGrantHeld() {
			t.Fatalf("the real answered probe did not establish the grant: %t, %v", holds, err)
		}
		if reads := wire.countDelivery(m); reads.consumerLists != 1 {
			t.Fatalf("the initial probe sent %d lists, want one", reads.consumerLists)
		}
		before := readGrantCache(m)
		now.advance(noGrantBackoff - time.Minute)
		rig.deregister(t, "ses.no.consumer", "")
		if got := readGrantCache(m); got != before {
			t.Fatalf("no-call cleanup refreshed an earlier reply: before %+v, after %+v", before, got)
		}
		if holds, err := m.holdsConsumerGrant(testwait.Context(t)); err != nil || !holds {
			t.Fatalf("the original positive answer expired early: %t, %v", holds, err)
		}
		if reads := wire.countDelivery(m); reads.consumers != 0 || reads.consumerLists != 0 {
			t.Fatalf("cleanup or a cached check sent %d info reads and %d lists", reads.consumers, reads.consumerLists)
		}
		now.advance(time.Minute)
		if holds, err := m.holdsConsumerGrant(testwait.Context(t)); err != nil || !holds {
			t.Fatalf("the permitted user's probe at the original expiry = %t, %v", holds, err)
		}
		if reads := wire.countDelivery(m); reads.consumerLists != 1 {
			t.Fatalf("the original expiry sent %d lists, want one; no-call cleanup must not extend it", reads.consumerLists)
		}
	})
	t.Run("active refusal keeps its original backoff", func(t *testing.T) {
		server, listenerURL, dispatchURL := grantHub(t)
		rig, now := grantCacheRig(t, listenerURL, dispatchURL)
		m := rig.deps.consumers
		if holds, err := m.holdsConsumerGrant(testwait.Context(t)); err != nil || holds || !m.grantRefused() {
			t.Fatalf("the real refused probe did not establish a refusal episode: %t, %v", holds, err)
		}
		before := readGrantCache(m)
		if before.noGrantUntil.IsZero() || !before.noGrantLogged || !before.grantedAt.IsZero() {
			t.Fatalf("the refused probe left the wrong cache state: %+v", before)
		}
		logged := len(server.Log())
		now.advance(noGrantBackoff - time.Nanosecond)
		rig.deregister(t, "ses.no.consumer", "")
		if got := readGrantCache(m); got != before {
			t.Fatalf("no-call cleanup changed the refusal: before %+v, after %+v", before, got)
		}
		if holds, err := m.holdsConsumerGrant(testwait.Context(t)); err != nil || holds {
			t.Fatalf("the ordinary grant check forgot the active refusal: %t, %v", holds, err)
		}
		if extra := server.Log()[logged:]; strings.Contains(extra, "$JS.API.CONSUMER.") {
			t.Fatalf("cleanup or the cached grant check sent a new refused consumer request:\n%s", extra)
		}
		if refused := refusedProbes(server); refused != 1 {
			t.Fatalf("inside the original backoff, the server refused %d lists, want one", refused)
		}
		now.advance(time.Nanosecond)
		if m.grantRefused() {
			t.Fatal("no-call cleanup extended the original refusal boundary")
		}
		// At the boundary the episode no longer stops the delete (tryDelete), so this cleanup
		// reaches the bus call, which makes no consumer request for an id that names no consumer.
		rig.deregister(t, "ses.no.consumer", "")
		if got := readGrantCache(m); got != before {
			t.Fatalf("no-call cleanup at the original backoff boundary changed the refusal: before %+v, after %+v", before, got)
		}
		if holds, err := m.holdsConsumerGrant(testwait.Context(t)); err != nil || holds {
			t.Fatalf("the refused user's answer at the original backoff boundary = %t, %v", holds, err)
		}
		if refused := refusedProbes(server); refused != 2 {
			t.Fatalf("at the original backoff boundary, the server refused %d lists, want two", refused)
		}
	})
}

func TestNoConsumerCleanupRemainsIdempotent(t *testing.T) {
	t.Parallel()
	for _, sessionID := range []string{"ses.no.consumer", "ses_already_absent"} {
		t.Run(sessionID, func(t *testing.T) {
			_, listenerURL, _ := grantHub(t)
			rig, _ := grantCacheRig(t, listenerURL, listenerURL)
			if sessionID == "ses_already_absent" {
				rig.requireNoConsumer(t, sessionID)
			}
			for range 2 {
				answer := rig.deregister(t, sessionID, "")
				// deregister requires HTTP 200 and waits for the asynchronous cleanup.
				if answer.Body.Len() != 0 {
					t.Fatalf("successful unconditional cleanup answered %q, want an empty body", answer.Body.String())
				}
				failed := &rig.deps.consumers.failed
				failed.mu.Lock()
				_, kept := failed.ids[sessionID]
				failed.mu.Unlock()
				if kept || rig.deps.consumers.grantRefused() {
					t.Fatal("idempotent cleanup failed or recorded a grant refusal")
				}
			}
			if sessionID == "ses_already_absent" {
				rig.requireNoConsumer(t, sessionID)
			}
		})
	}
}

func TestAnsweredConsumerOperationsKeepTheGrantAnswer(t *testing.T) {
	t.Parallel()
	for _, operation := range []string{"cleanup", "registration"} {
		t.Run(operation, func(t *testing.T) {
			server, listenerURL, dispatchURL := grantHub(t)
			rig, now := grantCacheRig(t, listenerURL, listenerURL)
			m := rig.deps.consumers
			const sessionID = "ses_answered_operation"
			body := `{"session_id":"` + sessionID + `","self_subscribed":true,"topics":[],
				"delivery":{"consumer":true,"epoch":"e"}}`
			rig.subscribe(t, body)
			before := readGrantCache(m)
			if before.grantedAt != now.Now() {
				t.Fatalf("the real registration did not cache its answer: %+v", before)
			}

			// A real refused cleanup records a refusal after the earlier positive answer.
			// Restore the permitted connection only after that episode's original boundary.
			permitted := m.consumers
			refused, err := bus.ConnectSessionConsumers([]string{dispatchURL}, 0, nil, heldClient(t)...)
			if err != nil {
				t.Fatalf("connect the refused consumer user: %v", err)
			}
			t.Cleanup(refused.Close)
			t.Cleanup(func() { m.consumers = permitted })
			m.consumers = refused
			now.advance(time.Minute)
			rig.deregister(t, "ses_refused_cleanup", "")
			refusal := readGrantCache(m)
			if !m.grantRefused() || !refusal.noGrantLogged || refusal.grantedAt != before.grantedAt {
				t.Fatalf("the real refused cleanup did not preserve the prior positive and record its refusal: %+v", refusal)
			}
			if !strings.Contains(server.Log(), "$JS.API.CONSUMER.INFO."+bus.Stream+".s-ses_refused_cleanup") {
				t.Fatalf("the server recorded no refusal of the cleanup's INFO request:\n%s", server.Log())
			}
			now.advance(noGrantBackoff)
			m.consumers = permitted
			wire := watchTakeoverWire(t, listenerURL)
			switch operation {
			case "cleanup":
				rig.deregister(t, sessionID, "")
			case "registration":
				rig.subscribe(t, body)
			}
			want := grantCacheState{grantedAt: now.Now()}
			if got := readGrantCache(m); got != want {
				t.Fatalf("answered %s did not refresh the positive answer and clear the refusal: got %+v, want %+v", operation, got, want)
			}
			if reads := wire.countDelivery(m); reads.consumers == 0 || reads.consumerLists != 0 {
				t.Fatalf("answered %s sent %d info reads and %d lists, want a real info reply and no grant probe", operation, reads.consumers, reads.consumerLists)
			}
			now.advance(noGrantBackoff - time.Nanosecond)
			if holds, err := m.holdsConsumerGrant(testwait.Context(t)); err != nil || !holds {
				t.Fatalf("the answered %s did not retain its positive answer before expiry: %t, %v", operation, holds, err)
			}
			if reads := wire.countDelivery(m); reads.consumerLists != 0 {
				t.Fatalf("the cached answer after %s sent %d extra lists, want none", operation, reads.consumerLists)
			}
			now.advance(time.Nanosecond)
			if holds, err := m.holdsConsumerGrant(testwait.Context(t)); err != nil || !holds {
				t.Fatalf("the permitted grant probe at the refreshed expiry = %t, %v", holds, err)
			}
			if reads := wire.countDelivery(m); reads.consumerLists != 1 {
				t.Fatalf("the refreshed expiry sent %d lists, want one", reads.consumerLists)
			}
		})
	}
}
