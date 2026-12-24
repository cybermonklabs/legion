package bus

import (
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	"bytes"
	"context"
	"encoding/json"
	"errors"
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	"context"
	"errors"
=======
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	"fmt"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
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

// BucketExistsReply is an ErrBucketExists with the server's successful reply to an
// identical STREAM.CREATE. It carries the existing stream's configuration from the
// member that has applied the stream, even if no stream leader can answer STREAM.INFO.
type BucketExistsReply struct {
	data []byte
}

func (*BucketExistsReply) Error() string { return ErrBucketExists.Error() }

func (*BucketExistsReply) Unwrap() error { return ErrBucketExists }

// StreamConfig decodes the configuration with the same checks as ServedStreamConfig.
func (r *BucketExistsReply) StreamConfig() (jetstream.StreamConfig, error) {
	return servedStreamConfig(r.data)
}

// CreateCopiedBucket creates bucket, one a listener copies, with its configuration at replicas
// copies (CopiedBucketConfig), or opens it as it is when it exists: a test fixture's
// (internal/bus/bustest), on a server of its own. Its waits end with ctx, the caller's, or at the
// start's hang guard (EnsureKeyValue).
func CreateCopiedBucket(ctx context.Context, conn *nats.Conn, js nats.JetStreamContext, bucket string, replicas int) (KeyValue, error) {
	return openCopiedBucket(ctx, conn, js, bucket, replicas, openOrCreate)
}

// CreateMissingCopiedBucket creates bucket, one a listener copies, with its configuration at
// replicas copies (CopiedBucketConfig). If the lookup or create answer finds the stream already
// there, the call returns an error matching ErrBucketExists and does not open, raise or
// update the bucket. A cluster's successful answer without did_create is a BucketExistsReply.
// Another client made it unless the error also matches ErrStreamCreateSent, in which case
// this call may have made it before losing an answer. On success, the handle reports
// whether the server confirms this client's creation (KeyValue.CreateConfirmedByServer).
// The call sends no STREAM.UPDATE on any server.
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

// ServedStreamConfig reads stream's configuration as the server answers it: one STREAM.INFO on
// conn, whose configuration is decoded whole into nats.go's jetstream.StreamConfig. The legacy
// nats.StreamConfig a JetStream context's StreamInfo answers drops each field newer than it, such
// as persist_mode, allow_atomic and allow_batched, where jetstream.StreamConfig holds every field
// of nats-server 2.15's stream configuration. A field it does not hold either, as a server newer
// than this build's nats.go can answer, fails the read naming the field rather than being dropped.
// `envoy-infra buckets create` judges a bucket the server holds by it.
//
// It answers as a JetStream context of this package answers StreamInfo: nats.ErrStreamNotFound for
// a stream the server does not hold, the server's *nats.APIError for any other refusal, a refusal
// under the connection's grant as ErrPublishDenied when a client owns conn (refusedBy), and a
// request made while conn reconnects as ErrReconnecting (namedOn). It ends with ctx, and at
// RequestTimeout when ctx has no deadline.
func ServedStreamConfig(ctx context.Context, conn *nats.Conn, stream string) (jetstream.StreamConfig, error) {
	if _, bounded := ctx.Deadline(); !bounded {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, RequestTimeout)
		defer cancel()
	}
	subject := jsAPI("STREAM.INFO", stream)
	return refusedBy(clientOwning(conn), []string{subject}, func() (jetstream.StreamConfig, error) {
		answer, err := conn.RequestWithContext(ctx, subject, nil)
		if err != nil {
			return jetstream.StreamConfig{}, namedOn(ctx, conn, err)
		}
		return servedStreamConfig(answer.Data)
	})
}

