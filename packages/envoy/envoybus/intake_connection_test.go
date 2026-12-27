package envoybus

import (
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheIntakeConnectionEndsAStalledWriteAtItsOwnDeadline(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	link := testnats.StartHandshakeHold(t, url)
	t.Cleanup(link.Restore)
	publisher, err := ConnectIntake(t.Name(), []string{link.URL()}, noEnvironment, "_INBOX_envoy.dispatch.host%2Eexample")
	require.NoError(t, err)
	t.Cleanup(publisher.client.Close)
	require.True(t, publisher.AwaitConnected(testwait.Context(t)))
	conn := publisher.client.Connection()
	disconnected := make(chan error, 1)
	var once sync.Once
	previous := conn.DisconnectErrHandler()
	conn.SetDisconnectErrHandler(func(conn *nats.Conn, err error) {
		once.Do(func() { disconnected <- err })
		if previous != nil {
			previous(conn, err)
		}
	})
	frozen := link.FreezeWrite(t, conn)
	defer frozen.Thaw()
	if t.Failed() {
		return
	}
	err = testwait.Receive(t, "the intake write deadline to end its stalled socket write", disconnected)
	require.True(t, errors.Is(err, os.ErrDeadlineExceeded), "%v", err)
	_, lasted := frozen.Ended(t)
	require.GreaterOrEqual(t, lasted, 4*time.Second)
	require.Less(t, lasted, 7*time.Second)
}
