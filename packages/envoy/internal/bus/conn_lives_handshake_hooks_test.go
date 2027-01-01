//go:build testhooks

package bus

import (
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestADrainBehindAFullListenerEndsTheLifeOfAnyDropItMayHaveMissed(t *testing.T) {
	t.Parallel()
	fiveAttempts := []nats.Status{
		nats.CONNECTING, nats.RECONNECTING, nats.CONNECTING, nats.RECONNECTING,
		nats.CONNECTING, nats.RECONNECTING, nats.CONNECTING, nats.RECONNECTING,
		nats.CONNECTING, nats.CONNECTED,
	}
	for _, row := range []struct {
		name    string
		queued  []nats.Status
		dropped nats.Status
		after   []nats.Status
	}{
		{"a drop's RECONNECTING dropped, then an attempt succeeds", fiveAttempts, nats.RECONNECTING,
			[]nats.Status{nats.CONNECTING, nats.CONNECTED}},
		{"a drop's RECONNECTING dropped, then an attempt fails and one succeeds", fiveAttempts, nats.RECONNECTING,
			[]nats.Status{nats.CONNECTING, nats.RECONNECTING, nats.CONNECTING, nats.CONNECTED}},
		{"a drop's RECONNECTING dropped, and the server stays down", fiveAttempts, nats.RECONNECTING, nil},
		{"a CONNECTED dropped, then the next drop", fiveAttempts[:len(fiveAttempts)-1], nats.CONNECTED,
			[]nats.Status{nats.RECONNECTING}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			l := handBuiltLife(t, len(row.queued))
			report(t, l, nats.RECONNECTING)
			release, held := make(chan struct{}), make(chan struct{})
			var lives []<-chan struct{}
			hold := func() {
				lives = append(lives, l.current())
				if len(lives) == 1 {
					close(held)
					<-release
				}
			}
			l.reportTaken.Store(&hold)
			l.reports <- nats.CONNECTING
			l.reports <- nats.RECONNECTING
			testwait.Receive(t, "the drain to hold at a failed handshake's RECONNECTING", held)
			for _, status := range row.queued {
				l.reports <- status
			}
			requests := l.current()
			select {
			case l.reports <- row.dropped:
				t.Fatalf("control: the listener of %d took the %s, so nats.go dropped nothing", len(row.queued), row.dropped)
			default:
			}
			close(release)
			taken(t, l)
			for _, status := range row.after {
				l.reports <- status
				taken(t, l)
			}
			const failedHandshakes = 5
			if len(lives) < failedHandshakes {
				t.Fatalf("control: the hook read %d lives, want one at each of the %d failed handshakes", len(lives), failedHandshakes)
			}
			for i, life := range lives[:failedHandshakes] {
				if life != requests {
					t.Fatalf("control: at failed handshake %d of %d the current life was not the request's: an earlier failed handshake ended it", i+1, failedHandshakes)
				}
			}
			if lifeCurrent(requests) {
				t.Fatalf("the %s that nats.go dropped behind a full listener ended no life, after %v: a request written before the drop is not told of its loss", row.dropped, row.after)
			}
		})
	}
}
