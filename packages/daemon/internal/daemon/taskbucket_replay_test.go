package daemon

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/legiontasks"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// silentReplayBucket sets up a real watch without the initial values or the end marker.
// This controls the replay window, which JetStream otherwise ends without waiting for the test.
type silentReplayBucket struct {
	jetstream.KeyValue
	started chan struct{}
}

func (b silentReplayBucket) WatchAll(ctx context.Context, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	defer close(b.started)
	return b.KeyValue.WatchAll(ctx, append(opts, jetstream.UpdatesOnly())...)
}

func TestTaskBucketDeletionEndsASilentReplay(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		every   time.Duration
		recheck bool
	}{
		{name: "periodic check", every: bucketCheck},
		{name: "requested recheck", every: time.Hour, recheck: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn := testnats.Connect(t, workflowNATS(t))
			ctx := testwait.Context(t)
			bucket, err := openTaskBucket(ctx, conn, "LEGION", natsConnection{}, quietLogger())
			if err != nil {
				t.Fatal(err)
			}
			started := make(chan struct{})
			bucket.kv = silentReplayBucket{KeyValue: bucket.kv, started: started}

			type result struct {
				handed bool
				err    error
			}
			done := make(chan result, 1)
			watching, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			go func() {
				handed, err := bucket.watchOnce(watching, &supervisor{}, supervise.TaskValueBoot, tc.every, taskBucketMarkerLife)
				done <- result{handed, err}
			}()
			testwait.Receive(t, "the JetStream watch to start", started)
			if err := bucket.js.DeleteKeyValue(ctx, legiontasks.Bucket); err != nil {
				t.Fatal(err)
			}
			if tc.recheck {
				bucket.checkSoon()
			}
			got := testwait.Receive(t, "the replay to notice the deleted bucket", done)
			if got.handed || !errors.Is(got.err, errTaskBucketMoved) {
				t.Fatalf("watchOnce = (%t, %v), want (false, %v)", got.handed, got.err, errTaskBucketMoved)
			}
		})
	}
}
