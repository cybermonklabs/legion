<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// Package bustest provides fixtures for tests that run without a listener: it provisions the
// notification stream through testnatsstream and opens test buckets. It also holds the deployed
// stream, checks and drift table used only by listener start tests, the fill for full-stream
// tests, the narrowing of a hub move's quiesce with its restore (narrow.go), the client a test
// opens its bus handles on with the options that hold its bounds to the test's give-up
// (client.go), the naming of a bucket's jetstream answer as its legacy handle names it, for a
// test's jetstream twin of a legacy wrapper (legacy.go), and the close of a client through the
// shared wait.
// The bus's own tests cannot import it (it imports the bus) and keep their own copies: the fixture
// deployedClusterStream, the drift table in internal/bus/stream_replicas_test.go,
// narrowedAsTheQuiesce in internal/bus/adhoc_topic_test.go, answered and movedAtTheGiveUp in
// internal/bus/clock_options_test.go, and closeClient in internal/bus/keeper_test.go. Their
// full-stream tests use testnats.FillStream, except
// TestAFullStreamRefusesAPublishAndKeepsEveryStoredMessage: it fills a single-server stream, where
// nats-server checks the store with no clustered in-flight count, and it reads back every envelope
// it filled by stream sequence. Every test outside package bus takes these from here.
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// Package bustest holds the deployed stream the start tests of envoy-listener and envoy-dispatch
// both begin from, the check each makes of what a start left of it, the drift table each start
// corrects, the fill the full-stream tests begin from, the narrowing of a hub move's quiesce with
// its restore (narrow.go), the client a test opens its bus handles on with the options that hold
// its bounds to the test's give-up (client.go), the naming of a bucket's jetstream answer as its
// legacy handle names it, for a test's jetstream twin of a legacy wrapper (legacy.go), and the
// close of a client through the shared wait.
// The bus's own tests cannot import it (it imports the bus) and keep their own copies: the fixture
// deployedClusterStream, the drift table in internal/bus/stream_replicas_test.go,
// narrowedAsTheQuiesce in internal/bus/adhoc_topic_test.go, answered and movedAtTheGiveUp in
// internal/bus/clock_options_test.go, and closeClient in internal/bus/keeper_test.go. Their
// full-stream tests use testnats.FillStream, except
// TestAFullStreamRefusesAPublishAndKeepsEveryStoredMessage: it fills a single-server stream, where
// nats-server checks the store with no clustered in-flight count, and it reads back every envelope
// it filled by stream sequence. Every test outside package bus takes these from here.
=======
// Package bustest holds the fill the full-stream tests begin from, the narrowing of a hub move's
// quiesce with its restore (narrow.go), the clients whose bounds run on a test's clock (client.go),
// the naming of a bucket's jetstream answer as its legacy handle names it, for a test's jetstream
// twin of a legacy wrapper (legacy.go), and the close of a client through the shared wait. The
// bus's own tests cannot import it (it imports the bus) and keep their own copies:
// narrowedAsTheQuiesce in internal/bus/adhoc_topic_test.go, and answered and movedAtTheGiveUp in
// internal/bus/clock_options_test.go. Their full-stream tests use
// testnats.FillStream, except TestAFullStreamRefusesAPublishAndKeepsEveryStoredMessage: it fills a
// single-server stream, where nats-server checks the store with no clustered in-flight count, and
// it reads back every envelope it filled by stream sequence. Every test outside package bus takes
// these from here.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
//
// It is also the one fixture helper for the stores on a test's or a dev rig's own NATS server
// (fixture.go). No program of a deployment creates a stream or a bucket: the stores open them only
// if they exist, and the provisioning step makes them. A fixture provisions its server instead, in
// one of two ways:
//
//   - a Go test that opens a store in its own process takes its connection through Connect or
//     Fixture, which apply the table to the server once (testnats.Provision);
//   - a rig that starts a listener binary provisions its server before the listener starts: a
//     script through the fixturebuckets command, which applies the whole table
//     (testnats.Provision), and a Go test through testnats.Provisioned, or through Provision or
//     ProvisionURL. The command, Provision and ProvisionURL mark the server as a fixture's
//     (MarkerStream), which refillrig's destructive commands require (RequireFixtureServer).
//
// It holds, too, the fixture of a test whose program connects to stores it no longer makes itself
// (provisioned.go): Provisioned applies the table through testnats.Provisioned, at the server's
// count of copies, and connects with bus.Connect, and ProvisionedWith takes the provisioning's own
// options apart from the client's. The bus's own tests call testnats.Provisioned and bus.Connect
// directly. A bucket a test makes for itself, one no row of the table declares, it creates on its
// own server (testnats.CreateKeyValueOn) and opens as a start does (bus.OpenKeyValueAtStart).
package bustest

