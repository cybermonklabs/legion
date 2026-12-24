package bustest

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	"github.com/sjawhar/envoy/internal/testwait"
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
=======
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
)

// MarkerStream is the stream Provision leaves on a server it provisioned, which marks the server as
// a fixture's own: refillrig's commands that create or recreate a copied bucket refuse a server
// without it (RequireFixtureServer). No deployment creates it.
const MarkerStream = "ENVOY_TEST_FIXTURE"

// markerSubject is the one subject MarkerStream captures; nothing publishes to it.
const markerSubject = "envoy.test.fixture"

// provisionWait bounds one provisioning of a fixture's server (provisionOnce), which no caller's
// context bounds: the table's every store made on a lone in-process server takes well under a
// second, and a cluster's elections a few seconds more.
const provisionWait = time.Minute

// Connect is testnats.Connect, a connection to the test's own server at uri, whose server it has
// provisioned (Fixture), so a store opened through it finds its bucket.
func Connect(t testing.TB, uri string) *natsgo.Conn {
	t.Helper()
	return Fixture(testnats.Connect(t, uri))
}

// Fixture provisions the server conn reaches, a test's own, with the table at one copy (each byte
// limit under testnats.FixtureMaxBytesCap) unless a provisioning ran there already
// (provisionOnce), and returns conn. No program creates a bucket, so a test that opens a store in
// its own process provisions its server first, as a deployment's provisioning step does. A
// provisioning that fails panics, naming the server: Fixture takes no testing.TB, and a test whose
// server it could not provision has nothing to run on.
func Fixture(conn *natsgo.Conn) *natsgo.Conn {
	if err := provisionOnce(conn, testnats.WithReplicas(1), testnats.WithMaxBytesCap(testnats.FixtureMaxBytesCap)); err != nil {
		panic(fmt.Sprintf("bustest.Fixture: provision %s: %v", conn.ConnectedUrlRedacted(), err))
	}
	return conn
}

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// Provision creates every bucket a listener copies on the server conn reaches, with its
// configuration at replicas copies (bus.CreateCopiedBucket), and the marker stream that says the
// server is a fixture's (MarkerStream). A rig runs it on its own server before it starts a listener,
// which creates none of those buckets. It acts once per server: a server that holds the marker
// already is left as it is, so a test that deletes a bucket and starts a listener again on the same
// server finds the bucket still missing. Its requests take nats.go's own wait and its creates no
// bound but the bus's, as a program with no test deadline, the fixturebuckets command, needs; a
// test takes ProvisionURL, whose waits are the test's.
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// Provision creates every bucket a listener copies on the server conn reaches, with its
// configuration at replicas copies (bus.CreateCopiedBucket), and the marker stream that says the
// server is a fixture's (MarkerStream). A rig runs it on its own server before it starts a listener,
// which creates none of those buckets. It acts once per server: a server that holds the marker
// already is left as it is, so a test that deletes a bucket and starts a listener again on the same
// server finds the bucket still missing.
=======
// Provision provisions the server conn reaches with the table at replicas copies (each byte limit
// under testnats.FixtureMaxBytesCap) and leaves the marker stream that says the server is a
// fixture's (MarkerStream). A rig runs it on its own server before it starts a listener, which
// creates no store. It acts once per server: a server that holds the marker already is left as it
// is, so a test that deletes a bucket and starts a listener again on the same server finds the
// bucket still missing.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
func Provision(conn *natsgo.Conn, replicas int) error {
	return provision(context.Background(), conn, replicas, createCopied)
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
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	for _, bucket := range bus.CopiedBuckets() {
		if err := open(ctx, conn, js, bucket, replicas); err != nil {
			return fmt.Errorf("create %s: %w", bucket, err)
		}
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	for _, bucket := range bus.CopiedBuckets() {
		if _, err := bus.CreateCopiedBucket(context.Background(), conn, js, bucket, replicas); err != nil {
			return fmt.Errorf("create %s: %w", bucket, err)
		}
=======
	if err := provisionOnce(conn, testnats.WithReplicas(replicas), testnats.WithMaxBytesCap(testnats.FixtureMaxBytesCap)); err != nil {
		return err
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	}
	return Mark(js)
}

// provisionOnce applies the table to the server conn reaches with opts (testnats.Provision),
// unless the notification stream there carries the table's version (topology.VersionMetadataKey):
// the first provisioning of a server decides its copies and its byte limits, as a deployment's one
// provisioning step does, and a later fixture of the same test changes none of them, so a stream
// one fixture made small for a full-stream test stays small. Each of Apply's refusals is taken as
// the server's own settings standing (provisionedOrRefused), since a store a test made at more
// copies or a higher limit than a later fixture asks for is the test's. It leaves out the session
// consumers' selection bucket (testnats.WithoutSessionConsumersBucket), which no fixture made
// before the provisioning step stood in for the owning start: the operator's create-bucket makes
// that bucket with its sentinel, a test that needs it makes it so
// (consumernames.CreateSessionBucket), and a listener in the fixed naming mode runs today's names
// on a server that holds none.
func provisionOnce(conn *natsgo.Conn, opts ...testnats.ProvisionOption) error {
	js, err := conn.JetStream()
	if err != nil {
		return err
	}
	if info, err := js.StreamInfo(bus.Stream); err == nil && info.Config.Metadata[topology.VersionMetadataKey] != "" {
		return nil
	} else if err != nil && !errors.Is(err, natsgo.ErrStreamNotFound) {
		return fmt.Errorf("read %s: %w", bus.Stream, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), provisionWait)
	defer cancel()
	_, err = testnats.Provision(ctx, conn, append(opts, testnats.WithoutSessionConsumersBucket())...)
	return provisionedOrRefused(err)
}

// provisionedOrRefused is err, a provisioning's, or nil when every error it joins is one of Apply's
// refusals (internal/topology's Refusal): a store whose copies, age or limits are above what this
// provisioning declares, or whose byte limit sits below its stored bytes, which the provisioning
// leaves as it is.
func provisionedOrRefused(err error) error {
	if refusalsOnly(err) {
		return nil
	}
	return err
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

// Mark makes the marker stream that says the server js reaches is a fixture's (MarkerStream), and
// leaves one the server holds already as it is. Provision ends with it, and so does the
// fixturebuckets command, once it has applied the table.
func Mark(js natsgo.JetStreamContext) error {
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
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	client := started(t, uri, Answered(t, append([]bus.ConnectOption{bus.WithName("bustest-provision"), bus.WithEnvironment(testnats.SeedOnly(""))}, options...)...))
	defer Close(t, client)
	testnats.AwaitJetStream(t, client.Connection())
	if err := provision(testwait.Context(t), Fixture(client.Connection()), replicas, ensureCopied, testnats.MaxWait(t)); err != nil {
		t.Fatalf("provision %s with the buckets a listener copies: %v", uri, err)
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	conn := testnats.Connect(t, uri, opts...)
	defer conn.Close()
	if err := Provision(conn, replicas); err != nil {
		t.Fatalf("provision %s with the buckets a listener copies: %v", uri, err)
=======
	conn := testnats.Connect(t, uri, opts...)
	defer conn.Close()
	if err := Provision(conn, replicas); err != nil {
		t.Fatalf("provision %s with the table: %v", uri, err)
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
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
