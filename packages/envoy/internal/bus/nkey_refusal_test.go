package bus_test

import (
	"fmt"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
func TestANkeyConnectionRefusedTwiceClosesAsAtTheMergeBase(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	_, other := testnats.User(t)
	server, url := testnats.StartNkeyAuthorizedServer(t, public)
	nc, err := bus.Dial("nkey-refusal-test", []string{url}, testnats.SeedOnly(seed))
	require.NoError(t, err)
	defer nc.Close()
	require.True(t, nc.IsConnected())

	server.Restart(t, fmt.Sprintf("jetstream {}\nauthorization {\n  users = [ { nkey: %q } ]\n}\n", other))
	testwait.Until(t, "the bus connection whose seed the hub refuses twice to close, as it does at the merge base", func() (nats.Status, bool) {
		status := nc.Status()
		return status, status == nats.CLOSED
	})
}
