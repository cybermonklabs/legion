package main

import (
	"context"
	"errors"
	"sync"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	natsgo "github.com/nats-io/nats.go"
)

var errCausePlantedRead = errors.New("a bucket read the row planted to fail")

type causeReadFault struct {
	natsgo.KeyValue
	mu    sync.Mutex
	key   string
	err   error
	taken int
}

func (f *causeReadFault) wrap(kv bus.KeyValue) bus.KeyValue {
	f.KeyValue = kv.Legacy()
	return bus.NewKeyValue(f, kv.WatchHandle(), kv.Streams())
}

func (f *causeReadFault) arm(key string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.key, f.err = key, err
}

func (f *causeReadFault) takenCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.taken
}

func (f *causeReadFault) take(key string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err == nil || key != f.key {
		return nil
	}
	err := f.err
	f.err = nil
	f.taken++
	return err
}

func (f *causeReadFault) Get(key string) (natsgo.KeyValueEntry, error) {
	if err := f.take(key); err != nil {
		return nil, err
	}
	return f.KeyValue.Get(key)
}

type causeLeaderReadFault struct {
	causeReadFault
	leader bus.KeyValue
}

func (f *causeLeaderReadFault) wrap(kv bus.KeyValue) bus.KeyValue {
	f.KeyValue, f.leader = kv.Legacy(), kv
	return bus.NewKeyValue(f, kv.WatchHandle(), kv.Streams())
}

func (f *causeLeaderReadFault) NewestFromLeader(ctx context.Context, key string) (natsgo.KeyValueEntry, error) {
	if err := f.take(key); err != nil {
		return nil, err
	}
	return f.leader.NewestFromLeader(ctx, key)
}

type causeWriteFault struct {
	natsgo.KeyValue
	mu    sync.Mutex
	key   string
	err   error
	taken int
}

func (f *causeWriteFault) wrap(kv bus.KeyValue) bus.KeyValue {
	f.KeyValue = kv.Legacy()
	return bus.NewKeyValue(f, watchHandleFor(f, kv.WatchHandle()), kv.Streams())
}

func (f *causeWriteFault) arm(key string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.key, f.err = key, err
}

func (f *causeWriteFault) takenCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.taken
}

func (f *causeWriteFault) refusal(key string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err == nil || key != f.key {
		return nil
	}
	err := f.err
	f.err = nil
	f.taken++
	return err
}

func (f *causeWriteFault) Put(key string, value []byte) (uint64, error) {
	if err := f.refusal(key); err != nil {
		return 0, err
	}
	return f.KeyValue.Put(key, value)
}

func (f *causeWriteFault) Create(key string, value []byte) (uint64, error) {
	if err := f.refusal(key); err != nil {
		return 0, err
	}
	return f.KeyValue.Create(key, value)
}

func (f *causeWriteFault) Update(key string, value []byte, revision uint64) (uint64, error) {
	if err := f.refusal(key); err != nil {
		return 0, err
	}
	return f.KeyValue.Update(key, value, revision)
}
