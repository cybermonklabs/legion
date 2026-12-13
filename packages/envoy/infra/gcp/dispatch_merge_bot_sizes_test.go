package gcp_test

import (
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
)

func TestMergeBotGroupSizesRender(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                   string
		sizes                  map[string]int
		modes                  map[string]string
		want, refusal, omitted string
	}{
		{name: "unset"},
		{name: "separate sizes", sizes: map[string]int{"owner-b/repo-b": 1, "owner-a/repo-a": 4}, modes: map[string]string{"owner-a/repo-a": "print"}, want: "owner-a/repo-a=4,owner-b/repo-b=1"},
		{name: "case independent", sizes: map[string]int{"Owner-A/Repo-A": 4}, modes: map[string]string{"owner-a/repo-a": "print"}, want: "Owner-A/Repo-A=4"},
		{name: "PostgreSQL integer maximum", sizes: map[string]int{"owner-a/repo-a": 2147483647}, modes: map[string]string{"owner-a/repo-a": "print"}, want: "owner-a/repo-a=2147483647"},
		{name: "above PostgreSQL integer maximum", sizes: map[string]int{"owner-a/repo-a": 2147483648}, modes: map[string]string{"owner-a/repo-a": "print"}, refusal: `mergeBotGroupSizes["owner-a/repo-a"] must be at most 2147483647`, omitted: "2147483648"},
		{name: "print without N", modes: map[string]string{"owner-a/repo-a": "print"}, refusal: "owner-a/repo-a is in print mode but has no group size N"},
		{name: "stage without N", modes: map[string]string{"owner-a/repo-a": "stage"}, refusal: "owner-a/repo-a is in stage mode but has no group size N"},
		{name: "land without N", modes: map[string]string{"owner-a/repo-a": "land"}, refusal: "owner-a/repo-a is in land mode but has no group size N"},
		{name: "stage at worker maximum", sizes: map[string]int{"owner-a/repo-a": 64}, modes: map[string]string{"owner-a/repo-a": "stage"}, want: "owner-a/repo-a=64"},
		{name: "land at worker maximum", sizes: map[string]int{"owner-a/repo-a": 64}, modes: map[string]string{"owner-a/repo-a": "land"}, want: "owner-a/repo-a=64"},
		{name: "stage above worker maximum", sizes: map[string]int{"owner-a/repo-a": 65}, modes: map[string]string{"owner-a/repo-a": "stage"}, refusal: `mergeBotGroupSizes["owner-a/repo-a"] must be at most 64 in stage mode`, omitted: "65"},
		{name: "land above worker maximum", sizes: map[string]int{"owner-a/repo-a": 65}, modes: map[string]string{"owner-a/repo-a": "land"}, refusal: `mergeBotGroupSizes["owner-a/repo-a"] must be at most 64 in land mode`, omitted: "65"},
		{name: "stage bound ignores repository case", sizes: map[string]int{"Owner-A/Repo-A": 65}, modes: map[string]string{"owner-a/repo-a": "stage"}, refusal: `mergeBotGroupSizes["owner-a/repo-a"] must be at most 64 in stage mode`, omitted: "65"},
		{name: "print keeps larger sizes", sizes: map[string]int{"owner-a/repo-a": 65}, modes: map[string]string{"owner-a/repo-a": "print"}, want: "owner-a/repo-a=65"},
		{name: "off keeps larger sizes", sizes: map[string]int{"owner-a/repo-a": 65}, modes: map[string]string{"owner-a/repo-a": "off"}, want: "owner-a/repo-a=65"},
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
				if row.omitted != "" {
					require.NotContains(t, err.Error(), row.omitted)
				}
				require.Empty(t, m.Types(), "no resource registers with an invalid group size")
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

func TestMergeBotGateAbsentRendersAndRefusesInvalidValues(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		value, want string
		refuse      bool
	}{{"", "", false}, {"block", "block", false}, {"allow", "allow", false}, {"ignore", "", true}} {
		t.Run(row.value, func(t *testing.T) {
			inputs := dispatchConstructBaseInputs()
			if row.value != "" {
				inputs["mergeBotGateAbsent"] = property.New(row.value)
			}
			m, _, err := constructDispatch(t, inputs, false)
			if row.refuse {
				require.ErrorContains(t, err, "mergeBotGateAbsent")
				require.Empty(t, m.Types())
				return
			}
			require.NoError(t, err)
			env := appEnv(t, m)
			if row.want == "" {
				require.NotContains(t, env, "DISPATCH_MERGE_BOT_GATE_ABSENT")
			} else {
				require.Equal(t, row.want, env["DISPATCH_MERGE_BOT_GATE_ABSENT"])
			}
		})
	}
}

func TestMergeBotCIRendersAndRefusesInvalidValues(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		value, want string
		refuse      bool
	}{{"", "", false}, {"staging", "staging", false}, {"dispatch", "dispatch", false}, {"other", "", true}} {
		t.Run(row.value, func(t *testing.T) {
			inputs := dispatchConstructBaseInputs()
			if row.value != "" {
				inputs["mergeBotCI"] = property.New(row.value)
			}
			m, _, err := constructDispatch(t, inputs, false)
			if row.refuse {
				require.ErrorContains(t, err, "mergeBotCI")
				require.Empty(t, m.Types())
				return
			}
			require.NoError(t, err)
			env := appEnv(t, m)
			if row.want == "" {
				require.NotContains(t, env, "DISPATCH_MERGE_BOT_CI")
			} else {
				require.Equal(t, row.want, env["DISPATCH_MERGE_BOT_CI"])
			}
		})
	}
}

// Group sizes are ints in DispatchArgs. The raw Construct boundary must also refuse a seed
// supplied as a string value, without including it in the refusal.
func TestMergeBotGroupSizesRefuseSeededConstructInputs(t *testing.T) {
	t.Parallel()
	seed, _ := testnats.User(t)
	for _, row := range []struct {
		name   string
		values map[string]property.Value
	}{
		{"a seeded key", map[string]property.Value{"owner-a/" + strings.ToLower(seed): property.New(4.0)}},
		{"a seeded value", map[string]property.Value{"owner-a/repo-a": property.New(strings.ToLower(seed))}},
	} {
		t.Run(row.name, func(t *testing.T) {
			inputs := dispatchConstructBaseInputs()
			inputs["mergeWindowImage"] = property.New(dispatchMergeWindowImage)
			inputs["mergeWindowRepos"] = stringArray("owner-a/repo-a")
			inputs["mergeBotGroupSizes"] = property.New(property.NewMap(row.values))
			m, _, err := constructDispatch(t, inputs, false)
			require.Error(t, err)
			require.ErrorContains(t, err, "mergeBotGroupSizes")
			require.NotContains(t, strings.ToUpper(err.Error()), seed)
			require.Empty(t, m.Types(), "no resource registers with a seeded input")
		})
	}
}
