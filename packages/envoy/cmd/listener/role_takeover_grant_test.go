package main

// A listener whose NATS user holds none of the session consumers' calls - Dispatch's, a host's - runs
// no takeover pass: the server says so, and the listeners that hold the calls copy what the previous
// holder did not read.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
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

// grantedHub is a server with JetStream whose one account holds three users: admin, which may
// publish and subscribe to every subject and makes what a deployment's fixtures make; dispatch,
// which holds exactly Dispatch's grant (natsgrant.Dispatch), the user the listener beside
// envoy-dispatch connects as; and listener, which holds exactly a shared listener's
// (natsgrant.Listener). It returns the server and its URL as each user.
func grantedHub(t *testing.T) (server *testnats.Server, adminURL, dispatchURL, listenerURL string) {
	t.Helper()
	config := fmt.Sprintf(`jetstream {}
authorization {
  users = [
    { user: admin, password: admin, permissions: { publish: { allow: [">"] }, subscribe: { allow: [">"] } } },
    { user: dispatch, password: dispatch, permissions: %s },
    { user: listener, password: listener, permissions: %s }
  ]
}
`, grantPermissions(natsgrant.Dispatch(besideDispatchMachine)), grantPermissions(natsgrant.Listener(grantedListenerMachine)))
	server, uri := testnats.StartConfig(t, config, []string{"-js"}, false)
	return server, asUser(t, uri, "admin"), asUser(t, uri, "dispatch"), asUser(t, uri, "listener")
}

// The machine ids grantedHub's two grants are rendered for.
const (
	besideDispatchMachine  = "dispatch"
	grantedListenerMachine = "granted-hub"
)

// publishViolations is each line of a server's log that records a publish the server refused.
func publishViolations(log string) []string {
	var refused []string
	for line := range strings.SplitSeq(log, "\n") {
		if strings.Contains(line, "Publish Violation") {
			refused = append(refused, line)
		}
	}
	return refused
}

// sessionConsumersConnection is the server's id of its one open session-consumer connection
// (bus.ConnectSessionConsumers names each so), 0 while it holds none.
func sessionConsumersConnection(t *testing.T, server *testnats.Server) uint64 {
	t.Helper()
	connz, err := server.Connz()
	if err != nil {
		t.Fatalf("list the server's connections: %v", err)
	}
	for _, conn := range connz.Conns {
		if strings.HasPrefix(conn.Name, "envoy-session-consumers") {
			return conn.Cid
		}
	}
	return 0
}

// startGrantedListener connects a listener of cfg's configuration as main.go's start does: its
// client, which owns the stream, its session-consumer connection (startSessionDelivery), and the
// start's steps of the consumer naming mode (startConsumerNaming), which in the fixed mode read the
// selection bucket's cutover marker on both connections unless the configuration says the
// listener's user holds no session-consumer grant.
func startGrantedListener(t *testing.T, cfg config.Service, logger *logging.Logger) (*bus.Client, *sessionDelivery) {
	t.Helper()
	client, err := bus.ConnectOwningStream(cfg.NATSURLs, heldClient(t, bus.WithReplicas(1))...)
	if err != nil {
		t.Fatalf("connect the listener of %s: %v", cfg.MachineID, err)
	}
	t.Cleanup(client.Close)
	delivery, err := startSessionDelivery(cfg, 0, client, logger, nil, newNATSStart(listenerCredentialWait))
	if err != nil {
		t.Fatalf("open the session delivery of %s: %v", cfg.MachineID, err)
	}
	t.Cleanup(delivery.close)
	awaitConsumerDeletesAtEnd(t, delivery)
	converted := func(err error) { t.Errorf("the reconnect of %s stopped the listener: %v", cfg.MachineID, err) }
	if err := startConsumerNaming(cfg, delivery.consumers, client, metrics.New(), logger, converted); err != nil {
		t.Fatalf("the consumer naming start of %s: %v", cfg.MachineID, err)
	}
	return client, delivery
}

