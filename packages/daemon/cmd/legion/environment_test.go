package main

import (
	"os"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
)

// startupRestored are the variables TestControllerStartOmitsTheOptionalPointersTheFileDoesNotSet
// takes out of this binary's own environment for its own run. Each is a pointer a pane's run of
// `legion controller start` reads, so a test that left one of them gone would hand every test
// after it an environment the process never had. That test names this list rather than spelling
// the variables again, both where it clears them and where it reads the child's environment
// back, so a name added here is cleared, asserted at the call site, and restored below.
var startupRestored = []string{"DISPATCH_URL", "DISPATCH_TOKEN_FILE", "ENVOY_TOKEN_FILE", "NATS_NKEY_SEED_FILE"}

// startupValue is what the process held of one variable: its value, and whether it held the
// variable at all, so an empty value is told from none (os.LookupEnv).
type startupValue struct {
	value string
	set   bool
}

// startupEnvironment is what the process held of startupRestored when the test binary started.
var startupEnvironment map[string]startupValue

// snapshotStartupEnvironment records what the process holds of startupRestored. TestMain calls it
// after it clears the NATS seed variables and before fixtureenv.Guard, the first thing after that
// in this binary that changes the environment, as fixtureenv takes its own unguarded snapshot there.
func snapshotStartupEnvironment() {
	startupEnvironment = make(map[string]startupValue, len(startupRestored))
	for _, name := range startupRestored {
		value, set := os.LookupEnv(name)
		startupEnvironment[name] = startupValue{value: value, set: set}
	}
}

// unsetRestored takes names out of this binary's own environment for the rest of t, as
// fixtureenv.Unset does, and asserts in a cleanup registered before that call that each is back
// once t ends. Cleanups run last registered first, so this one runs after the restore t.Setenv
// registers inside Unset: the test that takes a variable away is the test that proves it comes
// back, it proves it whatever order the runner picks the package's tests in, and it fails where
// the fault is. The whole-binary reader below stays as the backstop for a future test that
// leaves one of these changed and calls nothing here.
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
