package leaks

import (
	"fmt"
	"os"
	"testing"

	"example.com/gotestfixtures/state"
)

// leaked is the state TestLeaks leaves and nothing clears, as a service a test never shuts down.
var leaked bool

// TestMain fails the package after its tests whenever TestLeaks ran, printing why and then the
// line that starts with `TestMain check failed: `, as internal/dispatch/docs' TestMain does for a
// service a test left alive: a check of what the tests did, so a rerun of TestFlaky alone runs it
// without TestLeaks and passes it.
func TestMain(m *testing.M) {
	code := m.Run()
	if leaked {
		fmt.Fprintln(os.Stderr, "TestMain: TestLeaks left its service alive")
		fmt.Fprintln(os.Stderr, "TestMain check failed: TestLeaks left its service alive")
		code = 1
	}
	os.Exit(code)
}

func TestLeaks(t *testing.T) { leaked = true }

// TestFlaky fails on its first attempt and passes on any later one.
func TestFlaky(t *testing.T) {
	if attempt := state.Attempt(t, "flaky"); attempt == 1 {
		fmt.Printf("attempt %d fails, as a flake does\n", attempt)
		t.FailNow()
	}
}
