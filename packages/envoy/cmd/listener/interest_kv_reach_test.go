package main

import (
	"context"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"unsafe"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	natsgo "github.com/nats-io/nats.go"
)

type staleInterestKV struct {
	natsgo.KeyValue
	stale natsgo.KeyValueEntry
}

func (kv staleInterestKV) Get(key string) (natsgo.KeyValueEntry, error) {
	if key == kv.stale.Key() {
		return kv.stale, nil
	}
	return kv.KeyValue.Get(key)
}

func holdInterestCopyAt(t *testing.T, registry *store.Registry, stale natsgo.KeyValueEntry) {
	t.Helper()
	var base bus.KeyValue
	swapRegistryInterestHandle(t, registry, func(current bus.KeyValue) bus.KeyValue {
		base = current
		return bus.NewKeyValue(staleInterestKV{KeyValue: current.Legacy(), stale: stale}, current.WatchHandle(), current.Streams())
	})
	t.Cleanup(func() {
		swapRegistryInterestHandle(t, registry, func(bus.KeyValue) bus.KeyValue { return base })
	})
}

type laggingInterestKV struct {
	natsgo.KeyValue
	key    string
	gets   *atomic.Int32
	answer func(n int32) (natsgo.KeyValueEntry, error)
}

func (kv laggingInterestKV) Get(key string) (natsgo.KeyValueEntry, error) {
	if key == kv.key {
		if entry, err := kv.answer(kv.gets.Add(1)); entry != nil || err != nil {
			return entry, err
		}
	}
	return kv.KeyValue.Get(key)
}

func holdInterestCopyBy(t *testing.T, registry *store.Registry, key string, answer func(n int32) (natsgo.KeyValueEntry, error)) *atomic.Int32 {
	t.Helper()
	gets := new(atomic.Int32)
	var base bus.KeyValue
	swapRegistryInterestHandle(t, registry, func(current bus.KeyValue) bus.KeyValue {
		base = current
		return bus.NewKeyValue(laggingInterestKV{KeyValue: current.Legacy(), key: key, gets: gets, answer: answer}, current.WatchHandle(), current.Streams())
	})
	t.Cleanup(func() {
		swapRegistryInterestHandle(t, registry, func(bus.KeyValue) bus.KeyValue { return base })
	})
	return gets
}

type afterLeaderReadKV struct {
	natsgo.KeyValue
	leader bus.KeyValue
	key    string
	armed  *atomic.Bool
	after  func()
}

func (kv afterLeaderReadKV) NewestFromLeader(ctx context.Context, key string) (natsgo.KeyValueEntry, error) {
	entry, err := kv.leader.NewestFromLeader(ctx, key)
	if key == kv.key && kv.armed.CompareAndSwap(true, false) {
		kv.after()
	}
	return entry, err
}

func runAfterLeaderRead(t *testing.T, registry *store.Registry, sessionID string, after func()) {
	t.Helper()
	armed := &atomic.Bool{}
	armed.Store(true)
	var base bus.KeyValue
	swapRegistryInterestHandle(t, registry, func(current bus.KeyValue) bus.KeyValue {
		base = current
		return bus.NewKeyValue(afterLeaderReadKV{KeyValue: current.Legacy(), leader: current, key: sessionID, armed: armed, after: after}, current.WatchHandle(), current.Streams())
	})
	t.Cleanup(func() {
		swapRegistryInterestHandle(t, registry, func(bus.KeyValue) bus.KeyValue { return base })
	})
}

type unreadLeaderKV struct {
	natsgo.KeyValue
	leader bus.KeyValue
	fails  func(key string) bool
}

func (kv unreadLeaderKV) NewestFromLeader(ctx context.Context, key string) (natsgo.KeyValueEntry, error) {
	if kv.fails(key) {
		return nil, natsgo.ErrTimeout
	}
	return kv.leader.NewestFromLeader(ctx, key)
}

func leaderReadsFail(current bus.KeyValue, fails func(key string) bool) bus.KeyValue {
	return bus.NewKeyValue(unreadLeaderKV{KeyValue: current.Legacy(), leader: current, fails: fails}, current.WatchHandle(), current.Streams())
}

func failLeaderReadsAfter(t *testing.T, registry *store.Registry, sessionID string, pass int32) *atomic.Int32 {
	t.Helper()
	reads := new(atomic.Int32)
	var base bus.KeyValue
	swapRegistryInterestHandle(t, registry, func(current bus.KeyValue) bus.KeyValue {
		base = current
		return leaderReadsFail(current, func(key string) bool { return key == sessionID && reads.Add(1) > pass })
	})
	t.Cleanup(func() {
		swapRegistryInterestHandle(t, registry, func(bus.KeyValue) bus.KeyValue { return base })
	})
	return reads
}

func swapRegistryInterestHandle(t *testing.T, registry *store.Registry, swap func(bus.KeyValue) bus.KeyValue) {
	t.Helper()
	swapWatcherHandle(t, registry, swap)
}

func swapWatcherHandle(t *testing.T, owner any, swap func(bus.KeyValue) bus.KeyValue) {
	t.Helper()
	field := reflect.ValueOf(owner).Elem().FieldByName("watcher")
	watcher := reflect.NewAt(field.Type(), unsafe.Pointer(field.UnsafeAddr())).Elem().Interface().(*kvwatch.Watcher)
	fields := reflect.ValueOf(watcher).Elem()
	mu := (*sync.RWMutex)(unsafe.Pointer(fields.FieldByName("mu").UnsafeAddr()))
	mu.Lock()
	defer mu.Unlock()
	kv := fields.FieldByName("kv")
	handle := reflect.NewAt(kv.Type(), unsafe.Pointer(kv.UnsafeAddr())).Elem()
	handle.Set(reflect.ValueOf(swap(handle.Interface().(bus.KeyValue))))
}
