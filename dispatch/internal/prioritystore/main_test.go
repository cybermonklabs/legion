package prioritystore

import (
	"os"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
)

func TestMain(m *testing.M) { os.Exit(storetest.MainEager(m)) }
