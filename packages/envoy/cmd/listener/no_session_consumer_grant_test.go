package main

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
	"github.com/sjawhar/envoy/natslayout"
)

var storeWords = natslayout.StoreAccountWords()

func grantedHub(t *testing.T) (server *testnats.Server, adminURL, dispatchURL, listenerURL string) {
	t.Helper()
	listener := natsgrant.Listener(grantedListenerMachine, storeWords)
	listener.Publish = append(listener.Publish, natsgrant.PrivateProjectsRead()...)
	config := fmt.Sprintf(`jetstream {}
authorization {
  users = [
    { user: admin, password: admin, permissions: { publish: { allow: [">"] }, subscribe: { allow: [">"] } } },
    { user: dispatch, password: dispatch, permissions: %s },
    { user: listener, password: listener, permissions: %s }
  ]
}
`, grantPermissions(natsgrant.Dispatch(besideDispatchMachine, storeWords)), grantPermissions(listener))
	server, uri := testnats.StartConfig(t, config, []string{"-js"}, false)
	return server, asUser(t, uri, "admin"), asUser(t, uri, "dispatch"), asUser(t, uri, "listener")
}

const (
	besideDispatchMachine  = "dispatch"
	grantedListenerMachine = "granted-hub"
	unrelayedMachine       = "elsewhere"
)

func violations(log string) []string {
	var refused []string
	for line := range strings.SplitSeq(log, "\n") {
		if strings.Contains(line, "Violation") {
			refused = append(refused, line)
		}
	}
	return refused
}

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
	if err := startConsumerNaming(cfg, delivery.consumers, nil, client, metrics.New(), logger, converted); err != nil {
		t.Fatalf("the consumer naming start of %s: %v", cfg.MachineID, err)
	}
	return client, delivery
}

type grantedListener struct {
	deps      *listenerDeps
	mux       *http.ServeMux
	relays    *sessionRelays
	reaper    *session.SessionRegistry
	reapClock *stateClock
}

