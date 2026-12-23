//go:build unix

package testnats

import (
	"bytes"
	"runtime"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

const streamDeleteCleanup = "created by github.com/nats-io/nats-server/v2/server.(*stream).stop in goroutine "

const serverFrame = "github.com/nats-io/nats-server/v2/server."

// AwaitStreamDeleteCleanups waits until no goroutine that a stream delete started in this process
// is running, so that the next create of a stream, in an account whose last stream the test
// deleted, finds the account's directories where it makes them. A create that comes while that
// goroutine runs can lose the account's streams directory between making it and making its own
// stream's directory in it, and nats-server answers it "error creating store for stream"
// (err_code 10049, server/jetstream_api.go).
//
// No API says when the goroutine has run, and the store cannot show it either: the goroutine
// leaves a directory that is not empty where it is. The wait observes every in-process server's
// delete cleanup, not one stream's. The caller must keep a server running. A dump with server
// frames and no matching cleanup creator ends the wait, including its first read. A dump with
// no server frame fails the test because it cannot show the live server's cleanup state.
func AwaitStreamDeleteCleanups(t testing.TB) {
	t.Helper()
	buf := make([]byte, 1<<20)
	awaitStreamDeleteCleanups(t, func() []byte {
		for {
			n := runtime.Stack(buf, true)
			if n < len(buf) {
				return buf[:n]
			}
			buf = make([]byte, 2*len(buf))
		}
	})
}

func awaitStreamDeleteCleanups(t testing.TB, dump func() []byte) {
	t.Helper()
	testwait.Until(t, "no goroutine of a nats-server stream delete to be running", func() (int, bool) {
		running, hasServerFrame := streamDeleteCleanups(dump())
		if !hasServerFrame {
			t.Fatalf("the goroutines of this process hold no frame of nats-server (%s), so they cannot show a stream delete's", serverFrame)
		}
		return running, running == 0
	})
}

func streamDeleteCleanups(dump []byte) (running int, hasServerFrame bool) {
	return bytes.Count(dump, []byte(streamDeleteCleanup)), bytes.Contains(dump, []byte(serverFrame))
}
