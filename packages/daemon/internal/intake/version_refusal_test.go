package intake

import (
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/natsversion"

	"github.com/cybermonklabs/legion/packages/daemon/internal/testnats"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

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
	consumers, err := OpenConsumers(ctx, refused, testpg.ForProject(pool), consumerSpec(&lockedBuffer{}))
	if err == nil {
		t.Fatalf("OpenConsumers on the server announcing v2.10.29 opened %v, want a refusal naming its version", consumers)
	}
	if !strings.Contains(err.Error(), "2.10.29") || !strings.Contains(err.Error(), natsversion.FixedReleases) {
		t.Fatalf("the refusal = %q, want it to name 2.10.29 and %q", err, natsversion.FixedReleases)
	}

	js, _ := testJetStream(t)
	if _, err := OpenConsumers(ctx, js, testpg.ForProject(pool), consumerSpec(&lockedBuffer{})); err != nil {
		t.Fatalf("OpenConsumers on the package's server (%s): %v, want the consumers open", js.Conn().ConnectedServerVersion(), err)
	}
}
