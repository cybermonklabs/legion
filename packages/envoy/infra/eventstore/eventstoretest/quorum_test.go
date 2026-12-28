package eventstoretest_test

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/eventstore/eventstoretest"
)

// keepers answers Keeper's envi and mntr at an address of its own for each member, as the Keeper
// whose working directory dirs names, and returns the addresses.
func keepers(t *testing.T, dirs []string, state string) []string {
	t.Helper()
	addresses := make([]string, len(dirs))
	for i, dir := range dirs {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		t.Cleanup(func() { _ = listener.Close() })
		addresses[i] = listener.Addr().String()
		go serve(listener, func(conn net.Conn) {
			reply(conn, command(conn), dir, state)
			_ = conn.Close()
		})
	}
	return addresses
}

// serve hands each connection listener accepts to handle on a goroutine of its own, as Keeper
// answers each connection on a thread of its pool.
func serve(listener net.Listener, handle func(net.Conn)) {
	for {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		go handle(conn)
	}
}

// command reads Keeper's four-letter command from conn.
func command(conn net.Conn) string {
	command := make([]byte, 4)
	if _, err := io.ReadFull(conn, command); err != nil {
		return ""
	}
	return string(command)
}

// reply writes the answer to command of the Keeper whose working directory is dir and whose state
// is state.
func reply(conn net.Conn, command, dir, state string) {
	switch command {
	case "envi":
		_, _ = fmt.Fprintf(conn, "Environment:\nuser.dir=%s/\nuser.tmp=/tmp/\n", dir)
	case "mntr":
		_, _ = fmt.Fprintf(conn, "zk_version\tv26.8\nzk_server_state\t%s\n", state)
	}
}

// exiting answers at an address of its own as the Keeper whose working directory is ours, in no
// quorum, until it exits as a Keeper process does: it stops listening, another run's leader, whose
// working directory is theirs, listens at the address, and each connection it accepted closes. It
// exits once it has accepted a connection (exits "accept") or once it has read the command exits,
// whose answer it sends after the other run's leader listens. It returns the address.
func exiting(t *testing.T, ours, theirs, exits string) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	address := listener.Addr().String()
	var (
		mu       sync.Mutex
		accepted []net.Conn
		exited   bool
	)
	t.Cleanup(func() { _ = listener.Close() })
	exit := func() {
		mu.Lock()
		defer mu.Unlock()
		if exited {
			return
		}
		exited = true
		_ = listener.Close()
		replacement, err := net.Listen("tcp", address)
		if err != nil {
			t.Errorf("another run's Keeper listens at %s: %v", address, err)
			return
		}
		t.Cleanup(func() { _ = replacement.Close() })
		go serve(replacement, func(conn net.Conn) {
			reply(conn, command(conn), theirs, "leader")
			_ = conn.Close()
		})
	}
	closeAccepted := func() {
		mu.Lock()
		defer mu.Unlock()
		for _, conn := range accepted {
			_ = conn.Close()
		}
	}
	go serve(listener, func(conn net.Conn) {
		mu.Lock()
		accepted = append(accepted, conn)
		gone := exited
		mu.Unlock()
		if gone || exits == "accept" {
			exit()
			closeAccepted()
			return
		}
		asked := command(conn)
		if asked == exits {
			exit()
		}
		reply(conn, asked, ours, "standalone")
		_ = conn.Close()
		if asked == exits {
			closeAccepted()
		}
	})
	return address
}

func TestInQuorumTakesOnlyTheEnsembleThisRunStarted(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	const members = 3
	ours, theirs := make([]string, members), make([]string, members)
	for i := range members {
		dir := filepath.Join(root, eventstoretest.KeeperDir(i+1))
		require.NoError(t, os.Mkdir(dir, 0o755))
		var err error
		ours[i], err = filepath.EvalSymlinks(dir)
		require.NoError(t, err)
		theirs[i] = filepath.Join(t.TempDir(), eventstoretest.KeeperDir(i+1))
	}
	for _, c := range []struct {
		name   string
		dirs   []string
		state  string
		quorum bool
		fails  string
	}{
		{"this run's ensemble with a leader", ours, "leader", true, ""},
		{"this run's ensemble with no quorum", ours, "standalone", false, ""},
		{"another run's ensemble with a leader", theirs, "leader", false, "a Keeper of another run holds the address"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			quorum, err := eventstoretest.InQuorumAt(t.Context(), root, keepers(t, c.dirs, c.state))
			if c.fails != "" {
				require.ErrorContains(t, err, c.fails)
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, c.quorum, quorum)
		})
	}
	t.Run("an ended context", func(t *testing.T) {
		t.Parallel()
		addresses := keepers(t, ours, "leader")
		ended, cancel := context.WithTimeout(t.Context(), time.Nanosecond)
		defer cancel()
		<-ended.Done()
		quorum, err := eventstoretest.InQuorumAt(ended, root, addresses)
		require.NoError(t, err)
		require.False(t, quorum, "a quorum read after the caller's deadline is no quorum")
	})
	t.Run("this run's ensemble under a path with a newline", func(t *testing.T) {
		t.Parallel()
		root := filepath.Join(t.TempDir(), "a\nrun")
		dirs := make([]string, members)
		for i := range members {
			dir := filepath.Join(root, eventstoretest.KeeperDir(i+1))
			require.NoError(t, os.MkdirAll(dir, 0o755))
			var err error
			dirs[i], err = filepath.EvalSymlinks(dir)
			require.NoError(t, err)
		}
		quorum, err := eventstoretest.InQuorumAt(t.Context(), root, keepers(t, dirs, "leader"))
		require.NoError(t, err)
		require.True(t, quorum)
	})
}

func TestInQuorumTakesNoAnswerOfAKeeperInTheAddressOfOneThatExited(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dir := filepath.Join(root, eventstoretest.KeeperDir(1))
	require.NoError(t, os.Mkdir(dir, 0o755))
	ours, err := filepath.EvalSymlinks(dir)
	require.NoError(t, err)
	theirs := filepath.Join(t.TempDir(), eventstoretest.KeeperDir(1))
	for _, exits := range []string{"accept", "envi", "mntr"} {
		t.Run("this run's Keeper exits after "+exits, func(t *testing.T) {
			t.Parallel()
			quorum, err := eventstoretest.InQuorumAt(t.Context(), root, []string{exiting(t, ours, theirs, exits)})
			require.NoError(t, err)
			require.False(t, quorum, "the only leader is another run's, at the address of this run's Keeper once it exited")
		})
	}
}
