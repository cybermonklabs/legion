package intake

import (
	"math/rand/v2"
	"net"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/natsauth"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func theEnd(t *testing.T, ended <-chan error, since time.Time) {
	t.Helper()
	select {
	case err := <-ended:
		t.Logf("the reader ended %s after the deletion: %v", time.Since(since).Round(10*time.Millisecond), err)
		if err == nil {
			t.Error("the reader ended without an error")
		}
	case <-time.After(100 * time.Second):
		t.Error("the reader still runs 100 s after its consumer was deleted, and told nobody")
	}
}

func deletes(t *testing.T, r pullRig) time.Time {
	t.Helper()
	if err := r.stream.DeleteConsumer(testwait.Context(t), pullReader); err != nil {
		t.Fatal(err)
	}
	return time.Now()
}

func TestDeletedWhileConnected(t *testing.T) {
	t.Parallel()
	r := newPullRig(t)
	_, ended := r.read(t, r.consumer(t, time.Minute), func(jetstream.Msg) {})
	testwait.Eventually(t, "the first pull", func() bool { return r.info(t).NumWaiting == 1 })
	theEnd(t, ended, deletes(t, r))
}

func TestDeletedWhileConnectedAfterABreak(t *testing.T) {
	t.Parallel()
	r := newPullRig(t)
	_, ended := r.read(t, r.consumer(t, time.Minute), func(jetstream.Msg) {})
	testwait.Eventually(t, "the first pull", func() bool { return r.info(t).NumWaiting == 1 })
	r.breaks(t, 2, r.conn)
	testwait.Eventually(t, "the pull of the new reading", func() bool { return r.info(t).NumWaiting > 0 })
	theEnd(t, ended, deletes(t, r))
}

func TestDeletedWhileAway(t *testing.T) {
	t.Parallel()
	r := newPullRig(t)
	_, ended := r.read(t, r.consumer(t, time.Minute), func(jetstream.Msg) {})
	testwait.Eventually(t, "the first pull", func() bool { return r.info(t).NumWaiting == 1 })
	r.proxy.Cut()
	testwait.Eventually(t, "the connection cut", r.conn.IsReconnecting)
	at := deletes(t, r)
	time.Sleep(time.Second)
	r.proxy.Restore()
	theEnd(t, ended, at)
}

func TestDeletedInTheInstantOfTheBreak(t *testing.T) {
	t.Parallel()
	for range 40 {
		t.Run("", func(t *testing.T) {
			t.Parallel()
			r := newPullRig(t)
			_, ended := r.read(t, r.consumer(t, time.Minute), func(jetstream.Msg) {})
			testwait.Eventually(t, "the first pull", func() bool { return r.info(t).NumWaiting == 1 })
			broken := make(chan struct{})
			go func() {
				defer close(broken)
				time.Sleep(time.Duration(rand.IntN(1500)) * time.Microsecond)
				r.proxy.Drop()
			}()
			at := deletes(t, r)
			<-broken
			theEnd(t, ended, at)
		})
	}
}

func TestDeletedWithAMessageInHand(t *testing.T) {
	t.Parallel()
	r := newPullRig(t)
	entered, release := make(chan struct{}, 4), make(chan struct{})
	_, ended := r.read(t, r.consumer(t, time.Minute), func(message jetstream.Msg) {
		entered <- struct{}{}
		<-release
		_ = message.Ack()
	})
	r.publishOne(t, 0)
	testwait.Receive(t, "the message in hand", entered)
	r.proxy.Cut()
	testwait.Eventually(t, "the connection cut", r.conn.IsReconnecting)
	at := deletes(t, r)
	r.proxy.Restore()
	testwait.Eventually(t, "back", r.conn.IsConnected)
	select {
	case err := <-ended:
		t.Errorf("the reader ended with a message in hand: %v", err)
	case <-time.After(2 * time.Second):
	}
	close(release)
	theEnd(t, ended, at)
}

func TestARestartingHubEndsNoHealthyReader(t *testing.T) {
	t.Parallel()
	for _, down := range []time.Duration{0, 5 * time.Second, 35 * time.Second, 70 * time.Second} {
		t.Run(down.String(), func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			port := ln.Addr().(*net.TCPAddr).Port
			_ = ln.Close()
			start := func(jetStream bool) *server.Server {
				s, err := server.NewServer(&server.Options{Host: "127.0.0.1", Port: port, JetStream: jetStream, StoreDir: dir, NoLog: true, NoSigs: true})
				if err != nil {
					t.Fatal(err)
				}
				go s.Start()
				if !s.ReadyForConnections(20 * time.Second) {
					t.Fatal("hub not ready")
				}
				return s
			}
			stop := func(s *server.Server) { s.Shutdown(); s.WaitForShutdown() }
			hub := start(true)
			defer func() { stop(hub) }()
			admin, err := nats.Connect(hub.ClientURL(), nats.MaxReconnects(-1), nats.ReconnectWait(20*time.Millisecond))
			if err != nil {
				t.Fatal(err)
			}
			defer admin.Close()
			adminJS, _ := jetstream.New(admin)
			stream, err := adminJS.CreateStream(testwait.Context(t), jetstream.StreamConfig{Name: notificationStream, Subjects: []string{"notifications.>"}})
			if err != nil {
				t.Fatal(err)
			}
			conn, err := natsauth.Connect([]string{hub.ClientURL()}, "", t.Name(), natsauth.ReconnectForever(), nats.ReconnectWait(50*time.Millisecond), nats.ReconnectJitter(0, 0))
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			js, _ := jetstream.New(conn)
			r := pullRig{conn: conn, js: js, admin: adminJS, stream: stream}
			handled := make(chan struct{}, 8)
			_, ended := r.read(t, r.consumer(t, 30*time.Second), func(message jetstream.Msg) { _ = message.Ack(); handled <- struct{}{} })
			testwait.Eventually(t, "the first pull", func() bool { return r.info(t).NumWaiting == 1 })
			stop(hub)
			began := time.Now()
			if down > 0 {
				hub = start(false)
				time.Sleep(down)
				stop(hub)
			}
			hub = start(true)
			t.Logf("the hub answered without its streams for %s", time.Since(began).Round(100*time.Millisecond))
			testwait.Eventually(t, "both clients back", func() bool { return admin.IsConnected() && conn.IsConnected() })
			r.publishOne(t, 0)
			at := time.Now()
			select {
			case <-handled:
				t.Logf("the next message was handled %s after the hub was whole again", time.Since(at).Round(time.Millisecond))
			case err := <-ended:
				t.Fatalf("a healthy reader ended: %v", err)
			case <-time.After(100 * time.Second):
				t.Fatal("no message in 100 s")
			}
		})
	}
}
