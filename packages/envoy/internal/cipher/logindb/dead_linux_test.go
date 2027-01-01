package logindb_test

import (
	"context"
	"fmt"
	"net"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/logindb"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func poolsOf(t *testing.T) map[string]*pgxpool.Pool {
	t.Helper()
	login := open(t, storetest.URL(t))
	broker, err := store.New(t.Context(), setting, storetest.URL(t))
	require.NoError(t, err)
	t.Cleanup(broker.Close)
	return map[string]*pgxpool.Pool{
		"the-pool-that-makes-the-tables":     login.Pool,
		"a-pool-of-a-login":                  pathPool(t, login, 1),
		"a-pool-to-the-brokers-own-database": pathPool(t, logindb.In(broker, "broker_test"), 1),
	}
}

func TestTheKernelAsksAfterEachConnectionToTheLoginsDatabase(t *testing.T) {
	t.Parallel()
	for name, pool := range poolsOf(t) {
		conn, err := pool.Acquire(testwait.Context(t))
		require.NoError(t, err, name)
		defer conn.Release()
		socket, err := conn.Conn().PgConn().Conn().(syscall.Conn).SyscallConn()
		require.NoError(t, err, name)
		asks := map[string]int{}
		require.NoError(t, socket.Control(func(fd uintptr) {
			for option, number := range map[string]int{"idle": syscall.TCP_KEEPIDLE, "interval": syscall.TCP_KEEPINTVL, "count": syscall.TCP_KEEPCNT, "unacknowledged": unix.TCP_USER_TIMEOUT} {
				asks[option], err = syscall.GetsockoptInt(int(fd), syscall.IPPROTO_TCP, number)
				require.NoError(t, err, "%s: %s", name, option)
			}
		}), name)
		require.Equal(t, map[string]int{"idle": 10, "interval": 5, "count": 3, "unacknowledged": 25_000}, asks, name)
	}
}

// nobodyAnswers is an address whose machine drops each attempt to connect without a word, since the queue
// of its one listener is full.
func nobodyAnswers(t *testing.T) string {
	t.Helper()
	listener, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, 0)
	require.NoError(t, err)
	t.Cleanup(func() { _ = syscall.Close(listener) })
	require.NoError(t, syscall.Bind(listener, &syscall.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}}))
	require.NoError(t, syscall.Listen(listener, 0))
	bound, err := syscall.Getsockname(listener)
	require.NoError(t, err)
	address := fmt.Sprintf("127.0.0.1:%d", bound.(*syscall.SockaddrInet4).Port)
	for range 16 {
		conn, err := net.DialTimeout("tcp", address, 300*time.Millisecond)
		if err != nil {
			return address
		}
		t.Cleanup(func() { _ = conn.Close() })
	}
	t.Fatal("UNKNOWN: a listener that accepts nobody took 16 connections, so no attempt here goes unanswered")
	return ""
}

func TestADialToTheLoginsDatabaseEndsInTime(t *testing.T) {
	t.Parallel()
	address := nobodyAnswers(t)
	for name, pool := range poolsOf(t) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			began := time.Now()
			_, err := pool.Config().ConnConfig.DialFunc(ctx, "tcp", address)
			require.Error(t, err)
			require.Less(t, time.Since(began), 10*time.Second, "the time of a dial to an address where nobody answers")
		})
	}
}
