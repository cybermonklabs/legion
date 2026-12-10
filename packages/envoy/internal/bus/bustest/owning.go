package bustest

import (
	"context"
	"errors"
	"fmt"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
)

// ConnectOwningStream is the test path that stands where bus.ConnectOwningStream stood until the
// owning mode was retired, for the tests that have not yet moved to Provisioned: it provisions the
// server at urls (provisionOnce) at the copies and with the notification stream's byte limit its
// options name (bus.FixtureProvisioning: bus.WithReplicas, bus.WithStreamMaxBytes), through a
// connection of its own as the user its options' environment names (bus.Dial), and then connects
// with bus.Connect and options. A client makes and changes no store: the provisioning stands in
// for the deployment's provisioning step, once per server, so a second client of the same test
// changes none of the copies or the byte limit the first one's provisioning set. No program calls
// it.
func ConnectOwningStream(urls []string, options ...bus.ConnectOption) (*bus.Client, error) {
	replicas, maxBytes, environment := bus.FixtureProvisioning(options...)
	conn, err := bus.Dial("envoy-test-provision", urls, environment)
	if err != nil {
		return nil, fmt.Errorf("provision the test's server: %w", err)
	}
	opts := []testnats.ProvisionOption{testnats.WithReplicas(replicas), testnats.WithMaxBytesCap(testnats.FixtureMaxBytesCap)}
	if maxBytes > 0 {
		opts = append(opts, testnats.WithRowMaxBytes(bus.Stream, maxBytes))
	}
	err = provisionOnce(conn, opts...)
	conn.Close()
	if err != nil {
		return nil, fmt.Errorf("provision the test's server: %w", err)
	}
	return bus.Connect(urls, options...)
}

// EnsureKeyValue is the test path of the bucket create no program makes any more, for the tests
// that create a bucket of their own on a test's server: it opens the bucket config names as a start
// does (bus.OpenKeyValueAtStart), so a bucket the server holds is opened with the very requests a
// start sends, and only when the server holds none creates it with config (nats.go's
// CreateKeyValue) and opens it then. No program of a deployment calls it: refillrig, a rig command
// under internal/testnats, calls it on a fixture's server alone.
func EnsureKeyValue(ctx context.Context, conn *natsgo.Conn, js natsgo.JetStreamContext, config *natsgo.KeyValueConfig) (bus.KeyValue, error) {
	kv, err := bus.OpenKeyValueAtStart(ctx, conn, js, config.Bucket)
	if !errors.Is(err, bus.ErrBucketMissing) {
		return kv, err
	}
	if _, err := js.CreateKeyValue(config); err != nil && !errors.Is(err, natsgo.ErrStreamNameAlreadyInUse) {
		return bus.KeyValue{}, fmt.Errorf("create KV_%s: %w", config.Bucket, err)
	}
	return bus.OpenKeyValueAtStart(ctx, conn, js, config.Bucket)
}

// SetKeyValueMaxAge is the test path of a bucket's age, which no program changes any more: it sets
// the maximum age of the existing bucket's stream to maxAge, as the provisioning step's session age
// does, and returns the age the bucket carries afterwards. No program calls it.
func SetKeyValueMaxAge(ctx context.Context, _ *natsgo.Conn, js natsgo.JetStreamContext, bucket string, maxAge time.Duration) (time.Duration, error) {
	stream := "KV_" + bucket
	info, err := js.StreamInfo(stream, natsgo.Context(ctx))
	if err != nil {
		return 0, fmt.Errorf("set %s max age: %w", stream, err)
	}
	if info.Config.MaxAge == maxAge {
		return maxAge, nil
	}
	config := info.Config
	config.MaxAge = maxAge
	if _, err := js.UpdateStream(&config, natsgo.Context(ctx)); err != nil {
		return 0, fmt.Errorf("set %s max age: %w", stream, err)
	}
	return maxAge, nil
}
