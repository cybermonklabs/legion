package gcp_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/infra/gcp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

var dispatchSwitchModes = []struct {
	name     string
	args     func() *gcp.DispatchArgs
	defaults bool
}{
	{"tailnet with sign-in", dispatchArgs, true},
	{"tailnet without sign-in", dispatchTailnetWithoutSignInArgs, false},
	{"sandbox", dispatchSandboxArgs, false},
}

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
		require.EqualError(t, err, "parentStatusRuleProjects[1] holds an nkey seed (not echoed)")
		requireInputError(t, err, "parentStatusRuleProjects")
	})
}