// main.go hands the claim route and the sweep their answer from the listener's session delivery
// (holdsConsumerGrant), which remembers it as every consumer call's refusal is remembered.
//
// The listener beside envoy-dispatch connects as Dispatch's user (natsgrant.Dispatch), which holds
// none of the session consumers' calls and no read of their selection bucket, and its
// configuration says so (config.Service.NoSessionConsumerGrant). Under that grant it sends none of
// those calls: not at its start, where the fixed naming mode reads the cutover marker on both its
// connections; not from a takeover pass, the durable's hold of a copy for a session's consumer, a
// registration, a pass of the session reaper, the relays' list on gaining the durable binding or an
// unsubscribe's write of a session's consumer filter, the first of them before the refusal backoff
// (noGrantBackoff) and each again once a backoff has passed since the call before it; and not at a
// reconnect of either connection. Each caller is answered as a refusal answers it, the
// registration leaves no filter for its settle to judge, and the reaper still deletes the gone
// session's record. The server's log of the publishes it refused holds none of that listener's.
//
// The controls. A listener of no such configuration under a user with the same refusals is refused
// one read per refusal episode and asks the server again once the episode is over, so the server's
// log does record a refused call. A listener under a shared listener's own grant
// (natsgrant.Listener) sends the marker read on both connections and the grant's probe, the server
// answers both, refusing nothing, and its reaper deletes the gone session's consumer with its
// record; it is answered yes with no read while a consumer call it made succeeded less than that
// long ago.
func TestTheTakeoverGrantIsAskedOncePerEpisode(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	logger := logging.NewWithWriter("test", io.Discard)
	granted, adminURL, besideURL, grantedListenerURL := grantedHub(t)
	admin := testnats.Connect(t, adminURL)
	t.Cleanup(admin.Close)
	wire := make(chan *natsgo.Msg, 1<<10)
	const markerRead = "$JS.API.STREAM.MSG.GET.KV_" + consumernames.SessionBucket
	for _, subject := range []string{"$JS.API.CONSUMER.LIST." + bus.Stream, markerRead} {
		if _, err := admin.ChanSubscribe(subject, wire); err != nil {
			t.Fatalf("subscribe the wire reading to %s: %v", subject, err)
		}
	}
	if err := admin.Flush(); err != nil {
		t.Fatalf("flush the wire reading's subscriptions: %v", err)
	}
	var reapClock stateClock
	sessions, err := session.OpenSessionRegistry(t.Context(), bustest.Fixture(admin), session.WithSessionReplicas(1),
		session.WithSessionRequestWait(untilGiveUp(t)), session.WithSessionClock(reapClock.Now))
	if err != nil {
		t.Fatalf("open the session registry: %v", err)
	}
	waitForSessions(t, sessions)
	registry, err := store.Open(t.Context(), bustest.Fixture(admin), store.WithReplicas(1), store.WithRequestWait(untilGiveUp(t)))
	if err != nil {
		t.Fatalf("open the interest registry: %v", err)
	}
	waitForRegistry(t, registry)
	// reap registers a session with consumer delivery on machine, lets before act on it, moves the
	// registry's clock past the gone horizon, and runs one pass of the session reaper with the
	// consumer delete main.go wires (sessionDelivery.deleteConsumer on m and d). Whatever the delete
	// comes to, the pass deletes the session's record.
	reaps := 0
	reap := func(m *sessionDelivery, d *listenerDeps, machine string, before func(sessionID string)) string {
		t.Helper()
		reaps++
		sessionID := fmt.Sprintf("ses_reaped_%d", reaps)
		if err := sessions.Put(sessionID, session.SessionEntry{MachineID: machine, Delivery: session.DeliveryConsumer}); err != nil {
			t.Fatalf("register %s: %v", sessionID, err)
		}
		testwait.Until(t, "the session registry's copy to hold "+sessionID, func() (string, bool) {
			_, err := sessions.Get(sessionID)
			return fmt.Sprint(err), err == nil
		})
		before(sessionID)
		_, gone := sessions.Windows()
		reapClock.advance(gone + time.Millisecond)
		if reaped := sessions.ReapSessions(ctx, session.SessionReaper{DeleteConsumer: func(call context.Context, id string) { m.deleteConsumer(call, d, id, nil) }}); reaped != 1 {
			t.Errorf("the reap of %s deleted %d records, want its own", sessionID, reaped)
		}
		if _, err := sessions.RefreshFromLeader(ctx, sessionID); !errors.Is(err, natsgo.ErrKeyNotFound) {
			t.Errorf("the record of %s after its reap: %v, want none", sessionID, err)
		}
		return sessionID
	}

	logged := len(granted.Log())
	beside := config.Service{MachineID: besideDispatchMachine, NATSURLs: []string{besideURL}, NoSessionConsumerGrant: true}
	client, delivery := startGrantedListener(t, beside, logger)
	var clock stateClock
	delivery.now = clock.Now
	handler := listenerDeliveryHandlerConfig{client: client, consumerGrant: answeredBy(delivery.holdsConsumerGrant)}
	handler.consumerGrant.setRefused(delivery.grantRefused)
	deps := &listenerDeps{client: client, registry: registry, sessions: sessions, consumers: delivery, delivery: &handler}
	unsubscribes := 0
	callers := []struct {
		name string
		ask  func(name string)
	}{
		{"a takeover pass", func(name string) {
			if records, err := passRecords(ctx, handler, ""); err != nil || len(records) != 0 {
				t.Errorf("%s read %d takeover records (%v); want none and no error, as under a refusal", name, len(records), err)
			}
		}},
		{"the durable's hold for a session's consumer", func(name string) {
			if readsSessionConsumers(handler) {
				t.Errorf("%s would read the session's consumer; want the copy acknowledged, as under a refusal", name)
			}
		}},
		{"a registration", func(name string) {
			_, refusal, unlock := delivery.consumerFor(ctx, deps, listenerwire.SubscribeRequest{
				SessionID: "ses_beside_dispatch", SelfSubscribed: true,
				Delivery: &listenerwire.SubscribeDelivery{Consumer: true, Epoch: "e"},
			}, nil, false)
			unlock()
			if refusal == nil || refusal.status != http.StatusServiceUnavailable || refusal.Reason != deliveryReasonNoGrant {
				t.Errorf("%s was answered %+v; want 503 %s, as under a refusal", name, refusal, deliveryReasonNoGrant)
			} else if refusal.filtered {
				t.Errorf("%s left a filter for the registration's settle to judge; want none, as under a refusal", name)
			}
		}},
		{"a reap of a gone session", func(string) {
			reap(delivery, deps, besideDispatchMachine, func(string) {})
		}},
		{"the relays' list of the session consumers on gaining the durable binding", func(name string) {
			if listed := (&sessionRelays{ctx: ctx, delivery: delivery, logger: logger}).listConsumers(); listed != nil {
				t.Errorf("%s listed %d consumers; want none, as under a refusal", name, len(listed))
			}
		}},
		{"an unsubscribe's filter write for a session its consumer delivers", func(name string) {
			unsubscribes++
			sessionID := fmt.Sprintf("ses_unsubscribed_%d", unsubscribes)
			if err := sessions.Put(sessionID, session.SessionEntry{MachineID: grantedListenerMachine, Delivery: session.DeliveryConsumer}); err != nil {
				t.Fatalf("register %s: %v", sessionID, err)
			}
			testwait.Until(t, "the session registry's copy to hold "+sessionID, func() (string, bool) {
				_, err := sessions.Get(sessionID)
				return fmt.Sprint(err), err == nil
			})
			if err := delivery.refollow(ctx, deps, sessionID); err != nil {
				t.Errorf("%s answered %v; want nil, as under a refusal", name, err)
			}
			if err := delivery.refollowStrict(ctx, deps, sessionID); err == nil {
				t.Errorf("%s, made strict, answered nil; want the error a refusal answers", name)
			}
			if err := sessions.Delete(ctx, sessionID); err != nil {
				t.Fatalf("delete the record of %s: %v", sessionID, err)
			}
		}},
	}
	for _, caller := range callers {
		caller.ask(caller.name + " before the refusal backoff")
	}
	for _, caller := range callers {
		clock.advance(noGrantBackoff)
		caller.ask(caller.name + " after the refusal backoff")
	}
	hooked, consumersConnection := client.HookedConnectionEvents(), sessionConsumersConnection(t, granted)
	if err := client.Conn.ForceReconnect(); err != nil {
		t.Fatalf("reconnect the listener's client: %v", err)
	}
	if err := delivery.consumers.ForceReconnect(); err != nil {
		t.Fatalf("reconnect the session consumers' connection: %v", err)
	}
	testwait.Until(t, "the listener's client to run its reconnect hooks on its new connection", func() (string, bool) {
		events := client.HookedConnectionEvents()
		return fmt.Sprintf("%d connection events covered, %d before the reconnect", events, hooked), events > hooked
	})
	testwait.Until(t, "the session consumers' connection to reconnect", func() (string, bool) {
		connection := sessionConsumersConnection(t, granted)
		return fmt.Sprintf("connection %d, %d before the reconnect", connection, consumersConnection), connection != 0 && connection != consumersConnection
	})
	// Where the fixed mode gates the connection, this waits for a read of the marker on the new
	// connection, the reconnect hook's or its own.
	if err := delivery.consumers.OpenMarker(ctx); err != nil {
		t.Errorf("the session consumers' connection after the reconnect: %v", err)
	}
	if refused := publishViolations(granted.Log()[logged:]); len(refused) != 0 {
		t.Fatalf("the listener beside envoy-dispatch sent %d calls its grant refuses, at its start, from its callers before and after the refusal backoff and at a reconnect; want none:\n%s",
			len(refused), strings.Join(refused, "\n"))
	}

	// Control: a listener of no such configuration under the same refusals, today's listener
	// beside envoy-dispatch, sends the grant's probe once per refusal episode, and the server
	// refuses it.
	server, listenerURL, dispatchURL := grantHub(t)
	var episodes stateClock
	open := func(url string) *sessionDelivery {
		t.Helper()
		client, err := bus.ConnectOwningStream([]string{url}, heldClient(t, bus.WithReplicas(1))...)
		if err != nil {
			t.Fatalf("connect: %v", err)
		}
		t.Cleanup(client.Close)
		m, err := connectSessionDelivery([]string{url}, 0, client, logger, heldClient(t)...)
		if err != nil {
			t.Fatalf("open the session delivery: %v", err)
		}
		t.Cleanup(m.close)
		awaitConsumerDeletesAtEnd(t, m)
		m.now = episodes.Now
		return m
	}
	dispatch := open(dispatchURL)
	for range 3 {
		if holds, err := dispatch.holdsConsumerGrant(ctx); err != nil || holds {
			t.Fatalf("the dispatch user's delivery answered %t, %v; want no grant", holds, err)
		}
	}
	if refused := refusedProbes(server); refused != 1 {
		t.Fatalf("three asks inside one episode were refused %d times by the server, want once:\n%s", refused, server.Log())
	}
	episodes.advance(noGrantBackoff)
	if holds, err := dispatch.holdsConsumerGrant(ctx); err != nil || holds {
		t.Fatalf("the dispatch user's delivery after its episode answered %t, %v; want no grant", holds, err)
	}
	if refused := refusedProbes(server); refused != 2 {
		t.Fatalf("the ask after the episode was refused %d times in all, want twice: it asks the server again", refused)
	}

	// Control: a listener under a shared listener's own grant sends the marker read on both its
	// connections and the grant's probe, the server answers each, and its reaper deletes the
	// consumer of the session whose record it deletes.
	for len(wire) > 0 {
		<-wire
	}
	logged = len(granted.Log())
	holderClient, holder := startGrantedListener(t, config.Service{MachineID: grantedListenerMachine, NATSURLs: []string{grantedListenerURL}}, logger)
	if holds, err := holder.holdsConsumerGrant(ctx); err != nil || !holds {
		t.Fatalf("the delivery under the listener's grant answered %t, %v; want the grant", holds, err)
	}
	sent := map[string]int{}
	testwait.Until(t, "the listener under the listener's grant to send the marker read on both its connections and the grant's probe", func() (string, bool) {
		for len(wire) > 0 {
			sent[(<-wire).Subject]++
		}
		return fmt.Sprint(sent), sent[markerRead] >= 2 && sent["$JS.API.CONSUMER.LIST."+bus.Stream] >= 1
	})
	reaped := reap(holder, &listenerDeps{client: holderClient, sessions: sessions, consumers: holder}, grantedListenerMachine, func(sessionID string) {
		if _, err := holder.consumers.Ensure(ctx, sessionID, sessionConsumerFilter(sessionID, nil), 0); err != nil {
			t.Fatalf("create the consumer of %s: %v", sessionID, err)
		}
	})
	if info, err := holder.consumers.Info(ctx, reaped); !errors.Is(err, bus.ErrSessionConsumerNotFound) {
		t.Errorf("the consumer of %s after its reap under the listener's grant = %+v (%v), want it deleted", reaped, info, err)
	}
	if refused := publishViolations(granted.Log()[logged:]); len(refused) != 0 {
		t.Fatalf("the server refused the listener under the listener's grant %d calls; want none:\n%s", len(refused), strings.Join(refused, "\n"))
	}

	listener := open(listenerURL)
	watched := watchTakeoverWire(t, listenerURL)
	for range 3 {
		if holds, err := listener.holdsConsumerGrant(ctx); err != nil || !holds {
			t.Fatalf("the listener user's delivery answered %t, %v; want the grant", holds, err)
		}
	}
	// The reads go out on the delivery's own connection, so the mark does too.
	reads := watched.countAfter(func() error { return listener.consumers.Publish(ctx, &natsgo.Msg{Subject: watched.mark}) })
	if reads.consumerLists != 1 || reads.consumers != 0 {
		t.Fatalf("three asks of the listener user's delivery sent %d consumer lists and %d consumer info reads, want one list and no info: the first answer counts as a call that succeeded", reads.consumerLists, reads.consumers)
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
		return m.consumers.Publish(testwait.Context(w.t), &natsgo.Msg{Subject: w.mark})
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
