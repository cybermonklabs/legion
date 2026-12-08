package rooms

import (
	"flag"
	"os"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

// TestMain registers -capture-room-replies (captureRoomReplies), which m.Run parses, and removes
// the NATS server the package's tests share (testnats.Main).
func TestMain(m *testing.M) {
	flag.BoolVar(&captureRoomReplies, "capture-room-replies", false, "write live NATS room reply fixtures")
	os.Exit(testnats.Main(m))
}
