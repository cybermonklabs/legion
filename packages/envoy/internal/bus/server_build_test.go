package bus_test

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsversion"
)

// answering is the address of something that writes each part by itself to whoever connects, and then ends the connection
// unless it holds it open.
func answering(t *testing.T, hold bool, parts ...string) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				for _, part := range parts {
					_, _ = conn.Write([]byte(part))
					time.Sleep(time.Millisecond)
				}
				if hold {
					_, _ = conn.Read(make([]byte, 1))
				}
			}()
		}
	}()
	return listener.Addr().String()
}

func TestAServerSaysItsNameAndItsBuildBeforeAnyLogin(t *testing.T) {
	t.Parallel()
	address := answering(t, true, `INFO {"server_id":"S","server_na`, `me":"hub-1","version":"2.15.4","git_commit":"4eafb22","auth_required":true}`, "\r\n")
	name, build, err := bus.ServerBuildAt(testwait.Context(t), address)
	require.NoError(t, err)
	require.Equal(t, "hub-1", name)
	require.Equal(t, natsversion.HubBuild{Version: "2.15.4", GitCommit: "4eafb22"}, build)
}

func TestWhatGivesNoINFOHasNoBuild(t *testing.T) {
	t.Parallel()
	gone := answering(t, false)
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	require.NoError(t, closed.Close())
	for name, address := range map[string]string{
		"nobody listens there":   closed.Addr().String(),
		"it ends the connection": gone,
		"it says nothing":        answering(t, true),
		"another program":        answering(t, true, "SSH-2.0-example\r\n"),
		"half an INFO":           answering(t, false, `INFO {"server_name":"hub-1"`),
		"an INFO that is none":   answering(t, true, "INFO hub-1\r\n"),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(testwait.Context(t), 300*time.Millisecond)
			defer cancel()
			said, build, err := bus.ServerBuildAt(ctx, address)
			require.Error(t, err)
			require.Empty(t, said)
			require.Zero(t, build)
		})
	}
}
