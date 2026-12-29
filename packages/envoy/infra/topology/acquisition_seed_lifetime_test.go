//go:build unix

package topology

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestTopologyAcceptedSeedReconnectOutlivesAcquisitionBound(t *testing.T) {
	seed, public := testnats.User(t)
	_, server := testnats.StartNkeyUsers(t, testnats.NkeyUser{Public: public})
	first := testnats.StartProxy(t, server)
	second := testnats.StartProxy(t, server)
	path := filepath.Join(t.TempDir(), "seed")
	require.NoError(t, os.WriteFile(path, []byte(seed), 0o600))
	start := time.Unix(0, 0).UTC()
	clk := clocktest.New(start)
	parent, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	held, err := admitted(parent, clk, first.URL()+","+second.URL(), path, nil,
		11*time.Second, start.Add(11*time.Second), io.Discard, true)
	require.NoError(t, err)
	defer held.close()
	_, hasDeadline := held.owner.ctx.Deadline()
	require.False(t, hasDeadline)
	connected := held.conn.ConnectedUrlRedacted()
	clk.Advance(12 * time.Second)
	require.NoError(t, held.owner.ctx.Err())
	if connected == first.URL() {
		first.Cut()
	} else {
		second.Cut()
	}
	testwait.Eventually(t, "the accepted seeded attempt to reconnect after its acquisition bound", func() bool {
		return held.conn.IsConnected() && held.conn.ConnectedUrlRedacted() != connected
	})
	require.NoError(t, held.conn.FlushWithContext(testwait.Context(t)))
	held.close()
	require.ErrorIs(t, held.owner.ctx.Err(), context.Canceled)
}
