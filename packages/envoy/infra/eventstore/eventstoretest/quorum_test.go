package eventstoretest_test

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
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
		go func() {
			for {
				conn, err := listener.Accept()
				if err != nil {
					return
				}
				command := make([]byte, 4)
				if _, err := conn.Read(command); err == nil {
					switch string(command) {
					case "envi":
						_, _ = fmt.Fprintf(conn, "Environment:\nuser.dir=%s/\nuser.tmp=/tmp/\n", dir)
					case "mntr":
						_, _ = fmt.Fprintf(conn, "zk_version\tv26.8\nzk_server_state\t%s\n", state)
					}
				}
				_ = conn.Close()
			}
		}()
	}
	return addresses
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
}
