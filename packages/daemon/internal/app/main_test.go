package app

import (
	"os"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestMain(m *testing.M) {
	if window, ok := os.LookupEnv(testHeldLinesEnv); ok {
		os.Exit(startWithItsLinesHeld(window))
	}
	if _, ok := os.LookupEnv(testOneLineEnv); ok {
		os.Exit(startWritingOneLine())
	}
	os.Exit(testwait.Run(m))
}
