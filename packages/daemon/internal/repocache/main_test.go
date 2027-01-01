package repocache

import (
	"flag"
	"os"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

var forcedEvery = flag.Duration("forced.every", 0, "")

var forcedFirst = flag.Duration("forced.first", 0, "")

func TestMain(m *testing.M) {
	fixtureenv.MustGuard()
	forcedCheckDelay = func(first bool) time.Duration {
		if first {
			return *forcedEvery + *forcedFirst
		}
		return *forcedEvery
	}
	os.Exit(testwait.Run(m))
}
