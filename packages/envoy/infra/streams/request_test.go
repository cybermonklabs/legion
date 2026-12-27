package streams_test

import (
	"bufio"
	"context"
	"io"
	"net"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/streams"
	"github.com/sjawhar/envoy/internal/testwait"
)

// briefly is a connection whose requests each give up on an answer after wait, before
// streams.RequestWait.
type briefly struct {
	*natsgo.Conn
	wait time.Duration
}

func (b briefly) RequestWithContext(ctx context.Context, subject string, data []byte) (*natsgo.Msg, error) {
	ctx, cancel := context.WithTimeout(ctx, b.wait)
	defer cancel()
	return b.Conn.RequestWithContext(ctx, subject, data)
}

// silentHub answers no request. It serves a connection over a pipe: a wait for it runs on a
// synctest bubble's clock, which a socket's wait would hold still.
type silentHub struct{}

func (silentHub) InProcessConn() (net.Conn, error) {
	client, hub := net.Pipe()
	go func() {
		defer func() { _ = hub.Close() }()
		_, _ = io.WriteString(hub, `INFO {"server_id":"silent","version":"2.15.4","proto":1,"headers":true,"max_payload":1048576}`+"\r\n")
		for lines := bufio.NewScanner(hub); lines.Scan(); {
			if lines.Text() == "PING" {
				_, _ = io.WriteString(hub, "PONG\r\n")
			}
		}
	}()
	return client, nil
}

// A request no hub answers ends after 10 s, whatever its context allows, so a streams command on a
// hub that never answers ends UNKNOWN rather than waiting for good. The scenarios on a hub that
// never answers give each request a shorter wait (briefly).
func TestARequestNoHubAnswersEndsAtRequestWait(t *testing.T) {
	testwait.Bubble(t, func(t testing.TB) {
		conn, err := natsgo.Connect(natsgo.DefaultURL, natsgo.InProcessServer(silentHub{}), natsgo.NoReconnect())
		require.NoError(t, err)
		defer conn.Close()
		start := time.Now()
		err = streams.Request(context.Background(), conn, "$JS.API.INFO", nil, nil)
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.Equal(t, 10*time.Second, time.Since(start))
	})
}
