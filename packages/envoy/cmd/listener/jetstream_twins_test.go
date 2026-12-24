package main

// The registries' bucket writes a caller can give up on are given that caller's context
// (bus.KeyValue.CreateWithin, UpdateWithin, PutWithin, DeleteWithin), which sends them through the
// handle's jetstream handle rather than its legacy one. So each legacy wrapper below that holds a
// write fault has a jetstream twin holding the same fault over the wrapper's own state, and the
// swaps that install a wrapper (swapSessionBucket, setRegistryRoleKV, raceInterestWrites,
// refuseWatcherWrites, refuseLegionWrites, and the bucket wraps bucketWriteProbe.wrap gives the
// registries) install its twin as the handle's jetstream handle (watchHandleFor).

import (
	"context"
	"errors"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus/bustest"
)

// watchingKV is a legacy wrapper whose write faults have a jetstream twin: watching wraps the
// bucket's jetstream handle in it.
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
// is taken off first (twinned), since kv replaces that swap's wrapper: a test that puts the
// bucket's own legacy handle back (delayRoleBucketCalls) would otherwise keep the earlier wrapper's
// fault on the jetstream handle.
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

// racingRoleClaimUpdateJS is racingRoleClaimUpdate's jetstream twin: the first update runs the hook
// over the legacy handle first, counted with the wrapper's.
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

// staleLostWriteJS is staleLostWriteKV's jetstream twin: the first update of the role is lost the
// same way, over the wrapper's own state (staleLostWriteKV.loseFirstUpdate).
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

// sweepRouteRoleJS is sweepRouteRoleKV's jetstream twin: its deletes count with the wrapper's and
// take the wrapper's own delay (sweepRouteRoleKV.deleting), which stands in for the round trip a
// deployed bucket's call pays and an in-process server does not: what a request costs the bucket
// is the sweep rows' subject.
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

// refusingEntryJS is refusingEntryKV's jetstream twin: every write of an entry fails after before
// has run, a Put and the Create and Update the entry write sends alike.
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

// stalledSessionEntryJS is stalledSessionEntryKV's jetstream twin: its conditional write of the
// wrapper's key does not answer until released is closed or the write's context ends, as a
// jetstream request to a bucket that stopped answering ends with its context.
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

// racedSessionJS is racedSessionKV's jetstream twin: before each create or update the other writer
// stores its registration through the legacy handle, so the write's expected revision is stale.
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

// racedInterestJS is racedInterestKV's jetstream twin: before each create or update after the ones
// spared, counted down with the wrapper's, the other writer stores its row through the legacy
// handle, so the write's expected revision is stale.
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

// racedRoleJS is racedRoleKV's jetstream twin: before each update another session's claim is
// stored through the legacy handle, so the claim's expected revision is stale.
type racedRoleJS struct {
	jetstream.KeyValue
	kv racedRoleKV
}

func (j racedRoleJS) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	j.kv.race(key)
	return j.KeyValue.Update(ctx, key, value, revision)
}

func (p *bucketWriteProbe) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &bucketWriteProbeJS{KeyValue: inner, p: p}
}

// bucketWriteProbeJS is bucketWriteProbe's jetstream twin: each put, create, update and delete is
// counted, held and preceded as the wrapper's are (bucketWriteProbe.write), its answer named as the
// legacy handle names it (bustest.LegacyNamed), so the probe tells a key nats.go refuses before
// sending and a refused compare-and-swap from a sent write through either handle alike.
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
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517

func (f *causeWriteFault) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &causeWriteFaultJS{KeyValue: inner, f: f}
}

// causeWriteFaultJS is causeWriteFault's jetstream twin: the next put, create or update of the
// armed key fails with the armed error, sending nothing, taken with the wrapper's
// (causeWriteFault.refusal).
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
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
=======

// watching is fullBucket's jetstream twin over inner (watchHandleFor): fullBucketJS, running the
// same onCreate.
func (b fullBucket) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return fullBucketJS{KeyValue: inner, onCreate: b.onCreate}
}

// fullBucketJS is fullBucket's jetstream twin: every write a caller bounds by its context
// answers the full bucket's refusal as the jetstream handle reports it (fullStoreJetStreamAnswer),
// a put, a create, an update, a delete and a purge alike, and onCreate runs before each create as
// fullBucket's does. Its reads and its watches are inner's; inner is nil beside a fullBucket that
// names its bucket alone, a stand-in no read or watch reaches.
type fullBucketJS struct {
	jetstream.KeyValue
	onCreate func(string)
}

func (fullBucketJS) Put(context.Context, string, []byte) (uint64, error) {
	return 0, fullStoreJetStreamAnswer()
}

func (fullBucketJS) PutString(context.Context, string, string) (uint64, error) {
	return 0, fullStoreJetStreamAnswer()
}

func (b fullBucketJS) Create(_ context.Context, key string, _ []byte, _ ...jetstream.KVCreateOpt) (uint64, error) {
	if b.onCreate != nil {
		b.onCreate(key)
	}
	return 0, fullStoreJetStreamAnswer()
}

func (fullBucketJS) Update(context.Context, string, []byte, uint64) (uint64, error) {
	return 0, fullStoreJetStreamAnswer()
}

func (fullBucketJS) Delete(context.Context, string, ...jetstream.KVDeleteOpt) error {
	return fullStoreJetStreamAnswer()
}

func (fullBucketJS) Purge(context.Context, string, ...jetstream.KVDeleteOpt) error {
	return fullStoreJetStreamAnswer()
}
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
