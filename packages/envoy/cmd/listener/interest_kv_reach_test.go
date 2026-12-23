package main

import (
	"context"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"unsafe"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/store"
)

// staleInterestKV is a copy of the interest bucket one write behind its leader for one session: a
// direct get of stale's key answers stale, the row that copy still holds, as a replica a direct get
// reaches can (bus.KeyValue.Get says why), and every other call goes to the bucket. The leader's
// read of a key (bus.KeyValue.ReadFromLeader) is a stream message get on the bucket's own
// connection, not a call on this handle, so it answers the key's newest message.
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

// holdInterestCopyAt has every direct get of stale's key through registry answer stale from now
// on, whatever the bucket holds after it (staleInterestKV), until t ends.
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

// laggingInterestKV is a copy of the interest bucket behind its leader for one key, as the
// replicas a run of direct gets reaches in turn can be: the nth direct get of key (from 1) answers
// what answer gives for n, and an answer of nil with no error sends that get to the bucket. Every
// other call goes to the bucket, the leader's reads among them (staleInterestKV says why).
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

// holdInterestCopyBy has the direct gets of key through registry answered by answer from now on
// (laggingInterestKV), until t ends, and answers how many direct gets of key it has seen.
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

// afterLeaderReadKV is the interest bucket with a step after the leader's read of one key: the
// first read of key from the stream's leader (bus.LeaderReads, which bus.KeyValue.ReadFromLeader
// asks) runs after once its answer is in, before the reader gets that answer. Every other call,
// and every later read of key, goes to the bucket.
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

// runAfterLeaderRead has registry's next read of sessionID's interest row from the bucket's leader
// run after once its answer is in, before the reader gets it (afterLeaderReadKV), until t ends.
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

// unreadLeaderKV is the interest bucket whose reads of one key from the stream's leader
// (bus.LeaderReads, which bus.KeyValue.ReadFromLeader asks) fail with nats.go's timeout once pass
// of them went through, as a leader that does not answer fails them. Every other call goes to the
// bucket.
type unreadLeaderKV struct {
	natsgo.KeyValue
	leader bus.KeyValue
	key    string
	reads  *atomic.Int32
	pass   int32
}

func (kv unreadLeaderKV) NewestFromLeader(ctx context.Context, key string) (natsgo.KeyValueEntry, error) {
	if key == kv.key && kv.reads.Add(1) > kv.pass {
		return nil, natsgo.ErrTimeout
	}
	return kv.leader.NewestFromLeader(ctx, key)
}

// failLeaderReadsAfter has every read of sessionID's interest row from the bucket's leader through
// registry fail after the first pass of them (unreadLeaderKV), until t ends, and answers how many
// leader reads of the row it has seen.
func failLeaderReadsAfter(t *testing.T, registry *store.Registry, sessionID string, pass int32) *atomic.Int32 {
	t.Helper()
	reads := new(atomic.Int32)
	var base bus.KeyValue
	swapRegistryInterestHandle(t, registry, func(current bus.KeyValue) bus.KeyValue {
		base = current
		return bus.NewKeyValue(unreadLeaderKV{KeyValue: current.Legacy(), leader: current, key: sessionID, reads: reads, pass: pass}, current.WatchHandle(), current.Streams())
	})
	t.Cleanup(func() {
		swapRegistryInterestHandle(t, registry, func(bus.KeyValue) bus.KeyValue { return base })
	})
	return reads
}

// swapRegistryInterestHandle has registry read and write its interest bucket through what swap
// returns over the handle it reads through now. The handle is the one registry's watcher hands out
// (kvwatch.Watcher's unexported kv), set under the mutex every reader of it takes, so a swap made
// while a goroutine of the listener reads it is ordered with that read, as swapRegistryRoleHandle
// orders a swap of the role bucket's. The watch the watcher already runs keeps the handle it was
// created on, so the registry's copy goes on following the bucket.
func swapRegistryInterestHandle(t *testing.T, registry *store.Registry, swap func(bus.KeyValue) bus.KeyValue) {
	t.Helper()
	field := reflect.ValueOf(registry).Elem().FieldByName("watcher")
	watcher := reflect.NewAt(field.Type(), unsafe.Pointer(field.UnsafeAddr())).Elem().Interface().(*kvwatch.Watcher)
	fields := reflect.ValueOf(watcher).Elem()
	mu := (*sync.RWMutex)(unsafe.Pointer(fields.FieldByName("mu").UnsafeAddr()))
	mu.Lock()
	defer mu.Unlock()
	kv := fields.FieldByName("kv")
	handle := reflect.NewAt(kv.Type(), unsafe.Pointer(kv.UnsafeAddr())).Elem()
	handle.Set(reflect.ValueOf(swap(handle.Interface().(bus.KeyValue))))
}
