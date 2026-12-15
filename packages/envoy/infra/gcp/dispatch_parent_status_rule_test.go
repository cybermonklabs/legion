package gcp_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/gcp"
)

// dispatchSwitchModes is each mode that runs Dispatch: a tailnet Dispatch with browser sign-in and
// without it, and the sandbox. defaults is that args are the defaults' own, whose listener and
// front door pods have committed goldens.
var dispatchSwitchModes = []struct {
	name     string
	args     func() *gcp.DispatchArgs
	defaults bool
}{
	{"tailnet with sign-in", dispatchArgs, true},
	{"tailnet without sign-in", dispatchTailnetWithoutSignInArgs, false},
	{"sandbox", dispatchSandboxArgs, false},
}

// parentStatusRuleProjects renders DISPATCH_PARENT_STATUS_RULE_PROJECTS on the app's container,
// the keys joined by commas, right after DISPATCH_SERVER_URL, in each mode that runs Dispatch, and
// never DISPATCH_PARENT_STATUS_RULE, which Dispatch refuses at startup. Unset or empty renders the
// pod it always had: the listener's and the front door's pods are the defaults' own.
func TestTheParentStatusRuleProjectsInputRendersTheSetting(t *testing.T) {
	t.Parallel()
	const variable = "DISPATCH_PARENT_STATUS_RULE_PROJECTS"
	for _, mode := range dispatchSwitchModes {
		t.Run(mode.name, func(t *testing.T) {
			for _, none := range [][]string{nil, {}} {
				args := mode.args()
				args.ParentStatusRuleProjects = none
				unset, err := runDispatch(t, args, true)
				require.NoError(t, err)
				require.NotContains(t, appEnv(t, unset), variable)
				require.NotContains(t, appEnv(t, unset), "DISPATCH_PARENT_STATUS_RULE")
			}

			args := mode.args()
			args.ParentStatusRuleProjects = []string{"ACME", "BETA"}
			m, err := runDispatch(t, args, true)
			require.NoError(t, err)
			require.Equal(t, "ACME,BETA", appEnv(t, m)[variable])
			require.NotContains(t, appEnv(t, m), "DISPATCH_PARENT_STATUS_RULE")
			requireRightAfter(t, m, "DISPATCH_SERVER_URL", variable)
			if mode.defaults {
				requirePodGolden(t, m, "example-dispatch-listener", "dispatch-listener-pod.golden")
				requirePodGolden(t, m, "example-dispatch-tailnet", "dispatch-tailnet-pod.golden")
			}
		})
	}
}
