package bus

import (
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// closeClient is bustest.Close, which this package's tests cannot import (bustest imports the
// bus): it closes client through the shared wait, so a close that never returns fails the test
// naming the close rather than hanging the binary to its timeout.
func closeClient(t testing.TB, client *Client) {
	t.Helper()
	testwait.Returns(t, "the NATS client to close", client.Close)
}
