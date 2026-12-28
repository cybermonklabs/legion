package natsauth_test

import (
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/daemon/internal/natsauth"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testnats"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testnkeys"
)

func TestADaemonSeedRefusedTwiceCloses(t *testing.T) {
	_, allowed := testnkeys.User(t)
	url := testnats.StartNkeyAuthorizedInProcess(t, allowed)
	stranger := testnkeys.UserSeed(t)
	closed := make(chan struct{})
	conn, err := natsauth.Connect([]string{url}, stranger, "authabort-test",
		nats.RetryOnFailedConnect(true), natsauth.ReconnectForever(), nats.ReconnectWait(50*time.Millisecond),
		nats.ClosedHandler(func(*nats.Conn) { close(closed) }))
	if err != nil {
		t.Fatalf("Connect with RetryOnFailedConnect answered %v; it should hand back a connection that keeps trying", err)
	}
	defer conn.Close()
	select {
	case <-closed:
	case <-time.After(30 * time.Second):
		t.Fatalf("the connection kept trying after the same refusal twice: the daemon's seed path no longer gives up as at the merge base (connected: %t)", conn.IsConnected())
	}
}
