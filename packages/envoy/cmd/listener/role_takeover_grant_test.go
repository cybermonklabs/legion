package main

// A listener whose NATS user holds none of the session consumers' calls - Dispatch's, a host's - runs
// no takeover pass: the server says so, and the listeners that hold the calls copy what the previous
// holder did not read.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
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
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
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
// which holds exactly Dispatch's static grant (natsgrant.Dispatch, as cmd/dispatch-grant renders it
// for a hub's own configuration), the user the listener beside envoy-dispatch connects as; and
// listener, which holds a shared listener's grant as the auth service answers it
// (natsgrant.Listener with natsgrant.PrivateProjectsRead). It returns the server and its URL as
// each user.
func grantedHub(t *testing.T) (server *testnats.Server, adminURL, dispatchURL, listenerURL string) {
	t.Helper()
	listener := natsgrant.Listener(grantedListenerMachine)
	listener.Publish = append(listener.Publish, natsgrant.PrivateProjectsRead()...)
	config := fmt.Sprintf(`jetstream {}
authorization {
  users = [
    { user: admin, password: admin, permissions: { publish: { allow: [">"] }, subscribe: { allow: [">"] } } },
    { user: dispatch, password: dispatch, permissions: %s },
    { user: listener, password: listener, permissions: %s }
  ]
}
`, grantPermissions(natsgrant.Dispatch(besideDispatchMachine)), grantPermissions(listener))
	server, uri := testnats.StartConfig(t, config, []string{"-js"}, false)
	return server, asUser(t, uri, "admin"), asUser(t, uri, "dispatch"), asUser(t, uri, "listener")
}

// The machine ids grantedHub's two grants are rendered for.
const (
	besideDispatchMachine  = "dispatch"
	grantedListenerMachine = "granted-hub"
)

// violations is each line of a server's log that records a call the server refused: a publish or
// a subscription its user's grant does not allow.
func violations(log string) []string {
	var refused []string
	for line := range strings.SplitSeq(log, "\n") {
		if strings.Contains(line, "Violation") {
			refused = append(refused, line)
		}
	}
	return refused
}

// sessionConsumersConnections is the server's id of each open session-consumer connection
// (bus.ConnectSessionConsumers names each so).
func sessionConsumersConnections(t *testing.T, server *testnats.Server) []uint64 {
	t.Helper()
	connz, err := server.Connz()
	if err != nil {
		t.Fatalf("list the server's connections: %v", err)
	}
	var ids []uint64
	for _, conn := range connz.Conns {
		if strings.HasPrefix(conn.Name, "envoy-session-consumers") {
			ids = append(ids, conn.Cid)
		}
	}
	return ids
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
	reads := wire.countAfter(func() error { return listener.consumers.Publish(ctx, &natsgo.Msg{Subject: wire.mark}) })
	if reads.consumerLists != 1 || reads.consumers != 0 {
		t.Fatalf("three asks of the listener user's delivery sent %d consumer lists and %d consumer info reads, want one list and no info: the first answer counts as a call that succeeded", reads.consumerLists, reads.consumers)
	}
}

// grantedListener is a listener of a configuration on grantedHub's server, built as main.go builds
// one (startGrantedListener) with the parts main.go wires around its session delivery: its /v1
// routes, its session relays holding its machine's durable binding, and its copy of the private
// projects (privateProjectsFor), read once as main.go reads it before /v1 serves. Its environment
// names no NATS seed, as a password user's does, so a copy it holds reads the bucket
// (bus.ConnectsAsStaticUser). Its stores are a delivery harness's on grantedHub's admin user, as a
// deployment's fixtures make them, and its reaper reads a session registry of its own on a clock
// the row moves past the gone horizon (reap).
type grantedListener struct {
	client    *bus.Client
	delivery  *sessionDelivery
	handler   listenerDeliveryHandlerConfig
	deps      *listenerDeps
	mux       *http.ServeMux
	relays    *sessionRelays
	sessions  *session.SessionRegistry
	private   *privateProjects
	reaper    *session.SessionRegistry
	reapClock *stateClock
}

