package stagefault_test

import (
	"os"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func TestMain(m *testing.M) { os.Exit(testpg.Main("legion_stagefault_test", m.Run)) }
