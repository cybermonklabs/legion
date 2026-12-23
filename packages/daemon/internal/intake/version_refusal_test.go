package intake

import (
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/logtest"
	"github.com/sjawhar/envoy/natsversion"

	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The daemon opens no consumer on a NATS server that can skip a message on a consumer filtering
// on a wildcard and a literal at the same token: OpenConsumers answers an error naming the
// server's version and the fixed releases (natsversion.Refusal), and the daemon's boot ends on it.
// nats-server v2.10.29 is such a server. OpenConsumers decides on the version the connection
// reports (natsversion.ConnectedRefusal), so the server here announces v2.10.29 to its clients
// (testnats.StartAnnouncing); without the refusal it would open the consumers, being the linked
// release, and the row would fail. The control is the package's own server, the clustered hub's
// v2.15.3, on which the same call opens the consumers.
func TestOpenConsumersRefusesAServerThatSkipsAFilter(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ctx := testwait.Context(t)

	_, url := testnats.StartAnnouncing(t, "2.10.29")
	conn, err := nats.Connect(url, nats.Name(t.Name()))
	if err != nil {
		t.Fatalf("connect to the server announcing v2.10.29: %v", err)
	}
	t.Cleanup(conn.Close)
	refused, err := jetstream.New(conn)
	if err != nil {
		t.Fatalf("JetStream on the server announcing v2.10.29: %v", err)
	}
	if _, err := refused.CreateStream(ctx, jetstream.StreamConfig{Name: notificationStream, Subjects: []string{"notifications.>"}}); err != nil {
		t.Fatalf("create the stream on the server announcing v2.10.29: %v", err)
	}
	consumers, err := OpenConsumers(ctx, refused, testpg.ForProject(pool), consumerSpec(&logtest.Buffer{}))
	if err == nil {
		t.Fatalf("OpenConsumers on the server announcing v2.10.29 opened %v, want a refusal naming its version", consumers)
	}
	if !strings.Contains(err.Error(), "2.10.29") || !strings.Contains(err.Error(), natsversion.FixedReleases) {
		t.Fatalf("the refusal = %q, want it to name 2.10.29 and %q", err, natsversion.FixedReleases)
	}

	js, _ := testJetStream(t)
	if _, err := OpenConsumers(ctx, js, testpg.ForProject(pool), consumerSpec(&logtest.Buffer{})); err != nil {
		t.Fatalf("OpenConsumers on the package's server (%s): %v, want the consumers open", js.Conn().ConnectedServerVersion(), err)
	}
}
