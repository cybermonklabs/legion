package record

import (
	"os"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestMain(m *testing.M) {
	os.Exit(testpg.Main("legion_record_test", func() int { return testwait.Run(m) }))
}
