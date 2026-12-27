package envoybus

import (
	"log/slog"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func noEnvironment(string) (string, bool) { return "", false }

func TestPublisherConnectionUsesItsConfiguredInbox(t *testing.T) {
	t.Parallel()
	const prefix = "_INBOX_envoy.dispatch.host%2Eexample"
	seed, public := testnats.User(t)
	hub := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish: testnats.GrantRules{Allow: []string{">"}}, Subscribe: testnats.GrantRules{Allow: []string{prefix + ".>"}},
	}})
	admin := testnats.Connect(t, hub.AdminURL)
	js, err := admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	_, err = js.AddStream(&nats.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage})
	require.NoError(t, err)
	for _, connect := range []struct {
		name string
		open func(string, []string, func(string) (string, bool), string) (*Publisher, error)
	}{{"server", func(name string, urls []string, environment func(string) (string, bool), prefix string) (*Publisher, error) {
		return ConnectPublisher(name, urls, environment, prefix, PublisherClocks{})
	}}, {"command", ConnectCommand}} {
		t.Run(connect.name, func(t *testing.T) {
			publisher, err := connect.open(t.Name(), []string{hub.URL()}, testnats.SeedOnly(seed), prefix)
			require.NoError(t, err)
			t.Cleanup(publisher.client.Close)
			require.True(t, publisher.AwaitConnected(testwait.Context(t)))
			require.True(t, publisher.ConnectionUp())
			exists, err := publisher.StreamExists(testwait.Context(t))
			require.NoError(t, err)
			require.True(t, exists)
		})
	}
}

func TestACommandEndsOnAHubItCannotReachAndAServerWaitsForIt(t *testing.T) {
	t.Parallel()
	server, url := testnats.Start(t)
	server.Stop(t)
	command, err := ConnectCommand(t.Name(), []string{url}, noEnvironment, "")
	require.Error(t, err)
	require.Nil(t, command)
	publisher, err := ConnectPublisher(t.Name(), []string{url}, noEnvironment, "", PublisherClocks{})
	require.NoError(t, err)
	t.Cleanup(publisher.client.Close)
	require.False(t, publisher.ConnectionUp())
	_, err = publisher.OpenRedeliveryState(testwait.Context(t), 1, time.Hour)
	require.ErrorContains(t, err, "NATS is not connected")
}

func TestConnectionUpAnswersWhileAWriteHoldsTheConnectionsLock(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	hold := testnats.StartHandshakeHold(t, url)
	publisher, err := ConnectCommand(t.Name(), []string{hold.URL()}, noEnvironment, "")
	require.NoError(t, err)
	t.Cleanup(publisher.client.Close)
	conn := publisher.client.Connection()
	require.True(t, publisher.ConnectionUp())
	closed := conn.StatusChanged(nats.CLOSED)
	require.NoError(t, conn.FlushWithContext(testwait.Context(t)))
	conn.SetDisconnectErrHandler(nil)
	conn.SetClosedHandler(nil)
	conn.Close()
	testwait.Receive(t, "nats.go to report the closed connection", closed)
	testwait.Eventually(t, "the closed connection status to be observed", func() bool { return !publisher.ConnectionUp() })
	require.True(t, publisher.client.Connected(), "the connection-event flag must remain stale so it cannot stand in for the status")
	release := hold.HoldWriteLockUnfrozen(t, conn)
	defer release()
	answer := make(chan bool, 1)
	go func() { answer <- publisher.ConnectionUp() }()
	require.False(t, testwait.Receive(t, "the closed connection's status while its lock is held", answer))
	testnats.RequireLockHeld(t, conn)
}

func TestRedeliveryStateKeepsRevisionsAndScans(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	publisher, err := ConnectCommand(t.Name(), []string{url}, noEnvironment, "")
	require.NoError(t, err)
	t.Cleanup(publisher.client.Close)
	state, err := publisher.OpenRedeliveryState(testwait.Context(t), 1, time.Hour)
	require.NoError(t, err)
	first, err := state.Create("guid.one", []byte("one"))
	require.NoError(t, err)
	_, err = state.Create("guid.one", []byte("other"))
	require.True(t, IsCASConflict(err), "%v", err)
	second, err := state.Update("guid.one", []byte("two"), first)
	require.NoError(t, err)
	_, err = state.Update("guid.one", []byte("three"), first)
	require.True(t, IsCASConflict(err), "%v", err)
	entry, err := state.Get("guid.one")
	require.NoError(t, err)
	require.Equal(t, RedeliveryEntry{Key: "guid.one", Value: []byte("two"), Revision: second}, entry)
	_, err = state.Put("pending.20261227.01.00.one", []byte("unread"))
	require.NoError(t, err)
	var records, pending []RedeliveryEntry
	require.NoError(t, state.ScanRecords("guid.*", slog.Default(), func(entry RedeliveryEntry) error {
		records = append(records, entry)
		return nil
	}))
	require.Equal(t, []RedeliveryEntry{{Key: "guid.one", Value: []byte("two"), Revision: second}}, records)
	visited, err := state.ScanPending([]string{"pending.20261227.>"}, slog.Default(), func(entry RedeliveryEntry) error {
		pending = append(pending, entry)
		return nil
	})
	require.NoError(t, err)
	require.Equal(t, 1, visited)
	require.Equal(t, "pending.20261227.01.00.one", pending[0].Key)
	require.Empty(t, pending[0].Value)
	require.NoError(t, state.Delete("guid.one"))
	_, err = state.Get("guid.one")
	require.ErrorIs(t, err, nats.ErrKeyNotFound)
}
