package cistore

// The store's writes that a caller can give up on go through bucket handles given that caller's
// context (bus.KeyValue.CreateWithin, UpdateWithin, PutWithin, DeleteWithin), which send them
// through the handle's jetstream handle rather than its legacy one. So each legacy wrapper below
// that holds a write fault or counts writes has a jetstream twin holding the same fault or count
// over the wrapper's own state, and useKV takes the twin as the handle's jetstream handle
// (watchHandleFor).

import (
	"context"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// watchingKV is a legacy wrapper whose write faults or write counts have a jetstream twin: watching
// wraps the bucket's jetstream handle in it.
type watchingKV interface {
	watching(inner jetstream.KeyValue) jetstream.KeyValue
}

// twinned is the jetstream handle watchHandleFor installs beside a wrapper with a twin: the twin,
// over own, the jetstream handle it was installed over.
type twinned struct {
	jetstream.KeyValue
	own jetstream.KeyValue
}

// watchHandleFor is the jetstream handle to install beside kv in place of inner, the one installed
// now: kv's twin over inner when kv has one, and inner otherwise. A twin an earlier swap installed
// is taken off first (twinned), since kv replaces that swap's wrapper: a test that puts another
// wrapper over the bucket's own legacy handle, or that handle back, would otherwise keep the
// earlier wrapper's fault or count on the jetstream handle.
func watchHandleFor(kv natsgo.KeyValue, inner jetstream.KeyValue) jetstream.KeyValue {
	if earlier, ok := inner.(twinned); ok {
		inner = earlier.own
	}
	if twin, ok := kv.(watchingKV); ok {
		return twinned{KeyValue: twin.watching(inner), own: inner}
	}
	return inner
}

func (k *writeKV) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &writeJS{KeyValue: inner, kv: k}
}

// writeJS is writeKV's jetstream twin: its creates and updates take writeKV's delay, act and record.
type writeJS struct {
	jetstream.KeyValue
	kv *writeKV
}

func (j *writeJS) Create(ctx context.Context, key string, value []byte, opts ...jetstream.KVCreateOpt) (uint64, error) {
	return j.kv.write(key, value, func() (uint64, error) { return j.KeyValue.Create(ctx, key, value, opts...) })
}

func (j *writeJS) Update(ctx context.Context, key string, value []byte, last uint64) (uint64, error) {
	return j.kv.write(key, value, func() (uint64, error) { return j.KeyValue.Update(ctx, key, value, last) })
}

func (kv *interleavingKV) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &interleavingJS{KeyValue: inner, kv: kv}
}

// interleavingJS is interleavingKV's jetstream twin: an update that lands runs afterUpdate.
type interleavingJS struct {
	jetstream.KeyValue
	kv *interleavingKV
}

func (j *interleavingJS) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	updated, err := j.KeyValue.Update(ctx, key, value, revision)
	if err == nil && j.kv.afterUpdate != nil {
		j.kv.afterUpdate(key, value, updated)
	}
	return updated, err
}

func (kv *recordFieldsRequests) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &recordFieldsRequestsJS{KeyValue: inner, kv: kv}
}

// recordFieldsRequestsJS is recordFieldsRequests' jetstream twin: a request put that succeeds
// through it counts with the wrapper's.
type recordFieldsRequestsJS struct {
	jetstream.KeyValue
	kv *recordFieldsRequests
}

func (j *recordFieldsRequestsJS) Put(ctx context.Context, key string, value []byte) (uint64, error) {
	revision, err := j.KeyValue.Put(ctx, key, value)
	if err == nil && key == verifyKeyPrefix+"."+verifyRecordKey {
		j.kv.puts.Add(1)
	}
	return revision, err
}

// watching puts askKV's twin over inner, and under it the twin of the legacy handle askKV wraps
// where that handle has one: another askKV's, or a testnats.RacedKeyValue's (Watching), so a write
// through the jetstream handle meets every wrapper the legacy write meets, in the same order.
func (kv *askKV) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	switch wrapped := kv.KeyValue.(type) {
	case watchingKV:
		inner = wrapped.watching(inner)
	case interface {
		Watching(jetstream.KeyValue) jetstream.KeyValue
	}:
		inner = wrapped.Watching(inner)
	}
	return &askJS{KeyValue: inner, kv: kv}
}

// askJS is askKV's jetstream twin: an update of askKV's key takes askKV's hand and count.
type askJS struct {
	jetstream.KeyValue
	kv *askKV
}

func (j *askJS) Update(ctx context.Context, key string, value []byte, last uint64) (uint64, error) {
	if key != j.kv.key {
		return j.KeyValue.Update(ctx, key, value, last)
	}
	return j.kv.update(func() (uint64, error) { return j.KeyValue.Update(ctx, key, value, last) })
}
