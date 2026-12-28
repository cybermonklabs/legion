package e2e

import (
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) {
	secrets.DefaultDeadlineForTest(testwait.MainGiveUpAt)
	os.Exit(testwait.Run(m))
}
