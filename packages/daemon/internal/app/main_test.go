package app

import (
	"os"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestMain(m *testing.M) {
	if graceAndStop, ok := os.LookupEnv(testHeldLinesEnv); ok {
		os.Exit(startWithItsLinesHeld(graceAndStop))
	}
	if _, ok := os.LookupEnv(testOneLineEnv); ok {
		os.Exit(startWritingOneLine())
	}
	os.Exit(testwait.Run(m))
}
