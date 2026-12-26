package bus

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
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
			c.afterInstall = func(installed *nats.Conn) {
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

func TestALateEventOfAReplacedConnectionLeavesTheFlagToItsReplacement(t *testing.T) {
	t.Parallel()
	old, replacement := downConnection(t), downConnection(t)
	c := &Client{name: t.Name()}
	observed := observeConnections(c, map[*nats.Conn]string{old: "old", replacement: "replacement"})
	t.Cleanup(func() { forgetClient(c) })
	if err := c.install(old, false, true); err != nil {
		t.Fatalf("install the first connection: %v", err)
	}
	if err := c.install(replacement, false, true); err != nil {
		t.Fatalf("install the replacement: %v", err)
	}
	c.noteConnection(old, false)
	if c.ConnectedConn() != replacement {
		t.Fatal("a late disconnect of the replaced connection cleared the flag its replacement set")
	}
	c.noteConnection(old, true)
	c.noteConnection(replacement, false)
	if c.Connected() {
		t.Fatal("a late connect of the replaced connection set the flag after its replacement dropped")
	}
	want := []string{"installed(old, true)", "installed(replacement, true)", "ended(replacement)"}
	if !slices.Equal(*observed, want) {
		t.Fatalf("the observer heard %v, want %v: the replaced connection's events reach it as nothing", *observed, want)
	}
}

func observeConnections(c *Client, names map[*nats.Conn]string) *[]string {
	var observed []string
	c.observer = &connectionObserver{
		installed: func(nc *nats.Conn, up bool) {
			observed = append(observed, fmt.Sprintf("installed(%s, %t)", names[nc], up))
		},
		began:   func(nc *nats.Conn) { observed = append(observed, fmt.Sprintf("began(%s)", names[nc])) },
		ended:   func(nc *nats.Conn) { observed = append(observed, fmt.Sprintf("ended(%s)", names[nc])) },
		refused: func(*nats.Conn, string, string) {},
	}
	return &observed
}

func downConnection(t *testing.T) *nats.Conn {
	t.Helper()
	server, uri := testnats.Start(t)
	nc, err := nats.Connect(uri, nats.MaxReconnects(-1), nats.ReconnectWait(time.Hour))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(nc.Close)
	down := nc.StatusChanged(nats.RECONNECTING, nats.DISCONNECTED, nats.CLOSED)
	defer nc.RemoveStatusListener(down)
	server.Stop(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	for nc.IsConnected() {
		select {
		case <-down:
		case <-ctx.Done():
			t.Fatal("the connection still reads connected 10s after its server stopped")
		}
	}
	return nc
}
