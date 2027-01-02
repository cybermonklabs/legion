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

// Fixture marks conn as a fixture's, on which the bus creates the operator-managed buckets. It
// creates none there in a build without the tag testhooks: a test that runs in that build too and
// needs one calls ProvisionOn.
func Fixture(conn *natsgo.Conn) *natsgo.Conn {
	markFixture(conn)
	return conn
}

func Provision(conn *natsgo.Conn, replicas int) error {
	return provision(context.Background(), conn, replicas, createCopied)
}

func ProvisionOn(t testing.TB, conn *natsgo.Conn, replicas int) error {
	t.Helper()
	return provision(testwait.Context(t), conn, replicas, createCopied, testnats.MaxWait(t))
}

func ProvisionPrivateProjects(js natsgo.JetStreamContext, replicas int) error {
	return provisionBucket(js, replicas, topology.PrivateProjectsBucket)
}

func provisionBucket(js natsgo.JetStreamContext, replicas int, bucket string) error {
	for _, row := range topology.Declared() {
		if row.Name() == "KV_"+bucket {
			config := row.Config()
			config.Replicas, config.Metadata = replicas, map[string]string{bus.StreamIDMetadataKey: DeployedStreamID}
			_, err := js.AddStream(&config)
			return err
		}
	}
	return fmt.Errorf("topology does not declare %s", bucket)
}

func MarkPrivateProjectsSynced(js natsgo.JetStreamContext) error {
	kv, err := js.KeyValue(topology.PrivateProjectsBucket)
	if err != nil {
		return fmt.Errorf("open %s: %w", topology.PrivateProjectsBucket, err)
	}
	var last uint64
	switch before, err := kv.Get(bus.PrivateProjectsSyncedKey); {
	case err == nil:
		last = before.Revision()
	case !errors.Is(err, natsgo.ErrKeyNotFound):
		return fmt.Errorf("read %s in %s: %w", bus.PrivateProjectsSyncedKey, topology.PrivateProjectsBucket, err)
	}
	if _, err := kv.Update(bus.PrivateProjectsSyncedKey, []byte(time.Now().UTC().Format(time.RFC3339Nano)), last); err != nil {
		return fmt.Errorf("write %s in %s: %w", bus.PrivateProjectsSyncedKey, topology.PrivateProjectsBucket, err)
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

// Buckets are the buckets that the fixture makes: those that the operator makes for a deployment
// (bus.CopiedBuckets) and the two in which Dispatch looks up who holds a role, which no program makes.
func Buckets() []string {
	return append([]string{bus.RoleClaimBucket, bus.SessionBucket}, bus.CopiedBuckets()...)
}

func createCopied(ctx context.Context, conn *natsgo.Conn, js natsgo.JetStreamContext, bucket string, replicas int) error {
	config := natsgo.KeyValueConfig{Bucket: bucket, Replicas: replicas, Storage: natsgo.FileStorage}
	switch bucket {
	case bus.SessionBucket:
		config.TTL = bus.SessionBucketMaxAge
	case bus.RoleClaimBucket:
	default:
		_, err := bus.CreateCopiedBucket(ctx, conn, js, bucket, replicas)
		return err
	}
	_, err := js.CreateKeyValue(&config)
	if errors.Is(err, natsgo.ErrStreamNameAlreadyInUse) {
		return nil
	}
	return err
}

func provision(ctx context.Context, conn *natsgo.Conn, replicas int, open copiedOpen, jsOpts ...natsgo.JSOpt) error {
	var requests []natsgo.JSOpt
	if end, bounded := ctx.Deadline(); bounded {
		left := time.Until(end)
		if left <= 0 {
			return context.DeadlineExceeded
		}
		jsOpts = append(jsOpts, natsgo.MaxWait(left))
		requests = append(requests, natsgo.Context(ctx))
	}
	js, err := conn.JetStream(jsOpts...)
	if err != nil {
		return err
	}
	if _, err := js.StreamInfo(MarkerStream, requests...); err == nil {
		return nil
	} else if !errors.Is(err, natsgo.ErrStreamNotFound) {
		return fmt.Errorf("read %s: %w", MarkerStream, err)
	}
	buckets := Buckets()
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
	if _, err := js.AddStream(&natsgo.StreamConfig{Name: MarkerStream, Subjects: []string{markerSubject}, Storage: natsgo.MemoryStorage}, requests...); err != nil && !errors.Is(err, natsgo.ErrStreamNameAlreadyInUse) {
		return fmt.Errorf("mark the server as a fixture's (%s): %w", MarkerStream, err)
	}
	return nil
}

func ProvisionURL(t testing.TB, uri string, replicas int, options ...bus.ConnectOption) {
	t.Helper()
	client := started(t, uri, Answered(t, append([]bus.ConnectOption{bus.WithName("bustest-provision"), bus.WithEnvironment(testnats.SeedOnly(""))}, options...)...))
	defer Close(t, client)
	conn := client.Connection()
	ctx := testwait.Context(t)
	if _, bounded := ctx.Deadline(); bounded {
		js, err := conn.JetStream()
		if err != nil {
			t.Fatalf("open JetStream at %s: %v", uri, err)
		}
		testwait.Until(t, fmt.Sprintf("JetStream at %s to answer the fixture", uri), func() (error, bool) {
			_, err := js.AccountInfo(natsgo.Context(ctx))
			return err, err == nil
		})
	} else {
		testnats.AwaitJetStream(t, conn)
	}
	if err := provision(ctx, conn, replicas, createCopied, testnats.MaxWait(t)); err != nil {
		t.Fatalf("provision %s with the operator-managed buckets: %v", uri, err)
	}
}

func RequireFixtureServer(js natsgo.JetStreamContext) error {
	if _, err := js.StreamInfo(MarkerStream); err != nil {
		return fmt.Errorf("the server holds no %s stream, so no fixture provisioned it (bustest.Provision, the fixturebuckets command): refusing to create or recreate an operator-managed bucket on it: %w", MarkerStream, err)
	}
	return nil
}
