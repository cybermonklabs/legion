package bus

import (
	"context"
	"errors"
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
var ErrBucketMissing = fmt.Errorf("bucket is missing; only `envoy-infra buckets create` creates it, with `--break-glass` until the auth service's cutover, and needs no writer stopped: %w", nats.ErrBucketNotFound)

// ErrBucketExists means a create-only open's lookup or create answer finds the stream already
// there (CreateMissingCopiedBucket). A cluster's answer without did_create shows the stream was
// already there. Another client made it unless the error carries ErrStreamCreateSent, in which
// case this call's earlier create may have made it. The open leaves the bucket as it is.
var ErrBucketExists = errors.New("bucket exists; a create-only open creates only a missing bucket, and leaves one that is there as it is")

// CreateCopiedBucket creates bucket, one a listener copies, with its configuration at replicas
// copies (CopiedBucketConfig), or opens it as it is when it exists: a test fixture's
// (internal/bus/bustest), on a server of its own. Its waits end with ctx, the caller's, or at the
// start's hang guard (EnsureKeyValue).
func CreateCopiedBucket(ctx context.Context, conn *nats.Conn, js nats.JetStreamContext, bucket string, replicas int) (KeyValue, error) {
	return openCopiedBucket(ctx, conn, js, bucket, replicas, openOrCreate)
}

// CreateMissingCopiedBucket creates bucket, one a listener copies, with its configuration at
// replicas copies (CopiedBucketConfig). If the lookup or create answer finds the stream already
// there, the call returns ErrBucketExists and does not open, raise or update the bucket. A
// cluster's answer without did_create shows the stream was already there. Another client made it
// unless the error carries ErrStreamCreateSent. In that case, this call may have made it before
// losing an answer. On success, the handle reports whether the server confirms this client's
// creation (KeyValue.CreateConfirmedByServer). The call sends no STREAM.UPDATE on any server.
// Like CreateCopiedBucket, it sends a lookup or create again when the server leaves it
// unanswered, waits for the member to apply the create, and opens the handle it returns.
// Its waits end with ctx, and it sends no request once ctx has ended (addBucketStream).
func CreateMissingCopiedBucket(ctx context.Context, conn *nats.Conn, js nats.JetStreamContext, bucket string, replicas int) (KeyValue, error) {
	return openCopiedBucket(ctx, conn, js, bucket, replicas, createOnly)
}

// openCopiedBucket opens bucket, one a listener copies, with its configuration at replicas copies
// (CopiedBucketConfig), as mode says: CreateCopiedBucket's and CreateMissingCopiedBucket's one body.
// Its lines go where EnsureKeyValue's do: where the client that owns conn writes, and where
// slog.Default() points at each line when no client owns it (loggerOwning).
func openCopiedBucket(ctx context.Context, conn *nats.Conn, js nats.JetStreamContext, bucket string, replicas int, mode bucketOpen) (KeyValue, error) {
	config, ok := CopiedBucketConfig(bucket, replicas)
	if !ok {
		return KeyValue{}, fmt.Errorf("%s is no bucket a listener copies", bucket)
	}
	return openKeyValue(ctx, loggerOwning(conn), startHangGuard, conn, js, &config, mode)
}

// CopiedBucketStreamConfig is the stream a create of bucket, one a listener copies, at replicas
// copies makes on a server reporting serverVersion: CopiedBucketConfig made into a stream as
// nats.go's CreateKeyValue makes it (bucketStreamConfig), so its subjects, discard policy and
// direct get among the rest. `envoy-infra buckets create` compares a bucket the server holds against
// it. It is false when bucket is no copied bucket.
func CopiedBucketStreamConfig(bucket string, replicas int, serverVersion string) (nats.StreamConfig, bool) {
	config, ok := CopiedBucketConfig(bucket, replicas)
	if !ok {
		return nats.StreamConfig{}, false
	}
	// bucketStreamConfig refuses only a history above nats.KeyValueMaxHistory, which no copied
	// bucket's configuration holds (TestEveryCopiedBucketHasAStreamConfig).
	stream, err := bucketStreamConfig(&config, serverVersion)
	if err != nil {
		return nats.StreamConfig{}, false
	}
	return *stream, true
}
