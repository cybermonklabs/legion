package docs

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/docs/roombus"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/internal/testkit/testcleanup"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/natscred"
)

func newBusRooms(t *testing.T, url, name string, options ...envoybustest.ConnectOption) *envoybus.Rooms {
	t.Helper()
	rooms, err := envoybus.ConnectRooms(t.Name()+"/"+name, []string{url}, func(string) (string, bool) {
		return "", false
	}, natscred.Credential{}, testSigningKey.Derive(roombus.KeysInfo), options...)
	if err != nil {
		t.Fatalf("connect %s to the room bus: %v", name, err)
	}
	testcleanup.Add(t, func() {
		if err := rooms.Close(); err != nil {
			t.Errorf("close %s's room bus connection: %v", name, err)
		}
	})
	testwait.Eventually(t, name+"'s connection to the room bus", func() bool { return rooms.Connection() == envoybus.RoomConnected })
	return rooms
}

func newBusServiceOnClock(t *testing.T, database *store.Store, rooms *envoybus.Rooms, serviceClock clock.Clock) *Service {
	t.Helper()
	deps := testServiceDeps(database)
	deps.Rooms, deps.TestHooks = roombus.Over(rooms), testHooksOn
	deps.Settle, deps.Clock = time.Hour, serviceClock
	return newSeamService(t, deps)
}