import (
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
const (
	// StreamMaxBytes is the deployed stream's byte limit, one every member of a test cluster can
	// reserve.
	StreamMaxBytes = 8 << 20
	// DeployedStreamID is the deployed stream's id (bus.StreamIDMetadataKey).
	DeployedStreamID = "deployed-id"
)

// DeployedThreeCopyStream is the stream as a three-copy deployment with a byte limit
// (StreamMaxBytes) and an id (DeployedStreamID) holds it, discarding old messages as a stream an
// earlier build created does, changed by change.
func DeployedThreeCopyStream(change func(*natsgo.StreamConfig)) natsgo.StreamConfig {
	deployed := natsgo.StreamConfig{
		Name:       bus.Stream,
		Subjects:   bus.StreamCarriedSubjects(),
		Retention:  natsgo.LimitsPolicy,
		MaxAge:     contracts.DeliveryDuplicateWindow,
		Duplicates: contracts.DeliveryDuplicateWindow,
		Discard:    natsgo.DiscardOld,
		Storage:    natsgo.FileStorage,
		Replicas:   3,
		MaxBytes:   StreamMaxBytes,
		Metadata:   map[string]string{bus.StreamIDMetadataKey: DeployedStreamID},
	}
	change(&deployed)
	return deployed
}

// RequireKeptThreeCopyStream fails the test unless after, the DeployedThreeCopyStream after a
// start, holds three copies, the byte limit and every key of before's metadata, its id among them,
// with every subject this binary compiles in and its age, its duplicate window and discard
// corrected to the binary's: a full stream refuses new messages (DiscardNew). A start adds keys of
// its own (the stream's generation), so a key before does not carry is no failure.
func RequireKeptThreeCopyStream(t testing.TB, before natsgo.StreamConfig, after *natsgo.StreamInfo) {
	t.Helper()
	got := after.Config
	if got.Replicas != 3 || testnats.Copies(after.Cluster) != 3 {
		t.Errorf("stream replicas = %d with %d copies, want 3", got.Replicas, testnats.Copies(after.Cluster))
	}
	if got.MaxBytes != StreamMaxBytes || got.Discard != natsgo.DiscardNew {
		t.Errorf("stream byte limit = %d discarding %v, want %d discarding new", got.MaxBytes, got.Discard, StreamMaxBytes)
	}
	kept := true
	for key, value := range before.Metadata {
		kept = kept && got.Metadata[key] == value
	}
	if !kept || got.Metadata[bus.StreamIDMetadataKey] != DeployedStreamID {
		t.Errorf("stream metadata = %v, want the deployed %v kept in it", got.Metadata, before.Metadata)
	}
	if got.MaxAge != contracts.DeliveryDuplicateWindow || got.Duplicates != contracts.DeliveryDuplicateWindow {
		t.Errorf("stream age = %s and duplicate window = %s, want %s", got.MaxAge, got.Duplicates, contracts.DeliveryDuplicateWindow)
	}
	for _, subject := range bus.StreamCarriedSubjects() {
		if !slices.Contains(got.Subjects, subject) {
			t.Errorf("stream subjects = %v, want %s among them", got.Subjects, subject)
		}
	}
}

// StreamDrift is one difference between a deployed stream and the stream a start compiles in, and
// the change that makes a DeployedThreeCopyStream hold it.
type StreamDrift struct {
	Name   string
	Change func(*natsgo.StreamConfig)
}

// StreamDrifts are the three drifts a shared listener's start must correct: a subject the stream
// lacks, an age and a duplicate window of one minute, and no duplicate window at all.
// Only the listener's start tests (cmd/listener/stream_replicas_test.go) range over this table.
// Each call returns a new slice, so changing one entry changes no other caller's run.
func StreamDrifts() []StreamDrift {
	return []StreamDrift{
		{"a changed subject list", func(c *natsgo.StreamConfig) { c.Subjects = c.Subjects[:len(c.Subjects)-1] }},
		{"a one-minute age", func(c *natsgo.StreamConfig) { c.MaxAge, c.Duplicates = time.Minute, time.Minute }},
		{"no duplicate window", func(c *natsgo.StreamConfig) { c.Duplicates = 0 }},
	}
}

// RequireFirstStartAtOneCopyAndNoSecondWrite runs start twice against the single NATS server at
// url and fails the test unless the first start creates each stream in streams, each at one copy,
// and the second start writes nothing to JetStream's API. start runs one whole start and returns
// when that start has done its work. The watch of the API opens before the first start, so a write
// of either start is seen.
//
// The listener's default-settings start test (cmd/listener/stream_replicas_test.go) calls it
// with the streams that start opens. A second start that creates, updates or deletes anything
// writes a stream it should leave as it is.
func RequireFirstStartAtOneCopyAndNoSecondWrite(t testing.TB, url string, streams []string, start func()) {
	t.Helper()
	writes := testnats.WatchStreamWrites(t, url)

	start()
	created := make([]string, 0, len(streams))
	for _, stream := range streams {
		created = append(created, "$JS.API.STREAM.CREATE."+stream)
	}
	if got := writes.Take(t); !slices.Equal(slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(created))) {
		t.Fatalf("the first start wrote %v, want a create of each of %v", got, streams)
	}
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	for _, stream := range streams {
		info, err := js.StreamInfo(stream)
		if err != nil {
			t.Fatalf("read %s: %v", stream, err)
		}
		if info.Config.Replicas != 1 {
			t.Errorf("%s replicas = %d, want 1", stream, info.Config.Replicas)
		}
	}

	start()
	if got := writes.Take(t); len(got) != 0 {
		t.Fatalf("the second start wrote %v, want nothing", got)
	}
}

