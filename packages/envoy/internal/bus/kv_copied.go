package bus

import (
	"context"
	"fmt"
	"runtime"
	"sync"
	"weak"

	"github.com/nats-io/nats.go"
)

// fixtureConns are the connections a test fixture marked as its own (CreateCopiedBucketsOn), each
// held by a weak pointer, so a connection a test is done with is collected with all it references,
// and its entry removed then, rather than kept for the rest of the test process.
var fixtureConns sync.Map

// CreateCopiedBucketsOn marks conn as a test fixture's connection to a server of its own: an open
// through it (EnsureKeyValue) creates a copied bucket it finds missing, with the caller's
// configuration, as it creates every other bucket. Only a test's fixture calls it
// (internal/bus/bustest); no program of a deployment does, so no listener creates a bucket it
// copies.
func CreateCopiedBucketsOn(conn *nats.Conn) {
	key := weak.Make(conn)
	if _, marked := fixtureConns.LoadOrStore(key, struct{}{}); !marked {
		runtime.AddCleanup(conn, func(key weak.Pointer[nats.Conn]) { fixtureConns.Delete(key) }, key)
	}
}

// ErrBucketMissing is a bucket a listener copies that an open found missing (EnsureKeyValue). It
// wraps nats.ErrBucketNotFound, so a caller that reads that error reads this one too.
var ErrBucketMissing = fmt.Errorf("bucket is missing; no listener creates it: `envoy-infra topology apply` makes it on a hub that runs no hold, and `envoy-infra buckets create` inside a buckets-create hold on one that does: %w", nats.ErrBucketNotFound)

// CreateCopiedBucket creates bucket, one a listener copies, with its configuration at replicas
// copies (CopiedBucketConfig), or opens it as it is when it exists: the operator's creation,
// `envoy-infra buckets`, and a test fixture's (internal/bus/bustest), on a server of its own. Its
// waits end with ctx, the caller's, or at the start's hang guard (EnsureKeyValue).
func CreateCopiedBucket(ctx context.Context, conn *nats.Conn, js nats.JetStreamContext, bucket string, replicas int) (KeyValue, error) {
	config, ok := CopiedBucketConfig(bucket, replicas)
	if !ok {
		return KeyValue{}, fmt.Errorf("%s is no bucket a listener copies", bucket)
	}
	return CreateBucket(ctx, conn, js, config)
}

// CreateBucket is CreateCopiedBucket with config in place of CopiedBucketConfig: it creates the
// bucket config names with config, or opens it as it is when it exists, with the same resend of an
// unanswered lookup or create and the same wait for the member answering to apply it.
// `envoy-infra buckets` calls it with the bucket's row of the topology table
// (streamset.BucketConfig), the configuration `envoy-infra streams update` holds the bucket to. Its
// lines go where EnsureKeyValue's do: where the client that owns conn writes, and where
// slog.Default() points at each line when no client owns it (loggerOwning); and its hang guard and
// the limits of its reads run on that client's clock, the real one when no client owns conn
// (WithClock, ownClock), and the guard is that client's (WithStartHangGuard, ownStartGuard), as
// EnsureKeyValue's do: it looks that client up once (clientOwning).
func CreateBucket(ctx context.Context, conn *nats.Conn, js nats.JetStreamContext, config nats.KeyValueConfig) (KeyValue, error) {
	owner := clientOwning(conn)
	return openKeyValue(withWaitClock(ctx, owner.ownClock()), owner.log(), owner.ownStartGuard(), owner, conn, js, &config, openOrCreate)
}
