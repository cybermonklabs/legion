package main

import (
	"errors"
	"sync"

	natsgo "github.com/nats-io/nats.go"
)

// errCausePlantedRead is what a planted bucket read fails with.
var errCausePlantedRead = errors.New("a bucket read the row planted to fail")

// causeReadFault is a bucket handle whose next read of one key fails with the error armed for it;
// every other call is the embedded handle's.
type causeReadFault struct {
	natsgo.KeyValue
	mu    sync.Mutex
	key   string
	err   error
	taken int
}

func (f *causeReadFault) wrap(kv natsgo.KeyValue) natsgo.KeyValue { f.KeyValue = kv; return f }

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

func (f *causeReadFault) Get(key string) (natsgo.KeyValueEntry, error) {
	f.mu.Lock()
	if f.err != nil && key == f.key {
		err := f.err
		f.err = nil
		f.taken++
		f.mu.Unlock()
		return nil, err
	}
	f.mu.Unlock()
	return f.KeyValue.Get(key)
}

// causeWriteFault is a bucket handle whose next write of one key - a put, a create or an update at
// a revision - fails with the error armed for it, sending nothing; every other call is the
// embedded handle's.
type causeWriteFault struct {
	natsgo.KeyValue
	mu    sync.Mutex
	key   string
	err   error
	taken int
}

func (f *causeWriteFault) wrap(kv natsgo.KeyValue) natsgo.KeyValue { f.KeyValue = kv; return f }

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
