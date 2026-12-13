//go:build natslive

package gcp_test

import (
	"context"
	"errors"
	"net"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/pulumi/pulumi-go-provider/integration/fake"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAStrayAddressProbeCannotConnectToItself(t *testing.T) {
	t.Parallel()
	fd, port, err := testport.Reserve(&syscall.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, syscall.Close(fd)) })

	dialer := strayAddressDialer()
	dialer.LocalAddr.(*net.TCPAddr).Port = port
	// Reuse the held reservation to force the source-port collision without leaving the
	// destination free for another test's listener.
	dialer.Control = func(_, _ string, raw syscall.RawConn) error {
		var optionErr error
		err := raw.Control(func(fd uintptr) {
			optionErr = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 1)
		})
		if err != nil {
			return err
		}
		return optionErr
	}
	conn, err := dialer.DialContext(testwait.Context(t), "tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if conn != nil {
		t.Cleanup(func() { require.NoError(t, conn.Close()) })
		t.Logf("the probe connected from %s to %s", conn.LocalAddr(), conn.RemoteAddr())
	}
	require.ErrorIs(t, err, syscall.ECONNREFUSED, "the non-listening destination must refuse the probe, not return a TCP self-connection")
}

func TestAStrayAddressProbeIdentifiesAPulumiMonitor(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	monitor, done, err := fake.StartMonitorServer(ctx, fake.NewResourceMonitorServer(newMocks()))
	require.NoError(t, err)
	t.Cleanup(func() {
		cancel()
		require.NoError(t, testwait.Receive(t, "the Pulumi monitor to stop", done))
	})
	monitorHost, portText, err := net.SplitHostPort(monitor)
	require.NoError(t, err)
	require.Equal(t, "127.0.0.1", monitorHost)
	port, err := strconv.Atoi(portText)
	require.NoError(t, err)

	host := testport.LoopbackIP().String()
	const name = "stray-probe-control"
	natsServer := installTools(t, t.TempDir(), liveTool{natsServerTool, "nats-server"})[0]
	_, err = startReady(t, name, exec.Command(natsServer, "-a", host, "-p", portText, "-n", name), func(p *cmdtest.Process) error {
		if strings.Contains(p.Output.String(), "Server is ready") {
			return nil
		}
		return errors.New("the NATS control is not ready")
	})
	require.NoError(t, err)
	requireNoStrayReaches(t, name, host, port)
}
