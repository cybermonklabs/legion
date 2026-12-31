package intake

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/daemon/internal/natsauth"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testnats"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestABootWaitsOutACutWhileItOpensTheConsumers(t *testing.T) {
	t.Parallel()
	r := newCutRig(t)
	cutting := &cutOnStream{JetStream: r.js, cut: r.cut}
	if _, err := OpenConsumers(context.Background(), cutting, testpg.ForProject(r.pool), r.spec); err == nil {
		t.Fatal("OpenConsumers on a cut connection opened the consumers")
	} else if !natsauth.Unreachable(err) {
		t.Fatalf("OpenConsumers while cut = %v, which natsauth.Unreachable does not call transient: the boot would exit rather than wait", err)
	}
	if !cutting.done {
		t.Fatal("OpenConsumers never asked for a consumer, so the row cut nothing")
	}
	r.restoreAndOpen(t)
}

func TestABootWaitsOutACutBeforeItReadsTheServersVersion(t *testing.T) {
	t.Parallel()
	r := newCutRig(t)
	r.cut()
	attempt, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	_, err := OpenConsumers(attempt, r.js, testpg.ForProject(r.pool), r.spec)
	cancel()
	if err == nil {
		t.Fatal("OpenConsumers on a cut connection opened the consumers")
	}
	if !natsauth.Unreachable(err) {
		t.Fatalf("OpenConsumers cut before the version read = %v, which natsauth.Unreachable does not call transient: the boot would exit rather than wait", err)
	}
	r.restoreAndOpen(t)
}

type cutRig struct {
	pool *pgxpool.Pool
	conn *nats.Conn
	js   jetstream.JetStream
	p    *testnats.CutProxy
	spec ConsumerSpec
	cut  func()
}

func newCutRig(t *testing.T) *cutRig {
	t.Helper()
	r := &cutRig{pool: migratedPool(t), spec: consumerSpec(&lockedBuffer{})}
	admin := testnats.JetStream(t)
	testnats.CreateStream(t, admin, jetstream.StreamConfig{Name: notificationStream, Subjects: []string{"notifications.>"}})
	r.p = testnats.NewCutProxy(t, strings.TrimPrefix(admin.Conn().ConnectedUrl(), "nats://"))
	conn, err := natsauth.Connect([]string{"nats://" + r.p.Addr}, "", t.Name(),
		nats.ReconnectWait(10*time.Millisecond), nats.ReconnectJitter(0, 0), natsauth.ReconnectForever())
	if err != nil {
		t.Fatalf("connect through the proxy: %v", err)
	}
	t.Cleanup(conn.Close)
	if r.js, err = jetstream.New(conn); err != nil {
		t.Fatal(err)
	}
	r.conn = conn
	r.cut = func() {
		r.p.Cut()
		testwait.Eventually(t, "the connection cut", conn.IsReconnecting)
	}
	return r
}

func (r *cutRig) restoreAndOpen(t *testing.T) {
	t.Helper()
	r.p.Restore()
	testwait.Eventually(t, "the reconnect", r.conn.IsConnected)
	consumers, err := OpenConsumers(context.Background(), r.js, testpg.ForProject(r.pool), r.spec)
	if err != nil {
		t.Fatalf("OpenConsumers after the reconnect: %v", err)
	}
	consumers.Close()
}

type cutOnStream struct {
	jetstream.JetStream
	cut  func()
	done bool
}

func (c *cutOnStream) Consumer(ctx context.Context, stream, name string) (jetstream.Consumer, error) {
	if !c.done {
		c.done = true
		c.cut()
	}
	return c.JetStream.Consumer(ctx, stream, name)
}
