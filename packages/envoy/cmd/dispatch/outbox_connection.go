//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natsgrant"
)

const outboxInboxCheckEvery = 2 * time.Second

var errOutboxInboxRefused = errors.New("the NATS server refuses the outbox connection's subscription under its inbox prefix, which Dispatch's grant does not hold")

type outboxConnection struct {
	*bus.Client
	probe   string
	refused atomic.Bool
	mu      sync.Mutex
	changed chan struct{}
}

func dialOutbox(urls []string, lookup func(string) (string, bool), machineID string, extra ...bus.ConnectOption) (*outboxConnection, error) {
	inbox := natsgrant.DispatchOutboxInbox(machineID)
	options := append(serverClient(bus.WithEnvironment(lookup), bus.WithName("dispatch-outbox"), bus.WithInboxPrefix(inbox)), extra...)
	client, err := bus.Connect(urls, options...)
	if err != nil {
		return nil, err
	}
	c := &outboxConnection{Client: client, probe: inbox + ".ready", changed: make(chan struct{})}
	c.refused.Store(true)
	if _, err := client.SubscribeCore(c.probe, func(*nats.Msg) {}); err != nil {
		client.Close()
		return nil, fmt.Errorf("subscribe %s: %w", c.probe, err)
	}
	return c, nil
}

func (c *outboxConnection) Connected() bool {
	return c.Client.Connected() && c.CoreSubOK()
}

func (c *outboxConnection) ConnectionChanged() <-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.changed
}

func (c *outboxConnection) wake() {
	c.mu.Lock()
	defer c.mu.Unlock()
	close(c.changed)
	c.changed = make(chan struct{})
}

func (c *outboxConnection) refusal() error {
	if c == nil || !c.refused.Load() {
		return nil
	}
	return fmt.Errorf("%w: %s", errOutboxInboxRefused, c.probe)
}

func (c *outboxConnection) watch(ctx context.Context, clk clock.Clock) {
	ticks := clock.NewTicker(clk, outboxInboxCheckEvery, false)
	defer ticks.Stop()
	ready := c.observe()
	for {
		connection := c.Client.ConnectionChanged()
		woke := false
		select {
		case <-ctx.Done():
			return
		case <-connection:
			woke = true
		case <-ticks.C():
			ticks.Took()
			ticks.Next()
			c.sendRefusedAgain()
		}
		if now := c.observe(); woke || now != ready {
			ready = now
			c.wake()
		}
	}
}

func (c *outboxConnection) observe() bool {
	c.refused.Store(c.CoreSubRefused())
	return c.Connected()
}

func (c *outboxConnection) sendRefusedAgain() {
	if c.CoreSubOK() {
		return
	}
	if err := c.ResendRefusedCore(); err != nil {
		slog.Warn("dispatch: send the outbox connection's refused subscription again", "subject", c.probe, "error", err)
		return
	}
	if !c.CoreSubOK() {
		return
	}
	if conn := c.ConnectedConn(); conn != nil {
		if err := conn.ForceReconnect(); err != nil {
			slog.Warn("dispatch: reconnect the outbox connection once its grant admits its inbox", "error", err)
		}
	}
}