// startGrantedListenerWithRoutes starts a grantedListener of cfg whose session delivery and copy of
// the private projects take the refusal backoff's time from now.
func startGrantedListenerWithRoutes(t *testing.T, adminURL string, cfg config.Service, now func() time.Time) *grantedListener {
	t.Helper()
	admin := relayRigClient(t, adminURL)
	harness := newListenerDeliveryHarnessAt(t, admin, time.Now, nil)
	logger := harness.config.logger
	client, delivery := startGrantedListener(t, cfg, logger)
	delivery.now = now
	private := privateProjectsFor(cfg, client.Connection, logger, func(string) (string, bool) { return "", false })
	if private != nil {
		private.now = now
		private.refresh(testwait.Context(t))
	}
	handler := harness.config
	handler.client, handler.machineID = client, cfg.MachineID
	handler.consumerGrant = answeredBy(delivery.holdsConsumerGrant)
	handler.consumerGrant.setRefused(delivery.grantRefused)
	handler = wireTestRoleForwarder(t, handler)
	deps := holdRouteBounds(&listenerDeps{client: client, registry: harness.registry, sessions: harness.sessions, consumers: delivery, delivery: &handler, privateProjects: private})
	mux := http.NewServeMux()
	registerV1Routes(mux, deps, cfg.MachineID, logger)
	relays, err := startSessionRelays(delivery, handler)
	if err != nil {
		t.Fatalf("start the session relays of %s: %v", cfg.MachineID, err)
	}
	t.Cleanup(func() { testwait.Returns(t, "the session relays to stop", func() { relays.stop(testwait.Context(t)) }) })
	if private != nil {
		relays.private, relays.privateWithheld = private, newPrivateWithheldCounter(metrics.New())
	}
	relays.setOwned(true)
	reapClock := &stateClock{}
	reaper, err := session.OpenSessionRegistry(t.Context(), bustest.Fixture(admin.Conn), session.WithSessionReplicas(1),
		session.WithSessionRequestWait(untilGiveUp(t)), session.WithSessionClock(reapClock.Now))
	if err != nil {
		t.Fatalf("open the reaper's session registry: %v", err)
	}
	waitForSessions(t, reaper)
	return &grantedListener{client: client, delivery: delivery, handler: handler, deps: deps, mux: mux, relays: relays,
		sessions: harness.sessions, private: private, reaper: reaper, reapClock: reapClock}
}

// register writes sessionID's entry on consumer delivery naming machine, as its listener's
// registration writes one, and waits until this listener's copy holds it.
func (l *grantedListener) register(t *testing.T, sessionID, machine string) {
	t.Helper()
	if err := l.sessions.Put(sessionID, session.SessionEntry{MachineID: machine, Delivery: session.DeliveryConsumer}); err != nil {
		t.Fatalf("register %s: %v", sessionID, err)
	}
	testwait.Until(t, "the session registry's copy of "+sessionID+" to name "+machine, func() (string, bool) {
		entry, err := l.sessions.Get(sessionID)
		return fmt.Sprint(entry.MachineID, err), err == nil && entry.MachineID == machine
	})
}

// deleteAtEnd deletes sessionID's record once t ends, failed or not: the reaper of a later subtest
// takes every gone session's record, and counts this one's otherwise.
func (l *grantedListener) deleteAtEnd(t *testing.T, sessionID string) {
	t.Cleanup(func() {
		if err := l.sessions.Delete(context.Background(), sessionID); err != nil {
			t.Errorf("delete the record of %s: %v", sessionID, err)
		}
	})
}

// reap registers sessionID on consumer delivery naming machine, lets before act on it, moves the
// reaper's clock past the gone horizon and runs one pass of the session reaper with the consumer
// delete main.go wires (sessionDelivery.deleteConsumer). Whatever the delete comes to, the pass
// deletes the session's record.
func (l *grantedListener) reap(t *testing.T, sessionID, machine string, before func()) {
	t.Helper()
	ctx := testwait.Context(t)
	if err := l.reaper.Put(sessionID, session.SessionEntry{MachineID: machine, Delivery: session.DeliveryConsumer}); err != nil {
		t.Fatalf("register %s: %v", sessionID, err)
	}
	testwait.Until(t, "the reaper's copy to hold "+sessionID, func() (string, bool) {
		_, err := l.reaper.Get(sessionID)
		return fmt.Sprint(err), err == nil
	})
	before()
	_, gone := l.reaper.Windows()
	l.reapClock.advance(gone + time.Millisecond)
	deps := &listenerDeps{client: l.client, registry: l.deps.registry, sessions: l.reaper, consumers: l.delivery, delivery: &l.handler}
	if reaped := l.reaper.ReapSessions(ctx, session.SessionReaper{DeleteConsumer: func(call context.Context, id string) { l.delivery.deleteConsumer(call, deps, id, nil) }}); reaped != 1 {
		t.Errorf("the reap of %s deleted %d records, want its own", sessionID, reaped)
	}
	if _, err := l.reaper.RefreshFromLeader(ctx, sessionID); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Errorf("the record of %s after its reap: %v, want none", sessionID, err)
	}
}

