package envoybus

import (
	"bytes"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/testnatscallout"
)

func TestABusConnectionIsBackAtOnceAfterItsLoginEnds(t *testing.T) {
	t.Parallel()
	options := func(name string, hub *testnatscallout.EndingLogins) []bus.ConnectOption {
		return append(connectOptions(name, hub.Environment), bus.WithReconnectWait(time.Hour))
	}
	t.Run("private projects", func(t *testing.T) {
		t.Parallel()
		hub := testnatscallout.StartEndingLogins(t, "dispatch/example-dispatch/*")
		writer, err := bus.ConnectPrivateProjects([]string{hub.URL()}, options("dispatch-private-projects", hub)...)
		require.NoError(t, err)
		t.Cleanup(writer.Close)
		hub.RequireBackAfterTwoCuts(t, "dispatch-private-projects", writer.Connected)
	})
	t.Run("rooms", func(t *testing.T) {
		t.Parallel()
		hub := testnatscallout.StartEndingLogins(t, "dispatch/example-dispatch/*")
		rooms, err := bus.ConnectRooms([]string{hub.URL()}, [][]byte{bytes.Repeat([]byte{7}, 32)}, options("dispatch-rooms", hub)...)
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, rooms.Close()) })
		hub.RequireBackAfterTwoCuts(t, "dispatch-rooms", func() bool { return rooms.Connection() == RoomConnected })
	})
}
