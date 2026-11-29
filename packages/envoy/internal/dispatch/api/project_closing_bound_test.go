package api

import (
	"testing"

	"github.com/sjawhar/envoy/internal/privatebucket"
)

// TestTheListenersFailClosedBoundIsUnderTheClosingFloor: the longest a listener can go on reading a
// project as public after Dispatch writes its key, the closing state's start (access.StartClosing),
// is privatebucket.FailClosedAfter past its last confirmation plus one probe, privatebucket.ProbeEvery;
// by then it has failed closed. The switch to private completes no sooner than developerBoxSettle
// after closing_since, which StartClosing sets after the key's write, so every listener has applied
// the key or failed closed before any message of the project is stored private only
// (dispatch://INFRA-6179, D6, W14).
func TestTheListenersFailClosedBoundIsUnderTheClosingFloor(t *testing.T) {
	if bound := privatebucket.FailClosedAfter + privatebucket.ProbeEvery; bound >= developerBoxSettle {
		t.Fatalf("a listener fails closed up to %s (FailClosedAfter %s + ProbeEvery %s) after a key's write, not under the closing floor developerBoxSettle, %s",
			bound, privatebucket.FailClosedAfter, privatebucket.ProbeEvery, developerBoxSettle)
	}
}