||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
const (
	// StreamMaxBytes is the deployed stream's byte limit, one every member of a test cluster can
	// reserve.
	StreamMaxBytes = 8 << 20
	// DeployedStreamID is the deployed stream's id (bus.StreamIDMetadataKey).
	DeployedStreamID = "deployed-id"
)

// DeployedThreeCopyStream is the stream as a three-copy deployment with a byte limit
// (StreamMaxBytes) and an id (DeployedStreamID) holds it, discarding old messages as a stream an
// earlier build created does, changed by change.
func DeployedThreeCopyStream(change func(*natsgo.StreamConfig)) natsgo.StreamConfig {
	deployed := natsgo.StreamConfig{
		Name:       bus.Stream,
		Subjects:   bus.StreamCarriedSubjects(),
		Retention:  natsgo.LimitsPolicy,
		MaxAge:     contracts.DeliveryDuplicateWindow,
		Duplicates: contracts.DeliveryDuplicateWindow,
		Discard:    natsgo.DiscardOld,
		Storage:    natsgo.FileStorage,
		Replicas:   3,
		MaxBytes:   StreamMaxBytes,
		Metadata:   map[string]string{bus.StreamIDMetadataKey: DeployedStreamID},
	}
	change(&deployed)
	return deployed
}

// RequireKeptThreeCopyStream fails the test unless after, the DeployedThreeCopyStream after a
// start, holds three copies, the byte limit and every key of before's metadata, its id among them,
// with every subject this binary compiles in and its age, its duplicate window and discard
// corrected to the binary's: a full stream refuses new messages (DiscardNew). A start adds keys of
// its own (the stream's generation), so a key before does not carry is no failure.
func RequireKeptThreeCopyStream(t testing.TB, before natsgo.StreamConfig, after *natsgo.StreamInfo) {
	t.Helper()
	got := after.Config
	if got.Replicas != 3 || testnats.Copies(after.Cluster) != 3 {
		t.Errorf("stream replicas = %d with %d copies, want 3", got.Replicas, testnats.Copies(after.Cluster))
	}
	if got.MaxBytes != StreamMaxBytes || got.Discard != natsgo.DiscardNew {
		t.Errorf("stream byte limit = %d discarding %v, want %d discarding new", got.MaxBytes, got.Discard, StreamMaxBytes)
	}
	kept := true
	for key, value := range before.Metadata {
		kept = kept && got.Metadata[key] == value
	}
	if !kept || got.Metadata[bus.StreamIDMetadataKey] != DeployedStreamID {
		t.Errorf("stream metadata = %v, want the deployed %v kept in it", got.Metadata, before.Metadata)
	}
	if got.MaxAge != contracts.DeliveryDuplicateWindow || got.Duplicates != contracts.DeliveryDuplicateWindow {
		t.Errorf("stream age = %s and duplicate window = %s, want %s", got.MaxAge, got.Duplicates, contracts.DeliveryDuplicateWindow)
	}
	for _, subject := range bus.StreamCarriedSubjects() {
		if !slices.Contains(got.Subjects, subject) {
			t.Errorf("stream subjects = %v, want %s among them", got.Subjects, subject)
		}
	}
}

