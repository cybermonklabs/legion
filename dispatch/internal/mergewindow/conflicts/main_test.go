package conflicts_test

import (
	"os"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/mergewindow/mergewindowtest"
)

func TestMain(m *testing.M) { os.Exit(mergewindowtest.Main(m)) }
