package bus

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAPresenceRefusalCannotReopenAReplacementConnection(t *testing.T) {
	t.Parallel()
	hold := testnats.StartHandshakeHold(t, testnats.URL(t))
	requester := confirmedHeldRoles(t, hold)
	first := awaitProbed(t, requester)
	old := EndpointConnection{requester: requester, watch: first}
	if err := first.conn.ForceReconnect(); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the replacement connection to be probed", func() bool {
		current := requester.readReplies().probed
		return current.life != first.life && lifeCurrent(current.life)
	})
	current := requester.readReplies().probed
	if err := old.Reopen(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := requester.readReplies().probed; got.life != current.life || !lifeCurrent(current.life) {
		t.Fatal("a refused read reopened the replacement connection")
	}
}
