package main

import (
	"context"
	"errors"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
)

type watchingKV interface {
	watching(inner jetstream.KeyValue) jetstream.KeyValue
}

type twinned struct {
	jetstream.KeyValue
	own jetstream.KeyValue
}

func watchHandleFor(kv nats.KeyValue, inner jetstream.KeyValue) jetstream.KeyValue {
	if earlier, ok := inner.(twinned); ok {
		inner = earlier.own
	}
	if twin, ok := kv.(watchingKV); ok {
		return twinned{KeyValue: twin.watching(inner), own: inner}
	}
	return inner
}

func (kv *racingRoleClaimUpdate) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &racingRoleClaimUpdateJS{KeyValue: inner, kv: kv}
}

type racingRoleClaimUpdateJS struct {
	jetstream.KeyValue
	kv *racingRoleClaimUpdate
}

func (j *racingRoleClaimUpdateJS) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	j.kv.updates++
	if j.kv.updates == 1 {
		j.kv.beforeFirstUpdate(j.kv.KeyValue)
	}
	return j.KeyValue.Update(ctx, key, value, revision)
}

func (kv *staleLostWriteKV) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &staleLostWriteJS{KeyValue: inner, kv: kv}
}

type staleLostWriteJS struct {
	jetstream.KeyValue
	kv *staleLostWriteKV
}

func (j *staleLostWriteJS) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	if lost, err := j.kv.loseFirstUpdate(key); lost {
		return 0, err
	}
	return j.KeyValue.Update(ctx, key, value, revision)
}

func (kv *sweepRouteRoleKV) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &sweepRouteRoleJS{KeyValue: inner, kv: kv}
}

type sweepRouteRoleJS struct {
	jetstream.KeyValue
	kv *sweepRouteRoleKV
}

func (j *sweepRouteRoleJS) Delete(ctx context.Context, key string, opts ...jetstream.KVDeleteOpt) error {
	j.kv.deleting(key)
	return j.KeyValue.Delete(ctx, key, opts...)
}

func (kv refusingEntryKV) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return refusingEntryJS{KeyValue: inner, kv: kv}
}

type refusingEntryJS struct {
	jetstream.KeyValue
	kv refusingEntryKV
}

func (j refusingEntryJS) Put(context.Context, string, []byte) (uint64, error) { return j.kv.refuse() }

func (j refusingEntryJS) Create(context.Context, string, []byte, ...jetstream.KVCreateOpt) (uint64, error) {
	return j.kv.refuse()
}

func (j refusingEntryJS) Update(context.Context, string, []byte, uint64) (uint64, error) {
	return j.kv.refuse()
}

func (kv stalledSessionEntryKV) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return stalledSessionEntryJS{KeyValue: inner, kv: kv}
}

type stalledSessionEntryJS struct {
	jetstream.KeyValue
	kv stalledSessionEntryKV
}

func (j stalledSessionEntryJS) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	if key != j.kv.key {
		return j.KeyValue.Update(ctx, key, value, revision)
	}
	select {
	case <-j.kv.released:
		return 0, errors.New("the session bucket's write of the entry never answered")
	case <-ctx.Done():
		return 0, ctx.Err()
	}
}

func (kv racedSessionKV) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return racedSessionJS{KeyValue: inner, kv: kv}
}

type racedSessionJS struct {
	jetstream.KeyValue
	kv racedSessionKV
}

func (j racedSessionJS) Create(ctx context.Context, key string, value []byte, opts ...jetstream.KVCreateOpt) (uint64, error) {
	j.kv.race(key)
	return j.KeyValue.Create(ctx, key, value, opts...)
}

func (j racedSessionJS) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	j.kv.race(key)
	return j.KeyValue.Update(ctx, key, value, revision)
}

func (kv racedInterestKV) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return racedInterestJS{KeyValue: inner, kv: kv}
}

type racedInterestJS struct {
	jetstream.KeyValue
	kv racedInterestKV
}

func (j racedInterestJS) Create(ctx context.Context, key string, value []byte, opts ...jetstream.KVCreateOpt) (uint64, error) {
	j.kv.race(key)
	return j.KeyValue.Create(ctx, key, value, opts...)
}

func (j racedInterestJS) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	j.kv.race(key)
	return j.KeyValue.Update(ctx, key, value, revision)
}

func (kv racedRoleKV) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return racedRoleJS{KeyValue: inner, kv: kv}
}

type racedRoleJS struct {
	jetstream.KeyValue
	kv racedRoleKV
}

func (j racedRoleJS) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	j.kv.race(key)
	return j.KeyValue.Update(ctx, key, value, revision)
}

func (kv *grantThenAnother) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &grantThenAnotherJS{KeyValue: inner, kv: kv}
}

type grantThenAnotherJS struct {
	jetstream.KeyValue
	kv *grantThenAnother
}

func (j *grantThenAnotherJS) Update(ctx context.Context, key string, value []byte, last uint64) (uint64, error) {
	revision, err := j.KeyValue.Update(ctx, key, value, last)
	if err == nil {
		j.kv.landed(key, value)
	}
	return revision, err
}

func (p *bucketWriteProbe) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &bucketWriteProbeJS{KeyValue: inner, p: p}
}

type bucketWriteProbeJS struct {
	jetstream.KeyValue
	p *bucketWriteProbe
}

func (j *bucketWriteProbeJS) Put(ctx context.Context, key string, value []byte) (uint64, error) {
	return j.p.write("Put", key, value, func() (uint64, error) { return bustest.LegacyNamed(j.KeyValue.Put(ctx, key, value)) })
}

func (j *bucketWriteProbeJS) Create(ctx context.Context, key string, value []byte, opts ...jetstream.KVCreateOpt) (uint64, error) {
	return j.p.write("Create", key, value, func() (uint64, error) { return bustest.LegacyNamed(j.KeyValue.Create(ctx, key, value, opts...)) })
}

func (j *bucketWriteProbeJS) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	return j.p.write("Update", key, value, func() (uint64, error) { return bustest.LegacyNamed(j.KeyValue.Update(ctx, key, value, revision)) })
}

func (j *bucketWriteProbeJS) Delete(ctx context.Context, key string, opts ...jetstream.KVDeleteOpt) error {
	_, err := j.p.write("Delete", key, nil, func() (uint64, error) { return bustest.LegacyNamed(0, j.KeyValue.Delete(ctx, key, opts...)) })
	return err
}

func (f *causeWriteFault) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &causeWriteFaultJS{KeyValue: inner, f: f}
}

type causeWriteFaultJS struct {
	jetstream.KeyValue
	f *causeWriteFault
}

func (j *causeWriteFaultJS) Put(ctx context.Context, key string, value []byte) (uint64, error) {
	if err := j.f.refusal(key); err != nil {
		return 0, err
	}
	return j.KeyValue.Put(ctx, key, value)
}

func (j *causeWriteFaultJS) Create(ctx context.Context, key string, value []byte, opts ...jetstream.KVCreateOpt) (uint64, error) {
	if err := j.f.refusal(key); err != nil {
		return 0, err
	}
	return j.KeyValue.Create(ctx, key, value, opts...)
}

func (j *causeWriteFaultJS) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	if err := j.f.refusal(key); err != nil {
		return 0, err
	}
	return j.KeyValue.Update(ctx, key, value, revision)
}
