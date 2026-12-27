//go:build natslive

package core_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// row469LeaveFourSeconds is row found-rows-2-md 469's forced mode: it holds the test until 4 s are left
// before it gives up, less than the 5 s that the shipped listener takes to send a missed message again.
// The same bytes run at the base and the head.
func row469LeaveFourSeconds(t *testing.T) {
	t.Helper()
	end, bounded := testwait.GiveUpAt(t)
	if !bounded {
		t.Fatal("ROW469 FORCING: the test binary has no deadline")
	}
	held := time.Until(end) - 4*time.Second
	t.Logf("ROW469 FORCING: held for %s, so the message to the absent session is sent with 4 s left", held.Round(time.Millisecond))
	time.Sleep(held)
}
