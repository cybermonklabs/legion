package bustest

import (
	"context"
	"errors"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestTheFixtureMarkerFollowsEveryBucket(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	buckets := bus.CopiedBuckets()
	entered := make(chan string, len(buckets))
	release := make(chan struct{})
	defer close(release)
	opened := make(chan error, 1)
	go func() {
		opened <- provision(ctx, conn, 1, func(ctx context.Context, conn *natsgo.Conn, js natsgo.JetStreamContext, bucket string, replicas int) error {
			entered <- bucket
			select {
			case <-release:
			case <-ctx.Done():
				return ctx.Err()
			}
			return createCopied(ctx, conn, js, bucket, replicas)
		})
	}()
	seen := make(map[string]bool, len(buckets))
	for range buckets {
		seen[testwait.Receive(t, "each independent bucket open to begin", entered)] = true
	}
	for _, bucket := range buckets {
		if !seen[bucket] {
			t.Fatalf("bucket %s never began opening", bucket)
		}
	}
	if _, err := js.StreamInfo(MarkerStream); !errors.Is(err, natsgo.ErrStreamNotFound) {
		t.Fatalf("fixture marker before its buckets finish: %v, want stream not found", err)
	}
	select {
	case err := <-opened:
		t.Fatalf("provision returned %v while its bucket opens were still held", err)
	default:
	}
	for range buckets {
		release <- struct{}{}
	}
	if err := testwait.Receive(t, "the fixture to finish provisioning", opened); err != nil {
		t.Fatal(err)
	}
	for _, bucket := range buckets {
		if _, err := js.KeyValue(bucket); err != nil {
			t.Errorf("fixture marker with bucket %s unavailable: %v", bucket, err)
		}
	}
	if err := RequireFixtureServer(js); err != nil {
		t.Fatal(err)
	}
}

func TestARefusedFixtureJoinsItsOtherBucketOpensWithoutAMarker(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	buckets := bus.CopiedBuckets()
	first := errors.New("first bucket refused")
	second := errors.New("second bucket refused")
	finished := make(chan string, len(buckets))
	release := make(chan struct{})
	defer close(release)
	result := make(chan error, 1)
	go func() {
		result <- provision(ctx, conn, 1, func(_ context.Context, _ *natsgo.Conn, _ natsgo.JetStreamContext, bucket string, _ int) error {
			if bucket == buckets[len(buckets)-1] {
				select {
				case <-release:
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			finished <- bucket
			switch bucket {
			case buckets[0]:
				return first
			case buckets[1]:
				return second
			default:
				return nil
			}
		})
	}()
	for range len(buckets) - 1 {
		testwait.Receive(t, "every unblocked bucket open to finish", finished)
	}
	select {
	case err := <-result:
		t.Fatalf("provision returned %v while a bucket open was still held", err)
	default:
	}
	if _, err := js.StreamInfo(MarkerStream); !errors.Is(err, natsgo.ErrStreamNotFound) {
		t.Fatalf("fixture marker after a refused bucket: %v, want stream not found", err)
	}
	release <- struct{}{}
	if err := testwait.Receive(t, "the refused fixture to finish joining", result); !errors.Is(err, first) || errors.Is(err, second) {
		t.Fatalf("provision answered %v, want first bucket's refusal", err)
	}
	if _, err := js.StreamInfo(MarkerStream); !errors.Is(err, natsgo.ErrStreamNotFound) {
		t.Fatalf("fixture marker after provisioning failed: %v, want stream not found", err)
	}
}