func startGrantedListenerWithRoutes(t *testing.T, adminURL string, cfg config.Service, now func() time.Time) *grantedListener {
	t.Helper()
	admin := relayRigClient(t, adminURL)
	harness := newListenerDeliveryHarnessAt(t, admin, time.Now, nil)
	logger := harness.config.logger
	client, delivery := startGrantedListener(t, cfg, logger)
	delivery.now = now
	private := privateProjectsFor(cfg, client, logger, func(string) (string, bool) { return "", false })
	if private != nil {
		private.now = now
		private.refresh(testwait.Context(t))
	}
	handler := harness.config
	handler.client, handler.machineID = client, cfg.MachineID
	handler.consumerGrant = answeredBy(delivery.holdsConsumerGrant)
	handler.consumerGrant.setRefused(delivery.grantRefused)
	handler = wireTestRoleForwarder(t, handler)
	deps := holdRouteBounds(&listenerDeps{client: client, registry: harness.registry, sessions: harness.sessions, consumers: delivery, delivery: &handler, privateProjects: private, dispatchPrincipal: listenerListedSubject})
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

func (l *grantedListener) deleteAtEnd(t *testing.T, sessionID string) {
	t.Cleanup(func() {
		if err := l.deps.sessions.Delete(context.Background(), sessionID); err != nil {
			t.Errorf("delete the record of %s: %v", sessionID, err)
		}
	})
}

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
				t.Cleanup(func() {
					if refused := violations(granted.Log()[logged:]); len(refused) != 0 {
						t.Errorf("the server refused the listener beside envoy-dispatch %d calls; want none:\n%s", len(refused), strings.Join(refused, "\n"))
					}
				})
			}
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
				name          string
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
					if _, err := l.deps.registry.Upsert(store.Interest{SessionID: sessionID, MachineID: unrelayedMachine}, nil); err != nil {
						t.Fatalf("store the emptied interest row of %s: %v", sessionID, err)
					}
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
			if err := l.deps.consumers.consumers.OpenMarker(ctx); err != nil {
				t.Errorf("the session consumers' connection after the reconnect: %v", err)
			}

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
			issuer := newClusterIssuer(t)
			logger := l.deps.delivery.logger
			dispatch := apiAuth(listenerAPIAuth{verifier: issuer.verifier, logger: logger}, l.mux)
			call := func(handler http.Handler, authorization, method, path, body string) *httptest.ResponseRecorder {
				t.Helper()
				request := httptest.NewRequest(method, path, strings.NewReader(body))
				request.Host = "127.0.0.1:9020"
				request.Header.Set("Content-Type", "application/json")
				if authorization != "" {
					request.Header.Set("Authorization", authorization)
				}
				recorder := httptest.NewRecorder()
				handler.ServeHTTP(recorder, request)
				return recorder
			}
			if noGrant {
				for _, caller := range []struct {
					name, authorization string
					handler             http.Handler
				}{
					{"the shared bearer", "Bearer " + privShared, apiAuth(listenerAPIAuth{token: privShared, logger: logger}, l.mux)},
					{"an identity token", "Bearer " + issuer.token(t, listenerTestSubject), dispatch},
					{"no token", "", apiAuth(listenerAPIAuth{logger: logger}, l.mux)},
				} {
					for _, path := range []string{
						"/v1/sessions", "/v1/interests/",
						"/v1/registry/" + claimed, "/v1/interests/" + claimed,
						"/v1/roles/" + role, "/v1/roles/" + privRole,
					} {
						requireStatus(t, call(caller.handler, caller.authorization, http.MethodGet, path, ""), http.StatusForbidden, caller.name+": GET "+path)
					}
					for _, refusedRole := range []string{role, privRole} {
						requireStatus(t, call(caller.handler, caller.authorization, http.MethodPost, "/v1/roles/set",
							fmt.Sprintf(`{"session_id":%q,"role":%q}`, claimed, refusedRole)), http.StatusForbidden, caller.name+": claim "+refusedRole)
						requireStatus(t, call(caller.handler, caller.authorization, http.MethodPost, publishRoute,
							fmt.Sprintf(`{"topic":%q,"message":"withheld","source":"agent","source_session":%q}`, contracts.RoleTopicPrefix+refusedRole, claimed)), http.StatusForbidden, caller.name+": publish to "+refusedRole)
					}
					requireStatus(t, call(caller.handler, caller.authorization, http.MethodPost, sendRoute,
						fmt.Sprintf(`{"target_session":%q,"source_session":%q,"message":"withheld"}`, claimed, claimed)), http.StatusForbidden, caller.name+": send")
				}
				for _, refusedRole := range []string{role, privRole} {
					if held, err := own.harness.registry.RoleClaim(ctx, refusedRole); err != nil || held.HolderSessionID != "" {
						t.Errorf("the refused claims left %s held by %q (%v), want no holder", refusedRole, held.HolderSessionID, err)
					}
				}
				if last, err := own.harness.client.JS().GetLastMsg(bus.Stream, agent); err != nil || last.Sequence != firstSeq {
					t.Errorf("the refused sends left the last message on %s at %+v (%v), want sequence %d", agent, last, err, firstSeq)
				}
				requireStatus(t, call(dispatch, "Bearer "+issuer.token(t, listenerListedSubject), http.MethodGet, "/v1/sessions", ""), http.StatusOK, "Dispatch's session list")
			}
			claim := call(dispatch, "Bearer "+issuer.token(t, listenerListedSubject), http.MethodPost, "/v1/roles/set",
				fmt.Sprintf(`{"session_id":%q,"role":%q}`, claimed, role))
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
		testwait.Until(t, "the listener under the listener's grant to send the marker read and the grant's probe", func() (string, bool) {
			for len(wire) > 0 {
				sent[(<-wire).Subject]++
			}
			return fmt.Sprint(sent), sent[markerRead] > 0 && sent[consumerList] > 0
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

	for _, walker := range []struct {
		name  string
		walks bool
		cfg   config.Service
	}{
		{"beside envoy-dispatch", false, config.Service{MachineID: besideDispatchMachine, NATSURLs: []string{besideURL}, NoSessionConsumerGrant: true}},
		{"under a shared listener's grant", true, config.Service{MachineID: grantedListenerMachine, NATSURLs: []string{grantedListenerURL}}},
	} {
		t.Run("a pass of the expiry walk "+walker.name, func(t *testing.T) {
			const old = 49 * time.Hour
			ctx := testwait.Context(t)
			own := relayRigOver(t, newSessionConsumerRigOn(t, relayRigClient(t, adminURL), adminURL), adminURL, relayPauseFirst, relayPauseMax, nil)
			known := openKnownSessionsOn(t, own.harness.client.Conn, time.Now)
			own.deps.known, own.deps.delivery.known, own.relays.cfg.known = known, known, known
			own.relays.setOwned(true)
			stopped := fmt.Sprintf("ses_walked_%t", walker.walks)
			startSessionStandIn(t, adminURL, stopped, answerDone)
			own.subscribe(t, consumerRegistration(stopped, "epoch-1"))
			_, read := own.storeEvent(t, contracts.LegacyAgentSubject(stopped))
			awaitAcked(t, own.consumers, stopped, read)
			awaitSessionConsumerStored(t, own.harness.client.Conn, stopped)
			own.deregister(t, stopped, "")
			own.awaitNoConsumer(t, stopped)
			if err := known.UpdateExpiry(ctx, stopped, func(record *session.KnownSession, _ uint64) error {
				if record.Expiry != nil {
					record.Expiry.Settled = nil
				}
				return nil
			}); err != nil {
				t.Fatalf("take the settled position off the record of %s: %v", stopped, err)
			}

			server := testnats.StartUnansweredRelayOn(t, walker.cfg.NATSURLs[0], "expiry.unused")
			cfg := walker.cfg
			cfg.NATSURLs = []string{server.URL()}
			l := startGrantedListenerWithRoutes(t, adminURL, cfg, time.Now)
			l.relays.cfg.known = openKnownSessionsOn(t, l.deps.client.Conn, time.Now)
			logged, from := len(granted.Log()), time.Now()
			server.ShiftTimes(func(at time.Time) time.Time {
				if at.Before(from) {
					return at
				}
				return at.Add(old)
			})
			if err := l.relays.walkExpiry(ctx, from.Add(old)); err != nil {
				t.Errorf("the pass of the expiry walk: %v", err)
			}

			if refused := violations(granted.Log()[logged:]); len(refused) != 0 {
				t.Errorf("the server refused the pass %d calls; want none:\n%s", len(refused), strings.Join(refused, "\n"))
			}
			place, _, placed, err := known.ReadExpiryWalk(ctx)
			if err != nil || placed != walker.walks || walker.walks && place.Through < read {
				t.Errorf("after the pass the walk stands at %+v (saved %t, %v), want it saved %t, and then at the message at %d or later", place, placed, err, walker.walks, read)
			}
			record, found, err := known.Read(ctx, stopped)
			if err != nil || !found || record.Expiry != nil && len(record.Expiry.Owed) != 0 {
				t.Errorf("after the pass the record of %s holds %+v (found %t, %v), want it owed nothing", stopped, record.Expiry, found, err)
			}
			if err := own.harness.client.JS().PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Sequence: read + 1}); err != nil {
				t.Fatalf("remove the messages through %d from the stream: %v", read, err)
			}
			back := own.subscribe(t, consumerRegistration(stopped, "epoch-2"))
			if back.Delivery == nil || back.Delivery.Gap == nil || *back.Delivery.Gap {
				t.Errorf("the session that read all its mail comes back and is answered %s, want no gap", back.raw)
			}
		})
	}
}

