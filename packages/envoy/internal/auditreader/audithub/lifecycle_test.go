package audithub

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"syscall"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/config"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/boot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/natscallout"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testport"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func startHub(t *testing.T) (context.Context, *Hub) {
	t.Helper()
	ctx := testwait.Context(t)
	h, err := Start(ctx, Settings{Dir: MemoryDir(t), Static: []testnats.StaticUser{Flow()}})
	require.NoError(t, err)
	t.Cleanup(h.Close)
	return ctx, h
}

type socket struct {
	fd, port int
	idle     bool
}

func socketsAt(t *testing.T, host string) []socket {
	t.Helper()
	entries, err := os.ReadDir("/proc/self/fd")
	require.NoError(t, err)
	var found []socket
	for _, entry := range entries {
		fd, err := strconv.Atoi(entry.Name())
		require.NoError(t, err)
		name, err := syscall.Getsockname(fd)
		if err != nil {
			continue
		}
		address, ok := name.(*syscall.SockaddrInet4)
		if !ok || net.IP(address.Addr[:]).String() != host {
			continue
		}
		_, unconnected := syscall.Getpeername(fd)
		listens, err := syscall.GetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_ACCEPTCONN)
		found = append(found, socket{fd: fd, port: address.Port, idle: err == nil && listens == 0 && errors.Is(unconnected, syscall.ENOTCONN)})
	}
	return found
}

func held(t *testing.T, h *Hub) map[int]int {
	t.Helper()
	ports, descriptors := slices.Concat(h.clients, h.routes), map[int]int{}
	for _, s := range socketsAt(t, h.host) {
		if s.idle && slices.Contains(ports, s.port) {
			descriptors[s.port] = s.fd
		}
	}
	return descriptors
}

func routeAddresses(t *testing.T, config string) []string {
	t.Helper()
	options, err := natsserver.ProcessConfigFile(config)
	require.NoError(t, err)
	require.Len(t, options.Routes, 3)
	var addresses []string
	for _, route := range options.Routes {
		addresses = append(addresses, route.Host)
	}
	return addresses
}

func dialFrom(ctx context.Context, from, to string) error {
	local, err := net.ResolveTCPAddr("tcp", from)
	if err != nil {
		return err
	}
	conn, err := (&net.Dialer{LocalAddr: local}).DialContext(ctx, "tcp", to)
	if err != nil {
		return err
	}
	return errors.Join(conn.(*net.TCPConn).SetLinger(0), conn.Close())
}

func unblock(pipe string) {
	if end, err := os.OpenFile(pipe, os.O_RDWR, 0); err == nil {
		_ = os.Remove(pipe)
		_ = end.Close()
	}
}

func TestNoOutgoingConnectionTakesARoutePortBeforeItsServerStarts(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	dir := MemoryDir(t)
	peer, err := testport.ListenLoopback()
	require.NoError(t, err)
	t.Cleanup(func() { _ = peer.Close() })
	config := filepath.Join(dir, "n1.conf")
	require.NoError(t, syscall.Mkfifo(config, 0o600))

	var h *Hub
	var startErr error
	started := make(chan struct{})
	go func() {
		defer close(started)
		h, startErr = Start(ctx, Settings{Dir: dir})
	}()
	t.Cleanup(func() {
		<-started
		if h != nil {
			h.Close()
		}
	})
	t.Cleanup(func() {
		cancel()
		unblock(config)
	})

	var text []byte
	testwait.Returns(t, "the hub to write its first server's configuration", func() { text, err = os.ReadFile(config) })
	require.NoError(t, err)
	written := filepath.Join(dir, "written.conf")
	require.NoError(t, os.WriteFile(written, text, 0o600))
	var refusals []error
	for _, route := range routeAddresses(t, written) {
		refusals = append(refusals, dialFrom(ctx, route, peer.Addr().String()))
	}
	testwait.Returns(t, "the hub to read its first server's configuration", func() { err = os.WriteFile(config, text, 0o600) })
	require.NoError(t, err)
	testwait.Receive(t, "the hub's start", started)
	require.NoError(t, startErr)
	for _, refusal := range refusals {
		require.ErrorIs(t, refusal, syscall.EADDRINUSE, "an outgoing connection took a route port that its server had yet to bind")
	}
}

func TestAHubKeepsItsPortsWhileItsServersAreDown(t *testing.T) {
	t.Parallel()
	ctx, h := startHub(t)
	client, route := h.URLs(2)[0], h.running()[2].ClusterAddr().String()

	h.StopServers(0, 1, 2)
	require.Len(t, held(t, h), 6)

	require.NoError(t, h.StartServers(ctx, 0, 1, 2))
	conn, err := nats.Connect(client, AsStatic(FlowUser), nats.NoReconnect())
	require.NoError(t, err)
	defer conn.Close()
	require.Equal(t, "n3", conn.ConnectedServerName())
	require.Equal(t, route, h.running()[2].ClusterAddr().String())
}

