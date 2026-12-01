package bus

import (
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
// reads that deadline. The longer case, a test's give-up, gives way to RequestTimeout, so the bus
// still sends the create again. No verdict reads how long anything took.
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
		{name: "longer", setWait: true, wait: untilGiveUp(t), want: RequestTimeout},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			bucket := "envoy_resent_write_wait_" + tc.name
			relay := startUnansweredRelayOn(t, testnats.URL(t), createSubject(bucket))
			start := time.Unix(0, 0)
			fake := clocktest.New(start)
			client := relayedClient(t, relay, WithClock(fake))
			js := client.JS()
			t.Cleanup(func() { _ = js.DeleteKeyValue(bucket) })
			relay.arm(1)

			ctx := t.Context()
			if tc.setWait {
				ctx = WithResentWriteWait(ctx, tc.wait)
			}
			opened := runCall(func() (KeyValue, error) {
				return EnsureKeyValue(ctx, client.Conn, js, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.MemoryStorage})
			})
			relay.awaitSent(t, 1, "the first bucket create, which the relay drops")
			pending, moved := fake.SetWhen(func(_ time.Time, pending []time.Time) (time.Time, bool) {
				if len(pending) == 0 {
					return time.Time{}, false
				}
				return pending[0], true
			})
			if !moved {
				t.Fatal("the relay dropped the bucket create, but the start's clock has no pending deadline")
			}

			handle, err := opened.await(t, "the start to return after the dropped bucket create")
			if err != nil {
				t.Fatalf("the start did not create the bucket after the dropped send: %v", err)
			}
			if want := start.Add(tc.want); !pending[0].Equal(want) {
				t.Fatalf("earliest deadline on the start's clock = %v, want the create's %v", pending[0], want)
			}
			if sends := relay.sent(); sends < 2 {
				t.Fatalf("creates sent = %d, want the dropped create and at least one more", sends)
			}
			if _, err := handle.ReadStreamState(testwait.Context(t)); err != nil {
				t.Fatalf("read the bucket's stream through the handle the start returned: %v", err)
			}
		})
	}
}
