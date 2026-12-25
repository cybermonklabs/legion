package writerhold

import (
	"net"
	"net/url"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"

	"github.com/sjawhar/envoy/infra/writerhold/internal/dialobserve"
)

// The outside address must be marked before the unchanged real dial, not rejected,
// resolved by observer code, or detected from RemoteAddr after connecting. Removing
// the pre-dial Declared check makes this test fail even though TCP still succeeds.
func TestDialObserverChecksAnOutsideAddressBeforeTheRealDial(t *testing.T) {
	srv, err := natsserver.NewServer(&natsserver.Options{Host: "127.0.0.1", Port: -1, NoSigs: true, NoLog: true})
	if err != nil {
		t.Fatal(err)
	}
	go srv.Start()
	t.Cleanup(func() { srv.Shutdown(); srv.WaitForShutdown() })
	if !srv.ReadyForConnections(30 * time.Second) {
		t.Fatal("server did not start")
	}
	u, err := url.Parse(srv.ClientURL())
	if err != nil {
		t.Fatal(err)
	}
	outside := net.JoinHostPort("localhost", u.Port())
	started, ended := false, false
	observer := &dialobserve.Observer{Addresses: map[string]struct{}{u.Host: {}}, Start: func(a dialobserve.Attempt) func(dialobserve.Result) {
		started = true
		if a.Address != outside || a.Unattributed == "" {
			t.Fatalf("outside address was not marked before Dial: %+v", a)
		}
		return func(r dialobserve.Result) {
			ended = true
			if r.Unattributed == "" {
				t.Fatal("incomplete outside window was attributed")
			}
		}
	}}
	dialer, _ := observer.Options(dialobserve.OperatorInitial, []string{srv.ClientURL()}, 10*time.Second)
	if dialer == nil {
		t.Fatal("declared initial URL was not observed")
	}
	conn, err := dialer.Dial("tcp", outside)
	if err != nil {
		t.Fatalf("observer refused or rerouted a working outside address: %v", err)
	}
	if !started || ended || conn.RemoteAddr().String() != u.Host {
		t.Fatalf("real dial result changed: started=%t ended=%t remote=%s", started, ended, conn.RemoteAddr())
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	if !ended {
		t.Fatal("outside window did not finish")
	}
}
