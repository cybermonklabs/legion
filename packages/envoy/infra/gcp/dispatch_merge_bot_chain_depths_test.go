package gcp_test

import (
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/internal/testnats"
)

func TestMergeBotChainDepthsRender(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                   string
		depths                 map[string]int
		want, refusal, omitted string
	}{
		{name: "unset"},
		{name: "separate depths", depths: map[string]int{"owner-b/repo-b": 1, "owner-a/repo-a": 3}, want: "owner-a/repo-a=3,owner-b/repo-b=1"},
		{name: "case independent", depths: map[string]int{"Owner-A/Repo-A": 2}, want: "Owner-A/Repo-A=2"},
		{name: "PostgreSQL integer maximum", depths: map[string]int{"owner-a/repo-a": 2147483647}, want: "owner-a/repo-a=2147483647"},
		{name: "above PostgreSQL integer maximum", depths: map[string]int{"owner-a/repo-a": 2147483648}, refusal: `mergeBotChainDepths["owner-a/repo-a"] must be at most 2147483647`, omitted: "2147483648"},
		{name: "unknown repository", depths: map[string]int{"owner-c/repo-c": 2}, refusal: `mergeBotChainDepths["owner-c/repo-c"]: owner-c/repo-c is not a repository mergeWindowRepos names`},
		{name: "repeated repository ignoring case", depths: map[string]int{"owner-a/repo-a": 2, "Owner-A/Repo-A": 3}, refusal: "mergeBotChainDepths names owner-a/repo-a twice"},
		{name: "zero", depths: map[string]int{"owner-a/repo-a": 0}, refusal: `mergeBotChainDepths["owner-a/repo-a"] 0 must be at least 1`},
	} {
		t.Run(row.name, func(t *testing.T) {
			inputs := dispatchConstructBaseInputs()
			inputs["mergeWindowImage"] = property.New(dispatchMergeWindowImage)
			inputs["mergeWindowRepos"] = stringArray("owner-a/repo-a", "owner-b/repo-b")
			if row.depths != nil {
				values := map[string]property.Value{}
				for repo, depth := range row.depths {
					values[repo] = property.New(float64(depth))
				}
				inputs["mergeBotChainDepths"] = property.New(property.NewMap(values))
			}
			m, _, err := constructDispatch(t, inputs, false)
			if row.refusal != "" {
				require.ErrorContains(t, err, row.refusal)
				if row.omitted != "" {
					require.NotContains(t, err.Error(), row.omitted)
				}
				require.Empty(t, m.Types(), "no resource registers with an invalid chain depth")
				t.Log(err)
				return
			}
			require.NoError(t, err)
			env := appEnv(t, m)
			if row.want == "" {
				require.NotContains(t, env, "DISPATCH_MERGE_BOT_CHAIN_DEPTHS")
			} else {
				require.Equal(t, row.want, env["DISPATCH_MERGE_BOT_CHAIN_DEPTHS"])
			}
		})
	}
}

func TestMergeBotChainDepthsRefusalsNameTheInput(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		depths map[string]int
	}{
		{"unknown repository", map[string]int{"owner-c/repo-c": 2}},
		{"repeated repository ignoring case", map[string]int{"owner-a/repo-a": 2, "Owner-A/Repo-A": 3}},
		{"zero", map[string]int{"owner-a/repo-a": 0}},
		{"above PostgreSQL integer maximum", map[string]int{"owner-a/repo-a": 2147483648}},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := dispatchArgs()
			args.MergeWindowImage = dispatchMergeWindowImage
			args.MergeWindowRepos = []string{"owner-a/repo-a"}
			args.MergeBotChainDepths = row.depths
			_, err := gcp.ResolveDispatch(args)
			requireInputError(t, err, "mergeBotChainDepths")
		})
	}
}

// Chain depths are ints in DispatchArgs. The raw Construct boundary must also refuse a seed
// supplied as a string value, without including it in the refusal.
func TestMergeBotChainDepthsRefuseSeededConstructInputs(t *testing.T) {
	t.Parallel()
	seed, _ := testnats.User(t)
	for _, row := range []struct {
		name   string
		values map[string]property.Value
	}{
		{"a seeded key", map[string]property.Value{"owner-a/" + strings.ToLower(seed): property.New(2.0)}},
		{"a seeded value", map[string]property.Value{"owner-a/repo-a": property.New(strings.ToLower(seed))}},
	} {
		t.Run(row.name, func(t *testing.T) {
			inputs := dispatchConstructBaseInputs()
			inputs["mergeWindowImage"] = property.New(dispatchMergeWindowImage)
			inputs["mergeWindowRepos"] = stringArray("owner-a/repo-a")
			inputs["mergeBotChainDepths"] = property.New(property.NewMap(row.values))
			m, _, err := constructDispatch(t, inputs, false)
			require.Error(t, err)
			require.ErrorContains(t, err, "mergeBotChainDepths")
			require.NotContains(t, strings.ToUpper(err.Error()), seed)
			require.Empty(t, m.Types(), "no resource registers with a seeded input")
		})
	}
}
