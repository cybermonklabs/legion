package daemon

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testnatscallout"

	"github.com/sjawhar/legion/daemon/internal/natsauth"
	"github.com/sjawhar/legion/daemon/internal/testnkeys"
)

// A boot whose consumer open fails names that failure, not the delete of the obsolete consumer.
// The unscoped daemon answer refuses that delete. NATS keeps a refused publish as the
// connection's last error. If intake fails to open, workflow.connect can add that error to
// its own (natsauth.WithLastError), which natsauth.Unreachable then reads as a permission
// error. Intake sends the delete only after the public opens and private create attempts.
//
// The stream holds the project's earlier consumer and allows no more consumers, so the boot's
// first create, the Dispatch durable's, is refused with 10026, maximum consumers limit reached,
// within the boot attempt's bound. The boot fails naming that limit; its error neither names the
// earlier consumer's delete nor matches nats.ErrPermissionViolation; and the earlier consumer is
// still on the stream.
func TestABootWhoseConsumerOpenFailsDoesNotNameTheRefusedEarlierDelete(t *testing.T) {
	t.Parallel()
	hub := testnatscallout.Start(t, tokenServices, readServiceToken)
	cfg := daemonGrantConfig(hub.URL())
	earlier := natsgrant.DaemonEarlierConsumers(cfg.Project)
	admin, err := jetstream.New(hub.Admin(t))
	if err != nil {
		t.Fatalf("open JetStream as the hub's admin: %v", err)
	}
	stream, err := admin.CreateStream(t.Context(), jetstream.StreamConfig{
		Name: "ENVOY_NOTIFICATIONS", Subjects: testnatscallout.NotificationStreamSubjects(), MaxConsumers: len(earlier),
	})
	if err != nil {
		t.Fatalf("create the notification stream as the hub's admin: %v", err)
	}
	for _, name := range earlier {
		if _, err := stream.CreateConsumer(t.Context(), jetstream.ConsumerConfig{
			Durable: name, FilterSubject: "notifications.dispatch.server.started", AckPolicy: jetstream.AckExplicitPolicy,
		}); err != nil {
			t.Fatalf("create %s as the hub's admin: %v", name, err)
		}
	}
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
	if errors.Is(err, nats.ErrPermissionViolation) {
		t.Fatalf("the boot error = %v, want no permission violation", err)
	}
	for _, name := range earlier {
		if strings.Contains(err.Error(), earlierDeleteSubjectPrefix+name) {
			t.Errorf("the boot error = %v, which names the delete of %s as its cause", err, name)
		}
		if _, err := stream.Consumer(t.Context(), name); err != nil {
			t.Errorf("%s, which the daemon's grant may not delete, is gone: %v", name, err)
		}
	}
}
