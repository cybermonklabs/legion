package losshttp_test

import (
	"os"
	"testing"

	"github.com/cybermonklabs/legion/internal/testkit/cmdtest"
)

func TestMain(m *testing.M) {
	os.Exit(cmdtest.Main(m))
}
