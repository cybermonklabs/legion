//go:build gatecontrol

package main

import "testing"

// TestTheGateControlBuildBootsOnlyUnderTheTestHooks holds the gatecontrol build to a test's server:
// its boot refuses without DISPATCH_TEST_HOOKS=1, naming the setting and the build, and resolves
// with it.
func TestTheGateControlBuildBootsOnlyUnderTheTestHooks(t *testing.T) {
	t.Parallel()
	const refusal = "DISPATCH_TEST_HOOKS=1 required with the gatecontrol build"
	refusedWith(t, map[string]string{}, refusal)
	refusedWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "true"}, refusal)
	if boot := resolveWith(t, map[string]string{"DISPATCH_TEST_HOOKS": "1"}); !boot.TestHooksEnabled {
		t.Fatal("DISPATCH_TEST_HOOKS=1 resolved with the test hooks off")
	}
}
