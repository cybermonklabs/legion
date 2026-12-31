package intake

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testnatscallout"
	"github.com/sjawhar/envoy/testnatsstream"
	"github.com/sjawhar/legion/daemon/internal/natsauth"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestAScopedDaemonReadsItsPrivateWakesFromTheStreamTheListenerMakes(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	spec := consumerSpec(&lockedBuffer{})
	spec.Scoped = true
	hub := testnatscallout.Start(t, "daemon/-/-="+daemonGrantAccount, readDaemonGrantToken,
		testnatscallout.DaemonProjects(daemonGrantAccount, spec.Project))
	admin, err := jetstream.New(hub.Admin(t))
	if err != nil {
		t.Fatal(err)
	}
	stream, err := admin.CreateStream(ctx, jetstream.StreamConfig{Name: notificationStream, Subjects: testnatsstream.Subjects()})
	if err != nil {
		t.Fatal(err)
	}
	conn, err := natsauth.ConnectService([]string{hub.URL()}, daemonGrantTokenFile(t),
		natsauth.ServiceTokenFileKey, t.Name(), nats.CustomInboxPrefix(natsgrant.InboxPrefix(daemonGrantAccount)))
	if err != nil {
		t.Fatalf("connect the scoped daemon: %v\n%s", err, hub.ServiceLog())
	}
	t.Cleanup(conn.Close)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	consumers := openIntake(t, js, migratedPool(t), spec)
	t.Cleanup(consumers.Close)
	facts := make(chan Fact, 4)
	runConsumers(t, consumers, handlerFunc(func(_ context.Context, _ pgx.Tx, fact Fact) (Result, error) {
		facts <- fact
		return Result{}, nil
	}))

	const subject, reader, session = "private.CAPTURE.notifications.legion.wake", "legion-go-CAPTURE-private-wake", "ses_private_wake"
	report := func(id, kind string) {
		t.Helper()
		sent := publish(t, admin, subject, envelopeJSON(t, id, "envoy",
			fmt.Sprintf(`{"kind":%q,"path":"new","session":%q,"at":%d}`, kind, session, time.Now().UnixMilli())))
		assertAcknowledgedThrough(t, stream, reader, sent)
	}
	report("private-delivery-ready", "delivery_ready")
	report("private-agent-wake", ListenerWakeAgent)
	fact := testwait.Receive(t, "the daemon to apply its private wake", facts)
	if wake, ok := fact.(ListenerWake); !ok || wake.Kind != ListenerWakeAgent || wake.Session != session {
		t.Fatalf("the first fact = %#v, want the agent wake of %s: a delivery_ready report is none", fact, session)
	}
	if len(facts) != 0 {
		t.Fatalf("the daemon applied %#v after the agent wake, want nothing more", <-facts)
	}
}
