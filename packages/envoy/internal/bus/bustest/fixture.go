package bustest

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/topology"
)

const MarkerStream = "ENVOY_TEST_FIXTURE"

const markerSubject = "envoy.test.fixture"

func Connect(t testing.TB, uri string) *natsgo.Conn {
	t.Helper()
	return Fixture(testnats.Connect(t, uri))
}

func Fixture(conn *natsgo.Conn) *natsgo.Conn {
	bus.CreateCopiedBucketsOn(conn)
	return conn
}

func Provision(conn *natsgo.Conn, replicas int) error {
	return provision(context.Background(), conn, replicas, createCopied, false)
}

func ProvisionOn(t testing.TB, conn *natsgo.Conn, replicas int) error {
	t.Helper()
	return provision(testwait.Context(t), conn, replicas, createCopied, false, testnats.MaxWait(t))
}

func ProvisionPrivateProjects(js natsgo.JetStreamContext, replicas int) error {
	for _, row := range topology.Declared() {
		if row.Name() == "KV_"+topology.PrivateProjectsBucket {
			config := row.Config()
			config.Replicas = replicas
			_, err := js.AddStream(&config)
			return err
		}
	}
	return fmt.Errorf("topology does not declare %s", topology.PrivateProjectsBucket)
}

func ProvisionSyncedPrivateProjects(js natsgo.JetStreamContext, replicas int) error {
	if err := ProvisionPrivateProjects(js, replicas); err != nil {
		return fmt.Errorf("create %s with its %s marker: %w", topology.PrivateProjectsBucket, bus.PrivateProjectsSyncedKey, err)
	}
	return MarkPrivateProjectsSynced(js)
}

func MarkPrivateProjectsSynced(js natsgo.JetStreamContext) error {
	if _, err := js.Publish(testnats.KVSubject(topology.PrivateProjectsBucket, bus.PrivateProjectsSyncedKey), []byte(time.Now().UTC().Format(time.RFC3339Nano))); err != nil {
		return fmt.Errorf("put %s in %s: %w", bus.PrivateProjectsSyncedKey, topology.PrivateProjectsBucket, err)
	}
	return nil
}

func ProvisionCIEvidence(js natsgo.JetStreamContext, replicas int) error {
	return ProvisionCIEvidenceWithLimit(js, replicas, 64<<20)
}

func ProvisionCIEvidenceWithLimit(js natsgo.JetStreamContext, replicas int, maxBytes int64) error {
	for _, row := range topology.Declared() {
		switch row.Name() {
		case topology.CICopiesStream, topology.CIReceiptsStream:
			config := row.Config()
			config.Replicas = replicas
			config.MaxBytes = maxBytes
			if _, err := js.AddStream(&config); err != nil {
				return fmt.Errorf("provision fixture stream %s: %w", row.Name(), err)
			}
			for _, consumer := range row.Consumers {
				cfg := consumer.Config
				if _, err := js.AddConsumer(row.Name(), &cfg); err != nil {
					return fmt.Errorf("provision fixture consumer %s on %s: %w", cfg.Durable, row.Name(), err)
				}
			}
		}
	}
	return nil
}

type copiedOpen func(ctx context.Context, conn *natsgo.Conn, js natsgo.JetStreamContext, bucket string, replicas int) error

func createCopied(ctx context.Context, conn *natsgo.Conn, js natsgo.JetStreamContext, bucket string, replicas int) error {
	_, err := bus.CreateCopiedBucket(ctx, conn, js, bucket, replicas)
	return err
}

func ensureCopied(ctx context.Context, conn *natsgo.Conn, js natsgo.JetStreamContext, bucket string, replicas int) error {
	config, ok := bus.CopiedBucketConfig(bucket, replicas)
	if !ok {
		return fmt.Errorf("%s is no bucket a listener copies", bucket)
	}
	_, err := bus.EnsureKeyValue(ctx, conn, js, &config)
	return err
}

func provision(ctx context.Context, conn *natsgo.Conn, replicas int, open copiedOpen, synced bool, jsOpts ...natsgo.JSOpt) error {
	js, err := conn.JetStream(jsOpts...)
	if err != nil {
		return err
	}
	if _, err := js.StreamInfo(MarkerStream); err == nil {
		return nil
	} else if !errors.Is(err, natsgo.ErrStreamNotFound) {
		return fmt.Errorf("read %s: %w", MarkerStream, err)
	}
	buckets := bus.CopiedBuckets()
	errs := make([]error, len(buckets))
	var workers sync.WaitGroup
	for i, bucket := range buckets {
		workers.Go(func() {
			errs[i] = open(ctx, conn, js, bucket, replicas)
		})
	}
	workers.Wait()
	for i, err := range errs {
		if err != nil {
			return fmt.Errorf("create %s: %w", buckets[i], err)
		}
	}
	if synced {
		if err := ProvisionSyncedPrivateProjects(js, replicas); err != nil {
			return err
		}
	}
	if _, err := js.AddStream(&natsgo.StreamConfig{Name: MarkerStream, Subjects: []string{markerSubject}, Storage: natsgo.MemoryStorage}); err != nil && !errors.Is(err, natsgo.ErrStreamNameAlreadyInUse) {
		return fmt.Errorf("mark the server as a fixture's (%s): %w", MarkerStream, err)
	}
	return nil
}

func ProvisionURL(t testing.TB, uri string, replicas int, options ...bus.ConnectOption) {
	t.Helper()
	provisionURL(t, uri, replicas, false, options...)
}

func ProvisionSyncedURL(t testing.TB, uri string, replicas int, options ...bus.ConnectOption) {
	t.Helper()
	provisionURL(t, uri, replicas, true, options...)
}

func provisionURL(t testing.TB, uri string, replicas int, synced bool, options ...bus.ConnectOption) {
	t.Helper()
	client := started(t, uri, Answered(t, append([]bus.ConnectOption{bus.WithName("bustest-provision"), bus.WithEnvironment(testnats.SeedOnly(""))}, options...)...))
	defer Close(t, client)
	testnats.AwaitJetStream(t, client.Connection())
	if err := provision(testwait.Context(t), Fixture(client.Connection()), replicas, ensureCopied, synced, testnats.MaxWait(t)); err != nil {
		t.Fatalf("provision %s with the buckets a listener copies: %v", uri, err)
	}
}

func RequireFixtureServer(js natsgo.JetStreamContext) error {
	if _, err := js.StreamInfo(MarkerStream); err != nil {
		return fmt.Errorf("the server holds no %s stream, so no fixture provisioned it (bustest.Provision, the fixturebuckets command): refusing to create or recreate a bucket a listener copies on it: %w", MarkerStream, err)
	}
	return nil
}