func TestTheListenerBesideDispatchStopsNoAgentForTheSharedKey(t *testing.T) {
	t.Parallel()
	_, adminURL, besideURL, _ := grantedHub(t)
	beside := startGrantedListenerWithRoutes(t, adminURL, config.Service{MachineID: besideDispatchMachine, NATSURLs: []string{besideURL}, NoSessionConsumerGrant: true}, time.Now)
	rig := newPrivateRigWith(t, privateRigOptions{url: adminURL})
	rig.relays.setOwned(false)
	const agent, topic = "ses_beside_stopped", "notifications.team.beside"
	owner := rig.personToken(agent, "PRIV")
	requireStatus(t, rig.subscribe(t, owner, agent, privTopic, topic), http.StatusOK, "register the agent at the listener with the list")
	requireStatus(t, rig.claimAs(t, owner, agent, privRole), http.StatusOK, "claim the agent's role")
	rig.makePrivate(t, "PRIV")
	waiting, _ := rig.storeEvent(t, "notifications.dispatch.issue.PRIV.PRIV-7.comment.created")

	type held struct {
		registered bool
		holder     string
		topics     []string
	}
	stored := func() held {
		t.Helper()
		ctx := testwait.Context(t)
		_, registered, err := rig.deps.sessions.StoredByWriter(ctx, agent)
		if err != nil {
			t.Fatalf("read the agent's registration: %v", err)
		}
		row, _, err := rig.deps.registry.FromLeader(ctx, agent)
		if err != nil && !errors.Is(err, natsgo.ErrKeyNotFound) {
			t.Fatalf("read the agent's topics: %v", err)
		}
		return held{registered, rig.holder(t, privRole), row.Topics}
	}
	logger := beside.deps.delivery.logger
	call := func(auth listenerAPIAuth, authorization, method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		auth.logger = logger
		request := httptest.NewRequest(method, path, strings.NewReader(body))
		request.Host = "127.0.0.1:9020"
		request.Header.Set("Content-Type", "application/json")
		if authorization != "" {
			request.Header.Set("Authorization", authorization)
		}
		recorder := httptest.NewRecorder()
		apiAuth(auth, beside.mux).ServeHTTP(recorder, request)
		return recorder
	}
	type operation struct{ name, method, path, body string }
	unsubscribe := func(topics string) string {
		return fmt.Sprintf(`{"session_id":%q,"topics":%s}`, agent, topics)
	}
	one := operation{"unsubscribe from one topic", http.MethodPost, "/v1/interests/unsubscribe", unsubscribe(`["` + topic + `"]`)}
	every := operation{"unsubscribe with an empty list", http.MethodPost, "/v1/interests/unsubscribe", unsubscribe(`[]`)}
	stop := operation{"stop", http.MethodDelete, "/v1/sessions/" + agent, ""}
	conditional := operation{"stop one client instance", http.MethodDelete, "/v1/sessions/" + agent + "?client_instance_id=beside", ""}

	before := stored()
	if !before.registered || before.holder != agent || !slices.Contains(before.topics, topic) || !slices.Contains(before.topics, privTopic) {
		t.Fatalf("precondition: the agent holds %+v, want its registration, role and topics", before)
	}
	identity := listenerAPIAuth{verifier: rig.issuer.verifier}
	refused := func(state string, before held, operations ...operation) {
		t.Helper()
		for _, caller := range []struct {
			name, authorization string
			auth                listenerAPIAuth
		}{
			{"the shared bearer", "Bearer " + privShared, listenerAPIAuth{token: privShared}},
			{"an identity token", "Bearer " + rig.issuer.token(t, listenerTestSubject), identity},
			{"no token", "", listenerAPIAuth{}},
		} {
			for _, asked := range operations {
				answer := call(caller.auth, caller.authorization, asked.method, asked.path, asked.body)
				if after := stored(); after.registered != before.registered || after.holder != before.holder || !slices.Equal(after.topics, before.topics) {
					t.Fatalf("%s: %s of the %s agent was answered %d and left it %+v, want %+v", caller.name, asked.name, state, answer.Code, after, before)
				}
				requireStatus(t, answer, http.StatusForbidden, caller.name+": "+asked.name+" of the "+state+" agent")
			}
		}
	}
	refused("running", before, one, every, stop, conditional)
	requireStatus(t, rig.call(t, http.MethodDelete, owner, "/v1/sessions/"+agent, ""), http.StatusOK, "stop the agent at the listener with the list")
	stopped := stored()
	if stopped.registered || !slices.Contains(stopped.topics, topic) || !slices.Contains(stopped.topics, privTopic) {
		t.Fatalf("precondition: the stopped agent holds %+v, want its topics and no registration", stopped)
	}
	refused("stopped", stopped, one, every)

	standIn := startSessionStandIn(t, adminURL, agent, answerDone)
	rig.relays.setOwned(true)
	requireStatus(t, rig.subscribe(t, owner, agent), http.StatusOK, "register the agent again, naming no topic and no role")
	requireFrames(t, standIn.receive(t, 1), waiting)

	dispatch := "Bearer " + rig.issuer.token(t, listenerListedSubject)
	requireStatus(t, call(identity, dispatch, one.method, one.path, one.body), http.StatusOK, "Dispatch: "+one.name)
	if after := stored(); slices.Contains(after.topics, topic) || !slices.Contains(after.topics, privTopic) {
		t.Errorf("Dispatch's removal of %s left the topics %v", topic, after.topics)
	}
	requireStatus(t, call(identity, dispatch, every.method, every.path, every.body), http.StatusOK, "Dispatch: "+every.name)
	if after := stored(); len(after.topics) != 0 {
		t.Errorf("Dispatch's removal of every topic left %v", after.topics)
	}
	requireStatus(t, call(identity, dispatch, stop.method, stop.path, stop.body), http.StatusOK, "Dispatch: "+stop.name)
	if stored().registered {
		t.Error("Dispatch's stop left the agent registered")
	}
}
