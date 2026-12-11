package main

// The registries' bucket writes a caller can give up on are given that caller's context
// (bus.KeyValue.CreateWithin, UpdateWithin, PutWithin, DeleteWithin), which sends them through the
// handle's jetstream handle rather than its legacy one. So each legacy wrapper below that holds a
// write fault has a jetstream twin holding the same fault over the wrapper's own state, and the
// swaps that install a wrapper (swapSessionBucket, setRegistryRoleKV, raceInterestWrites, and the
// bucket wraps bucketWriteProbe.wrap gives the registries) install its twin as the handle's
// jetstream handle (watchHandleFor).

import (
	"context"
	"errors"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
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
// legacy handle names it (legacyNamed), so the probe tells a key nats.go refuses before sending and
// a refused compare-and-swap from a sent write through either handle alike.
type bucketWriteProbeJS struct {
	jetstream.KeyValue
	p *bucketWriteProbe
}

func (j *bucketWriteProbeJS) Put(ctx context.Context, key string, value []byte) (uint64, error) {
	return j.p.write("Put", key, value, func() (uint64, error) { return legacyNamed(j.KeyValue.Put(ctx, key, value)) })
}

func (j *bucketWriteProbeJS) Create(ctx context.Context, key string, value []byte, opts ...jetstream.KVCreateOpt) (uint64, error) {
	return j.p.write("Create", key, value, func() (uint64, error) { return legacyNamed(j.KeyValue.Create(ctx, key, value, opts...)) })
}

func (j *bucketWriteProbeJS) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	return j.p.write("Update", key, value, func() (uint64, error) { return legacyNamed(j.KeyValue.Update(ctx, key, value, revision)) })
}

func (j *bucketWriteProbeJS) Delete(ctx context.Context, key string, opts ...jetstream.KVDeleteOpt) error {
	_, err := j.p.write("Delete", key, nil, func() (uint64, error) { return legacyNamed(0, j.KeyValue.Delete(ctx, key, opts...)) })
	return err
}

// legacyNamed answers revision, and err, an answer of the bucket's jetstream handle, beside the
// names the legacy handle gives the same answer: a refusal the server sent (a *jetstream.APIError)
// is also a *nats.APIError of the same status, code and description, which bus.IsCASConflict
// matches by its code, and the jetstream package's refusal of a key outside nats.go's alphabet,
// made before anything is sent, is also nats.ErrInvalidKey. Its text is err's own, and err stays
// in its chain, so bus.KeyValue reads the answer as it reads err.
func legacyNamed(revision uint64, err error) (uint64, error) {
	errs := []error{err}
	if api, ok := errors.AsType[*jetstream.APIError](err); ok {
		errs = append(errs, &nats.APIError{Code: api.Code, ErrorCode: nats.ErrorCode(api.ErrorCode), Description: api.Description})
	}
	if errors.Is(err, jetstream.ErrInvalidKey) {
		errs = append(errs, nats.ErrInvalidKey)
	}
	if len(errs) == 1 {
		return revision, err
	}
	return revision, legacyNamedAnswer{errs: errs}
}

// legacyNamedAnswer is a jetstream answer, errs[0], beside the legacy errors it is (legacyNamed).
type legacyNamedAnswer struct{ errs []error }

func (e legacyNamedAnswer) Error() string   { return e.errs[0].Error() }
func (e legacyNamedAnswer) Unwrap() []error { return e.errs }