// StreamDrift is one difference between a deployed stream and the stream a start compiles in, and
// the change that makes a DeployedThreeCopyStream hold it.
type StreamDrift struct {
	Name   string
	Change func(*natsgo.StreamConfig)
}

// StreamDrifts are the three drifts a start must correct: a subject the stream lacks, an age and a
// duplicate window of one minute, and no duplicate window at all. The start tests of
// envoy-listener and envoy-dispatch (cmd/listener/stream_replicas_test.go,
// cmd/dispatch/stream_replicas_test.go) both range over this table. Each call returns a new slice,
// so a caller that changes one entry changes no other caller's run.
func StreamDrifts() []StreamDrift {
	return []StreamDrift{
		{"a changed subject list", func(c *natsgo.StreamConfig) { c.Subjects = c.Subjects[:len(c.Subjects)-1] }},
		{"a one-minute age", func(c *natsgo.StreamConfig) { c.MaxAge, c.Duplicates = time.Minute, time.Minute }},
		{"no duplicate window", func(c *natsgo.StreamConfig) { c.Duplicates = 0 }},
	}
}

// RequireFirstStartAtOneCopyAndNoSecondWrite runs start twice against the single NATS server at
// url and fails the test unless the first start creates each stream in streams, each at one copy,
// and the second start writes nothing to JetStream's API. start runs one whole start and returns
// when that start has done its work. The watch of the API opens before the first start, so a write
// of either start is seen.
//
// The default-settings start tests of envoy-listener and envoy-dispatch
// (cmd/listener/stream_replicas_test.go, cmd/dispatch/stream_replicas_test.go) both call it, each
// with the streams its own binary opens. A second start that creates or updates anything is the
// failure both tests are for: it reconciles a stream it should leave as it is, and a reconcile of
// a deployed stream can lower it.
func RequireFirstStartAtOneCopyAndNoSecondWrite(t testing.TB, url string, streams []string, start func()) {
	t.Helper()
	writes := testnats.WatchStreamWrites(t, url)

	start()
	created := make([]string, 0, len(streams))
	for _, stream := range streams {
		created = append(created, "$JS.API.STREAM.CREATE."+stream)
	}
	if got := writes.Take(t); !slices.Equal(slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(created))) {
		t.Fatalf("the first start wrote %v, want a create of each of %v", got, streams)
	}
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	for _, stream := range streams {
		info, err := js.StreamInfo(stream)
		if err != nil {
			t.Fatalf("read %s: %v", stream, err)
		}
		if info.Config.Replicas != 1 {
			t.Errorf("%s replicas = %d, want 1", stream, info.Config.Replicas)
		}
	}

	start()
	if got := writes.Take(t); len(got) != 0 {
		t.Fatalf("the second start wrote %v, want nothing", got)
	}
}

=======
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
// FillSubject is the subject below which FillStream publishes, one the stream captures.
const FillSubject = "notifications.github.fill"

// FillStream fills the stream client owns until it holds too much to store one more message of one
// byte (testnats.FillStream), on subjects below FillSubject. The test must provision the stream
// with a small byte limit (testnats.WithRowMaxBytes): a stream with none fails the test. The stream
// then refuses every message no smaller than a one-byte fill message, any envelope among them.
func FillStream(t *testing.T, client *bus.Client) {
	t.Helper()
	testnats.FillStream(t, client.JS(), bus.Stream, FillSubject)
}

// Close closes client, as a test's cleanup does once the test is over, or as a test does to end
// what runs on the client's connection the way a lost connection would, through the shared wait:
// a close that never returns fails the test naming the close rather than hanging the binary to its
// timeout.
func Close(t testing.TB, client *bus.Client) {
	t.Helper()
	testwait.Returns(t, "the NATS client to close", client.Close)
}
