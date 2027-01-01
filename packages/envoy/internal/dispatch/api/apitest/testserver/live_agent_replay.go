//go:build testhooks

package testserver

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
)

func EndedReasonOf(t *testing.T, frame any, sub string) string {
	t.Helper()
	ended, ok := frame.(access.LiveEnded)
	if !ok || ended.Sub != sub {
		t.Fatalf("frame = %+v, want the end of %s", frame, sub)
	}
	return ended.Reason
}
