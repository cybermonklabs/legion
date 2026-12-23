package bustest

import (
	"context"
	"errors"
	"fmt"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/topology"
)

// MarkerStream is the stream Provision leaves on a server it provisioned, which marks the server as
// a fixture's own: refillrig's commands that create or recreate a copied bucket refuse a server
// without it (RequireFixtureServer). No deployment creates it.
const MarkerStream = "ENVOY_TEST_FIXTURE"

// markerSubject is the one subject MarkerStream captures; nothing publishes to it.
const markerSubject = "envoy.test.fixture"

// Connect is testnats.Connect, a connection to the test's own server at uri, marked as a fixture's
// (Fixture): a store opened through it creates a copied bucket it finds missing.
func Connect(t testing.TB, uri string) *natsgo.Conn {
	t.Helper()
	return Fixture(testnats.Connect(t, uri))
}

// Fixture marks conn, a connection to a test's own server, as a fixture's
// (bus.CreateCopiedBucketsOn), and returns it.
func Fixture(conn *natsgo.Conn) *natsgo.Conn {
	bus.CreateCopiedBucketsOn(conn)
	return conn
}

// Provision creates every bucket a listener copies on the server conn reaches, with its
// configuration at replicas copies (bus.CreateCopiedBucket), and the marker stream that says the
// server is a fixture's (MarkerStream). A rig runs it on its own server before it starts a listener,
// which creates none of those buckets. It acts once per server: a server that holds the marker
// already is left as it is, so a test that deletes a bucket and starts a listener again on the same
// server finds the bucket still missing. Its requests take nats.go's own wait and its creates no
// bound but the bus's, as a program with no test deadline, the fixturebuckets command, needs; a
// test takes ProvisionURL, whose waits are the test's.
func Provision(conn *natsgo.Conn, replicas int) error {
	return provision(context.Background(), conn, replicas, createCopied)
}

// ProvisionPrivateProjects creates the topology row at the fixture's replica count.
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

// copiedOpen opens bucket, one a listener copies, at replicas copies on conn, creating it when it
// is missing: the one step of provision that Provision and ProvisionURL make differently.
type copiedOpen func(ctx context.Context, conn *natsgo.Conn, js natsgo.JetStreamContext, bucket string, replicas int) error

// createCopied is Provision's copiedOpen: bus.CreateCopiedBucket, whose create ends at ctx or at
// the bus's own start hang guard, the bound a program with no test deadline keeps.
func createCopied(ctx context.Context, conn *natsgo.Conn, js natsgo.JetStreamContext, bucket string, replicas int) error {
	_, err := bus.CreateCopiedBucket(ctx, conn, js, bucket, replicas)
	return err
}

// ensureCopied is ProvisionURL's copiedOpen: the bucket's configuration (bus.CopiedBucketConfig)
// opened through bus.EnsureKeyValue, on conn, a fixture's connection (Fixture) that a client owns.
// EnsureKeyValue creates a copied bucket it finds missing only on such a connection, and it bounds
// the create by the owning client's start hang guard (bus.WithStartHangGuard), where
// bus.CreateCopiedBucket keeps the bus's own 36 s whoever owns the connection.
func ensureCopied(ctx context.Context, conn *natsgo.Conn, js natsgo.JetStreamContext, bucket string, replicas int) error {
	config, ok := bus.CopiedBucketConfig(bucket, replicas)
	if !ok {
		return fmt.Errorf("%s is no bucket a listener copies", bucket)
	}
	_, err := bus.EnsureKeyValue(ctx, conn, js, &config)
	return err
}

// provision is Provision with ctx bounding each bucket's open, which open makes, through a
// JetStream context opened on conn with jsOpts.
func provision(ctx context.Context, conn *natsgo.Conn, replicas int, open copiedOpen, jsOpts ...natsgo.JSOpt) error {
	js, err := conn.JetStream(jsOpts...)
	if err != nil {
		return err
	}
	if _, err := js.StreamInfo(MarkerStream); err == nil {
		return nil
	} else if !errors.Is(err, natsgo.ErrStreamNotFound) {
		return fmt.Errorf("read %s: %w", MarkerStream, err)
	}
	for _, bucket := range bus.CopiedBuckets() {
		if err := open(ctx, conn, js, bucket, replicas); err != nil {
			return fmt.Errorf("create %s: %w", bucket, err)
		}
	}
	if _, err := js.AddStream(&natsgo.StreamConfig{Name: MarkerStream, Subjects: []string{markerSubject}, Storage: natsgo.MemoryStorage}); err != nil && !errors.Is(err, natsgo.ErrStreamNameAlreadyInUse) {
		return fmt.Errorf("mark the server as a fixture's (%s): %w", MarkerStream, err)
	}
	return nil
}

// ProvisionURL is Provision of the server at uri, a test's own, through a client of its own that it
// closes before it returns (Close), so the server's connections are as the test left them. The
// client is dialled and made ready as Client's is (started, testnats.AwaitJetStream), and it reads no
// credential or proxy from the process's environment: it takes an empty one
// (bus.WithEnvironment(testnats.SeedOnly(""))), as testnats.Connect reads none. A server that
// admits no client without a credential is given one in options
// (bus.WithEnvironment(testnats.SeedOnly(seed))), which win over that empty one. A failed
// provisioning fails t.
//
// The waits it sets are the test's, not a margin a loaded runner can pass with nothing wrong: the
// client is built through Answered, so, while the test's give-up is still ahead, its request wait
// (bus.WithRequestWait) and start hang guard are the time left to that give-up unless options
// override them; its JetStream requests, the marker read among them, each wait the span
// testnats.MaxWait reads once, as provisioning starts, to the end of a wait on the server's own
// fact, not nats.go's own five seconds; and each bucket is created through bus.EnsureKeyValue
// (ensureCopied), whose create ends at the test's give-up (testwait.Context) or the client's guard,
// where bus.CreateCopiedBucket's ends at the bus's own 36 s.
func ProvisionURL(t testing.TB, uri string, replicas int, options ...bus.ConnectOption) {
	t.Helper()
	client := started(t, uri, Answered(t, append([]bus.ConnectOption{bus.WithName("bustest-provision"), bus.WithEnvironment(testnats.SeedOnly(""))}, options...)...))
	defer Close(t, client)
	testnats.AwaitJetStream(t, client.Connection())
	if err := provision(testwait.Context(t), Fixture(client.Connection()), replicas, ensureCopied, testnats.MaxWait(t)); err != nil {
		t.Fatalf("provision %s with the buckets a listener copies: %v", uri, err)
	}
}

// RequireFixtureServer answers an error unless the server js reaches holds the marker Provision
// leaves (MarkerStream): a command that creates or deletes a copied bucket outside `envoy-infra
// buckets` runs only on a server a fixture provisioned.
func RequireFixtureServer(js natsgo.JetStreamContext) error {
	if _, err := js.StreamInfo(MarkerStream); err != nil {
		return fmt.Errorf("the server holds no %s stream, so no fixture provisioned it (bustest.Provision, the fixturebuckets command): refusing to create or recreate a bucket a listener copies on it: %w", MarkerStream, err)
	}
	return nil
}
