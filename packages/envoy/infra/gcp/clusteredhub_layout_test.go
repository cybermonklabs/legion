package gcp_test

import (
	"slices"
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

// staticPublishDeny reaches every static user the render writes, with no step and at each layout
// step, whatever account holds the user; the render accepts the added deny, and the pods' deny
// digest is the digest of that auth.conf, so a change of the input rolls the pods and barrier-read
// compares the annotation with the text the ConfigMap holds. At the containment cut the hub leaves
// out the hand-written user that publishes `>`, whose stream creates the cut's verifier refuses.
func TestStaticPublishDenyReachesEveryStaticUserAtEachStep(t *testing.T) {
	t.Parallel()
	const deny = "notifications.envoy.deliver.registered.*"
	for _, step := range []natslayout.Step{natslayout.StepNone, natslayout.StepFirstHold, natslayout.StepContainment} {
		t.Run("step="+string(step), func(t *testing.T) {
			t.Parallel()
			args := accountLayoutArgs()
			args.AccountLayout = string(step)
			if step == natslayout.StepContainment {
				args.Users = slices.DeleteFunc(args.Users, func(u gcp.NATSUserArgs) bool { return u.Name == "example-operator" })
			}
			without, err := gcp.ResolveClusteredNatsHub(args)
			require.NoError(t, err)
			args.StaticPublishDeny = []string{deny}
			hub, err := gcp.ResolveClusteredNatsHub(args)
			require.NoError(t, err)
			users, err := core.ConfUsers([]byte(hub.AuthConf))
			require.NoError(t, err)
			require.NotEmpty(t, users)
			for _, u := range users {
				require.NotNil(t, u.Publish, "%s has no publish rules", u.Name)
				require.Contains(t, u.Publish.Deny, deny, "%s in %q lacks the static publish deny", u.Name, u.Account)
			}
			digest, err := core.DenyRenderDigestOf([]byte(hub.AuthConf))
			require.NoError(t, err)
			require.Equal(t, digest, hub.PodAnnotations[core.DenyRenderAnnotation])
			require.NotEqual(t, without.PodAnnotations[core.DenyRenderAnnotation], hub.PodAnnotations[core.DenyRenderAnnotation])
		})
	}
}
