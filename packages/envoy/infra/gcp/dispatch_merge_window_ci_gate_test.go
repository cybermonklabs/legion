package gcp_test

import (
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/stretchr/testify/require"
)

// mergeWindowCIGateRepos renders DISPATCH_MERGE_WINDOW_CI_GATE only where it names a repository:
// the names in name order, joined by commas. Each is one of mergeWindowRepos, compared as Dispatch
// compares them, without case, and named once; anything else, a gate with no merge window among
// it, is refused, as Dispatch would refuse to start on it, and nothing registers.
func TestMergeWindowCIGateReposRender(t *testing.T) {
	t.Parallel()
	const variable = "DISPATCH_MERGE_WINDOW_CI_GATE"
	for _, row := range []struct {
		name      string
		repos     []string
		gated     []string
		wantValue string
		wantError string
	}{
		{name: "unset", repos: []string{"owner-a/repo-a"}},
		{name: "empty", repos: []string{"owner-a/repo-a"}, gated: []string{}},
		{name: "one repository", repos: []string{"owner-a/repo-a", "owner-b/repo-b"}, gated: []string{"owner-a/repo-a"}, wantValue: "owner-a/repo-a"},
		{name: "two repositories", repos: []string{"owner-a/repo-a", "owner-b/repo-b"}, gated: []string{"owner-b/repo-b", "owner-a/repo-a"},
			wantValue: "owner-a/repo-a,owner-b/repo-b"},
		{name: "a repository named in another case", repos: []string{"Owner-A/Repo-A"}, gated: []string{"owner-a/repo-a"}, wantValue: "owner-a/repo-a"},
		{name: "a repository the window does not serve", repos: []string{"owner-a/repo-a"}, gated: []string{"owner-c/repo-c"},
			wantError: `mergeWindowCIGateRepos[0] "owner-c/repo-c": owner-c/repo-c is not a repository mergeWindowRepos names`},
		{name: "a gate with no merge window", gated: []string{"owner-a/repo-a"},
			wantError: `mergeWindowCIGateRepos[0] "owner-a/repo-a": owner-a/repo-a is not a repository mergeWindowRepos names`},
		{name: "one repository in two cases", repos: []string{"owner-a/repo-a"}, gated: []string{"owner-a/repo-a", "Owner-A/Repo-A"},
			wantError: `mergeWindowCIGateRepos names owner-a/repo-a twice`},
	} {
		t.Run(row.name, func(t *testing.T) {
			inputs := dispatchConstructBaseInputs()
			if row.repos != nil {
				inputs["mergeWindowImage"] = property.New(dispatchMergeWindowImage)
				inputs["mergeWindowRepos"] = stringArray(row.repos...)
			}
			if row.gated != nil {
				inputs["mergeWindowCIGateRepos"] = stringArray(row.gated...)
			}
			m, _, err := constructDispatch(t, inputs, false)
			if row.wantError != "" {
				require.ErrorContains(t, err, row.wantError)
				require.Empty(t, m.Types(), "no resource registers with an invalid mergeWindowCIGateRepos")
				return
			}
			require.NoError(t, err)
			env := appEnv(t, m)
			if row.wantValue == "" {
				require.NotContains(t, env, variable)
				return
			}
			require.Equal(t, row.wantValue, env[variable])
		})
	}
}
