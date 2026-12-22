package gcp_test

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// The default-off input must leave existing pods unchanged. When enabled it reaches only the
// app, in every mode that runs Dispatch, beside the existing permission switch.
func TestTheIssueCreateScopeInputRendersTheSetting(t *testing.T) {
	t.Parallel()
	for _, mode := range dispatchSwitchModes {
		for _, existing := range []struct {
			name    string
			enabled bool
		}{
			{"alone", false},
			{"beside the parent-status rule", true},
		} {
			t.Run(mode.name+" "+existing.name, func(t *testing.T) {
				args := mode.args()
				args.ParentStatusRuleProjects = parentStatusRuleProjectsOf(existing.enabled)
				unset, err := runDispatch(t, args, true)
				require.NoError(t, err)
				unsetEnv := appEnv(t, unset)
				require.NotContains(t, unsetEnv, "DISPATCH_ISSUE_CREATE_SCOPE")
				if existing.enabled {
					require.Equal(t, "ACME", unsetEnv["DISPATCH_PARENT_STATUS_RULE_PROJECTS"])
				}

				args = mode.args()
				args.ParentStatusRuleProjects = parentStatusRuleProjectsOf(existing.enabled)
				args.IssueCreateScope = true
				m, err := runDispatch(t, args, true)
				require.NoError(t, err)
				require.Equal(t, "on", appEnv(t, m)["DISPATCH_ISSUE_CREATE_SCOPE"])
				requireOnlyTheAppEnvDiffers(t, unset, m, "DISPATCH_ISSUE_CREATE_SCOPE")
			})
		}
	}
}

// parentStatusRuleProjectsOf is the parent-status rule's projects with the rule beside another
// input (enabled), and none without it.
func parentStatusRuleProjectsOf(enabled bool) []string {
	if enabled {
		return []string{"ACME"}
	}
	return nil
}
