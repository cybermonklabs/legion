package gcp_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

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

func TestTheIssueCreateOutageProjectsInputRendersTheSetting(t *testing.T) {
	t.Parallel()
	for _, mode := range dispatchSwitchModes {
		t.Run(mode.name, func(t *testing.T) {
			args := mode.args()
			args.IssueCreateScope = true
			unset, err := runDispatch(t, args, true)
			require.NoError(t, err)
			require.NotContains(t, appEnv(t, unset), "DISPATCH_ISSUE_CREATE_OUTAGE_PROJECTS")

			args = mode.args()
			args.IssueCreateScope = true
			args.IssueCreateOutageProjects = []string{"LEGION", "ACME"}
			m, err := runDispatch(t, args, true)
			require.NoError(t, err)
			require.Equal(t, "LEGION ACME", appEnv(t, m)["DISPATCH_ISSUE_CREATE_OUTAGE_PROJECTS"])
			requireOnlyTheAppEnvDiffers(t, unset, m, "DISPATCH_ISSUE_CREATE_OUTAGE_PROJECTS")

			for _, row := range []struct {
				projects []string
				want     string
			}{
				{[]string{"legion"}, contracts.ProjectKeyRule},
				{[]string{"LEGION", "LEGION"}, "issueCreateOutageProjects names LEGION twice"},
			} {
				args := mode.args()
				args.IssueCreateOutageProjects = row.projects
				_, err := runDispatch(t, args, true)
				require.ErrorContains(t, err, "issueCreateOutageProjects")
				require.ErrorContains(t, err, row.want)
			}
		})
	}
}

func parentStatusRuleProjectsOf(enabled bool) []string {
	if enabled {
		return []string{"ACME"}
	}
	return nil
}