// The listener beside envoy-dispatch connects as Dispatch's user, here its static grant
// (natsgrant.Dispatch), which holds none of the session consumers' calls, no read of their
// selection bucket and no read of the private projects' bucket. Its configuration says so of the
// session consumers (config.Service.NoSessionConsumerGrant), and with that setting it sends no call
// the grant refuses: the server logs no violation at all of its, from its start to its end. Each
// caller is answered as a refusal answers it, and a session's delivery goes on through its own
// listener. The same listener on the same server with the setting false, today's, sends each call
// and is refused it, so the count is not empty for want of a call.
//
// The rows drive each caller as main.go wires it. At the start: the fixed naming mode's read of the
// cutover marker on both connections, the private projects' first read (privateProjectsFor) and
// the ClickHouse durable's create, which asks the grant. Each once before the refusal backoff
// (noGrantBackoff) and again once a backoff has passed since the call before it: a takeover pass,
// the durable's hold of a copy for a session's consumer, a registration, which leaves no filter for
// its settle to judge, a pass of the session reaper, which still deletes the gone session's record,
// the relays' list on gaining the durable binding, an unsubscribe's write of a session's consumer
// filter, and a read of the private projects. Then a reconnect of both connections. Then a role
// claim through this listener of a session that registered through its own listener: with the
// setting the claim keeps the session's machine, and its own listener relays the next message to
// it; today the claim writes this listener's machine, its own listener stops relaying it, and this
// one starts a relay whose read of the session's consumer the grant refuses. Last, a session whose
// entry already names this listener's machine, as such a claim leaves one: with the setting this
// listener relays no session.
//
// The last subtest is the control of the grant itself: a listener under a shared listener's grant
// as the auth service answers it sends the marker read on both connections and the grant's probe,
// the server answers each and refuses it nothing, and its reaper deletes the gone session's
// consumer with its record.
func TestTheListenerBesideDispatchMakesNoCallItsGrantRefuses(t *testing.T) {
	t.Parallel()
	granted, adminURL, besideURL, grantedListenerURL := grantedHub(t)
	const markerRead = "$JS.API.STREAM.MSG.GET.KV_" + consumernames.SessionBucket
	// elsewhere is the machine of a session no listener on this server relays.
	const elsewhere = "elsewhere"
	for _, noGrant := range []bool{true, false} {
		t.Run(fmt.Sprintf("%s %t", bus.NoSessionConsumerGrantEnvVar, noGrant), func(t *testing.T) {
			ctx := testwait.Context(t)
			prefix := fmt.Sprintf("ses_beside_%t_", noGrant)
			logged := len(granted.Log())
			var backoff stateClock
			l := startGrantedListenerWithRoutes(t, adminURL, config.Service{MachineID: besideDispatchMachine, NATSURLs: []string{besideURL}, NoSessionConsumerGrant: noGrant}, backoff.Now)
			if noGrant && l.private != nil {
				t.Errorf("the listener beside envoy-dispatch reads the private projects; want no copy, since nothing it serves reads them")
			}
			if asked, unread := ensureClickHouseDurable(ctx, slog.New(slog.DiscardHandler), nil, false, l.delivery.holdsConsumerGrant, l.client); asked || unread {
				t.Errorf("the ClickHouse durable's create asked %t, read no grant %t; want neither", asked, unread)
			}
			calls := 0
			callers := []struct {
				name string
				ask  func(name string)
			}{
				{"a takeover pass", func(name string) {
					if records, err := passRecords(ctx, l.handler, ""); err != nil || len(records) != 0 {
						t.Errorf("%s read %d takeover records (%v); want none and no error, as under a refusal", name, len(records), err)
					}
				}},
				{"the durable's hold for a session's consumer", func(name string) {
					if readsSessionConsumers(l.handler) {
						t.Errorf("%s would read the session's consumer; want the copy acknowledged, as under a refusal", name)
					}
				}},
				{"a registration", func(name string) {
					_, refusal, unlock := l.delivery.consumerFor(ctx, l.deps, listenerwire.SubscribeRequest{
						SessionID: prefix + "registered", SelfSubscribed: true,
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
					calls++
					l.reap(t, fmt.Sprintf("%sreaped_%d", prefix, calls), elsewhere, func() {})
				}},
				{"the relays' list of the session consumers on gaining the durable binding", func(name string) {
					if listed := (&sessionRelays{ctx: ctx, delivery: l.delivery, logger: l.handler.logger}).listConsumers(); listed != nil {
						t.Errorf("%s listed %d consumers; want none, as under a refusal", name, len(listed))
					}
				}},
				{"an unsubscribe's filter write for a session its consumer delivers", func(name string) {
					calls++
					sessionID := fmt.Sprintf("%sunsubscribed_%d", prefix, calls)
					l.register(t, sessionID, elsewhere)
					if err := l.delivery.refollow(ctx, l.deps, sessionID); err != nil {
						t.Errorf("%s answered %v; want nil, as under a refusal", name, err)
					}
					if err := l.delivery.refollowStrict(ctx, l.deps, sessionID); err == nil {
						t.Errorf("%s, made strict, answered nil; want the error a refusal answers", name)
					}
					if err := l.sessions.Delete(ctx, sessionID); err != nil {
						t.Fatalf("delete the record of %s: %v", sessionID, err)
					}
				}},
				{"a read of the private projects", func(string) {
					if l.private != nil {
						l.private.refresh(ctx)
					}
				}},
			}
			for _, caller := range callers {
				caller.ask(caller.name + " before the refusal backoff")
			}
			for _, caller := range callers {
				backoff.advance(noGrantBackoff)
				caller.ask(caller.name + " after the refusal backoff")
			}

			hooked, connected := l.client.HookedConnectionEvents(), sessionConsumersConnections(t, granted)
			if err := l.client.Conn.ForceReconnect(); err != nil {
				t.Fatalf("reconnect the listener's client: %v", err)
			}
			if err := l.delivery.consumers.ForceReconnect(); err != nil {
				t.Fatalf("reconnect the session consumers' connection: %v", err)
			}
			testwait.Until(t, "the listener's client to run its reconnect hooks on its new connection", func() (string, bool) {
				events := l.client.HookedConnectionEvents()
				return fmt.Sprintf("%d connection events covered, %d before the reconnect", events, hooked), events > hooked
			})
			testwait.Until(t, "the session consumers' connection to reconnect", func() (string, bool) {
				connections := sessionConsumersConnections(t, granted)
				return fmt.Sprintf("connections %v, %v before the reconnect", connections, connected),
					slices.ContainsFunc(connections, func(id uint64) bool { return !slices.Contains(connected, id) })
			})
			// Where the fixed mode gates the connection, this waits for a read of the marker on the
			// new connection, the reconnect hook's or its own.
			if err := l.delivery.consumers.OpenMarker(ctx); err != nil {
				t.Errorf("the session consumers' connection after the reconnect: %v", err)
			}

			// The session's own listener, under a user that holds every call, relays it as main
			// relays a session.
			own := relayRigOver(t, newSessionConsumerRigOn(t, relayRigClient(t, adminURL), adminURL), adminURL, relayPauseFirst, relayPauseMax, nil)
			own.relays.receiptWait = math.MaxInt64
			own.relays.setOwned(true)
			claimed := prefix + "claimed"
			agent := contracts.LegacyAgentSubject(claimed)
			standIn := startSessionStandIn(t, adminURL, claimed, answerDone)
			own.subscribe(t, consumerRegistration(claimed, "epoch-1"))
			l.deleteAtEnd(t, claimed)
			first, firstSeq := own.storeEvent(t, agent)
			requireFrames(t, standIn.collect(t, 1, 10*time.Second), first)
			awaitAcked(t, own.consumers, claimed, firstSeq)
			registered := own.entry(t, claimed)
			claim := httptest.NewRecorder()
			l.mux.ServeHTTP(claim, httptest.NewRequest(http.MethodPost, "/v1/roles/set",
				strings.NewReader(`{"session_id":"`+claimed+`","role":"beside-claim-`+strconv.FormatBool(noGrant)+`"}`)))
			if claim.Code != http.StatusOK {
				t.Fatalf("the role claim of %s through the listener beside envoy-dispatch: status %d: %s", claimed, claim.Code, claim.Body.String())
			}
			var refreshed session.SessionEntry
			testwait.Until(t, "the own listener's copy of "+claimed+" to hold the claim's refresh", func() (string, bool) {
				entry, err := own.harness.sessions.Get(claimed)
				refreshed = entry
				return fmt.Sprint(entry.MachineID, entry.UpdatedAt, err), err == nil && entry.UpdatedAt != registered.UpdatedAt
			})
			ownRelays, _ := own.relays.wanted(claimed)
			named := prefix + "named"
			l.register(t, named, besideDispatchMachine)
			l.deleteAtEnd(t, named)
			relaysNamed, _ := l.relays.wanted(named)

			if noGrant {
				if refreshed.MachineID != registered.MachineID || !ownRelays {
					t.Errorf("the claim through the listener beside envoy-dispatch wrote machine %q, and the session's own listener relays it %t; want %q kept and relayed there", refreshed.MachineID, ownRelays, registered.MachineID)
				}
				sent, _ := own.storeEvent(t, agent)
				frames := standIn.collect(t, 1, 10*time.Second)
				requireFrames(t, frames, sent)
				if from := frames[0].listener(); from != own.relays.inbox {
					t.Errorf("the message after the claim came from the relay at %s, want the session's own listener's at %s", from, own.relays.inbox)
				}
				if relaysNamed {
					t.Errorf("the listener beside envoy-dispatch relays %s, whose entry names its machine; want no session relayed", named)
				}
				if refused := violations(granted.Log()[logged:]); len(refused) != 0 {
					t.Errorf("the server refused the listener beside envoy-dispatch %d calls; want none:\n%s", len(refused), strings.Join(refused, "\n"))
				}
			} else {
				if refreshed.MachineID != besideDispatchMachine || ownRelays || !relaysNamed {
					t.Errorf("control: today's claim wrote machine %q, the session's own listener relays it %t and this one relays %s %t; want %s, false and true", refreshed.MachineID, ownRelays, named, relaysNamed, besideDispatchMachine)
				}
				relayRead := "$JS.API.CONSUMER.INFO." + bus.Stream + ".s-" + claimed
				testwait.Until(t, "today's relay of "+claimed+" to send the read of its consumer", func() (string, bool) {
					return relayRead, strings.Contains(granted.Log()[logged:], relayRead)
				})
				refused := strings.Join(violations(granted.Log()[logged:]), "\n")
				for _, call := range []string{"$JS.API.CONSUMER.LIST." + bus.Stream, markerRead, ".s-" + prefix + "reaped_", ".s-" + prefix + "unsubscribed_", relayRead, "$JS.API.STREAM.INFO.KV_" + bus.PrivateProjectsBucket} {
					if !strings.Contains(refused, call) {
						t.Errorf("control: the server refused today's listener beside envoy-dispatch no call naming %s:\n%s", call, refused)
					}
				}
			}
		})
	}

	t.Run("a shared listener's grant", func(t *testing.T) {
		ctx := testwait.Context(t)
		logged := len(granted.Log())
		admin := testnats.Connect(t, adminURL)
		wire := make(chan *natsgo.Msg, 1<<10)
		for _, subject := range []string{"$JS.API.CONSUMER.LIST." + bus.Stream, markerRead} {
			if _, err := admin.ChanSubscribe(subject, wire); err != nil {
				t.Fatalf("subscribe the wire reading to %s: %v", subject, err)
			}
		}
		if err := admin.Flush(); err != nil {
			t.Fatalf("flush the wire reading's subscriptions: %v", err)
		}
		l := startGrantedListenerWithRoutes(t, adminURL, config.Service{MachineID: grantedListenerMachine, NATSURLs: []string{grantedListenerURL}}, time.Now)
		if holds, err := l.delivery.holdsConsumerGrant(ctx); err != nil || !holds {
			t.Fatalf("the delivery under the listener's grant answered %t, %v; want the grant", holds, err)
		}
		sent := map[string]int{}
		testwait.Until(t, "the listener under the listener's grant to send the marker read on both its connections and the grant's probe", func() (string, bool) {
			for len(wire) > 0 {
				sent[(<-wire).Subject]++
			}
			return fmt.Sprint(sent), sent[markerRead] >= 2 && sent["$JS.API.CONSUMER.LIST."+bus.Stream] >= 1
		})
		const reaped = "ses_granted_reaped"
		l.reap(t, reaped, elsewhere, func() {
			if _, err := l.delivery.consumers.Ensure(ctx, reaped, sessionConsumerFilter(reaped, nil), 0); err != nil {
				t.Fatalf("create the consumer of %s: %v", reaped, err)
			}
		})
		if info, err := l.delivery.consumers.Info(ctx, reaped); !errors.Is(err, bus.ErrSessionConsumerNotFound) {
			t.Errorf("the consumer of %s after its reap under the listener's grant = %+v (%v), want it deleted", reaped, info, err)
		}
		if refused := violations(granted.Log()[logged:]); len(refused) != 0 {
			t.Errorf("the server refused the listener under the listener's grant %d calls; want none:\n%s", len(refused), strings.Join(refused, "\n"))
		}
	})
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
