package main

// The listener beside envoy-dispatch connects as Dispatch's NATS user, which holds none of the
// session consumers' calls, and its configuration says so (ENVOY_NO_SESSION_CONSUMER_GRANT): it
// sends no call that grant refuses.

import (
	"cmp"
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
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natsgrant"
)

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

// The machine ids grantedHub's two grants are rendered for, and the machine of a session no
// listener on its server relays.
const (
	besideDispatchMachine  = "dispatch"
	grantedListenerMachine = "granted-hub"
	unrelayedMachine       = "elsewhere"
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

// grantedListener is a listener of a configuration on grantedHub's server, built as main.go builds
// one (startGrantedListener) with the parts main.go wires around its session delivery: its /v1
// routes over deps, its session relays holding its machine's durable binding, and its copy of the
// private projects (privateProjectsFor), read once as main.go reads it before /v1 serves. Its
// environment names no NATS seed, as a password user's does, so a copy it holds reads the bucket
// (bus.ConnectsAsStaticUser). Its stores are a delivery harness's on grantedHub's admin user, as a
// deployment's fixtures make them, and its reaper reads a session registry of its own on a clock
// the row moves past the gone horizon (reap).
type grantedListener struct {
	deps      *listenerDeps
	mux       *http.ServeMux
	relays    *sessionRelays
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
	relays, err := startSessionRelays(delivery, handler, nil)
	if err != nil {
		t.Fatalf("start the session relays of %s: %v", cfg.MachineID, err)
	}
	t.Cleanup(func() { relays.stop(testwait.Context(t)) })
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
	return &grantedListener{deps: deps, mux: mux, relays: relays, reaper: reaper, reapClock: reapClock}
}

// register writes sessionID's entry on consumer delivery naming machine, as its listener's
// registration writes one, and waits until this listener's copy holds it.
func (l *grantedListener) register(t *testing.T, sessionID, machine string) {
	t.Helper()
	if err := l.deps.sessions.Put(sessionID, session.SessionEntry{MachineID: machine, Delivery: session.DeliveryConsumer}); err != nil {
		t.Fatalf("register %s: %v", sessionID, err)
	}
	testwait.Until(t, "the session registry's copy of "+sessionID+" to name "+machine, func() (string, bool) {
		entry, err := l.deps.sessions.Get(sessionID)
		return fmt.Sprint(entry.MachineID, err), err == nil && entry.MachineID == machine
	})
}

// deleteAtEnd deletes sessionID's record once t ends, failed or not: the reaper of a later subtest
// takes every gone session's record, and counts this one's otherwise.
func (l *grantedListener) deleteAtEnd(t *testing.T, sessionID string) {
	t.Cleanup(func() {
		if err := l.deps.sessions.Delete(context.Background(), sessionID); err != nil {
			t.Errorf("delete the record of %s: %v", sessionID, err)
		}
	})
}

// reap registers sessionID on consumer delivery naming a machine no listener relays, lets before
// act on it, moves the reaper's clock past the gone horizon and runs one pass of the session reaper
// with the consumer delete main.go wires (sessionDelivery.deleteConsumer). Whatever the delete
// comes to, the pass deletes the session's record.
func (l *grantedListener) reap(t *testing.T, sessionID string, before func()) {
	t.Helper()
	ctx := testwait.Context(t)
	if err := l.reaper.Put(sessionID, session.SessionEntry{MachineID: unrelayedMachine, Delivery: session.DeliveryConsumer}); err != nil {
		t.Fatalf("register %s: %v", sessionID, err)
	}
	testwait.Until(t, "the reaper's copy to hold "+sessionID, func() (string, bool) {
		_, err := l.reaper.Get(sessionID)
		return fmt.Sprint(err), err == nil
	})
	before()
	_, gone := l.reaper.Windows()
	l.reapClock.advance(gone + time.Millisecond)
	reaping := &listenerDeps{client: l.deps.client, registry: l.deps.registry, sessions: l.reaper, consumers: l.deps.consumers, delivery: l.deps.delivery}
	if reaped := l.reaper.ReapSessions(ctx, session.SessionReaper{DeleteConsumer: func(call context.Context, id string) { l.deps.consumers.deleteConsumer(call, reaping, id, nil) }}); reaped != 1 {
		t.Errorf("the reap of %s deleted %d records, want its own", sessionID, reaped)
	}
	if _, err := l.reaper.RefreshFromLeader(ctx, sessionID); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Errorf("the record of %s after its reap: %v, want none", sessionID, err)
	}
}

