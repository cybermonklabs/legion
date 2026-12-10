package bus

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// ownWaitSpare is what the deadline a row gives the request it holds (ownWait) leaves of the test
// binary's deadline: testwait.Margin, the span before that deadline at which every wait of the row
// gives up, and five seconds more. So the request's own deadline, the binary's deadline less Margin
// and 5 s, comes 5 s before the row's give-up, the binary's deadline less Margin, whatever Margin
// is: the order holds by construction.
const ownWaitSpare = testwait.Margin + 5*time.Second

// ownWait is the deadline a row gives the request it holds: what the test binary's deadline leaves
// less ownWaitSpare (testwait.Remaining), so the request's own deadline fires, and fails the row
// with its own error, five seconds before the row's wait for it gives up.
func ownWait(t *testing.T) time.Duration { return testwait.Remaining(t, ownWaitSpare) }
