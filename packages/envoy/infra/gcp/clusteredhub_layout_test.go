package gcp_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/natslayout"
)

// accountLayoutArgs is a clustered hub with the auth service's user and its callout, the hub a
// layout step can be rendered on.
func accountLayoutArgs() *gcp.ClusteredNatsHubArgs {
	args := withoutTailnet(clusteredArgs())
	args.Users = append(args.Users, authServiceUser())
	args.AuthCallout = authCallout()
	return args
}

// accountLayout set to first-hold puts the step's server tag and its accounts block, every static
// user in CLIENTS and the callout's account CLIENTS, into the hub's rendered auth.conf, and rolls
// the pods: the callout annotation differs from the unset hub's. Unset, the hub renders the
// single-account text, with no accounts block and no step tag. A value that names no step, a step
// on a hub with no callout, and edge machines without a step are each refused naming their input.
func TestTheClusteredHubRendersTheLayoutStep(t *testing.T) {
	t.Parallel()
	unset, err := gcp.ResolveClusteredNatsHub(accountLayoutArgs())
	require.NoError(t, err)
	require.NotContains(t, unset.AuthConf, "accounts {")
	require.NotContains(t, unset.AuthConf, natslayout.StepTagPrefix)

	require.NotContains(t, unset.PodAnnotations, natslayout.StepAnnotation)
	args := accountLayoutArgs()
	args.AccountLayout = string(natslayout.StepFirstHold)
	step, err := gcp.ResolveClusteredNatsHub(args)
	require.NoError(t, err)
	require.Contains(t, step.AuthConf, `server_tags: ["`+natslayout.StepTag(natslayout.StepFirstHold)+`"]`+"\n")
	require.Contains(t, step.AuthConf, "accounts {\n")
	require.Contains(t, step.AuthConf, "  "+natslayout.ClientsAccount+" {\n")
	require.Contains(t, step.AuthConf, `    account: "`+natslayout.ClientsAccount+`"`+"\n")
	users, err := core.ConfUsers([]byte(step.AuthConf))
	require.NoError(t, err)
	require.NotEmpty(t, users)
	for _, u := range users {
		require.Equal(t, natslayout.ClientsAccount, u.Account, "%s sits outside CLIENTS", u.Name)
	}
	require.NotEqual(t, unset.PodAnnotations[core.AuthCalloutAnnotation], step.PodAnnotations[core.AuthCalloutAnnotation], "a step change rolls no pod")
	require.Equal(t, string(natslayout.StepFirstHold), step.PodAnnotations[natslayout.StepAnnotation])

	for _, row := range []struct {
		name, input, message string
		edit                 func(a *gcp.ClusteredNatsHubArgs)
	}{
		{"an unknown step", "accountLayout", `"serving" is no layout step`, func(a *gcp.ClusteredNatsHubArgs) { a.AccountLayout = "serving" }},
		{"a step with no callout", "accountLayout", "needs authCallout", func(a *gcp.ClusteredNatsHubArgs) {
			a.AccountLayout = string(natslayout.StepFirstHold)
			a.AuthCallout = nil
			a.Users = a.Users[:len(a.Users)-1]
		}},
		{"edge machines without a step", "accountLayoutEdgeMachines", "accountLayout", func(a *gcp.ClusteredNatsHubArgs) {
			a.AccountLayoutEdgeMachines = []string{"example-edge"}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			args := accountLayoutArgs()
			row.edit(args)
			_, err := gcp.ResolveClusteredNatsHub(args)
			requireInputError(t, err, row.input)
			require.True(t, strings.Contains(err.Error(), row.message), "%v", err)
		})
	}
}
