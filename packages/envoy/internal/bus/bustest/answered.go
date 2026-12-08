package bustest

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// Answered is options with a request wait (bus.WithRequestWait) and a start's hang guard
// (bus.WithStartHangGuard), each of the time left to the test's give-up (testwait.GiveUpAt), put
// first, for a client whose JetStream requests and start the test needs answered, since the bus's
// ten seconds and its 36 s guard are margins a loaded runner can pass. Under -timeout 0, whose
// waits have no end, it puts neither first. An option the test names in options, a
// WithRequestWait or a WithStartHangGuard of its own among them, wins: the options apply in order.
// It is the copy, for tests outside package bus, of the bus's own tests' answered
// (internal/bus/clock_options_test.go).
func Answered(t *testing.T, options ...bus.ConnectOption) []bus.ConnectOption {
	end, bounded := testwait.GiveUpAt(t)
	if !bounded {
		return options
	}
	left := time.Until(end)
	return append([]bus.ConnectOption{bus.WithStartHangGuard(left), bus.WithRequestWait(left)}, options...)
}
