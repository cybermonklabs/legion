package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/nats-io/nats.go"
)

type bucketWriteAttempt struct {
	write   observedBucketWrite
	outcome string
}

type observedBucketWrite struct {
	kind, key string
	value     []byte
	revision  uint64
}

type bucketWriteProbe struct {
	nats.KeyValue
	leader       bus.KeyValue
	writes       atomic.Int64
	conflicts    atomic.Int64
	beforeUpdate func(string)
	after        func(observedBucketWrite)
	beforeSend   func(kind, key string) error
	answer       func(observedBucketWrite) error
	read         func(key string) error
	readLeader   func(key string) error
	mu           sync.Mutex
	attempts     []bucketWriteAttempt
}

func (p *bucketWriteProbe) set(hook func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	hook()
}

func hookOf[Hook any](p *bucketWriteProbe, hook *Hook) Hook {
	p.mu.Lock()
	defer p.mu.Unlock()
	return *hook
}

func (p *bucketWriteProbe) write(kind, key string, value []byte, call func() (uint64, error)) (uint64, error) {
	if beforeUpdate := hookOf(p, &p.beforeUpdate); kind == "Update" && beforeUpdate != nil {
		beforeUpdate(key)
	}
	var revision uint64
	var err error
	if beforeSend := hookOf(p, &p.beforeSend); beforeSend != nil {
		err = beforeSend(kind, key)
	}
	outcome := "failed"
	if err == nil {
		revision, err = call()
		outcome = "answered"
		if err != nil {
			outcome = "refused"
		}
	}
	if errors.Is(err, nats.ErrInvalidKey) {
		return revision, err
	}
	p.writes.Add(1)
	if bus.IsCASConflict(err) {
		p.conflicts.Add(1)
	}
	write := observedBucketWrite{kind, key, slices.Clone(value), revision}
	if answer := hookOf(p, &p.answer); err == nil && answer != nil {
		if err = answer(write); err != nil {
			outcome = "lost"
		}
	}
	p.mu.Lock()
	p.attempts = append(p.attempts, bucketWriteAttempt{write, outcome})
	p.mu.Unlock()
	if after := hookOf(p, &p.after); (outcome == "answered" || outcome == "lost") && after != nil {
		after(write)
	}
	return revision, err
}

func (p *bucketWriteProbe) Get(key string) (nats.KeyValueEntry, error) {
	if read := hookOf(p, &p.read); read != nil {
		if err := read(key); err != nil {
			return nil, err
		}
	}
	return p.KeyValue.Get(key)
}

func (p *bucketWriteProbe) NewestFromLeader(ctx context.Context, key string) (nats.KeyValueEntry, error) {
	if p.readLeader != nil {
		if err := p.readLeader(key); err != nil {
			return nil, err
		}
	}
	return p.leader.NewestFromLeader(ctx, key)
}

func (p *bucketWriteProbe) Put(key string, value []byte) (uint64, error) {
	return p.write("Put", key, value, func() (uint64, error) { return p.KeyValue.Put(key, value) })
}
func (p *bucketWriteProbe) Create(key string, value []byte) (uint64, error) {
	return p.write("Create", key, value, func() (uint64, error) { return p.KeyValue.Create(key, value) })
}
func (p *bucketWriteProbe) Update(key string, value []byte, revision uint64) (uint64, error) {
	return p.write("Update", key, value, func() (uint64, error) { return p.KeyValue.Update(key, value, revision) })
}
func (p *bucketWriteProbe) Delete(key string, opts ...nats.DeleteOpt) error {
	_, err := p.write("Delete", key, nil, func() (uint64, error) { return 0, p.KeyValue.Delete(key, opts...) })
	return err
}

func (p *bucketWriteProbe) wrap(kv bus.KeyValue) bus.KeyValue {
	p.KeyValue, p.leader = kv.Legacy(), kv
	return bus.NewKeyValue(p, watchHandleFor(p, kv.WatchHandle()), kv.Streams())
}

func putStoredAgain(kv nats.KeyValue, key string) error {
	entry, err := kv.Get(key)
	if err != nil {
		return fmt.Errorf("read %s: %w", key, err)
	}
	if _, err := kv.Put(key, entry.Value()); err != nil {
		return fmt.Errorf("write %s again: %w", key, err)
	}
	return nil
}

var errCallbackStepFailed = errors.New("a step a callback ran failed")

type callbackTB struct{ testing.TB }

func (t callbackTB) Fatal(args ...any)                 { t.Error(args...); t.FailNow() }
func (t callbackTB) Fatalf(format string, args ...any) { t.Errorf(format, args...); t.FailNow() }
func (t callbackTB) FailNow()                          { t.Fail(); panic(errCallbackStepFailed) }

func callbackStep(t testing.TB, step func(testing.TB)) (err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			if recovered != errCallbackStepFailed {
				panic(recovered)
			}
			err = errCallbackStepFailed
		}
	}()
	step(callbackTB{t})
	return nil
}
