package gcp_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/internal/testnats"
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

// parentStatusRuleProjects is refused by its own name, as a core.InputError naming it, before
// anything registers, in each mode that runs Dispatch, on each entry that is not a project key as
// written (contracts.ProjectKeyPattern). Dispatch refuses to start on an entry that is no project
// key (parentStatusRuleProjects in packages/envoy/cmd/dispatch/boot_config_features.go), and at
// one replica the app's Recreate strategy has removed the old pod by then; an entry holding a
// comma or whitespace around a key, which the boot would split or trim, is refused too, so the
// list renders the keys as given. The refusal names the entry by its index. A seed in an entry is
// refused as in every plain input, without echoing it.
//
// Control: drop the check, and every row but the seed's registers Dispatch and fails.
func TestDispatchRefusesAParentStatusRuleProjectsEntryThatIsNoProjectKey(t *testing.T) {
	t.Parallel()
	const rule = " is not a project key: an uppercase letter, then 1 to 9 uppercase letters or digits, such as CORE"
	for _, row := range []struct {
		name    string
		entries []string
		want    string
	}{
		{"a key in lower case", []string{"legion"}, `parentStatusRuleProjects[0] "legion"` + rule},
		{"a bad key after a good one", []string{"ACME", "Beta"}, `parentStatusRuleProjects[1] "Beta"` + rule},
		{"an empty entry", []string{""}, `parentStatusRuleProjects[0] ""` + rule},
		{"one letter", []string{"A"}, `parentStatusRuleProjects[0] "A"` + rule},
		{"eleven characters", []string{"ACMEPROJECT"}, `parentStatusRuleProjects[0] "ACMEPROJECT"` + rule},
		{"a leading digit", []string{"1ACME"}, `parentStatusRuleProjects[0] "1ACME"` + rule},
		{"an issue key", []string{"ACME-1"}, `parentStatusRuleProjects[0] "ACME-1"` + rule},
		{"two keys joined by a comma", []string{"ACME,BETA"}, `parentStatusRuleProjects[0] "ACME,BETA"` + rule},
		{"a key with a space before it", []string{" ACME"}, `parentStatusRuleProjects[0] " ACME"` + rule},
	} {
		for _, mode := range dispatchSwitchModes {
			t.Run(row.name+", "+mode.name, func(t *testing.T) {
				args := func() *gcp.DispatchArgs {
					a := mode.args()
					a.ParentStatusRuleProjects = row.entries
					return a
				}
				_, err := gcp.ResolveDispatch(args())
				require.EqualError(t, err, row.want)
				requireInputError(t, err, "parentStatusRuleProjects")
				m, err := runDispatch(t, args(), true)
				require.ErrorContains(t, err, "envoy-infra:gcp:Dispatch example-dispatch: "+row.want)
				require.NotContains(t, m.Types(), deploymentType, "nothing of Dispatch's registers")
			})
		}
	}
	t.Run("a seed in an entry", func(t *testing.T) {
		seed, _ := testnats.User(t)
		args := dispatchArgs()
		args.ParentStatusRuleProjects = []string{"ACME", strings.ToLower(seed)}
		_, err := gcp.ResolveDispatch(args)
		// The message names the entry by its path; the core.InputError names the list.
		require.EqualError(t, err, "parentStatusRuleProjects[1] holds an nkey seed (not echoed)")
		requireInputError(t, err, "parentStatusRuleProjects")
	})
}
