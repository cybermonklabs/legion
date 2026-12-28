package bus

import (
	"errors"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestSessionPullLostNamesOnlyARunningClientsOpenConnection(t *testing.T) {
	t.Parallel()
	t.Run("open then closed", func(t *testing.T) {
		t.Parallel()
		_, consumers := sessionConsumersOnStream(t)
		client := consumers.client
		conn := client.Connection()
		pull := &SessionPull{watch: connWatch{client: client, conn: conn}}
		err := pull.Lost()
		if !errors.Is(err, ErrSessionPullReconnected) || !errors.Is(err, ErrRequestLostWithConnection) || !Reconnected(testwait.Context(t), err) {
			t.Fatalf("open connection's loss = %v; want a pull loss naming the running client", err)
		}
		conn.Close()
		if err := pull.Lost(); err != nil {
			t.Fatalf("closed connection's loss = %v; want nil, since the pull cannot reconnect on it", err)
		}
	})
	t.Run("stopped client", func(t *testing.T) {
		t.Parallel()
		_, consumers := sessionConsumersOnStream(t)
		client := consumers.client
		pull := &SessionPull{watch: connWatch{client: client, conn: client.Connection()}}
		consumers.Close()
		if err := pull.Lost(); err != nil {
			t.Fatalf("stopped client's loss = %v; want nil", err)
		}
	})
}
