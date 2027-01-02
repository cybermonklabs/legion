//go:build unix

package todayhub

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/agenthost/abi"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const deliverySubject = "notifications.envoy.deliver.ses_today_test"

func TestReceivesFrameAndPublishesReceipt(t *testing.T) {
	t.Parallel()
	uri := startServer(t)
	peer := connectPeer(t, uri)
	receipts, err := peer.SubscribeSync("test.receipt")
	must(t, err)
	must(t, peer.Flush())
	inbound := startInbound(t, uri)
	query := &nats.Msg{Subject: deliverySubject, Reply: "test.receipt", Header: nats.Header{"Envoy-Test": {"one", "two"}}, Data: []byte("the notice")}
	must(t, peer.PublishMsg(query))
	want := abi.Frame{Subject: query.Subject, Reply: query.Reply, Header: map[string][]string(query.Header), Data: query.Data}
	if got := testwait.Receive(t, "a frame from the NATS hub", inbound.Frames()); !reflect.DeepEqual(got, want) {
		t.Fatalf("received %+v, want %+v", got, want)
	}
	must(t, inbound.Publish(query.Reply, []byte("received")))
	must(t, inbound.Flush(t.Context()))
	receipt, err := receipts.NextMsg(2 * time.Second)
	must(t, err)
	if got := string(receipt.Data); got != "received" {
		t.Fatalf("receipt = %q", got)
	}
}

func TestPublishesLiveView(t *testing.T) {
	t.Parallel()
	uri := startServer(t)
	peer := connectPeer(t, uri)
	const subject = "agentstream.ses_today_test.frames"
	frames, err := peer.SubscribeSync(subject)
	must(t, err)
	must(t, peer.Flush())
	inbound := startInbound(t, uri)
	const frame = `{"seq":1}`
	must(t, inbound.Publish(subject, []byte(frame)))
	must(t, inbound.Flush(t.Context()))
	msg, err := frames.NextMsg(2 * time.Second)
	must(t, err)
	if got := string(msg.Data); got != frame {
		t.Fatalf("live view frame = %q, want %q", got, frame)
	}
}

func TestReconnectRestoresDeliverySubscription(t *testing.T) {
	t.Parallel()
	uri := startServer(t)
	peer := connectPeer(t, uri)
	proxy := testnats.StartProxy(t, uri)
	inbound := startInbound(t, proxy.URL())
	proxy.Cut()
	testwait.Until(t, "the inbound observes the connection drop", func() (bool, bool) {
		up := inbound.Connected()
		return up, !up
	})
	proxy.Restore()
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	must(t, inbound.Flush(ctx))
	must(t, peer.Publish(deliverySubject, []byte("after reconnect")))
	must(t, peer.Flush())
	if got := testwait.Receive(t, "delivery after reconnect", inbound.Frames()); string(got.Data) != "after reconnect" {
		t.Fatalf("received %+v after reconnect", got)
	}
}

func TestRequiresSessionBrokerCredential(t *testing.T) {
	if _, err := New([]string{"nats://127.0.0.1:4222"}, nil, nil); err == nil || !strings.Contains(err.Error(), "broker credential") {
		t.Fatal("started a today's-hub inbound without a session broker credential")
	}
}

func startServer(t *testing.T) string {
	t.Helper()
	srv, _ := testnats.StartOptions(t, &server.Options{Host: "127.0.0.1", Port: -1, NoSigs: true})
	return srv.ClientURL()
}

func connectPeer(t *testing.T, uri string) *nats.Conn {
	t.Helper()
	conn, err := nats.Connect(uri, nats.NoReconnect(), nats.Timeout(2*time.Second))
	must(t, err)
	t.Cleanup(conn.Close)
	return conn
}

func startInbound(t *testing.T, uri string) abi.Inbound {
	t.Helper()
	inbound, err := newInbound([]string{uri}, func(string) (string, bool) { return "", false }, bus.WithCredential(nil, nil))
	must(t, err)
	must(t, inbound.Subscribe(deliverySubject))
	must(t, inbound.Subscribe(deliverySubject))
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- inbound.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != context.Canceled {
				t.Errorf("Run ended with %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Error("Run did not stop")
		}
	})
	flush, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	must(t, inbound.Flush(flush))
	return inbound
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
