package admincmd

import (
	"os"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/fixtureenv"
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
