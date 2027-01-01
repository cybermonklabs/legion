package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/config"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/testnatscallout"
)

func plainWaitOfAnHour(environment func(string) (string, bool)) []bus.ConnectOption {
	return append(listenerDialOptions(), bus.WithEnvironment(environment), bus.WithReconnectWait(time.Hour))
}

func TestAListenersConnectionIsBackAtOnceAfterItsLoginEnds(t *testing.T) {
	t.Parallel()
	const shared, edgeOnly = "listener/example-hub/*", "edge-listener/" + edgeStartMachine + "/" + edgeProject
	logger := logging.NewWithWriter("test", io.Discard)
	type dialled struct {
		connected func() bool
		close     func()
	}
	ofClient := func(client *bus.Client, err error) (dialled, error) {
		if err != nil {
			return dialled{}, err
		}
		return dialled{client.Connected, client.Close}, nil
	}
	for _, row := range []struct {
		name, entry, connection string
		dial                    func(hub *testnatscallout.EndingLogins, cfg config.Service, edge *edgeGrant, start *natsStart) (dialled, error)
	}{
		{"the stream's client", shared, listenerConnectionName(listenerTryInstance, noSettings), func(_ *testnatscallout.EndingLogins, cfg config.Service, _ *edgeGrant, start *natsStart) (dialled, error) {
			return ofClient(connectListenerBus(cfg, nil, listenerTryInstance, start))
		}},
		{"the session consumers", shared, "envoy-session-consumers", func(hub *testnatscallout.EndingLogins, cfg config.Service, _ *edgeGrant, start *natsStart) (dialled, error) {
			delivery, err := startSessionDelivery(cfg, bus.SessionConsumerInactiveThreshold, nil, logger, nil, start)
			if err != nil {
				return dialled{}, err
			}
			return dialled{func() bool { return hub.Holds("envoy-session-consumers") }, delivery.close}, nil
		}},
		{"the role lane", shared, "envoy-role-lane", func(_ *testnatscallout.EndingLogins, cfg config.Service, _ *edgeGrant, start *natsStart) (dialled, error) {
			lane := startRoleLane(cfg, nil, func(*nats.Msg) {}, nil, metrics.New(), logger, start)
			return dialled{lane.client.Connected, func() { lane.stopWatch(); lane.client.Close() }}, nil
		}},
		{"the delivery lease", shared, "envoy-listener-lease pod-a", func(hub *testnatscallout.EndingLogins, cfg config.Service, _ *edgeGrant, _ *natsStart) (dialled, error) {
			conn, err := dialLease(t.Context(), cfg.NATSURLs, "pod-a", hub.Environment, bus.WithReconnectWait(time.Hour))
			if err != nil {
				return dialled{}, err
			}
			return dialled{conn.IsConnected, conn.Close}, nil
		}},
		{"an edge's client", edgeOnly, listenerConnectionName(listenerTryInstance, noSettings), func(_ *testnatscallout.EndingLogins, cfg config.Service, edge *edgeGrant, start *natsStart) (dialled, error) {
			return ofClient(connectListenerBus(cfg, edge, listenerTryInstance, start))
		}},
		{"an edge's session sockets", edgeOnly, "envoy-relay-sockets", func(_ *testnatscallout.EndingLogins, cfg config.Service, edge *edgeGrant, start *natsStart) (dialled, error) {
			return ofClient(connectRelaySockets(cfg, edge, start))
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			hub := testnatscallout.StartEndingLogins(t, row.entry)
			cfg, edge := edgeStartRun(t, hub.URL())
			if row.entry == edgeOnly {
				testnats.CreateStreamOn(t, hub.Admin(t), nats.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage})
			}
			connection := testwait.Until(t, "a start that its first login outlasts", func() (dialled, bool) {
				start := newNATSStart(listenerCredentialWait)
				start.extra = plainWaitOfAnHour(hub.Environment)
				connection, err := row.dial(hub, cfg, edge, start)
				if err != nil {
					t.Logf("start again: %v", err)
				}
				return connection, err == nil
			})
			t.Cleanup(connection.close)
			hub.RequireBackAfterTwoCuts(t, row.connection, connection.connected)
		})
	}
}

func admittingUsers(users ...string) string {
	return fmt.Sprintf("jetstream {}\nauthorization {\n  users = [ %s ]\n}\n", strings.Join(users, ", "))
}

func TestAListenerWhoseSeedIsRefusedTwiceStillTakesBrokerTokens(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	_, other := testnats.User(t)
	server, uri := testnats.StartNkeyAuthorizedServer(t, public)
	start := newNATSStart(listenerCredentialWait)
	logs := &logtest.Buffer{}
	start.extra = append(plainWaitOfAnHour(testnats.SeedOnly(seed)), bus.WithLogger(logging.NewWithWriter("test", logs).Slog()))
	client, err := connectListenerBus(config.Service{NATSURLs: []string{uri}, NATSReplicas: 1}, nil, listenerTryInstance, start)
	if err != nil {
		t.Fatalf("start the listener's client with a seed: %v", err)
	}
	t.Cleanup(client.Close)
	first := client.Connection()

	tokens, broker := stubBrokerTokens(t, client)
	caller := ciphertokentest.NewCaller(t)
	const token = "access-token"
	broker.Says(token, sessionAnswer("ses_refused_seed", "ada@example.com", caller.JKT()))
	handler := apiAuth(listenerAPIAuth{brokers: tokens, logger: logging.NewWithWriter("test", io.Discard)},
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	requireTaken := func(when string) {
		t.Helper()
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, brokerTokenRequest(t, caller, http.MethodGet, "/v1/sessions", token, ""))
		if recorder.Code != http.StatusNoContent {
			t.Fatalf("%s a request with a broker token answered %d %s, want 204", when, recorder.Code, recorder.Body)
		}
	}
	requireTaken("before the refusals")

	before := strings.Count(logs.String(), nats.ErrAuthorization.Error())
	server.Restart(t, admittingUsers(nkeyUser(other)))
	testwait.Until(t, "the listener's client to hear the server refuse its seed twice", func() (int, bool) {
		refusals := strings.Count(logs.String(), nats.ErrAuthorization.Error()) - before
		return refusals, refusals >= 2
	})
	server.Restart(t, admittingUsers(nkeyUser(public), nkeyUser(other)))
	testwait.Eventually(t, "the listener's client to be connected again once the server admits its seed", client.Connected)
	if client.Connection() != first {
		t.Error("the listener's client left the connection of its start, which its store of used broker tokens holds")
	}
	requireTaken("after two refusals of its seed")
}

func TestRaiseHolderEpochsLosesItsConnectionOnceItsSeedIsRefusedTwice(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	_, other := testnats.User(t)
	server, uri := testnats.StartNkeyAuthorizedServer(t, public)
	options, err := raiseHolderEpochsDialOptions(config.Service{})
	if err != nil {
		t.Fatalf("read the command's dial options: %v", err)
	}
	client, err := bus.Connect([]string{uri}, append(options, bus.WithEnvironment(testnats.SeedOnly(seed)))...)
	if err != nil {
		t.Fatalf("connect the command with a seed: %v", err)
	}
	t.Cleanup(client.Close)
	first := client.Connection()

	server.Restart(t, admittingUsers(nkeyUser(other)))
	testwait.Until(t, "the command's connection to close, which ends the command, after the server refuses its seed twice", func() (nats.Status, bool) {
		return first.Status(), first.IsClosed()
	})
}
