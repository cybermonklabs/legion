package main

import (
	"bytes"
	"errors"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_NATIVE_REMOVAL_STEP": func(t *testing.T) {
		if boot := resolveWith(t, map[string]string{"DISPATCH_NATIVE_REMOVAL_STEP": "on"}); !boot.NativeRemovalStep {
			t.Error("DISPATCH_NATIVE_REMOVAL_STEP=on: NativeRemovalStep false, want true")
		}
		if boot := resolveWith(t, map[string]string{"DISPATCH_NATIVE_REMOVAL_STEP": "off"}); boot.NativeRemovalStep {
			t.Error("DISPATCH_NATIVE_REMOVAL_STEP=off: NativeRemovalStep true, want false")
		}
	},
})

// runReleaseCommandWith runs envoy-dispatch with args as runReleaseCommand does, with
// DISPATCH_NATIVE_REMOVAL_STEP at value, or unset where value is nil, and answers its exit code and
// everything it printed. Its database is on a closed local port, so a command that gets past its
// settings fails at its first connection.
func runReleaseCommandWith(t *testing.T, value *string, args ...string) (int, string) {
	t.Helper()
	cmd := releaseCommand(t, map[string]string{"DATABASE_URL": "postgres://dispatch@127.0.0.1:1/dispatch"}, args...)
	cmd.Env = slices.DeleteFunc(cmd.Env, func(entry string) bool {
		return strings.HasPrefix(entry, "DISPATCH_NATIVE_REMOVAL_STEP=")
	})
	if value != nil {
		cmd.Env = append(cmd.Env, "DISPATCH_NATIVE_REMOVAL_STEP="+*value)
	}
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return 0, out.String()
	case errors.As(err, &exit) && exit.ExitCode() >= 0:
		return exit.ExitCode(), out.String()
	default:
		t.Fatalf("%v: %v\n%s", args, err, &out)
		return -1, ""
	}
}

// The server's start and config check refuse DISPATCH_NATIVE_REMOVAL_STEP unset or other than on
// or off, naming it, and every other command takes any value or none: migrate and migrate wait
// read the same boot configuration as the server, yet name no problem of the setting.
func TestOnlyTheServerAndConfigCheckRefuseANativeRemovalStepUnsetOrUnparseable(t *testing.T) {
	t.Parallel()
	empty, yes, off := "", "yes", "off"
	for _, row := range []struct {
		name  string
		value *string
	}{{"unset", nil}, {"empty", &empty}, {"yes", &yes}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if code, out := runReleaseCommandWith(t, row.value, "config", "check"); code != 1 || !strings.Contains(out, "DISPATCH_NATIVE_REMOVAL_STEP") {
				t.Errorf("config check: exit %d, want 1 naming DISPATCH_NATIVE_REMOVAL_STEP:\n%s", code, out)
			}
			if code, out := runReleaseCommandWith(t, row.value); code != 1 || !strings.Contains(out, "DISPATCH_NATIVE_REMOVAL_STEP") {
				t.Errorf("the server's start: exit %d, want 1 naming DISPATCH_NATIVE_REMOVAL_STEP:\n%s", code, out)
			}
			for _, args := range [][]string{{"migrate"}, {"migrate", "wait", "--timeout", "1ms"}} {
				if _, out := runReleaseCommandWith(t, row.value, args...); strings.Contains(out, "DISPATCH_NATIVE_REMOVAL_STEP") {
					t.Errorf("%s names DISPATCH_NATIVE_REMOVAL_STEP, want it to take the setting %s:\n%s", strings.Join(args, " "), row.name, out)
				}
			}
		})
	}
	t.Run("off", func(t *testing.T) {
		t.Parallel()
		if _, out := runReleaseCommandWith(t, &off, "config", "check"); strings.Contains(out, "DISPATCH_NATIVE_REMOVAL_STEP") {
			t.Errorf("config check with the setting off names it:\n%s", out)
		}
	})
}
