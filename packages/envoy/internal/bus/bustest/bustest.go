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
