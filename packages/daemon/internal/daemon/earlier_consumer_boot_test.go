package daemon

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testnatscallout"
)

// A boot whose consumer open fails names that failure, not the delete of the obsolete consumer.
// The daemon connects by its seed as the static user an older hub renders, holding
// natsgrant.Daemon(), which grants no consumer delete, so that delete is refused. NATS keeps a
// refused publish as the connection's last error. If intake fails to open, workflow.connect can add
// that error to its own (natsauth.WithLastError), which natsauth.Unreachable then reads as a
// permission error. Intake sends the delete only after the public opens and private create attempts.
//
// The stream has room only for the obsolete durable. The Dispatch create hits that limit.
// The boot reports the create failure, and the obsolete durable stays on the stream.
func TestABootWhoseConsumerOpenFailsDoesNotNameTheRefusedEarlierDelete(t *testing.T) {
	t.Parallel()
	server := startDaemonGrantHub(t, natsgrant.Daemon())
	cfg := daemonGrantConfig(server.url)
	earlier := natsgrant.DaemonEarlierConsumers(cfg.Project)
	if len(earlier) != 1 || earlier[0] != "legion-go-"+cfg.Project+"-dispatch-server" {
		t.Fatalf("earlier consumers = %q, want only the Dispatch server durable", earlier)
	}
	stream, err := server.js.CreateStream(t.Context(), jetstream.StreamConfig{
		Name: "ENVOY_NOTIFICATIONS", Subjects: testnatscallout.NotificationStreamSubjects(), MaxConsumers: len(earlier),
	})
	if err != nil {
		t.Fatalf("create the notification stream as the hub's admin: %v", err)
	}
	createEarlierConsumers(t, stream, earlier)
	w := grantWorkflow(t, &syncBuffer{})

	boot, cancel := context.WithTimeout(t.Context(), bootTimeout)
	defer cancel()
	err = w.connect(boot, cfg, natsConnection{seed: server.seed})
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
		if strings.Contains(err.Error(), consumerAPI("DELETE", name)) {
			t.Errorf("the boot error = %v, which names the delete of %s as its cause", err, name)
		}
		if _, err := stream.Consumer(t.Context(), name); err != nil {
			t.Errorf("%s, which the daemon's grant may not delete, is gone: %v", name, err)
		}
	}
}
