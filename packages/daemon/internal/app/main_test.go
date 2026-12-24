package app

import (
	"os"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestMain(m *testing.M) {
	if grace, ok := os.LookupEnv(testHeldLinesEnv); ok {
		os.Exit(startWithItsLinesHeld(grace))
	}
	os.Exit(testwait.Run(m))
}
