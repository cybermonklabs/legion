package bus

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

// ConnectOwningStream is this package's test path that stands where ConnectOwningStream stood
// until the owning mode was retired, for its tests that have not yet moved to
// testnats.Provisioned and Connect, and for the package's external tests beside them: it
// provisions the server at urls once (provisionTestServer) at the copies and with the notification
// stream's byte limit its options name (FixtureProvisioning), through a connection of its own as
// the user its options' environment names (Dial), and then connects with Connect. A client makes
// and changes no store: the provisioning stands in for the deployment's provisioning step.
// internal/bus/bustest's ConnectOwningStream is the same path for every other package.
func ConnectOwningStream(urls []string, options ...ConnectOption) (*Client, error) {
	replicas, maxBytes, environment := FixtureProvisioning(options...)
	conn, err := Dial("envoy-test-provision", urls, environment)
	if err != nil {
		return nil, fmt.Errorf("provision the test's server: %w", err)
	}
	opts := []testnats.ProvisionOption{testnats.WithReplicas(replicas), testnats.WithMaxBytesCap(testnats.FixtureMaxBytesCap)}
	if maxBytes > 0 {
		opts = append(opts, testnats.WithRowMaxBytes(Stream, maxBytes))
	}
	err = provisionTestServer(conn, opts...)
	conn.Close()
	if err != nil {
		return nil, fmt.Errorf("provision the test's server: %w", err)
	}
	return Connect(urls, options...)
}

// provisionTestServer applies the table to the server conn reaches with opts (testnats.Provision),
// unless the notification stream there carries the table's version already, so the first
// provisioning of a server decides its copies and byte limits; each of Apply's refusals is taken as
// the server's own settings standing.
func provisionTestServer(conn *nats.Conn, opts ...testnats.ProvisionOption) error {
	js, err := conn.JetStream()
	if err != nil {
		return err
	}
	if info, err := js.StreamInfo(Stream); err == nil && info.Config.Metadata[topology.VersionMetadataKey] != "" {
		return nil
	} else if err != nil && !errors.Is(err, nats.ErrStreamNotFound) {
		return fmt.Errorf("read %s: %w", Stream, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	// The session consumers' selection bucket is left out, as internal/bus/bustest's fixture leaves
	// it out: a test that needs it makes it with its sentinel (consumernames.CreateSessionBucket).
	opts = append(opts, testnats.WithoutSessionConsumersBucket())
	if _, err := testnats.Provision(ctx, conn, opts...); !refusalsOnly(err) {
		return err
	}
	return nil
}

// refusalsOnly reports whether err, through every wrap and join, holds only Apply's refusals.
func refusalsOnly(err error) bool {
	switch e := err.(type) {
	case nil:
		return true
	case *reconcile.Refusal:
		return true
	case interface{ Unwrap() []error }:
		for _, inner := range e.Unwrap() {
			if !refusalsOnly(inner) {
				return false
			}
		}
		return true
	case interface{ Unwrap() error }:
		return refusalsOnly(e.Unwrap())
	default:
		return false
	}
}

// EnsureKeyValue is this package's test path of the bucket create no program makes any more: it
// opens the bucket config names as a start does (OpenKeyValueAtStart), so a bucket the server holds
// is opened with the very requests a start sends, and only when the server holds none creates it
// with config (nats.go's CreateKeyValue) and opens it then.
func EnsureKeyValue(ctx context.Context, conn *nats.Conn, js nats.JetStreamContext, config *nats.KeyValueConfig) (KeyValue, error) {
	kv, err := OpenKeyValueAtStart(ctx, conn, js, config.Bucket)
	if !errors.Is(err, ErrBucketMissing) {
		return kv, err
	}
	if _, err := js.CreateKeyValue(config); err != nil && !errors.Is(err, nats.ErrStreamNameAlreadyInUse) {
		return KeyValue{}, fmt.Errorf("create KV_%s: %w", config.Bucket, err)
	}
	return OpenKeyValueAtStart(ctx, conn, js, config.Bucket)
}

// SetKeyValueMaxAge is this package's test path of a bucket's age, which no program changes any
// more: it sets the maximum age of the existing bucket's stream to maxAge, as the provisioning
// step's session age does, and returns the age the bucket carries afterwards.
func SetKeyValueMaxAge(ctx context.Context, _ *nats.Conn, js nats.JetStreamContext, bucket string, maxAge time.Duration) (time.Duration, error) {
	stream := "KV_" + bucket
	info, err := js.StreamInfo(stream, nats.Context(ctx))
	if err != nil {
		return 0, fmt.Errorf("set %s max age: %w", stream, err)
	}
	if info.Config.MaxAge == maxAge {
		return maxAge, nil
	}
	config := info.Config
	config.MaxAge = maxAge
	if _, err := js.UpdateStream(&config, nats.Context(ctx)); err != nil {
		return 0, fmt.Errorf("set %s max age: %w", stream, err)
	}
	return maxAge, nil
}
