package bus

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// secondProbeBound is the second probe's own bound: far inside the keeper's read limit of an hour,
// so a probe held on the slot behind that read ends here, and far past a read nats.go refuses at once.
const secondProbeBound = 5 * time.Second

// A probe of a copied bucket (ProbeCopiedBucket), such as the listener's read of its missing
// buckets, is not held while the keeper's read of that bucket waits for the connection: the
// keeper's read, in the bucket's probe slot (probeCopiedBucket), answers the loss of its
// connection, lets the slot go, and waits for the reconnect outside it (keepBuckets). The row
// sends the keeper's read through a relay that drops it (testnats.UnansweredRelay), then cuts the
// connection and refuses every reconnect (testnats.Proxy.Cut), and once the keeper waits for the
// connection (Client.reconnectWaits) probes the bucket a second time within secondProbeBound. That
// probe answers before its own bound: nats.go refuses its read while the connection is down. Once
// the row restores the connection, the keeper makes its read again, which the relay counts.
//
// The control is the code of c88e5ff8, where the keeper's read waited for the reconnect inside
// sentAgain (awaitReconnect), its slot held, for up to RequestTimeout: the second probe waits on
// the slot until its own bound ends.
func TestASecondProbeOfABucketIsNotHeldWhileTheKeepersReadWaitsForTheConnection(t *testing.T) {
	t.Parallel()
	bucket := CopiedBuckets()[0]
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), "$JS.API.STREAM.INFO.KV_"+bucket)
	proxy := testnats.StartProxy(t, relay.URL())
	t.Cleanup(proxy.Restore)
	client, err := Connect([]string{proxy.URL()}, answered(t, WithStreamSubjectsRefresh(time.Hour))...)
	if err != nil {
		t.Fatalf("connect through the relay: %v", err)
	}
	t.Cleanup(client.Close)
	// The keeper's read waits for its answer as long as the test, so it is the cut, not its read
	// limit, that ends it.
	keeping, stop := context.WithCancel(context.WithValue(testwait.Context(t), firstReadLimitKey{}, time.Hour))
	kept := make(chan struct{})
	// returned holds the keeper's return for the wait below, which reads an early answer by len.
	returned := make(chan struct{}, 1)
	t.Cleanup(func() {
		stop()
		proxy.Restore()
		testwait.Receive(t, "the keeper's pass to end", kept)
	})
	relay.Arm(1)
	go func() {
		defer close(kept)
		client.keepBuckets(keeping, client.JS(), []string{bucket}, 3)
		returned <- struct{}{}
	}()
	testwait.UntilBeforeAnswer(t, "the relay to count a send of "+relay.Subject(), "the keeper's pass", returned, func() (int, bool) {
		sent := relay.Sent()
		return sent, sent >= 1
	})
	waits := client.reconnectWaits.Load()
	proxy.Cut()
	testwait.Until(t, "the keeper to wait for the connection its read lost (reconnectWaits)", func() (uint64, bool) {
		now := client.reconnectWaits.Load()
		return now, now > waits
	})

	probe, cancel := context.WithTimeout(context.Background(), secondProbeBound)
	defer cancel()
	began := time.Now()
	_, err = ProbeCopiedBucket(probe, client.JS(), bucket, func() (*nats.StreamInfo, error) {
		return client.JS().StreamInfo("KV_"+bucket, nats.Context(probe))
	})
	took := time.Since(began)
	t.Logf("the second probe answered after %s: %v", took, err)
	if probe.Err() != nil || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the second probe of %s answered %v after %s, at its own bound %s: it was held on the probe slot while the keeper's read waited for the connection", bucket, err, took, secondProbeBound)
	}
	proxy.Restore()
	testwait.Until(t, "the keeper to read the bucket again once the connection was back (keepBuckets)", func() (int, bool) {
		return relay.Sent(), relay.Sent() >= 2
	})
}
