//go:build testhooks

package bus

import (
	"errors"
	"net"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

func closesEachConnection(t *testing.T) string {
	t.Helper()
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()
	return "nats://" + listener.Addr().String()
}

func refusesEachLogin(t *testing.T) string {
	t.Helper()
	_, public := testnats.User(t)
	return testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: refusingGrant()}).URL()
}

func TestASubscriptionAfterAFailedReconnectTryIsJudgedByItsOwnErrors(t *testing.T) {
	t.Parallel()
	for _, try := range []struct {
		name  string
		next  func(*testing.T) string
		dial  bool
		count uint64
	}{
		{name: "no failed try", count: 1},
		{name: "a refused dial", next: func(t *testing.T) string { return "nats://" + testport.Refused(t) }, dial: true, count: 1},
		{name: "a refused login", next: refusesEachLogin, count: 2},
		{name: "an endpoint that closes before its greeting", next: closesEachConnection, count: 2},
	} {
		reconnected := func(t *testing.T) (*Client, *nats.Conn) {
			t.Helper()
			server := testnats.StartGrantedAnonymously(t, refusingGrant())
			first := testnats.StartReplyHold(t, server.URL())
			urls := []string{first.URL()}
			if try.next != nil {
				urls = append(urls, try.next(t))
			}
			client, err := Connect(append(urls, server.URL()))
			if err != nil {
				t.Fatalf("connect: %v", err)
			}
			t.Cleanup(client.Close)
			conn, back := client.Connection(), make(chan struct{}, 1)
			handle, report, failed := conn.Opts.ReconnectedCB, conn.Opts.ReconnectErrCB, make(chan error, 1)
			conn.Opts.ReconnectErrCB = func(nc *nats.Conn, err error) {
				report(nc, err)
				failed <- err
			}
			conn.SetReconnectHandler(func(nc *nats.Conn) {
				handle(nc)
				back <- struct{}{}
			})
			first.Cut()
			testwait.Receive(t, "the client to handle the reconnect", back)
			if try.next != nil {
				if err := testwait.Receive(t, "the client to handle the failed try", failed); errors.As(err, new(dialError)) != try.dial {
					t.Fatalf("the client takes the failed try %v for a failed dial: %t, want %t", err, !try.dial, try.dial)
				}
			}
			if count, last := reconnectsOf(conn), conn.LastError(); count != try.count || last != nil {
				t.Fatalf("UNKNOWN: nats.go counts %d reconnects with %v as the last error, want %d and none", count, last, try.count)
			}
			return client, conn
		}
		t.Run("accepted beside a slow consumer after "+try.name, func(t *testing.T) {
			t.Parallel()
			client, conn := reconnected(t)
			if _, err := client.SubscribeAccepted(testwait.Context(t), client.Connection, "attempts.granted", func() (*nats.Subscription, error) {
				sub, err := conn.SubscribeSync("attempts.granted")
				behindTheAnswer(t, conn, []connStep{slowConsumer})
				return sub, err
			}); err != nil {
				t.Fatalf("a granted subscription beside a slow consumer = %v", err)
			}
		})
		t.Run("sent beside a slow consumer after "+try.name, func(t *testing.T) {
			t.Parallel()
			client, conn := reconnected(t)
			client.beforeCoreSendFlush = func() { behindTheAnswer(t, conn, []connStep{slowConsumer}) }
			registration := recoverableSubscription{transport: coreSubscription, subject: "attempts.granted", handler: func(*nats.Msg) {}}
			if _, refusal, err := sendCoreOnce(t, client, registration, reconnectsOf(conn)); refusal != nil || err != nil {
				t.Fatalf("a granted core send beside a slow consumer: refusal %v, error %v", refusal, err)
			}
		})
		t.Run("revoked before it is kept after "+try.name, func(t *testing.T) {
			t.Parallel()
			client, conn := reconnected(t)
			requireRevokedBeforeKept(t, client, conn, "attempts.granted")
		})
	}
}

