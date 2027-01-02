package stream

import (
	"os"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestMain(m *testing.M) {
	os.Exit(testwait.Run(m))
}
