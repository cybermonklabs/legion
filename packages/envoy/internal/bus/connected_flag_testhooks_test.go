//go:build testhooks

package bus

import (
	"testing"

	"github.com/nats-io/nats.go"
)

// The connected flag follows the installed connection's last event, whatever the order of that
// event and the install. A connection's events reach the client on nats.go's callback goroutine
// while the install runs on another, so an event can land before the install, or after it has
// set the flag, and the flag must end as the last event said. Rows that let events land after the
// install use the install's test hook (afterInstall), the moment an install that set the flag and
// then asked the connection for its state, apart from the flag, could lose the event: a reconnect
// landing there left the flag reading down on a live connection, and nothing set it again until
// the connection's next event. The connection itself is down throughout, so a flag that asked it
// would read down; only the events say up.
func TestTheConnectedFlagFollowsTheInstalledConnectionsLastEventInAnyOrder(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// dialedUp is how the dial returned the connection: connected for a dial that waited for
		// the connect (the constructor's foreground dial, a recovery's replacement), not for the
		// background dial nats.go connects later.
		dialedUp bool
		before   []bool // events of the connection before the install
		after    []bool // events of the connection after the install has set the flag
		want     bool
	}{
		{"a disconnect and a reconnect land after a foreground install", true, nil, []bool{false, true}, true},
		{"a background install's first connect lands after it", false, nil, []bool{true}, true},
		{"a background install's first connect lands before it", false, []bool{true}, nil, true},
		{"a drop lands before a foreground install", true, []bool{false}, nil, false},
		{"a drop lands after a foreground install", true, nil, []bool{false}, false},
		{"a background install with no event yet", false, nil, nil, false},
		{"a foreground install with no event yet", true, nil, nil, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			nc := downConnection(t)
			c := &Client{name: t.Name()}
			t.Cleanup(func() { forgetClient(c) })
			for _, up := range row.before {
				c.noteConnection(nc, up)
			}
			c.testHooks.afterInstall = func(installed *nats.Conn) {
				for _, up := range row.after {
					c.noteConnection(installed, up)
				}
			}
			if err := c.install(nc, false, row.dialedUp); err != nil {
				t.Fatalf("install: %v", err)
			}
			if got := c.ConnectedConn() == nc; got != row.want || c.Connected() != row.want {
				t.Fatalf("after events %v, the install (dialed up %v) and events %v, the client reads connected %v, want %v",
					row.before, row.dialedUp, row.after, got, row.want)
			}
		})
	}
}
