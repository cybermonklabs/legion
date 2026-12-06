package once

import (
	"fmt"
	"testing"

	"example.com/gotestfixtures/state"
)

// TestFailsOnceThenPasses fails its first attempt and passes any later one, as a flake does:
// go-test.test.sh holds that its first failure fails the step on every event.
func TestFailsOnceThenPasses(t *testing.T) {
	if attempt := state.Attempt(t, "once"); attempt == 1 {
		fmt.Printf("attempt %d fails, as a flake does\n", attempt)
		t.FailNow()
	}
}

func TestPassesEveryTime(t *testing.T) {}
