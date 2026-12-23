package main

import (
	"os"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
)

var startupRestored = []string{"DISPATCH_URL", "DISPATCH_TOKEN_FILE", "ENVOY_TOKEN_FILE", "NATS_NKEY_SEED_FILE"}

type startupValue struct {
	value string
	set   bool
}

var startupEnvironment map[string]startupValue

func snapshotStartupEnvironment() {
	startupEnvironment = make(map[string]startupValue, len(startupRestored))
	for _, name := range startupRestored {
		value, set := os.LookupEnv(name)
		startupEnvironment[name] = startupValue{value: value, set: set}
	}
}

func unsetRestored(t *testing.T, names ...string) {
	t.Helper()
	held := make(map[string]startupValue, len(names))
	for _, name := range names {
		value, set := os.LookupEnv(name)
		held[name] = startupValue{value: value, set: set}
	}
	t.Cleanup(func() {
		for _, name := range names {
			want := held[name]
			value, set := os.LookupEnv(name)
			switch {
			case want.set && !set:
				t.Errorf("%s is unset once this test ended; it held %q when the test began", name, want.value)
			case !want.set && set:
				t.Errorf("%s is set to %q once this test ended; the test began without it at all", name, value)
			case value != want.value:
				t.Errorf("%s holds %q once this test ended, against %q when the test began", name, value, want.value)
			}
		}
	})
	fixtureenv.Unset(t, names...)
}

// A variable a test takes out of this binary's own environment is back once that test ends.
// TestControllerStartOmitsTheOptionalPointersTheFileDoesNotSet clears the four of startupRestored
// through fixtureenv.Unset, which leaves putting them back to Go's own cleanup; this test reads
// them again and compares each with what the process held when the binary started, whether it
// held it included. The unsetter changes the whole process's environment, so it runs one at a
// time with the package's other serial tests, and this test calls t.Parallel: go test starts a
// parallel test only once every serial test of the package has ended, whatever order -shuffle
// gives them, and a reader that ran before the unsetter would prove nothing.
//
// Three of the four are provable this way, not all four. TestMain clears NATS_NKEY_SEED_FILE
// before it takes the snapshot (main_test.go): the snapshot records that name as absent, and it
// stays absent whatever any test here does. The call at the site covers all four; what this test
// proves is DISPATCH_URL, DISPATCH_TOKEN_FILE and ENVOY_TOKEN_FILE.
func TestTheVariablesAControllerTestClearsAreBackOnceItEnds(t *testing.T) {
	t.Parallel()
	if startupEnvironment == nil {
		t.Fatal("TestMain took no snapshot of the environment this binary started with")
	}
	for _, name := range startupRestored {
		want := startupEnvironment[name]
		value, set := os.LookupEnv(name)
		switch {
		case want.set && !set:
			t.Errorf("%s is unset; the binary started with it %q", name, want.value)
		case !want.set && set:
			t.Errorf("%s is %q; the binary started without it", name, value)
		case value != want.value:
			t.Errorf("%s is %q; the binary started with %q", name, value, want.value)
		}
	}
}