// The listener beside envoy-dispatch reads no list of private projects (privateProjectsFor), so it
// could hold no broker token to the projects the token names: its start refuses broker
// authentication beside ENVOY_NO_SESSION_CONSUMER_GRANT, naming both settings, by each set of
// settings that turns it on (resolveListenerBrokerConfig, listenerBrokerConfig.configured): the
// broker and the listener's own origin with either identity, and further proof origins. Control:
// the same broker settings with the setting off start, and the setting with no broker settings
// starts.
func TestTheNoSessionConsumerGrantSettingRefusesBrokerAuthentication(t *testing.T) {
	t.Parallel()
	broker := map[string]string{EnvBrokerURL: "https://broker.example", EnvPublicURL: "https://listener.example"}
	for _, test := range []struct {
		name string
		env  map[string]string
	}{
		{"a projected account token", map[string]string{EnvBrokerAccountTokenFile: "/var/run/secrets/broker/token"}},
		{"a Google identity", map[string]string{EnvBrokerGoogleAudience: "https://broker.example"}},
		{"a Google identity and further proof origins", map[string]string{EnvBrokerGoogleAudience: "https://broker.example", EnvProofOrigins: "https://listener.other.example"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			resolved, err := resolveListenerBrokerConfig(func(name string) string { return cmp.Or(test.env[name], broker[name]) })
			if err != nil || !resolved.configured() {
				t.Fatalf("precondition: the broker settings resolve to %+v, %v; want broker authentication on", resolved, err)
			}
			err = validateNoSessionConsumerGrant(config.Service{NoSessionConsumerGrant: true}, resolved)
			if err == nil || !strings.Contains(err.Error(), bus.NoSessionConsumerGrantEnvVar+"=true") || !strings.Contains(err.Error(), EnvBrokerURL) {
				t.Errorf("the setting beside broker authentication answered %v; want a refusal naming %s=true and %s", err, bus.NoSessionConsumerGrantEnvVar, EnvBrokerURL)
			}
			if err := validateNoSessionConsumerGrant(config.Service{}, resolved); err != nil {
				t.Errorf("control: broker authentication without the setting answered %v; want it to start", err)
			}
		})
	}
	if err := validateNoSessionConsumerGrant(config.Service{NoSessionConsumerGrant: true}, listenerBrokerConfig{}); err != nil {
		t.Errorf("control: the setting with no broker settings answered %v; want it to start", err)
	}
}

