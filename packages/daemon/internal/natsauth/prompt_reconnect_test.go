package natsauth_test

import (
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/testnatscallout"

	"github.com/cybermonklabs/legion/packages/daemon/internal/natsauth"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testnats"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testnkeys"
)

func TestTheDaemonIsBackAtOnceAfterItsServiceLoginEnds(t *testing.T) {
	t.Parallel()
	hub := testnatscallout.StartEndingLogins(t, "daemon/-/*")
	conn := connectService(t, hub.Hub, hub.TokenFile, nil, nats.ReconnectWait(time.Hour))
	hub.RequireBackAfterTwoCuts(t, t.Name(), conn.IsConnected)
}

func TestASeedLoginKeepsThePlainReconnectWait(t *testing.T) {
	t.Parallel()
	seed, public := testnkeys.User(t)
	conn, err := natsauth.Connect([]string{testnats.StartNkeyAuthorizedInProcess(t, public)}, seed, t.Name(), natsauth.ReconnectForever())
	if err != nil {
		t.Fatalf("connect with the seed: %v", err)
	}
	t.Cleanup(conn.Close)
	if conn.Opts.CustomReconnectDelayCB != nil || conn.Opts.ReconnectWait != nats.DefaultReconnectWait {
		t.Fatalf("a seed login waits %s with a wait of its own set %t, want nats.go's %s and none: the same refusal twice in a row closes such a connection for good, and prompt waits bring the second within a quarter of a second",
			conn.Opts.ReconnectWait, conn.Opts.CustomReconnectDelayCB != nil, nats.DefaultReconnectWait)
	}
}
