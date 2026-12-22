package main

import (
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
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

// bucketWriteProbe counts each call once its inner call returns, except nats.ErrInvalidKey,
// which nats.go answers before sending anything. Sent attempts the bucket refuses still count.
// It can hold an answer only after the real bucket has committed the write.
type bucketWriteProbe struct {
	nats.KeyValue
	writes       atomic.Int64
	conflicts    atomic.Int64
	beforeUpdate func(string)
	after        func(observedBucketWrite)
	// answer changes only the answer of a write the bucket already stored. beforeSend can
	// fail an attempt without storing it; neither fault is mistaken for another send.
	beforeSend func(kind, key string) error
	answer     func(observedBucketWrite) error
	read       func(key string) error
	mu         sync.Mutex
	attempts   []bucketWriteAttempt
}

func (p *bucketWriteProbe) write(kind, key string, value []byte, call func() (uint64, error)) (uint64, error) {
	if kind == "Update" && p.beforeUpdate != nil {
		p.beforeUpdate(key)
	}
	var revision uint64
	var err error
	if p.beforeSend != nil {
		err = p.beforeSend(kind, key)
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
	if err == nil && p.answer != nil {
		if err = p.answer(write); err != nil {
			outcome = "lost"
		}
	}
	p.mu.Lock()
	p.attempts = append(p.attempts, bucketWriteAttempt{write, outcome})
	p.mu.Unlock()
	if (outcome == "answered" || outcome == "lost") && p.after != nil {
		p.after(write)
	}
	return revision, err
}

func (p *bucketWriteProbe) Get(key string) (nats.KeyValueEntry, error) {
	if p.read != nil {
		if err := p.read(key); err != nil {
			return nil, err
		}
	}
	return p.KeyValue.Get(key)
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

// wrap installs p over kv: over its legacy handle, and as its jetstream twin (bucketWriteProbeJS)
// over the jetstream handle a write under its caller's context goes through (watchHandleFor), on
// kv's own connection.
func (p *bucketWriteProbe) wrap(kv bus.KeyValue) bus.KeyValue {
	p.KeyValue = kv.Legacy()
	return bus.NewKeyValue(p, watchHandleFor(p, kv.WatchHandle()), kv.Streams())
}

// A probe's callbacks (beforeUpdate, beforeSend, answer, after and read) run inside the bucket
// call they wrap, which bus.BoundedOn makes on a goroutine of its own and waits on for its answer,
// and a seam hook of the session delivery runs wherever the code under test runs it, a clean
// stop's delete off the handler's goroutine among them. A Fatal there ends that goroutine with no
// answer sent, and a caller on a held fake clock then waits for good. So each such callback reports
// a failure with t.Errorf, or as the error it answers where it answers one, and returns.

// putStoredAgain writes key's stored value again through kv, a raw handle, so the key's revision
// moves under a writer whose compare-and-swap was built on the revision before.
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

// errCallbackStepFailed is what callbackStep answers for a step that failed.
var errCallbackStepFailed = errors.New("a step a callback ran failed")

// callbackTB is the testing.TB callbackStep hands its step: Fatal, Fatalf and FailNow report the
// failure on the test and end the step alone, never the goroutine the callback runs on.
type callbackTB struct{ testing.TB }

func (t callbackTB) Fatal(args ...any)                 { t.Error(args...); t.FailNow() }
func (t callbackTB) Fatalf(format string, args ...any) { t.Errorf(format, args...); t.FailNow() }
func (t callbackTB) FailNow()                          { t.Fail(); panic(errCallbackStepFailed) }

// callbackStep runs step, a helper that takes a testing.TB, from a callback that may run off the
// test goroutine, and answers errCallbackStepFailed where the step failed.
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
