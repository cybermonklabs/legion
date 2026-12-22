package api

import (
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Every mount of the live socket signals its upgrade's resolution (liveUpgradeResolved, which the
// sight gate's viewer read sends, liveSocketViewer): the socket's checks start only once it has,
// so a mount whose chain never sends it leaves its socket unchecked for its whole life
// (whileCallerResolves). The server is mounted as a checkProcess mounts it, on a
// routing.RecordingMux, which records each pattern register mounted, with a fake clock and a check
// each second. Each mount of liveSocketPattern is dialled with the shared bearer: its socket
// carries the signal closed, and its first check is armed one check after the open.
//
// Control: liveSocketViewer without its call of liveUpgradeResolved fails naming the mount.
func TestEachMountOfTheLiveSocketSignalsItsUpgradesResolution(t *testing.T) {
	t.Parallel()
	const check = time.Second
	mux := &routing.RecordingMux{}
	process := newCheckProcessOn(t, storetest.Open(t), check, mux)
	var mounts int
	for _, mount := range mux.Mounts {
		path := mount.Pattern
		if _, after, method := strings.Cut(path, " "); method {
			path = after
		}
		if path != liveSocketPattern {
			continue
		}
		mounts++
		opened := process.clock.Now()
		client := openLiveSocketAt(t, gws.DefaultDialer, process.wsURL(liveSocketPattern+"?"+contracts.LiveSocketWebBuildParam+"=dev"), withBearer("agent-token")).read()
		socket := testwait.Until(t, "the live socket mounted at "+mount.Pattern+" to register", func() (*liveSocket, bool) {
			open := process.served.liveSockets.all()
			if len(open) != 1 {
				return nil, false
			}
			return open[0], true
		})
		resolved, carried := socket.ctx.Value(liveUpgradeResolvedKey{}).(chan struct{})
		if !carried || !ended(resolved) {
			t.Fatalf("the live socket mounted at %q opened with its upgrade's resolution never signalled (signal carried: %t): its checks never start", mount.Pattern, carried)
		}
		awaitArmedAt(t, process.clock, "the first check of the live socket mounted at "+mount.Pattern, opened.Add(check))
		_ = client.conn.Close()
		waitUntil(t, "the live socket mounted at "+mount.Pattern+" to close", func() bool { return len(process.served.liveSockets.all()) == 0 })
	}
	if mounts == 0 {
		t.Fatalf("register mounted nothing at %s, want the live socket (mounts: %v)", liveSocketPattern, mux.Mounts)
	}
}