// The listener beside envoy-dispatch connects as Dispatch's user, here its static grant
// (natsgrant.Dispatch), which holds none of the session consumers' calls, no read of their
// selection bucket and no read of the private projects' bucket. Its configuration says so of the
// session consumers (config.Service.NoSessionConsumerGrant), and with that setting it sends no call
// the grant refuses: the server logs no violation of its calls from its start to the row's end,
// where the row reads the log once the listener's relays, session delivery and client have stopped.
// Each caller is answered as a refusal answers it, and a session's delivery goes on through its own
// listener.
//
// The rows drive each caller as main.go wires it. At the start: the fixed naming mode's read of the
// cutover marker on both connections, the private projects' first read (privateProjectsFor) and
// the ClickHouse durable's create, which asks the grant. Each once before the refusal backoff
// (noGrantBackoff) and again once a backoff has passed since the call before it: a takeover pass,
// the durable's hold of a copy for a session's consumer, a registration, which leaves no filter for
// its settle to judge, a pass of the session reaper, which still deletes the gone session's record,
// the relays' list on regaining the durable binding, an unsubscribe's write of a session's consumer
// filter, and a read of the private projects. Then a reconnect of both connections. Then a role
// claim through this listener of a session that registered through its own listener: with the
// setting the claim leaves the session's entry and its interest row on its own machine, and its own
// listener holds a message the session has not acknowledged (its stand-in answers no frame) for the
// session's consumer and relays it to the session. Last, a session whose entry already names this
// listener's machine, as such a claim leaves one: with the setting this listener relays no session.
//
// The control is the same listener on the same server with the setting false, today's: the server
// refuses it the consumer list of the ClickHouse durable's create, of the relays' list each time
// and of the takeover pass's and the hold's grant probe once each backoff has passed (the 10-minute
// re-probe), the marker read, the reap's and the unsubscribe's consumer calls and the private
// projects' read; its claim writes this listener's machine on the entry and the row, the session's
// own listener stops relaying the session and acknowledges its message as another listener's, and
// this listener starts a relay whose read of the session's consumer the grant refuses.
//
// The last subtest is the control of the grant itself: a listener under a shared listener's grant
// as the auth service answers it sends the marker read on both connections and the grant's probe,
// the server answers each and refuses it nothing, and its reaper deletes the gone session's
// consumer with its record.
func TestTheListenerBesideDispatchMakesNoCallItsGrantRefuses(t *testing.T) {
	t.Parallel()
	granted, adminURL, besideURL, grantedListenerURL := grantedHub(t)
	const markerRead = "$JS.API.STREAM.MSG.GET.KV_" + consumernames.SessionBucket
	const consumerList = "$JS.API.CONSUMER.LIST." + bus.Stream
	for _, noGrant := range []bool{true, false} {
		t.Run(fmt.Sprintf("%s %t", bus.NoSessionConsumerGrantEnvVar, noGrant), func(t *testing.T) {
			ctx := testwait.Context(t)
			prefix := fmt.Sprintf("ses_beside_%t_", noGrant)
			logged, listed := len(granted.Log()), refusedProbes(granted)
			if noGrant {
				// Registered first, so it runs last: the log is read once every part this row
				// starts has stopped.
				t.Cleanup(func() {
					if refused := violations(granted.Log()[logged:]); len(refused) != 0 {
						t.Errorf("the server refused the listener beside envoy-dispatch %d calls; want none:\n%s", len(refused), strings.Join(refused, "\n"))
					}
				})
			}
			// lists runs ask and, in the control, waits for the server to refuse one consumer list more.
			lists := func(what string, ask func()) {
				before := refusedProbes(granted)
				ask()
				if !noGrant {
					testwait.Until(t, what+" to have the server refuse a consumer list", func() (string, bool) {
						refused := refusedProbes(granted)
						return fmt.Sprintf("%d refused, %d before", refused, before), refused > before
					})
				}
			}
			var backoff stateClock
			l := startGrantedListenerWithRoutes(t, adminURL, config.Service{MachineID: besideDispatchMachine, NATSURLs: []string{besideURL}, NoSessionConsumerGrant: noGrant}, backoff.Now)
			if noGrant && l.deps.privateProjects != nil {
				t.Errorf("the listener beside envoy-dispatch reads the private projects; want no copy, since nothing it serves reads them")
			}
			if !noGrant {
				testwait.Until(t, "today's relays to have the server refuse their list at the start", func() (string, bool) {
					refused := refusedProbes(granted)
					return fmt.Sprintf("%d refused, %d before the start", refused, listed), refused > listed
				})
			}
			lists("the ClickHouse durable's create", func() {
				if asked, unread := ensureClickHouseDurable(ctx, slog.New(slog.DiscardHandler), nil, false, l.deps.consumers.holdsConsumerGrant, l.deps.client); asked || unread {
					t.Errorf("the ClickHouse durable's create asked %t, read no grant %t; want neither", asked, unread)
				}
			})
			calls := 0
			callers := []struct {
				name string
				// probes is a caller that asks the grant, which a refusal episode answers; lists, one
				// that lists the consumers whatever the episode.
				probes, lists bool
				ask           func(name string)
			}{
				{name: "a takeover pass", probes: true, ask: func(name string) {
					if records, err := passRecords(ctx, *l.deps.delivery, ""); err != nil || len(records) != 0 {
						t.Errorf("%s read %d takeover records (%v); want none and no error, as under a refusal", name, len(records), err)
					}
				}},
				{name: "the durable's hold for a session's consumer", probes: true, ask: func(name string) {
					if readsSessionConsumers(*l.deps.delivery) {
						t.Errorf("%s would read the session's consumer; want the copy acknowledged, as under a refusal", name)
					}
				}},
				{name: "a registration", ask: func(name string) {
					_, refusal, unlock := l.deps.consumers.consumerFor(ctx, l.deps, listenerwire.SubscribeRequest{
						SessionID: prefix + "registered", SelfSubscribed: true,
						Delivery: &listenerwire.SubscribeDelivery{Consumer: true, Epoch: "e"},
					}, nil, false, nil)
					unlock()
					if refusal == nil || refusal.status != http.StatusServiceUnavailable || refusal.Reason != refusedNoGrant {
						t.Errorf("%s was answered %+v; want 503 %s, as under a refusal", name, refusal, refusedNoGrant)
					} else if refusal.filtered {
						t.Errorf("%s left a filter for the registration's settle to judge; want none, as under a refusal", name)
					}
				}},
				{name: "a reap of a gone session", ask: func(string) {
					calls++
					l.reap(t, fmt.Sprintf("%sreaped_%d", prefix, calls), func() {})
				}},
				{name: "the relays' list of the session consumers on regaining the durable binding", lists: true, ask: func(string) {
					l.relays.setOwned(false)
					l.relays.setOwned(true)
				}},
				{name: "an unsubscribe's filter write for a session its consumer delivers", ask: func(name string) {
					calls++
					sessionID := fmt.Sprintf("%sunsubscribed_%d", prefix, calls)
					l.register(t, sessionID, unrelayedMachine)
					if err := l.deps.consumers.refollow(ctx, l.deps, sessionID); err != nil {
						t.Errorf("%s answered %v; want nil, as under a refusal", name, err)
					}
					if err := l.deps.consumers.refollowStrict(ctx, l.deps, sessionID); err == nil {
						t.Errorf("%s, made strict, answered nil; want the error a refusal answers", name)
					}
					if err := l.deps.sessions.Delete(ctx, sessionID); err != nil {
						t.Fatalf("delete the record of %s: %v", sessionID, err)
					}
				}},
				{name: "a read of the private projects", ask: func(string) {
					if l.deps.privateProjects != nil {
						l.deps.privateProjects.refresh(ctx)
					}
				}},
			}
			for _, caller := range callers {
				name := caller.name + " before the refusal backoff"
				if caller.lists {
					lists(name, func() { caller.ask(name) })
					continue
				}
				caller.ask(name)
			}
			for _, caller := range callers {
				backoff.advance(noGrantBackoff)
				name := caller.name + " after the refusal backoff"
				if caller.probes || caller.lists {
					lists(name, func() { caller.ask(name) })
					continue
				}
				caller.ask(name)
			}

			hooked, connected := l.deps.client.HookedConnectionEvents(), sessionConsumersConnections(t, granted)
			if err := l.deps.client.Conn.ForceReconnect(); err != nil {
				t.Fatalf("reconnect the listener's client: %v", err)
			}
			if err := l.deps.consumers.consumers.ForceReconnect(); err != nil {
				t.Fatalf("reconnect the session consumers' connection: %v", err)
			}
			testwait.Until(t, "the listener's client to run its reconnect hooks on its new connection", func() (string, bool) {
				events := l.deps.client.HookedConnectionEvents()
				return fmt.Sprintf("%d connection events covered, %d before the reconnect", events, hooked), events > hooked
			})
			testwait.Until(t, "the session consumers' connection to reconnect", func() (string, bool) {
				connections := sessionConsumersConnections(t, granted)
				return fmt.Sprintf("connections %v, %v before the reconnect", connections, connected),
					slices.ContainsFunc(connections, func(id uint64) bool { return !slices.Contains(connected, id) })
			})
			// Where the fixed mode gates the connection, this waits for a read of the marker on the
			// new connection, the reconnect hook's or its own.
			if err := l.deps.consumers.consumers.OpenMarker(ctx); err != nil {
				t.Errorf("the session consumers' connection after the reconnect: %v", err)
			}

			// The session's own listener, under a user that holds every call, relays it as main
			// relays a session.
			own := relayRigOver(t, newSessionConsumerRigOn(t, relayRigClient(t, adminURL), adminURL), adminURL, relayPauseFirst, relayPauseMax, nil)
			own.relays.receiptWait = math.MaxInt64
			own.relays.setOwned(true)
			claimed := prefix + "claimed"
			role := "beside-claim-" + strconv.FormatBool(noGrant)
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
				strings.NewReader(`{"session_id":"`+claimed+`","role":"`+role+`"}`)))
			if claim.Code != http.StatusOK {
				t.Fatalf("the role claim of %s through the listener beside envoy-dispatch: status %d: %s", claimed, claim.Code, claim.Body.String())
			}
			var refreshed session.SessionEntry
			testwait.Until(t, "the own listener's copy of "+claimed+" to hold the claim's refresh", func() (string, bool) {
				entry, err := own.harness.sessions.Get(claimed)
				refreshed = entry
				return fmt.Sprint(entry.MachineID, entry.UpdatedAt, err), err == nil && entry.UpdatedAt != registered.UpdatedAt
			})
			var row store.Interest
			testwait.Until(t, "the own listener's copy of "+claimed+"'s interest row to carry the claimed role", func() (string, bool) {
				cached, ok := own.harness.registry.CachedInterest(claimed)
				row = cached
				return fmt.Sprint(cached.MachineID, cached.Topics), ok && slices.Contains(cached.Topics, contracts.RoleTopicPrefix+role)
			})
			ownRelays, _, _ := own.relays.wanted(claimed)
			named := prefix + "named"
			l.register(t, named, besideDispatchMachine)
			l.deleteAtEnd(t, named)
			relaysNamed, _, _ := l.relays.wanted(named)

			standIn.silent.Store(true)
			sent, sentSeq := own.storeEvent(t, agent)
			verdict, _ := agentSubjectNeedsDelivery(*own.deps.delivery, claimed, sentSeq, false)
			awaitKeptHandoversIdle(t, l.deps.delivery, role)
			want := struct {
				machine                string
				verdict                durableVerdict
				ownRelays, relaysNamed bool
			}{registered.MachineID, durableHoldForConsumer, true, false}
			if !noGrant {
				want.machine, want.verdict, want.ownRelays, want.relaysNamed = besideDispatchMachine, durableAcknowledge, false, true
			}
			if refreshed.MachineID != want.machine || row.MachineID != want.machine || verdict != want.verdict || ownRelays != want.ownRelays || relaysNamed != want.relaysNamed {
				t.Errorf("the claim through the listener beside envoy-dispatch left the entry on %q and the interest row on %q; the session's own listener decides %d for a message the session has not acknowledged and relays the session %t; this listener relays %s %t; want %+v",
					refreshed.MachineID, row.MachineID, verdict, ownRelays, named, relaysNamed, want)
			}
			if noGrant {
				frames := standIn.collect(t, 1, 10*time.Second)
				requireFrames(t, frames, sent)
				if from := frames[0].listener(); from != own.relays.inbox {
					t.Errorf("the message after the claim came from the relay at %s, want the session's own listener's at %s", from, own.relays.inbox)
				}
				return
			}
			relayRead := "$JS.API.CONSUMER.INFO." + bus.Stream + ".s-" + claimed
			testwait.Until(t, "today's relay of "+claimed+" to send the read of its consumer", func() (string, bool) {
				return relayRead, strings.Contains(granted.Log()[logged:], relayRead)
			})
			refused := strings.Join(violations(granted.Log()[logged:]), "\n")
			for _, call := range []string{consumerList, markerRead, ".s-" + prefix + "reaped_", ".s-" + prefix + "unsubscribed_", relayRead, "$JS.API.STREAM.INFO.KV_" + bus.PrivateProjectsBucket} {
				if !strings.Contains(refused, call) {
					t.Errorf("control: the server refused today's listener beside envoy-dispatch no call naming %s:\n%s", call, refused)
				}
			}
		})
	}

	t.Run("a shared listener's grant", func(t *testing.T) {
		ctx := testwait.Context(t)
		logged := len(granted.Log())
		// Registered first, so it runs last, once every part this row starts has stopped.
		t.Cleanup(func() {
			if refused := violations(granted.Log()[logged:]); len(refused) != 0 {
				t.Errorf("the server refused the listener under the listener's grant %d calls; want none:\n%s", len(refused), strings.Join(refused, "\n"))
			}
		})
		admin := testnats.Connect(t, adminURL)
		wire := make(chan *natsgo.Msg, 1<<10)
		for _, subject := range []string{consumerList, markerRead} {
			if _, err := admin.ChanSubscribe(subject, wire); err != nil {
				t.Fatalf("subscribe the wire reading to %s: %v", subject, err)
			}
		}
		if err := admin.Flush(); err != nil {
			t.Fatalf("flush the wire reading's subscriptions: %v", err)
		}
		l := startGrantedListenerWithRoutes(t, adminURL, config.Service{MachineID: grantedListenerMachine, NATSURLs: []string{grantedListenerURL}}, time.Now)
		if holds, err := l.deps.consumers.holdsConsumerGrant(ctx); err != nil || !holds {
			t.Fatalf("the delivery under the listener's grant answered %t, %v; want the grant", holds, err)
		}
		sent := map[string]int{}
		testwait.Until(t, "the listener under the listener's grant to send the marker read on both its connections and the grant's probe", func() (string, bool) {
			for len(wire) > 0 {
				sent[(<-wire).Subject]++
			}
			return fmt.Sprint(sent), sent[markerRead] >= 2 && sent[consumerList] >= 1
		})
		const reaped = "ses_granted_reaped"
		l.reap(t, reaped, func() {
			if _, err := l.deps.consumers.consumers.Ensure(ctx, reaped, sessionConsumerFilter(reaped, nil), 0); err != nil {
				t.Fatalf("create the consumer of %s: %v", reaped, err)
			}
		})
		if info, err := l.deps.consumers.consumers.Info(ctx, reaped); !errors.Is(err, bus.ErrSessionConsumerNotFound) {
			t.Errorf("the consumer of %s after its reap under the listener's grant = %+v (%v), want it deleted", reaped, info, err)
		}
	})
}
