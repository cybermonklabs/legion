package bus

import (
	"errors"
	"net"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestADialGateChecksEachSocketWithoutRemovingPermittedFailover(t *testing.T) {
	t.Parallel()
	for _, refuse := range []bool{false, true} {
		name := "permitted failover"
		if refuse {
			name = "refused failover"
		}
		t.Run(name, func(t *testing.T) {
			first, err := testport.ListenLoopback()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = first.Close() })
			last := testnats.StartProxy(t, testnats.URL(t))
			var closed atomic.Bool
			held := errors.New("the record form refuses dials")
			go func() {
				conn, err := first.Accept()
				if err == nil {
					closed.Store(refuse)
					_ = conn.Close()
				}
			}()
			client, err := Connect([]string{"nats://" + first.Addr().(*net.TCPAddr).String(), last.URL()},
				WithEnvironment(lookupOf(nil)), WithoutStreamSubjects(), WithoutReconnect(), WithOneConnectTry(), WithDialGate(func() error {
					if closed.Load() {
						return held
					}
					return nil
				}))
			if refuse {
				if client != nil {
					client.Close()
				}
				if !errors.Is(err, held) {
					t.Errorf("the refused failover answered %v, want the dial gate's refusal", err)
				}
				if n := last.Relayed(); n != 0 {
					t.Errorf("the second server received %d sockets after refusal, want none", n)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(client.Close)
			if err := client.Flush(testwait.Context(t)); err != nil {
				t.Fatalf("the permitted second server: %v", err)
			}
		})
	}
}

func TestADialGateRefusesTheFirstSocket(t *testing.T) {
	t.Parallel()
	proxy := testnats.StartProxy(t, testnats.URL(t))
	held := errors.New("the record form refuses dials")
	client, err := Connect([]string{proxy.URL()}, WithEnvironment(lookupOf(nil)), WithoutStreamSubjects(), WithOneConnectTry(), WithDialGate(func() error { return held }))
	if client != nil {
		client.Close()
	}
	if !errors.Is(err, held) {
		t.Fatalf("the refused initial dial answered %v, want the gate's refusal", err)
	}
	if n := proxy.Relayed(); n != 0 {
		t.Fatalf("the server received %d sockets while dials were refused, want none", n)
	}
}
