//go:build testhooks

package main

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type routeBounds struct {
	*clocktest.Fake
	mu   sync.Mutex
	arms []routeBound
}

type routeBound struct {
	armed, due time.Time
}

func (c *routeBounds) record(due time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.arms = append(c.arms, routeBound{armed: c.Fake.Now(), due: due})
}

func (c *routeBounds) WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	c.record(c.Fake.Now().Add(d))
	return c.Fake.WithTimeout(ctx, d)
}

func (c *routeBounds) WithTimeoutCause(ctx context.Context, d time.Duration, cause error) (context.Context, context.CancelFunc) {
	c.record(c.Fake.Now().Add(d))
	return c.Fake.WithTimeoutCause(ctx, d, cause)
}

func (c *routeBounds) WithDeadline(ctx context.Context, at time.Time) (context.Context, context.CancelFunc) {
	c.record(at)
	return c.Fake.WithDeadline(ctx, at)
}

func (c *routeBounds) WithDeadlineCause(ctx context.Context, at time.Time, cause error) (context.Context, context.CancelFunc) {
	c.record(at)
	return c.Fake.WithDeadlineCause(ctx, at, cause)
}

type knownLeaderReads struct {
	natsgo.KeyValue
	mu     sync.Mutex
	leader bus.KeyValue
	key    string
	reads  int
	at     func(ctx context.Context, n int) error
	after  func(n int, err error)
}

var errKnownLeaderUnopened = errors.New("the row's handle of the known-session bucket's leader is not open yet")

func (k *knownLeaderReads) open(t *testing.T, url string) *natsgo.Conn {
	t.Helper()
	conn := testnats.Connect(t, url)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open the row's JetStream: %v", err)
	}
	leader, err := bus.OpenKeyValue(testwait.Context(t), conn, js, bus.KnownSessionBucket)
	if err != nil {
		t.Fatalf("open the known-session bucket's leader handle: %v", err)
	}
	k.mu.Lock()
	k.leader = leader
	k.mu.Unlock()
	return conn
}

func (k *knownLeaderReads) NewestFromLeader(ctx context.Context, key string) (natsgo.KeyValueEntry, error) {
	k.mu.Lock()
	leader, at, after := k.leader, k.at, k.after
	n := 0
	if at != nil && key == k.key {
		k.reads++
		n = k.reads
	}
	k.mu.Unlock()
	if !leader.Opened() {
		return nil, errKnownLeaderUnopened
	}
	if n == 0 {
		return leader.NewestFromLeader(ctx, key)
	}
	var entry natsgo.KeyValueEntry
	err := at(ctx, n)
	if err == nil {
		entry, err = leader.NewestFromLeader(ctx, key)
	}
	if after != nil {
		after(n, err)
	}
	return entry, err
}
