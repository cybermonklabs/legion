package main

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
)

type rowReads struct {
	natsgo.KeyValue
	inner  bus.KeyValue
	mu     sync.Mutex
	key    string
	before func(ctx context.Context)
	fail   error
	after  func()
	stale  map[string]natsgo.KeyValueEntry
	leader atomic.Int32
	copied atomic.Int32
}

func (r *rowReads) wrap(kv bus.KeyValue) bus.KeyValue {
	r.KeyValue = kv.Legacy()
	r.inner = kv
	return bus.NewKeyValue(r, kv.WatchHandle(), kv.Streams())
}

func (r *rowReads) arm(key string, before func(ctx context.Context), fail error, after func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.key, r.before, r.fail, r.after = key, before, fail, after
}

func (r *rowReads) answerStale(t *testing.T, key string) {
	t.Helper()
	entry, err := r.KeyValue.Get(key)
	if err != nil {
		t.Fatalf("setup: read %s's row: %v", key, err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stale == nil {
		r.stale = map[string]natsgo.KeyValueEntry{}
	}
	r.stale[key] = entry
}

func (r *rowReads) NewestFromLeader(ctx context.Context, key string) (natsgo.KeyValueEntry, error) {
	r.mu.Lock()
	armed := r.key != "" && key == r.key
	before, fail, after := r.before, r.fail, r.after
	if armed {
		r.key = ""
	}
	r.mu.Unlock()
	if !armed {
		return r.inner.NewestFromLeader(ctx, key)
	}
	r.leader.Add(1)
	if before != nil {
		before(ctx)
	}
	if fail != nil {
		return nil, fail
	}
	entry, err := r.inner.NewestFromLeader(ctx, key)
	if after != nil {
		after()
	}
	return entry, err
}

func (r *rowReads) Get(key string) (natsgo.KeyValueEntry, error) {
	r.mu.Lock()
	stale, ok := r.stale[key]
	r.mu.Unlock()
	if ok {
		r.copied.Add(1)
		return stale, nil
	}
	return r.KeyValue.Get(key)
}
