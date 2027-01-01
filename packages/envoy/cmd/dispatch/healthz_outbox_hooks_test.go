//go:build testhooks

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/outbox"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
)

func TestHealthzReportsWhetherThisProcessPublishesTheOutbox(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	envoybustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	database := storetest.Open(t)
	type process struct {
		outbox  *outbox.Outbox
		handler http.Handler
		stop    func()
	}
	start := func(database *store.Store, stoodBy func()) *process {
		t.Helper()
		client, err := envoybustest.Connect([]string{url}, envoybustest.WithLogger(envoybustest.Logger(t)))
		if err != nil {
			t.Fatalf("connect NATS: %v", err)
		}
		t.Cleanup(client.Close)
		pool, err := database.Pool.Outbox()
		if err != nil {
			t.Fatalf("open the outbox's pool: %v", err)
		}
		deps := outbox.Deps{
			Store: &store.Store{Pool: pool}, Publisher: client, Broker: events.NewBroker(), Listen: database.Pool.Listener,
		}
		deps.StoodBy = stoodBy
		publisher := outbox.New(deps)
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { publisher.Run(ctx); close(done) }()
		stop := func() { cancel(); <-done }
		t.Cleanup(stop)
		return &process{outbox: publisher, handler: dispatchHandler(http.NewServeMux(), metrics.New(), database, nil, clock.DeadlineAt(testwait.GiveUpAt(t)), natsHealth{client: client, presence: newStreamPresence(streamUnknown, nil)}, publisher, nil, "", nil, issuers{}, nil), stop: stop}
	}
	probe := func(p *process) bool {
		t.Helper()
		response := httptest.NewRecorder()
		p.handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/healthz", nil))
		var health map[string]any
		if err := json.NewDecoder(response.Body).Decode(&health); err != nil {
			t.Fatalf("decode health response: %v", err)
		}
		if response.Code != http.StatusOK || health["ok"] != true {
			t.Fatalf("healthz = %d %#v, want 200 and ok whether or not this process publishes", response.Code, health)
		}
		publishing, isBool := health["outbox_publisher"].(bool)
		if !isBool {
			t.Fatalf("healthz outbox_publisher = %#v, want a boolean", health["outbox_publisher"])
		}
		return publishing
	}

	first := start(database, nil)
	testwait.Until(t, "healthz to report the only outbox publishing", func() (bool, bool) {
		publishing := probe(first)
		return publishing, publishing
	})

	stoodBy := make(chan struct{})
	second := start(storetest.SecondProcess(t, database), sync.OnceFunc(func() { close(stoodBy) }))
	testwait.Receive(t, "the second outbox to try the publisher hold and find it held", stoodBy)
	if probe(second) || !probe(first) {
		t.Fatalf("outbox_publisher: first %t, second %t, want only the first, which holds the publisher hold", probe(first), probe(second))
	}

	first.stop()
	if probe(first) {
		t.Fatal("healthz reported a stopped outbox publishing")
	}
	testwait.Until(t, "healthz to report the standby publishing once the holder stops", func() (bool, bool) {
		publishing := probe(second)
		return publishing, publishing
	})
}
