package stores

import (
	"context"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func oneSet(conn *nats.Conn) Conns { return Conns{Log: conn, Native: conn} }

func TestARequestWhoseStreamHasNoSideIsNotSent(t *testing.T) {
	t.Parallel()
	const unknown = "KV_envoy_store_without_a_side"
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url, nats.ReconnectBufSize(-1))
	store, err := New(oneSet(conn), NewPlaces(), SignIn, new(bus.LeaderAsks))
	require.NoError(t, err)
	sent := conn.Stats().OutMsgs
	for _, subject := range []string{
		"$JS.API.STREAM.INFO." + unknown, "$JS.API.STREAM.MSG.GET." + unknown, "$JS.API.STREAM.INFO.", "$JS.API.STREAM.NAMES",
		native.DeadLetterPrefix + "ses_a.c1", "$KV." + native.PresenceBucket + "." + native.ReadServiceKey,
	} {
		for _, requests := range []bus.Requester{store, infoRequests{store: store}} {
			_, err := requests.RequestWithContext(testnats.Context(t), subject, nil)
			require.Error(t, err, subject)
		}
	}
	_, err = store.publish(testnats.Context(t), unknown, func(*nats.Conn) (uint64, error) {
		t.Error("a write to a stream without a side was begun")
		return 0, nil
	})
	require.Error(t, err)
	require.Equal(t, sent, conn.Stats().OutMsgs)
}

func TestARecordIsWrittenOnlyWhileBothConnectionsStand(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	reconnect := func(t *testing.T, conn *nats.Conn) {
		require.NoError(t, conn.ForceReconnect())
		testwait.Until(t, "the storage connection to stand again", func() (uint64, bool) {
			reconnects := conn.Stats().Reconnects
			return reconnects, reconnects > 0 && conn.IsConnected()
		})
	}
	ends := func(_ *testing.T, conn *nats.Conn) { conn.Close() }
	for _, row := range []struct {
		name   string
		meets  func(t *testing.T, conn *nats.Conn)
		native bool
		writes bool
	}{
		{"both_stand", func(*testing.T, *nats.Conn) {}, false, true},
		{"the_log_connection_made_again", reconnect, false, false},
		{"the_native_connection_made_again", reconnect, true, false},
		{"the_log_connection_lost", ends, false, false},
		{"the_native_connection_lost", ends, true, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			dial := func() *nats.Conn {
				conn, err := testnats.AwaitConnectSeed(t, url, "", nats.ReconnectBufSize(-1), nats.MaxReconnects(-1), nats.ReconnectWait(10*time.Millisecond),
					func(options *nats.Options) error { options.AllowReconnect = true; return nil })
				require.NoError(t, err)
				t.Cleanup(conn.Close)
				return conn
			}
			s := recordStore(t, recordInfo)
			s.conns = Conns{Log: dial(), Native: dial()}
			at := Record{Key: "session.ses_a", StoreID: "records-a", Value: bus.StreamValue{Seq: 8}, connection: s.connection()}
			if row.native {
				row.meets(t, s.conns.Native)
			} else {
				row.meets(t, s.conns.Log)
			}
			wrote := false
			_, err := s.changeRecord(testnats.Context(t), time.Second, at, []byte(`{"place":7}`), false, false, func(context.Context, uint64) (uint64, error) {
				wrote = true
				return 9, nil
			})
			require.Equal(t, row.writes, wrote)
			require.Equal(t, row.writes, err == nil, "%v", err)
		})
	}
}
