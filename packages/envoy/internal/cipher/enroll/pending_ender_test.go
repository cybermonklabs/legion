package enroll_test

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestMain hands package enroll's own tests the requests package's PendingEnder
// (enroll.RequestsPendingEnder), the writer of an ended enrollment's pending requests, which those
// tests cannot import: requests imports enroll, and this package, enroll_test, may.
func TestMain(m *testing.M) {
	enroll.RequestsPendingEnder = requests.PendingEnder{}
	os.Exit(testwait.Run(m))
}
