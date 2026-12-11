package sandbox

import (
	"context"
	"net"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

func TestLauncherStartMetricBracketsWrite(t *testing.T) {
	t.Parallel()
	d := testLaunchers()
	conn, peer := net.Pipe()
	defer conn.Close()
	defer peer.Close()
	s := &launcherSession{conn: conn, write: shimwire.NewWriter(conn)}
	started := make(chan struct{}, 1)
	finished := make(chan bool, 1)
	ctx := context.WithValue(context.Background(), launcherStartMetricKey{}, func() func(bool) {
		started <- struct{}{}
		return func(ok bool) { finished <- ok }
	})
	done := make(chan error, 1)
	go func() { done <- d.writeFrame(ctx, s, shimwire.LauncherStart{ID: "one"}) }()
	<-started
	select {
	case <-finished: t.Fatal("write completed before the peer read it")
	default:
	}
	if _, err := shimwire.NewReader(peer).ReadLine(); err != nil { t.Fatal(err) }
	if err := <-done; err != nil { t.Fatal(err) }
	if ok := <-finished; !ok { t.Fatal("successful write reported failure") }

	peer.Close()
	if err := d.writeFrame(ctx, s, shimwire.LauncherStart{ID: "two"}); err == nil { t.Fatal("write to closed peer succeeded") }
	<-started
	if ok := <-finished; ok { t.Fatal("failed write reported success") }
	if err := d.writeFrame(ctx, s, shimwire.LauncherStop{ID: "stop"}); err == nil { t.Fatal("write to closed peer succeeded") }
	select {
	case <-started: t.Fatal("a stop frame started launch timing")
	default:
	}
}
