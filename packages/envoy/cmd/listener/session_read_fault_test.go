package main

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
)

type sessionReadFault struct {
	natsgo.KeyValue
	leader bus.KeyValue
	fault  func(key string) error
}

func (kv sessionReadFault) Get(key string) (natsgo.KeyValueEntry, error) {
	if err := kv.fault(key); err != nil {
		return nil, err
	}
	return kv.KeyValue.Get(key)
}

func (kv sessionReadFault) NewestFromLeader(ctx context.Context, key string) (natsgo.KeyValueEntry, error) {
	if err := kv.fault(key); err != nil {
		return nil, err
	}
	return kv.leader.NewestFromLeader(ctx, key)
}

func faultSessionReads(t *testing.T, delivery *sessionDelivery, sessions *session.SessionRegistry, fault func(key string) error) {
	t.Helper()
	swapSessionHandle(t, delivery, sessions, func(old bus.KeyValue) bus.KeyValue {
		return bus.NewKeyValue(sessionReadFault{KeyValue: old.Legacy(), leader: old, fault: fault}, old.WatchHandle(), old.Streams())
	})
}

func countSessionBucketReads(t *testing.T, delivery *sessionDelivery, sessions *session.SessionRegistry) *atomic.Int64 {
	t.Helper()
	reads := &atomic.Int64{}
	faultSessionReads(t, delivery, sessions, func(string) error {
		reads.Add(1)
		return nil
	})
	return reads
}

func failTheNextSessionRead(t *testing.T, delivery *sessionDelivery, sessions *session.SessionRegistry) *atomic.Bool {
	t.Helper()
	return failTheNextSessionReadOf(t, delivery, sessions, "")
}

func failTheNextSessionReadOf(t *testing.T, delivery *sessionDelivery, sessions *session.SessionRegistry, key string) *atomic.Bool {
	t.Helper()
	failed := &atomic.Bool{}
	faultSessionReads(t, delivery, sessions, func(read string) error {
		if (key == "" || read == key) && failed.CompareAndSwap(false, true) {
			return errors.New("the session bucket's read did not answer")
		}
		return nil
	})
	return failed
}
