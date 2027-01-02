package bus_test

import (
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/natscred"
)

func TestARoomConnectionReadsAPlannedRenewalApartFromACut(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	proxy := testnats.StartProxy(t, url)
	now := clocktest.New(time.Unix(1_800_000_000, 0))
	client, err := bus.Connect([]string{proxy.URL()}, bus.Answered(t, bus.WithLogger(slog.New(slog.DiscardHandler)), bus.WithClock(now))...)
	require.NoError(t, err)
	t.Cleanup(client.Close)
	rooms, err := bus.NewRooms(client, [][]byte{make([]byte, 32)})
	require.NoError(t, err)
	conn := client.Connection()

	connected := func(when string) {
		t.Helper()
		testwait.Eventually(t, "the rooms to be connected "+when, func() bool { return rooms.Connection() == bus.RoomConnected })
	}
	renew := func() (renewed chan bool) {
		t.Helper()
		ctx := testwait.Context(t)
		renewed = make(chan bool, 1)
		go func() { renewed <- natscred.Renew(ctx, conn) }()
		return renewed
	}
	away := func(when string) bus.RoomConnection {
		t.Helper()
		return testwait.Until(t, "the connection to go "+when, func() (bus.RoomConnection, bool) {
			connection := rooms.Connection()
			return connection, connection != bus.RoomConnected
		})
	}
	cut := func(when string) {
		t.Helper()
		proxy.Cut()
		require.Equal(t, bus.RoomCut, away(when), "a reconnect that no renewal planned, %s", when)
	}

	connected("at the start")
	proxy.Freeze()
	renewed := renew()
	require.Equal(t, bus.RoomRenewing, away("for its renewal"), "as the renewal cut the connection")
	now.Advance(bus.RoomRenewalLimit - time.Nanosecond)
	require.Equal(t, bus.RoomRenewing, rooms.Connection(), "just before the limit")
	now.Advance(time.Nanosecond)
	require.Equal(t, bus.RoomCut, rooms.Connection(), "at the limit")
	proxy.Restore()
	require.True(t, testwait.Receive(t, "the late renewal to end", renewed))
	connected("after the late renewal")

	renewDuringACut := func(began uint64, when string) (renewed chan bool) {
		t.Helper()
		cut(when)
		renewed = renew()
		testwait.Eventually(t, "a renewal to begin during the cut", func() bool { return natscred.Renewals(conn).Began == began })
		require.Equal(t, bus.RoomCut, rooms.Connection(), "once a renewal began during the cut")
		return renewed
	}
	renewed = renewDuringACut(2, "after a renewal")
	proxy.Restore()
	require.True(t, testwait.Receive(t, "the renewal during the cut to end", renewed))
	connected("after the cut")

	renewDuringACut(3, "after a renewal that began during a cut")
	client.Close()
	require.Equal(t, bus.RoomCut, rooms.Connection(), "once the client closed during the cut")
}
