//go:build testhooks

package bus

import (
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestReadsByNumberStartInEvenStepsWhateverTheNumbersHold(t *testing.T) {
	t.Parallel()
	const reads, lateEvery, late = 1_200, 100, 5 * storedReadStep
	fake := clocktest.New(time.Now())
	var behind atomic.Int64
	clk := clocktest.WithNow(fake, func() time.Time { return fake.Now().Add(time.Duration(behind.Load())) })
	owner, err := ConnectOwningStream([]string{testnats.URL(t)}, answered(t, WithReplicas(1))...)
	if err != nil {
		t.Fatalf("connect owning the stream: %v", err)
	}
	t.Cleanup(owner.Close)
	var numbers []uint64
	for i := range 3 {
		ack, err := owner.JS().Publish("notifications.agent.ses_gate", fmt.Appendf(nil, `{"n":%d}`, i))
		if err != nil {
			t.Fatalf("store message %d: %v", i, err)
		}
		numbers = append(numbers, ack.Sequence)
	}
	if err := owner.JS().DeleteMsg(Stream, numbers[1]); err != nil {
		t.Fatalf("delete the message at %d: %v", numbers[1], err)
	}
	starts := make(chan time.Time, reads)
	client := serverClient(t, testnats.URL(t), WithClock(clk), WithKeepClock(clocktest.New(fake.Now())), withBeforeRequestSend(func() { starts <- clk.Now() }))
	for len(starts) > 0 {
		<-starts
	}
	ctx := testwait.Context(t)
	asked, ended := make(chan uint64, reads), make(chan error, 2*StoredReadsAtOnce)
	for i := range reads {
		asked <- numbers[i%len(numbers)]
	}
	close(asked)
	for range 2 * StoredReadsAtOnce {
		go func() {
			var failed []error
			for number := range asked {
				if err := readByNumber(ctx, client, number); err != nil && !errors.Is(err, nats.ErrMsgNotFound) {
					failed = append(failed, err)
				}
			}
			ended <- errors.Join(failed...)
		}()
	}
	began := testwait.Receive(t, "the first read to start", starts)
	before := began
	for i := 1; i < reads; i++ {
		due, turn := fake.Now().Add(storedReadStep), before.Add(storedReadStep)
		fake.AwaitArmedWhere(t, "the next read to wait for its turn", func(armed []time.Time) bool {
			return len(starts) > 0 || slices.ContainsFunc(armed, due.Equal)
		})
		if len(starts) > 0 {
			t.Fatalf("read %d started %s after the one before it, want %s", i, (<-starts).Sub(before), storedReadStep)
		}
		if i%lateEvery == 0 {
			behind.Add(int64(late))
			turn = turn.Add(late)
		}
		fake.Set(due)
		if at := testwait.Receive(t, "the next read to start", starts); !at.Equal(turn) {
			t.Fatalf("read %d started at %s, want it at its turn %s", i, at, turn)
		}
		before = turn
	}
	for range 2 * StoredReadsAtOnce {
		if err := testwait.Receive(t, "the reads to end", ended); err != nil {
			t.Errorf("the reads of a stored and a deleted number: %v", err)
		}
	}
	if took, want := before.Sub(began), (reads-1)*storedReadStep+(reads-1)/lateEvery*late; took != want {
		t.Errorf("%d reads started over %s, want %s", reads, took, want)
	}
}
