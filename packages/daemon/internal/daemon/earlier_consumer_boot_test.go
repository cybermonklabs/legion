package daemon

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/testnatscallout"

	"github.com/cybermonklabs/legion/packages/daemon/internal/natsauth"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testnkeys"
)

// A boot whose consumer open fails names that failure, and never the delete of the consumer the
// daemon's earlier releases made, which the grant the NATS auth service answers a daemon with
// (natsgrant.Daemon()) refuses. NATS keeps a refused publish as the connection's last error, and
// the workflow's connect folds that error into its own when the intake fails to open
// (natsauth.WithLastError), where natsauth.Unreachable then reads it as a permission the server
// refuses, which no wait fixes. So the delete comes after the three opens (intake's
// OpenConsumers), where nothing fails after it.
//
// The stream holds the project's earlier consumer and allows no more consumers, so the boot's
// first create, the Dispatch durable's, is refused with 10026, maximum consumers limit reached,
// within the boot attempt's bound. The boot fails naming that limit; its error neither names the
// earlier consumer's delete nor matches nats.ErrPermissionViolation; and the earlier consumer is
// still on the stream.
func TestABootWhoseConsumerOpenFailsDoesNotNameTheRefusedEarlierDelete(t *testing.T) {
	t.Parallel()
	hub := testnatscallout.Start(t, tokenServices, readServiceToken)
	admin, err := jetstream.New(hub.Admin(t))
	if err != nil {
		t.Fatalf("open JetStream as the hub's admin: %v", err)
	}
	stream, err := admin.CreateStream(t.Context(), jetstream.StreamConfig{Name: "ENVOY_NOTIFICATIONS", Subjects: []string{"notifications.>"}, MaxConsumers: 1})
	if err != nil {
		t.Fatalf("create the notification stream as the hub's admin: %v", err)
	}
	if _, err := stream.CreateConsumer(t.Context(), jetstream.ConsumerConfig{
		Durable: earlierGrantConsumer, FilterSubject: "notifications.dispatch.server.started", AckPolicy: jetstream.AckExplicitPolicy,
	}); err != nil {
		t.Fatalf("create %s as the hub's admin: %v", earlierGrantConsumer, err)
	}
	cfg := daemonGrantConfig(hub.URL())
	credential, err := natsauth.DaemonCredential("", tokenFile(t, testnkeys.ServiceToken(tokenAccount, time.Now().Add(time.Hour))), cfg.NatsURLs, "", lookup(nil))
	if err != nil {
		t.Fatalf("DaemonCredential of nats_daemon_service_token_file: %v", err)
	}
	nc, err := chooseNATSConnection(credential, "")
	if err != nil {
		t.Fatalf("chooseNATSConnection of the service token: %v", err)
	}
	w := grantWorkflow(t, &syncBuffer{})

	boot, cancel := context.WithTimeout(t.Context(), bootTimeout)
	defer cancel()
	err = w.connect(boot, cfg, nc)
	if err == nil {
		w.closeNATS()
		t.Fatal("the boot opened its consumers on a stream that allows no more")
	}
	if !strings.Contains(err.Error(), "maximum consumers limit") {
		t.Fatalf("the boot error = %v, want the Dispatch durable's create refused for the stream's consumer limit", err)
	}
	if strings.Contains(err.Error(), earlierDeleteGrantSubject) || errors.Is(err, nats.ErrPermissionViolation) {
		t.Fatalf("the boot error = %v, which names the refused delete of %s as its cause: that delete caused nothing", err, earlierGrantConsumer)
	}
	if _, err := stream.Consumer(t.Context(), earlierGrantConsumer); err != nil {
		t.Fatalf("%s, which the daemon's grant may not delete, is gone: %v", earlierGrantConsumer, err)
	}
}
