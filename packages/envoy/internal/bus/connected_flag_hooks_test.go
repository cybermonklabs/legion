//go:build testhooks

package bus

import (
	"slices"
	"testing"

	"github.com/nats-io/nats.go"
)

func TestTheConnectedFlagFollowsTheInstalledConnectionsLastEventInAnyOrder(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		dialedUp bool
		before   []bool
		after    []bool
		want     bool
		observed []string
	}{
		{"a disconnect and a reconnect land after a foreground install", true, nil, []bool{false, true}, true, []string{"installed(nc, true)", "ended(nc)", "began(nc)"}},
		{"a background install's first connect lands after it", false, nil, []bool{true}, true, []string{"installed(nc, false)", "began(nc)"}},
		{"a background install's first connect lands before it", false, []bool{true}, nil, true, []string{"installed(nc, true)"}},
		{"a drop lands before a foreground install", true, []bool{false}, nil, false, []string{"installed(nc, false)"}},
		{"a drop lands after a foreground install", true, nil, []bool{false}, false, []string{"installed(nc, true)", "ended(nc)"}},
		{"a background install with no event yet", false, nil, nil, false, []string{"installed(nc, false)"}},
		{"a foreground install with no event yet", true, nil, nil, true, []string{"installed(nc, true)"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			nc := downConnection(t)
			c := &Client{name: t.Name()}
			observed := observeConnections(c, map[*nats.Conn]string{nc: "nc"})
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
			if !slices.Equal(*observed, row.observed) {
				t.Fatalf("after events %v, the install (dialed up %v) and events %v, the observer heard %v, want %v",
					row.before, row.dialedUp, row.after, *observed, row.observed)
			}
		})
	}
}
