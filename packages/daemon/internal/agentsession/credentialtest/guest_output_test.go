package credentialtest

import (
	"errors"
	"os"
	"os/exec"
	"testing"
)

func TestGuestPassRequiresCompletedFramedCases(t *testing.T) {
	const childMode = "LEGION_TEST_CREDENTIAL_REPORT_FIXTURE"
	parent := t.Name()
	if mode := os.Getenv(childMode); mode != "" {
		if mode == "parent_only" {
			return
		}
		t.Run("run", func(t *testing.T) {
			t.Log("a quoted --- SKIP: marker is not a skipped test")
			if mode == "skipped" {
				t.Skip("the guest did not run this case")
			}
			if mode == "failed" {
				t.Fatal("the guest reached its assertion")
			}
		})
		if mode != "run_only" {
			t.Run("split", func(t *testing.T) {})
		}
		t.Run("control: the executor's own user", func(t *testing.T) {})
		t.Run("held child", func(t *testing.T) {
			t.Run("exec", func(t *testing.T) {})
		})
		return
	}
	for _, tc := range []struct {
		name, mode, filter, verbose string
		leaves                      []string
		want                        bool
	}{
		{"clean", "clean", t.Name(), "-test.v=test2json", nil, true},
		{"parent_only", "parent_only", t.Name(), "-test.v=test2json", nil, false},
		{"missing_split", "run_only", t.Name(), "-test.v=test2json", nil, false},
		{"skipped", "skipped", t.Name(), "-test.v=test2json", nil, false},
		{"failed", "failed", t.Name(), "-test.v=test2json", nil, false},
		{"no_cases", "clean", "TestDoesNotExist", "-test.v=test2json", nil, false},
		{"unframed", "clean", t.Name(), "-test.v", nil, false},
		{"parent_only_declared", "parent_only", t.Name(), "-test.v=test2json", []string{ParentOnly}, true},
		{"parent_only_declared_no_cases", "parent_only", "TestDoesNotExist", "-test.v=test2json", []string{ParentOnly}, false},
		{"parent_only_declared_failed", "failed", t.Name(), "-test.v=test2json", []string{ParentOnly}, false},
		{"no_leaves", "clean", t.Name(), "-test.v=test2json", []string{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^"+tc.filter+"$", tc.verbose)
			cmd.Env = []string{childMode + "=" + tc.mode}
			out, err := cmd.CombinedOutput()
			code := 0
			if err != nil {
				var exit *exec.ExitError
				if !errors.As(err, &exit) {
					t.Fatal(err)
				}
				code = exit.ExitCode()
			}
			leaves := tc.leaves
			if leaves == nil {
				leaves = []string{"run", "split", "control:_the_executor's_own_user", "held_child/exec"}
			}
			if got := guestPassed(parent, code, out, leaves); got != tc.want {
				t.Fatalf("guest pass = %t, want %t (exit %d):\n%s", got, tc.want, code, out)
			}
		})
	}
}
