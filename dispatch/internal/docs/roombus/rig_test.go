//go:build unix

package roombus_test

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/dispatch/internal/docs/roombus"
	"github.com/cybermonklabs/legion/internal/metrics"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus"
	"github.com/cybermonklabs/legion/packages/envoy/natscred"
)

const document = "doc-1"

var roomKeys = [][]byte{bytes.Repeat([]byte{1}, 32)}

func connectRooms(t *testing.T, url, name string) *envoybus.Rooms {
	t.Helper()
	rooms, err := envoybus.ConnectRooms(t.Name()+"/"+name, []string{url}, func(string) (string, bool) { return "", false }, natscred.Credential{}, roomKeys)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, rooms.Close()) })
	testwait.Eventually(t, name+"'s connection to the bus", func() bool { return rooms.Connection() == envoybus.RoomConnected })
	return rooms
}

type process struct {
	rooms    *envoybus.Rooms
	bus      *roombus.Bus
	registry *metrics.Registry
}

func startProcess(t *testing.T, url, name string, hears receiver) *process {
	t.Helper()
	return startProcessWith(t, url, name, hears, roombus.Options{})
}

func startProcessWith(t *testing.T, url, name string, hears receiver, options roombus.Options) *process {
	t.Helper()
	p := &process{rooms: connectRooms(t, url, name), registry: metrics.New()}
	options.Metrics, options.Logger = p.registry, slog.New(slog.DiscardHandler)
	p.bus = roombus.New(roombus.Over(p.rooms), name, options)
	ctx, stop := context.WithCancel(context.WithoutCancel(t.Context()))
	ended := make(chan error, 1)
	go func() { ended <- p.bus.Run(ctx, hears) }()
	t.Cleanup(func() {
		stop()
		require.NoError(t, testwait.Receive(t, name+"'s Run to return", ended))
	})
	other := roombus.New(roombus.Over(p.rooms), "another process", roombus.Options{})
	testwait.Eventually(t, name+" to answer a probe", func() bool { return other.Probe(t.Context(), name) == nil })
	return p
}

func counted(t *testing.T, registry *metrics.Registry, series string) int {
	t.Helper()
	page := httptest.NewRecorder()
	registry.Handler().ServeHTTP(page, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	for line := range strings.Lines(page.Body.String()) {
		if value, ok := strings.CutPrefix(strings.TrimSpace(line), series+" "); ok {
			n, err := strconv.Atoi(value)
			require.NoError(t, err, "read %q", line)
			return n
		}
	}
	t.Fatalf("the registry serves no series %s", series)
	return 0
}

func drops(kind string) string {
	return `envoy_dispatch_room_bus_drops_total{kind="` + kind + `"}`
}

type receiver struct {
	relayed      func(roombus.Relay)
	relayDropped func(room string)
	signalled    func(roombus.Signal)
	heard        func(room string, body []byte)
	queried      func(context.Context, roombus.Query) (roombus.Answer, bool)
	queryRefused func(roombus.Query)
	reread       func()
}

func (r receiver) Relayed(_ context.Context, relay roombus.Relay) {
	if r.relayed != nil {
		r.relayed(relay)
	}
}

func (r receiver) RelayDropped(room string) {
	if r.relayDropped != nil {
		r.relayDropped(room)
	}
}

func (r receiver) Signalled(_ context.Context, signal roombus.Signal) {
	if r.signalled != nil {
		r.signalled(signal)
	}
}

func (r receiver) AwarenessHeard(_ context.Context, room string, body []byte) {
	if r.heard != nil {
		r.heard(room, body)
	}
}

func (r receiver) Queried(ctx context.Context, query roombus.Query, answer func(roombus.Answer)) {
	if r.queried == nil {
		return
	}
	if queried, answers := r.queried(ctx, query); answers {
		answer(queried)
	}
}

func (r receiver) QueryRefused(query roombus.Query) {
	if r.queryRefused != nil {
		r.queryRefused(query)
	}
}

func (r receiver) Reread() {
	if r.reread != nil {
		r.reread()
	}
}
