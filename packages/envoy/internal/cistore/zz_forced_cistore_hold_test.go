//go:build memory

package cistore

import (
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
)

// forcedCistoreChild is the child test that owns the proxy. The base's serveHeapBucket has no
// testing.TB argument; capturing the test here keeps the same forcing at both signatures without
// changing child mode, the fill, or any memory assertion. Only the server child uses the proxy.
var forcedCistoreChild *testing.T

// forcedCistoreHoldSpan is the forcing's subject: hold a request past nats.go's five-second
// default wait, then answer it within the deadline that testnats.MaxWait(t) uses at the head.
const forcedCistoreHoldSpan = 6 * time.Second

func forcedCistoreStartProxy(target string) *testnats.Proxy {
	return testnats.StartProxy(forcedCistoreChild, target)
}

// forcedCistoreHold arms after EnsureKeyValue has finished. The first matching request is the
// fill's final js.StreamInfo, whose error returns directly to the child's t.Fatal. Releasing
// this one hold leaves the second fill unchanged. The parent still connects to the server's
// original URL, not through this proxy.
func forcedCistoreHold(proxy *testnats.Proxy) {
	subject := "$JS.API.STREAM.INFO.KV_" + bus.CIStateBucket
	withheld := proxy.Withhold(subject, "")
	ended := make(chan struct{})
	forcedCistoreChild.Cleanup(func() { close(ended) })
	go func() {
		select {
		case <-withheld.Held():
			fmt.Printf("testnats forced hold: held %s %s\n", subject, forcedCistoreHoldSpan)
			time.AfterFunc(forcedCistoreHoldSpan, withheld.Release)
		case <-ended:
		}
	}()
}
