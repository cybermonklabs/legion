package stream

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/stream/transport"
)

func TestActorBootstrapAcknowledgesOneFrameThenCloses(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	server := httptest.NewUnstartedServer(nil)
	defer server.Close()
	address := "wss://" + server.Listener.Addr().String() + transport.Path
	l, err := Listen(ctx, address, defaultResolver().resolve, Options{RPCTimeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	seen := make(chan shimwire.ActorBootstrap, 2)
	if err := l.SetActorBootstrap(func(_ context.Context, f shimwire.ActorBootstrap) (shimwire.ActorBootstrapAck, error) {
		seen <- f
		return shimwire.ActorBootstrapAck{BindingID: "binding-fixture", LauncherGeneration: 1}, nil
	}); err != nil {
		t.Fatal(err)
	}
	launchers := make(chan shimwire.LauncherHello, 1)
	l.SetLauncherResolver(func(f shimwire.LauncherHello) (LauncherHandler, shimwire.LauncherHelloAck, string) {
		launchers <- f
		return &launcherServe{}, shimwire.LauncherHelloAck{}, ""
	})
	server.Config.Handler = http.HandlerFunc(l.ServeHTTP)
	server.StartTLS()
	dial, err := transport.NewDial("wss", writeWorkerTestCA(t, server.Certificate().Raw))
	if err != nil {
		t.Fatal(err)
	}
	conn, err := dial(ctx, address)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(time.Second))
	read, write := shimwire.NewReader(conn), shimwire.NewWriter(conn)
	claim := shimwire.ActorBootstrap{ActorUID: "actor-fixture", StartToken: strings.Repeat("A", 43), Thumbprint: strings.Repeat("A", 43)}
	if err := write.WriteFrame(claim); err != nil {
		t.Fatal(err)
	}
	line, err := read.ReadLine()
	if err != nil {
		t.Fatal(err)
	}
	frame, err := shimwire.Decode(line)
	if ack, ok := frame.(shimwire.ActorBootstrapAck); err != nil || !ok || ack.BindingID != "binding-fixture" || ack.LauncherGeneration != 1 {
		t.Fatalf("bootstrap ack = %#v, err=%v", frame, err)
	}
	if got := <-seen; got != claim {
		t.Fatal("the bootstrap handler did not receive the exact actor proof")
	}
	if line, err := read.ReadLine(); err == nil || len(line) != 0 {
		t.Fatalf("the one-frame stream stayed open: %v", err)
	}
	if conn, err := dial(ctx, address); err != nil {
		t.Fatal(err)
	} else {
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(time.Second))
		f := shimwire.LauncherHello{Token: claim.StartToken, Sandbox: "actor-fixture", PodUID: claim.ActorUID, Role: "tester", LauncherID: "old"}
		if err := shimwire.NewWriter(conn).WriteFrame(f); err != nil {
			t.Fatal(err)
		}
		if _, err := shimwire.NewReader(conn).ReadLine(); err == nil {
			t.Fatal("actor launcher accepted a token without proof")
		}
	}
	if len(launchers) != 0 || len(seen) != 0 {
		t.Fatal("the unauthenticated connection reached an ordinary launcher handler")
	}
}

func TestActorBootstrapRefusesPlainWorkerStream(t *testing.T) {
	h := startListener(t, harnessOptions{})
	if err := h.listener.SetActorBootstrap(func(context.Context, shimwire.ActorBootstrap) (shimwire.ActorBootstrapAck, error) {
		return shimwire.ActorBootstrapAck{}, nil
	}); err == nil {
		t.Fatal("actor start tokens were admitted on a plaintext worker stream")
	}
}
