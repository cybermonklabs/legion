package countmain

import (
	"fmt"
	"os"
	"testing"

	"example.com/gotestfixtures/state"
)

// TestMain prints a count after the tests on every run, as internal/dispatch/docs' TestMain prints
// its count of services, and fails the package for nothing it counts: the line carries no
// `TestMain check failed: ` mark.
func TestMain(m *testing.M) {
	code := m.Run()
	fmt.Fprintln(os.Stderr, "countmain: 0 services still alive after the tests")
	os.Exit(code)
}

func TestLeaks(t *testing.T) {}

// TestFlaky fails on its first attempt and passes on any later one.
func TestFlaky(t *testing.T) {
	if attempt := state.Attempt(t, "flaky"); attempt == 1 {
		fmt.Printf("attempt %d fails, as a flake does\n", attempt)
		t.FailNow()
	}
}
