package githubtest

import (
	"testing"

	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
)

func RequestDeadlineAtTheGiveUp(t testing.TB) clock.Deadline {
	return clock.DeadlineAt(testwait.GiveUpAt(t))
}
