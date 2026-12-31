package gcp_test

import (
	"maps"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/gcp"
)

// TestTheVerificationInputRendersTheSetting holds, in each mode that runs Dispatch, alone and
// beside verificationRepos, that verification true renders DISPATCH_VERIFICATION=on on the
// envoy-dispatch container and changes nothing else, and that the input's zero value renders no
// DISPATCH_VERIFICATION.
func TestTheVerificationInputRendersTheSetting(t *testing.T) {
	t.Parallel()
	for _, mode := range dispatchSwitchModes {
		for _, existing := range []struct {
			name    string
			enabled bool
		}{
			{"alone", false},
			{"beside verificationRepos", true},
		} {
			t.Run(mode.name+" "+existing.name, func(t *testing.T) {
				args := mode.args()
				setVerificationReposOf(args, existing.enabled)
				unset, err := runDispatch(t, args, true)
				require.NoError(t, err)
				unsetEnv := appEnv(t, unset)
				require.NotContains(t, unsetEnv, "DISPATCH_VERIFICATION")
				if existing.enabled {
					require.Equal(t, "owner-a/repo-a=AAA", unsetEnv["DISPATCH_VERIFICATION_REPOS"])
				}

				args = mode.args()
				setVerificationReposOf(args, existing.enabled)
				args.Verification = true
				m, err := runDispatch(t, args, true)
				require.NoError(t, err)
				require.Equal(t, "on", appEnv(t, m)["DISPATCH_VERIFICATION"])
				requireOnlyTheAppEnvDiffers(t, unset, m, "DISPATCH_VERIFICATION")
			})
		}
	}
}

// TestTheVerificationInputRendersOnlyWhenTrue holds the input under its schema name, verification:
// absent or false, it renders no DISPATCH_VERIFICATION, and true renders on.
func TestTheVerificationInputRendersOnlyWhenTrue(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		inputs map[string]property.Value
		want   string
	}{
		{"absent", nil, ""},
		{"false", map[string]property.Value{"verification": property.New(false)}, ""},
		{"true", map[string]property.Value{"verification": property.New(true)}, "on"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			inputs := dispatchConstructBaseInputs()
			maps.Copy(inputs, row.inputs)
			m, _, err := constructDispatch(t, inputs, false)
			require.NoError(t, err)
			env := appEnv(t, m)
			if row.want == "" {
				require.NotContains(t, env, "DISPATCH_VERIFICATION")
				return
			}
			require.Equal(t, row.want, env["DISPATCH_VERIFICATION"])
		})
	}
}

func setVerificationReposOf(args *gcp.DispatchArgs, enabled bool) {
	if enabled {
		args.MergeWindowImage = dispatchMergeWindowImage
		args.MergeWindowRepos = []string{"owner-a/repo-a"}
		args.VerificationRepos = []string{"owner-a/repo-a=AAA"}
	}
}
