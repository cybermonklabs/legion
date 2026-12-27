package dialobserve

import (
	"net/url"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
)

// Returning a server, returning a delay, filtering the supplied pool, overlooking
// a hostname before DNS, or installing this callback on NoReconnect probes breaks
// one of these controls. No callback calls a *nats.Conn method.
func TestReconnectObserverChecksPoolBeforeHostLookupWithoutSelecting(t *testing.T) {
	for _, kind := range []DialKind{OperatorInitial, Probe} {
		for _, address := range []string{"127.0.0.1:4222", "localhost:4222", "127.0.0.2:4222"} {
			t.Run(string(kind)+"/"+address, func(t *testing.T) {
				var events []Event
				o := &Observer{Addresses: map[string]struct{}{"127.0.0.1:4222": {}}, Notify: func(e Event) { events = append(events, e) }}
				d, options := o.Options(kind, []string{"nats://127.0.0.1:4222"}, 10*time.Second)
				opts := nats.GetDefaultOptions()
				if kind == OperatorInitial {
					nats.MaxReconnects(-1)(&opts)
				} else {
					nats.NoReconnect()(&opts)
				}
				for _, option := range options {
					if err := option(&opts); err != nil {
						t.Fatal(err)
					}
				}
				if kind == Probe {
					if opts.ReconnectToServerCB != nil {
						t.Fatal("probe callback would filter NoReconnect's pool")
					}
					return
				}
				if opts.MaxReconnect != -1 || opts.ReconnectToServerCB == nil {
					t.Fatal("operator detection does not retain unlimited reconnects")
				}
				u, err := url.Parse("nats://" + address)
				if err != nil {
					t.Fatal(err)
				}
				pool := []nats.Server{{URL: u, Reconnects: 100}}
				chosen, delay := opts.ReconnectToServerCB(pool, nats.ServerInfo{})
				if chosen != nil || delay != 0 || len(pool) != 1 || pool[0].URL != u || pool[0].Reconnects != 100 {
					t.Fatal("observer selected, delayed or mutated the server pool")
				}
				outside := address != "127.0.0.1:4222"
				if d.outside.Load() != outside || (len(events) != 0) != outside {
					t.Fatalf("pre-DNS detection: outside=%t events=%+v", d.outside.Load(), events)
				}
				if outside && (events[0].Kind != EventOutsideTopology || events[0].Connection != d.id) {
					t.Fatalf("outside event lost connection identity: %+v", events)
				}
			})
		}
	}
}