func TestEachReconnectOfAConnectionIsHandledOnce(t *testing.T) {
	t.Parallel()
	var (
		dial    = dialError{&net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}}
		upgrade = errors.New("invalid websocket connection")
	)
	for _, row := range []struct {
		name    string
		handled [][]error
		want    bool
	}{
		{name: "the first connect alone", handled: [][]error{{nil}}},
		{name: "the first connect and the reconnect", handled: [][]error{{nil, nil}}, want: true},
		{name: "a refused dial before the reconnect", handled: [][]error{{nil, dial}}},
		{name: "a first try whose login was refused", handled: [][]error{{nats.ErrAuthorization}}},
		{name: "the connect that a failed first try put off", handled: [][]error{{errors.New("EOF"), nil}}, want: true},
		{name: "a refused login before the second", handled: [][]error{{}, {nil, nats.ErrAuthorization}}},
		{name: "a refused login and the second", handled: [][]error{{}, {nil, nats.ErrAuthorization, nil}}, want: true},
		{name: "a refused upgrade between two reconnects", handled: [][]error{{nil, nil, upgrade}, {}}},
		{name: "a refused upgrade and both reconnects", handled: [][]error{{nil, nil, upgrade}, {nil}}, want: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var heard heardErrors
			_, uri := testnats.StartConfig(t, "", nil, true)
			conn, err := nats.Connect(uri, nats.MaxReconnects(-1), nats.ReconnectWait(10*time.Millisecond))
			if err != nil {
				t.Fatalf("connect: %v", err)
			}
			t.Cleanup(conn.Close)
			for _, tries := range row.handled {
				reconnect(t, conn)
				for _, err := range tries {
					heard.attempted(conn, err)
				}
			}
			place := heard.place(conn)
			defer place.stop()
			if _, known := place.refusalsFrom(); known != row.want {
				t.Fatalf("after %d reconnects of the connection, a publish takes every later error for its own: %t, want %t", conn.Stats().Reconnects, known, row.want)
			}
		})
	}
}

func TestTheConnectThatAFailedFirstTryPutOffIsHandledAsTheReconnectItCountsAs(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		other []string
	}{
		{name: "the server closes the first try"},
		{name: "another address refuses it before", other: []string{"nats://" + testport.Refused(t)}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			hold := testnats.StartReplyHold(t, testnats.StartGrantedAnonymously(t, refusingGrant()).URL())
			hold.Cut()
			client, err := Connect(append(row.other, hold.URL()), WithConnectInBackground())
			if err != nil {
				t.Fatalf("connect in the background: %v", err)
			}
			t.Cleanup(client.Close)
			hold.Restore()
			testwait.Eventually(t, "the client to be connected", client.Connected)
			conn := client.Connection()
			if reconnectsOf(conn) == 0 {
				t.Fatal("UNKNOWN: nats.go counts no reconnect for a connect that a failed first try put off")
			}
			testwait.Eventually(t, "the client to have handled each reconnect that nats.go counts", func() bool {
				place := client.heard.place(conn)
				defer place.stop()
				_, known := place.refusalsFrom()
				return known
			})
		})
	}
}

func TestARefusalThatIsTheLastErrorProvesEachReconnectBeforeItHandled(t *testing.T) {
	t.Parallel()
	client := connectRefused(t, refusingGrant())
	conn := client.Connection()
	handled := conn.Opts.ReconnectedCB
	unreported := make(chan struct{}, 1)
	conn.SetReconnectHandler(func(*nats.Conn) { unreported <- struct{}{} })
	reconnect(t, conn)
	testwait.Receive(t, "nats.go to report the reconnect", unreported)
	conn.SetReconnectHandler(handled)

	watch := client.heard.watch(conn)
	defer watch.stop()
	if _, known := watch.refusalsFrom(); known {
		t.Fatal("UNKNOWN: the client has handled the reconnect that it never heard of")
	}
	drawRefusal(t, conn, hiddenSubject)
	testwait.Eventually(t, "the watch to keep the refusal that the server gave after the reconnect", func() bool {
		found, _ := watch.find(conn, func(err error) bool { return publishDenial(err, hiddenSubject) != nil })
		return found != nil
	})
	if err := client.deniedSend(hiddenSubject, watch); err == nil {
		t.Fatal("the refusal counts for no publish that waited for it")
	}
}