// servedStreamConfig decodes the configuration from a reply containing stream info,
// or returns the server's refusal: nats.ErrStreamNotFound for a missing stream, as
// nats.go's StreamInfo names it, and the server's *nats.APIError otherwise.
func servedStreamConfig(answer []byte) (jetstream.StreamConfig, error) {
	var reply struct {
		Error  *nats.APIError  `json:"error"`
		Config json.RawMessage `json:"config"`
	}
	if err := json.Unmarshal(answer, &reply); err != nil {
		return jetstream.StreamConfig{}, err
	}
	if reply.Error != nil {
		if errors.Is(reply.Error, nats.ErrStreamNotFound) {
			return jetstream.StreamConfig{}, nats.ErrStreamNotFound
		}
		return jetstream.StreamConfig{}, reply.Error
	}
	decoder := json.NewDecoder(bytes.NewReader(reply.Config))
	decoder.DisallowUnknownFields()
	var config jetstream.StreamConfig
	if err := decoder.Decode(&config); err != nil {
		return jetstream.StreamConfig{}, fmt.Errorf("decode the stream's configuration with every field the server answers: %w", err)
	}
	return config, nil
}
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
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
var ErrBucketMissing = fmt.Errorf("bucket is missing; only `envoy-infra buckets` creates it: `create --break-glass` while its writers run, or the normal create once every writer of it has ended: %w", nats.ErrBucketNotFound)

// ErrBucketExists is a bucket a create-only open found there (CreateMissingCopiedBucket): at its
// lookup, or in the answer "stream name already in use" to its create, when another client made
// the bucket between the two. The open leaves it as it is.
var ErrBucketExists = errors.New("bucket exists; a create-only open creates only a missing bucket, and leaves one that is there as it is")

// CreateCopiedBucket creates bucket, one a listener copies, with its configuration at replicas
// copies (CopiedBucketConfig), or opens it as it is when it exists: the operator's creation,
// `envoy-infra buckets`, and a test fixture's (internal/bus/bustest), on a server of its own. Its
// waits end with ctx, the caller's, or at the start's hang guard (EnsureKeyValue).
func CreateCopiedBucket(ctx context.Context, conn *nats.Conn, js nats.JetStreamContext, bucket string, replicas int) (KeyValue, error) {
	return openCopiedBucket(ctx, conn, js, bucket, replicas, openOrCreate)
}

// CreateMissingCopiedBucket creates bucket, one a listener copies, with its configuration at
// replicas copies (CopiedBucketConfig), only when the server does not hold it: a bucket its lookup
// finds, or one another client makes between that lookup and its create, is ErrBucketExists, and is
// neither opened, raised nor updated (createOnly). As CreateCopiedBucket does, it sends a lookup or
// a create the server leaves unanswered again (sentAgain), looks the bucket up until the member
// answering has applied the create, and opens the handle it answers with (awaitBucketApplied,
// wrapKeyValue). `envoy-infra buckets create --break-glass` calls it.
func CreateMissingCopiedBucket(ctx context.Context, conn *nats.Conn, js nats.JetStreamContext, bucket string, replicas int) (KeyValue, error) {
	return openCopiedBucket(ctx, conn, js, bucket, replicas, createOnly)
}

// openCopiedBucket opens bucket, one a listener copies, with its configuration at replicas copies
// (CopiedBucketConfig), as mode says: CreateCopiedBucket's and CreateMissingCopiedBucket's one body.
// Its lines go where EnsureKeyValue's do: where the client that owns conn writes, and where
// slog.Default() points at each line when no client owns it (loggerOwning); and its hang guard and
// the limits of its reads run on that client's clock, the real one when no client owns conn
// (WithClock, ownClock), and the guard is that client's (WithStartHangGuard, ownStartGuard), as
// EnsureKeyValue's do: it looks that client up once (clientOwning).
func openCopiedBucket(ctx context.Context, conn *nats.Conn, js nats.JetStreamContext, bucket string, replicas int, mode bucketOpen) (KeyValue, error) {
	config, ok := CopiedBucketConfig(bucket, replicas)
	if !ok {
		return KeyValue{}, fmt.Errorf("%s is no bucket a listener copies", bucket)
	}
	owner := clientOwning(conn)
	return openKeyValue(withWaitClock(ctx, owner.ownClock()), owner.log(), owner.ownStartGuard(), owner, conn, js, &config, mode)
}
=======
// ErrBucketMissing is a bucket a start's open found missing (OpenKeyValueAtStart). No serving
// program creates a bucket: the provisioning step does, so the open reports it and repairs
// nothing. It wraps nats.ErrBucketNotFound, so a caller that reads that error reads this one too.
var ErrBucketMissing = fmt.Errorf("bucket is missing; no listener creates it: `envoy-infra topology apply` makes it on a hub that runs no hold, and `envoy-infra buckets create` inside a buckets-create hold on one that does: %w", nats.ErrBucketNotFound)
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
