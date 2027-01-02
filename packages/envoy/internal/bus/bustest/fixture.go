package bustest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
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
	return provision(context.Background(), conn, replicas, createCopied, true)
}

func ProvisionOn(t testing.TB, conn *natsgo.Conn, replicas int) error {
	t.Helper()
	return provision(testwait.Context(t), conn, replicas, createCopied, true, testnats.MaxWait(t))
}

// ProvisionOnWithDeclaredKeptNotices provisions the fixture's copied buckets on a hub whose
// declared topology has already created the kept-notices stream and its durable.
func ProvisionOnWithDeclaredKeptNotices(t testing.TB, conn *natsgo.Conn, replicas int) error {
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

func MarkPrivateProjectsSynced(js natsgo.JetStreamContext) error {
	kv, err := js.KeyValue(topology.PrivateProjectsBucket)
	if err != nil {
		return fmt.Errorf("open %s: %w", topology.PrivateProjectsBucket, err)
	}
	if _, err := kv.Put(bus.PrivateProjectsSyncedKey, []byte(time.Now().UTC().Format(time.RFC3339Nano))); err != nil {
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

// ProvisionKeptNotices makes the kept-notices stream and Dispatch's durable from their declared
// row (topology.KeptNoticesStream), as the topology Job makes them, with replicas copies and a
// byte limit a test server holds. Each request takes requests, where provision passes the test's
// bounded context as it does for its own requests.
func ProvisionKeptNotices(js natsgo.JetStreamContext, replicas int, requests ...natsgo.JSOpt) error {
	for _, row := range topology.Declared() {
		if row.Name() != topology.KeptNoticesStream {
			continue
		}
		config := row.Config()
		config.Replicas = replicas
		config.MaxBytes = 4 << 20
		if _, err := js.AddStream(&config, requests...); err != nil {
			return fmt.Errorf("provision fixture stream %s: %w", row.Name(), err)
		}
		for _, consumer := range row.Consumers {
			cfg := consumer.Config
			if _, err := js.AddConsumer(row.Name(), &cfg, requests...); err != nil {
				return fmt.Errorf("provision fixture consumer %s on %s: %w", cfg.Durable, row.Name(), err)
			}
		}
		return nil
	}
	return fmt.Errorf("the topology declares no %s", topology.KeptNoticesStream)
}

type copiedOpen func(ctx context.Context, conn *natsgo.Conn, js natsgo.JetStreamContext, bucket string, replicas int) error

func createCopied(ctx context.Context, conn *natsgo.Conn, js natsgo.JetStreamContext, bucket string, replicas int) error {
	_, err := bus.CreateCopiedBucket(ctx, conn, js, bucket, replicas)
	return err
}

func provision(ctx context.Context, conn *natsgo.Conn, replicas int, open copiedOpen, provisionNotices bool, jsOpts ...natsgo.JSOpt) error {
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
	if provisionNotices {
		if err := ProvisionKeptNotices(js, replicas, requests...); err != nil {
			return err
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
	if err := provision(ctx, conn, replicas, createCopied, true, testnats.MaxWait(t)); err != nil {
		t.Fatalf("provision %s with the operator-managed buckets: %v", uri, err)
	}
}

// AgeRegistration dates the stored registration of session back by age. A listener judges by that
// registration alone whether a session is live, unresponsive or gone.
func AgeRegistration(t testing.TB, js natsgo.JetStreamContext, session string, age time.Duration) {
	t.Helper()
	sessions, err := js.KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatalf("open %s: %v", bus.SessionBucket, err)
	}
	entry, err := sessions.Get(session)
	if err != nil {
		t.Fatalf("read the registration of %s: %v", session, err)
	}
	var registration map[string]json.RawMessage
	if err := json.Unmarshal(entry.Value(), &registration); err != nil {
		t.Fatalf("read the registration of %s: %v", session, err)
	}
	registration["updated_at"] = json.RawMessage(strconv.FormatInt(time.Now().Add(-age).UnixMilli(), 10))
	aged, err := json.Marshal(registration)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sessions.Update(session, aged, entry.Revision()); err != nil {
		t.Fatalf("date the registration of %s back: %v", session, err)
	}
}

func RequireFixtureServer(js natsgo.JetStreamContext) error {
	if _, err := js.StreamInfo(MarkerStream); err != nil {
		return fmt.Errorf("the server holds no %s stream, so no fixture provisioned it (bustest.Provision, the fixturebuckets command): refusing to create or recreate an operator-managed bucket on it: %w", MarkerStream, err)
	}
	return nil
}
