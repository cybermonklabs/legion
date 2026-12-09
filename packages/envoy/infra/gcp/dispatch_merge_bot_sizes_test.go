package gcp_test

import (
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/stretchr/testify/require"
)

func TestMergeBotGroupSizesRender(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		sizes         map[string]int
		modes         map[string]string
		want, refusal string
	}{
		{name: "unset"},
		{name: "separate sizes", sizes: map[string]int{"owner-b/repo-b": 1, "owner-a/repo-a": 4}, modes: map[string]string{"owner-a/repo-a": "print"}, want: "owner-a/repo-a=4,owner-b/repo-b=1"},
		{name: "case independent", sizes: map[string]int{"Owner-A/Repo-A": 4}, modes: map[string]string{"owner-a/repo-a": "print"}, want: "Owner-A/Repo-A=4"},
		{name: "print without N", modes: map[string]string{"owner-a/repo-a": "print"}, refusal: "owner-a/repo-a is in print mode but has no group size N"},
		{name: "stage without N", modes: map[string]string{"owner-a/repo-a": "stage"}, refusal: "owner-a/repo-a is in stage mode but has no group size N"},
		{name: "land without N", modes: map[string]string{"owner-a/repo-a": "land"}, refusal: "owner-a/repo-a is in land mode but has no group size N"},
		{name: "unknown repository", sizes: map[string]int{"owner-c/repo-c": 4}, refusal: `mergeBotGroupSizes["owner-c/repo-c"]: owner-c/repo-c is not a repository mergeWindowRepos names`},
		{name: "repeated repository", sizes: map[string]int{"owner-a/repo-a": 4, "Owner-A/Repo-A": 5}, refusal: "mergeBotGroupSizes names owner-a/repo-a twice"},
		{name: "zero", sizes: map[string]int{"owner-a/repo-a": 0}, refusal: `mergeBotGroupSizes["owner-a/repo-a"] 0 must be at least 1`},
	} {
		t.Run(row.name, func(t *testing.T) {
			inputs := dispatchConstructBaseInputs()
			inputs["mergeWindowImage"] = property.New(dispatchMergeWindowImage)
			inputs["mergeWindowRepos"] = stringArray("owner-a/repo-a", "owner-b/repo-b")
			if row.sizes != nil {
				values := map[string]property.Value{}
				for repo, n := range row.sizes {
					values[repo] = property.New(float64(n))
				}
				inputs["mergeBotGroupSizes"] = property.New(property.NewMap(values))
			}
			if row.modes != nil {
				values := map[string]property.Value{}
				for repo, mode := range row.modes {
					values[repo] = property.New(mode)
				}
				inputs["mergeBotModes"] = property.New(property.NewMap(values))
			}
			m, _, err := constructDispatch(t, inputs, false)
			if row.refusal != "" {
				require.ErrorContains(t, err, row.refusal)
				t.Log(err)
				return
			}
			require.NoError(t, err)
			env := appEnv(t, m)
			if row.want == "" {
				require.NotContains(t, env, "DISPATCH_MERGE_BOT_GROUP_SIZES")
			} else {
				require.Equal(t, row.want, env["DISPATCH_MERGE_BOT_GROUP_SIZES"])
			}
		})
	}
}
