package bus

import (
	"reflect"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// nats.go exposes no getter for a legacy JetStream context's MaxWait, and its ConsumerNames wraps
// a deadline-less context in that wait once for all pages (getJSContextOpts, jsm.go:1886-1887 in
// v1.56.1-0.20261214110948-3817e088bf1f).
//
//nolint:paralleltest // it sets streamEnsureJetStreamHook, which every owning client's ensure of the stream after a connection event calls.
func TestAClientsJetStreamContextsCarryItsJetStreamWait(t *testing.T) {
	client, err := ConnectOwningStream([]string{testnats.URL(t)}, answered(t, WithName(t.Name()))...)
	if err != nil {
		t.Fatalf("connect owning the stream: %v", err)
	}
	t.Cleanup(func() { closeClient(t, client) })
	type ensureContext struct {
		conn *nats.Conn
		js   nats.JetStreamContext
	}
	ensures := make(chan ensureContext, 8)
	hook := func(c *Client, conn *nats.Conn, js nats.JetStreamContext) {
		if c != client {
			return
		}
		select {
		case ensures <- ensureContext{conn: conn, js: js}:
		default:
		}
	}
	previous := streamEnsureJetStreamHook.Swap(&hook)
	t.Cleanup(func() { streamEnsureJetStreamHook.Store(previous) })

	want := client.jetStreamWait()
	if want == natsGosDefaultTimeout {
		t.Fatalf("control: the client's jetStreamWait is nats.go's own default, %s, which a context without the client's wait holds too", natsGosDefaultTimeout)
	}
	if got := natsJetStreamWait(t, client.JS()); got != want {
		t.Fatalf("on the client's first connection, the JetStream context its bind and its start's consumer-name lister run on holds a wait of %s in nats.go, want the client's jetStreamWait, %s", got, want)
	}

	first := client.Connection()
	first.Close()
	replacement := testwait.Until(t, "the client to dial a connection in place of the one the row closed", func() (*nats.Conn, bool) {
		conn := client.Connection()
		return conn, conn != first && conn != nil && conn.IsConnected()
	})
	if got := natsJetStreamWait(t, client.JS()); got != want {
		t.Fatalf("on the client's replacement connection, the JetStream context its bind runs on holds a wait of %s in nats.go, want the client's jetStreamWait, %s", got, want)
	}
	ensured := testwait.Until(t, "the ensure of the stream after the replacement to build its JetStream context on the replacement connection", func() (nats.JetStreamContext, bool) {
		for {
			select {
			case built := <-ensures:
				if built.conn == replacement {
					return built.js, true
				}
			default:
				return nil, false
			}
		}
	})
	if got := natsJetStreamWait(t, ensured); got != want {
		t.Fatalf("after the replacement connection, the JetStream context the ensure of the stream built, which a reconnect's consumer-name lister runs on, holds a wait of %s in nats.go, want the client's jetStreamWait, %s", got, want)
	}
}

func natsJetStreamWait(t *testing.T, js nats.JetStreamContext) time.Duration {
	t.Helper()
	for unwrapped := false; !unwrapped; {
		switch wrapped := js.(type) {
		case refusalReads:
			js = wrapped.JetStreamContext
		case namedRequests:
			js = wrapped.JetStreamContext
		case contextRequests:
			js = wrapped.JetStreamContext
		default:
			unwrapped = true
		}
	}
	held := reflect.ValueOf(js)
	if held.Kind() != reflect.Pointer || held.Type().Elem().PkgPath() != natsPackage || held.Type().Elem().Name() != "js" {
		t.Fatalf("the JetStream context under the bus's wrappers is a %T, not nats.go's *nats.js, whose opts.wait this row reads", js)
	}
	opts := held.Elem().FieldByName("opts")
	if !opts.IsValid() || opts.Kind() != reflect.Pointer || opts.IsNil() || opts.Type().Elem().Kind() != reflect.Struct {
		t.Fatal("nats.go's *nats.js has no opts field that points to its options, where js.go of nats.go v1.56.1-0.20261214110948-3817e088bf1f holds them: read the wait where this nats.go holds it")
	}
	wait := opts.Elem().FieldByName("wait")
	if !wait.IsValid() || wait.Type() != reflect.TypeFor[time.Duration]() {
		t.Fatalf("nats.go's JetStream options (%s) have no wait field of type time.Duration, where js.go of nats.go v1.56.1-0.20261214110948-3817e088bf1f holds a context's MaxWait: read the wait where this nats.go holds it", opts.Type().Elem())
	}
	return time.Duration(wait.Int())
}