//nolint:paralleltest // The descriptor numbers that Close releases must be free to come back, so no other test may open one.
func TestCloseReleasesEachPortOnce(t *testing.T) {
	_, h := startHub(t)
	holds := held(t, h)
	require.Len(t, holds, 6, "each port is held beside its server's listener")

	h.Close()
	require.Empty(t, socketsAt(t, h.host))

	stranger, port, err := testport.Reserve(&syscall.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}})
	require.NoError(t, err)
	t.Cleanup(func() { _ = syscall.Close(stranger) })
	var released, reused []int
	for _, fd := range holds {
		released = append(released, fd)
	}
	for _, fd := range released {
		again, err := unix.FcntlInt(uintptr(stranger), unix.F_DUPFD_CLOEXEC, fd)
		require.NoError(t, err)
		t.Cleanup(func() { _ = syscall.Close(again) })
		if slices.Contains(released, again) {
			reused = append(reused, again)
		}
	}
	require.NotEmpty(t, reused, "no descriptor number of a released port came back, so a second close proves nothing")

	h.Close()
	for _, fd := range reused {
		name, err := syscall.Getsockname(fd)
		require.NoError(t, err, "a second Close closed a descriptor that is no longer the hub's")
		require.Equal(t, port, name.(*syscall.SockaddrInet4).Port)
	}
}

func TestAStartThatFailsHalfwayReleasesItsPorts(t *testing.T) {
	t.Parallel()
	ctx, dir := testwait.Context(t), MemoryDir(t)
	require.NoError(t, os.Mkdir(filepath.Join(dir, "n2.conf"), 0o700))
	_, err := Start(ctx, Settings{Dir: dir})
	require.ErrorIs(t, err, syscall.EISDIR)
	host, _, err := net.SplitHostPort(routeAddresses(t, filepath.Join(dir, "n1.conf"))[0])
	require.NoError(t, err)
	require.Empty(t, socketsAt(t, host))
}

func TestCloseWaitsForAServersStart(t *testing.T) {
	t.Parallel()
	ctx, h := startHub(t)
	h.StopServers(2)
	found, err := filepath.Glob(filepath.Join(h.settings.Dir, "n3", "jetstream", "*", "_js_", "_meta_", "peers.idx"))
	require.NoError(t, err)
	require.Len(t, found, 1, "the file of its Raft peers that n3 reads as it starts")
	peers := found[0]
	state, err := os.ReadFile(peers)
	require.NoError(t, err)
	require.NoError(t, os.Remove(peers))
	require.NoError(t, syscall.Mkfifo(peers, 0o600))
	t.Cleanup(func() { unblock(peers) })

	ended, end := context.WithCancel(ctx)
	end()
	require.ErrorIs(t, h.StartServers(ended, 2), context.Canceled)
	servers := h.running()
	require.Len(t, servers, 3)
	writer := testwait.Until(t, "n3 to read its Raft peers", func() (*os.File, bool) {
		file, err := os.OpenFile(peers, os.O_WRONLY|syscall.O_NONBLOCK, 0)
		return file, err == nil
	})
	t.Cleanup(func() { _ = writer.Close() })

	closed := make(chan struct{}, 1)
	go func() {
		h.Close()
		closed <- struct{}{}
	}()
	testwait.Returns(t, "the end of n1 and n2", func() {
		servers[0].WaitForShutdown()
		servers[1].WaitForShutdown()
	})
	require.True(t, servers[2].Running(), "n3 was shut down before its start returned")
	require.Len(t, held(t, h), 6)
	require.Empty(t, closed, "the hub closed before n3's start returned")

	_, err = writer.Write(state)
	require.NoError(t, err)
	require.NoError(t, writer.Close())
	testwait.Receive(t, "the hub's close", closed)
	require.False(t, servers[2].Running())
	require.Empty(t, socketsAt(t, h.host))
}

func TestAServersFatalErrorEndsTheHubsStart(t *testing.T) {
	t.Parallel()
	ctx, dir := testwait.Context(t), MemoryDir(t)
	require.NoError(t, os.Mkdir(filepath.Join(dir, "n3"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "n3", "jetstream"), nil, 0o600))
	_, err := Start(ctx, Settings{Dir: dir})
	require.ErrorContains(t, err, "n3")
	require.ErrorContains(t, err, "storage directory is not a directory")
	require.NoError(t, ctx.Err(), "the start waited for its context to end")
}

func TestAFatalServerErrorFailsAReadyHub(t *testing.T) {
	t.Parallel()
	ctx, h := startHub(t)
	h.running()[2].Fatalf("lost the disk of its streams: %v", syscall.EIO)

	err := h.AwaitReady(ctx)
	require.ErrorContains(t, err, "n3")
	require.ErrorContains(t, err, "lost the disk of its streams: input/output error")
	require.NoError(t, ctx.Err(), "the wait lasted until its context ended")

	h.StopServers(2)
	require.NoError(t, h.AwaitReady(ctx), "a stopped server's fatal error outlived it")
}

func TestAnAuditLoginIsCappedFromItsReceipt(t *testing.T) {
	t.Parallel()
	services, err := config.ParseNATSServices("audit-read/-/*=system:serviceaccount:example-ns:audit-reader", boot.Settings{})
	require.NoError(t, err)
	require.Len(t, services, 1)
	service := services[0]
	h := &Hub{
		settings: Settings{Services: services, UserLife: 30 * time.Second},
		secret:   []byte("audit hub test key"),
	}
	now := time.Now().Truncate(time.Second)
	deps := natscallout.Deps{ServiceToken: h.verify, Now: func() time.Time { return now }}
	req := natscallout.Request{
		User:     service.User(),
		Password: h.Token(service, 2*time.Minute),
		Received: now.Add(-time.Second),
	}
	decision, err := h.decide(t.Context(), deps, services, req)
	require.NoError(t, err)
	require.Equal(t, now.Add(29*time.Second), decision.Expires, "the login lasts 30 seconds from the receipt")
}
