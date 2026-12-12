package bus

import (
	"context"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A create that a relay drops is sent again once its own wait ends, and that wait is the shorter
// of the caller's WithResentWriteWait and RequestTimeout, or RequestTimeout where the caller set
// none or zero. Each case moves the start's fake clock once, to the earliest pending deadline, and
// reads that deadline. It takes the real-clock bound off the create's sends (WithoutRealClockBound),
// so a stall of the wall clock past the send's wait cannot end the dropped try before the case
// reads that deadline. The longer case, twice RequestTimeout, gives way to RequestTimeout, so the
// bus still sends the create again. No verdict reads how long anything took.
func TestAResentBucketCreateWaitsAtMostRequestTimeout(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		setWait bool
		wait    time.Duration
		want    time.Duration
	}{
		{name: "unset", want: RequestTimeout},
		{name: "zero", setWait: true, wait: 0, want: RequestTimeout},
		{name: "shorter", setWait: true, wait: 2 * time.Second, want: 2 * time.Second},
		{name: "longer", setWait: true, wait: 2 * RequestTimeout, want: RequestTimeout},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			bucket := "envoy_resent_write_wait_" + tc.name
			relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), createSubject(bucket))
			start := time.Unix(0, 0)
			fake := clocktest.New(start)
			client := relayedClient(t, relay, WithClock(fake))
			js := client.JS()
			t.Cleanup(func() { _ = js.DeleteKeyValue(bucket) })
			relay.Arm(1)

			ctx := WithoutRealClockBound(t.Context())
			if tc.setWait {
				ctx = WithResentWriteWait(ctx, tc.wait)
			}
			opened := runCall(func() (KeyValue, error) {
				return EnsureKeyValue(ctx, client.Conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
			})
			awaitSent(t, relay, 1, "the first bucket create, which the relay drops")
			deadline := moveToEarliest(t, fake, "the relay dropped the bucket create, but the start's clock has no pending deadline")

			handle, err := opened.await(t, "the start to return after the dropped bucket create")
			if err != nil {
				t.Fatalf("the start did not create the bucket after the dropped send: %v", err)
			}
			if want := start.Add(tc.want); !deadline.Equal(want) {
				t.Fatalf("earliest deadline on the start's clock = %v, want the create's %v", deadline, want)
			}
			if sends := relay.Sent(); sends < 2 {
				t.Fatalf("creates sent = %d, want the dropped create and at least one more", sends)
			}
			if _, err := handle.ReadStreamState(testwait.Context(t)); err != nil {
				t.Fatalf("read the bucket's stream through the handle the start returned: %v", err)
			}
		})
	}
}

// WithoutRealClockBound takes the real-clock bound off each send of a write the bus sends again on a
// clock other than the real one, and changes nothing on the real clock. Each case reads the
// deadline the send's own context reports to nats.go (resentWriteWait), with no wait on any clock:
// without the key, a send on the row's fake reports the real clock's deadline of its wait; with it,
// the same send reports only the deadline the fake shows, far past that one, and ends where the row
// moves the fake past its wait; on the real clock, the send reports the real deadline with the key
// too. A resentWriteWait that ignored the key, or that armed no real-clock bound, fails a case.
func TestWithoutRealClockBoundTakesTheRealBoundOffOnlyOffTheRealClock(t *testing.T) {
	t.Parallel()
	const wait = 2 * time.Second
	start := time.Unix(0, 0)
	fake := clocktest.New(start)
	onFake := WithResentWriteWait(withWaitClock(t.Context(), fake), wait)
	send := func(ctx context.Context) context.Context {
		t.Helper()
		opt, cancel := resentWriteWait(ctx)
		t.Cleanup(cancel)
		sendCtx, ok := opt.(nats.ContextOpt)
		if !ok {
			t.Fatalf("resentWriteWait gave nats.go %T, want the send's own context (nats.ContextOpt)", opt)
		}
		return sendCtx.Context
	}
	deadline := func(what string, ctx context.Context) time.Time {
		t.Helper()
		at, reported := ctx.Deadline()
		if !reported {
			t.Fatalf("%s reports no deadline, which nats.go refuses", what)
		}
		return at
	}

	bounded := deadline("the send on the fake without the key", send(onFake))
	free := send(WithoutRealClockBound(onFake))
	if shown := deadline("the send on the fake with the key", free); !shown.After(bounded.Add(RequestTimeout)) {
		t.Fatalf("the send on the fake with the key reports %v, and without it %v; want the key to take the real clock's deadline of the %s wait off, leaving the fake's far one", shown, bounded, wait)
	}
	fake.AwaitArmedAt(t, "the wait of the send with the key, on the fake", start.Add(wait))
	if err := free.Err(); err != nil {
		t.Fatalf("the send on the fake with the key ended at %v before the row moved the fake", err)
	}
	fake.Set(start.Add(wait))
	testwait.Until(t, "the send on the fake with the key to end at the row's move past its wait", func() (error, bool) {
		err := free.Err()
		return err, err != nil
	})

	realParent := WithoutRealClockBound(WithResentWriteWait(t.Context(), wait))
	before := time.Now()
	realSend := send(realParent)
	after := time.Now()
	onReal := deadline("the send on the real clock with the key", realSend)
	earliest, latest := before.Add(wait), after.Add(wait)
	if parentEnd, ok := realParent.Deadline(); ok {
		if parentEnd.Before(earliest) {
			earliest = parentEnd
		}
		if parentEnd.Before(latest) {
			latest = parentEnd
		}
	}
	if onReal.Before(earliest) || onReal.After(latest) {
		t.Fatalf("the send on the real clock with the key reports %v; want its %s wait's deadline between %v and %v, with an earlier parent deadline taking precedence", onReal, wait, earliest, latest)
	}
}
