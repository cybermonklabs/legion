package main

import (
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatscallout"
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
		name, entry string
		dial        func(hub *testnatscallout.EndingLogins, cfg config.Service, edge *edgeGrant, start *natsStart) (dialled, error)
	}{
		{"the stream's client", shared, func(_ *testnatscallout.EndingLogins, cfg config.Service, _ *edgeGrant, start *natsStart) (dialled, error) {
			return ofClient(connectListenerBus(cfg, nil, listenerTryInstance, start))
		}},
		{"the session consumers", shared, func(hub *testnatscallout.EndingLogins, cfg config.Service, _ *edgeGrant, start *natsStart) (dialled, error) {
			delivery, err := startSessionDelivery(cfg, bus.SessionConsumerInactiveThreshold, nil, logger, nil, start)
			if err != nil {
				return dialled{}, err
			}
			return dialled{func() bool { return hub.Holds("envoy-session-consumers") }, delivery.close}, nil
		}},
		{"the role lane", shared, func(_ *testnatscallout.EndingLogins, cfg config.Service, _ *edgeGrant, start *natsStart) (dialled, error) {
			lane, err := startRoleLane(cfg, nil, func(*nats.Msg) {}, nil, metrics.New(), logger, start)
			if err != nil {
				return dialled{}, err
			}
			return dialled{lane.client.Connected, func() { lane.stopWatch(); lane.client.Close() }}, nil
		}},
		{"an edge's client", edgeOnly, func(_ *testnatscallout.EndingLogins, cfg config.Service, edge *edgeGrant, start *natsStart) (dialled, error) {
			return ofClient(connectListenerBus(cfg, edge, listenerTryInstance, start))
		}},
		{"an edge's session sockets", edgeOnly, func(_ *testnatscallout.EndingLogins, cfg config.Service, edge *edgeGrant, start *natsStart) (dialled, error) {
			return ofClient(connectRelaySockets(cfg, edge, start.extra))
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
			hub.RequireBackAfterTwoCuts(t, connection.connected)
		})
	}
}

func TestAListenerWhoseSeedIsRefusedTwiceComesBackByItself(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	_, other := testnats.User(t)
	admitting := func(users ...string) string {
		return fmt.Sprintf("jetstream {}\nauthorization {\n  users = [ %s ]\n}\n", strings.Join(users, ", "))
	}
	server, uri := testnats.StartNkeyAuthorizedServer(t, public)
	start := newNATSStart(listenerCredentialWait)
	start.extra = plainWaitOfAnHour(testnats.SeedOnly(seed))
	client, err := connectListenerBus(config.Service{NATSURLs: []string{uri}, NATSReplicas: 1}, nil, listenerTryInstance, start)
	if err != nil {
		t.Fatalf("start the listener's client with a seed: %v", err)
	}
	t.Cleanup(client.Close)
	first := client.Connection()

	server.Restart(t, admitting(nkeyUser(other)))
	testwait.Until(t, "the connection whose seed the server refuses twice to close for good", func() (nats.Status, bool) {
		return first.Status(), first.IsClosed()
	})
	server.Restart(t, admitting(nkeyUser(public), nkeyUser(other)))
	testwait.Eventually(t, "the listener's client to be connected again once the server admits its seed", client.Connected)
}
