package cistore

import (
	"context"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

type watchingKV interface {
	watching(inner jetstream.KeyValue) jetstream.KeyValue
}

type twinned struct {
	jetstream.KeyValue
	own jetstream.KeyValue
}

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

type writeJS struct {
	jetstream.KeyValue
	kv *writeKV
}

func (j *writeJS) Create(ctx context.Context, key string, value []byte, opts ...jetstream.KVCreateOpt) (uint64, error) {
	return j.kv.write(ctx, key, value, func() (uint64, error) { return j.KeyValue.Create(ctx, key, value, opts...) })
}

func (j *writeJS) Update(ctx context.Context, key string, value []byte, last uint64) (uint64, error) {
	return j.kv.write(ctx, key, value, func() (uint64, error) { return j.KeyValue.Update(ctx, key, value, last) })
}

func (kv *interleavingKV) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &interleavingJS{KeyValue: inner, kv: kv}
}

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
