package bus

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

type heldAdmissionContext struct {
	context.Context
	armed   atomic.Bool
	entered chan struct{}
	release chan struct{}
}

func (c *heldAdmissionContext) Err() error {
	err := c.Context.Err()
	if c.armed.CompareAndSwap(true, false) {
		close(c.entered)
		<-c.release
	}
	return err
}

type admissionSendCounter struct{ before func() }

func (s admissionSendCounter) Inc(...[2]string) { s.before() }

func TestAnAbandonedWriteCannotPublishAfterItsLastLiveContextCheck(t *testing.T) {
	t.Parallel()
	base := modernNoStreamBucket(t, "kv_abandoned_admission")
	const key = "terminal.admission"
	seed := modernNoStreamSeed(t, base, key, "original")
	caller, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	type answer struct {
		revision    uint64
		answered    bool
		disposition WriteDisposition
		err         error
	}
	atAdmission := make(chan *heldAdmissionContext, 1)
	returned := make(chan error, 1)
	done := make(chan answer, 1)
	go func() {
		revision, answered, disposition, err := BoundedWriteOn(caller, base, func(ctx context.Context) (uint64, error) {
			live := &heldAdmissionContext{
				Context: context.WithoutCancel(ctx), entered: make(chan struct{}), release: make(chan struct{}),
			}
			atAdmission <- live
			kv := NewKeyValue(base.Legacy(), base.WatchHandle(), nil).CountingSends(admissionSendCounter{
				before: func() { live.armed.Store(true) },
			})
			revision, err := kv.UpdateWithin(live, key, []byte("must not be stored"), seed)
			returned <- err
			return revision, err
		})
		done <- answer{revision: revision, answered: answered, disposition: disposition, err: err}
	}()
	live := testwait.Receive(t, "the live send context", atAdmission)
	var once sync.Once
	release := func() { once.Do(func() { close(live.release) }) }
	defer release()
	testwait.Receive(t, "the last live context observation before publication admission", live.entered)
	cancel()
	got := testwait.Receive(t, "the bounded write before releasing its admission check", done)
	if got.revision != 0 || got.answered || got.disposition != WriteNotSent || !errors.Is(got.err, context.Canceled) {
		t.Errorf("the abandoned write answered %+v, want no admitted publication and the caller's cancellation", got)
	}
	var notApplied *GuardedWriteNotAppliedError
	if !errors.As(got.err, &notApplied) {
		t.Errorf("the abandoned write lost its known-nonwrite result: %v", got.err)
	}
	release()
	if err := testwait.Receive(t, "the callback after its stale live context observation", returned); err == nil {
		t.Error("the abandoned callback published after its admission check resumed")
	}
	entry, err := base.GetFromLeader(testwait.Context(t), key)
	if !modernNoStreamEntry(entry, err, base.Bucket(), key, "original", seed) {
		t.Fatalf("the abandoned callback changed the stored preimage: %v, %v; want original at %d", entry, err, seed)
	}
}

func TestAnUncertainRefusalOfAnAdmittedWriteLeavesItSentAndUnsettled(t *testing.T) {
	t.Parallel()
	const put = "$KV.kv_admission_refused.terminal.admission"
	for _, row := range []struct {
		name    string
		refusal error
		want    WriteDisposition
	}{
		{"control: a refusal only the write could have drawn", grantRefusalOf(put), WriteExplicitlyRefused},
		{"a refusal another send could have drawn as well", uncertainRefusalOf(put), WriteSentUnsettled},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			_, answered, disposition, err := BoundedWriteOn(testwait.Context(t), KeyValue{}, func(ctx context.Context) (uint64, error) {
				return admittedWrite(ctx, func() (uint64, error) { return 0, row.refusal })
			})
			var notApplied *GuardedWriteNotAppliedError
			if !answered || disposition != row.want || !errors.Is(err, row.refusal) || errors.As(err, &notApplied) != (row.want == WriteExplicitlyRefused) {
				t.Fatalf("the admitted write refused with %v answered %t, disposition %d, %v; want disposition %d, and a known nonwrite only for a refusal no other send could have drawn", row.refusal, answered, disposition, err, row.want)
			}
		})
	}
}
