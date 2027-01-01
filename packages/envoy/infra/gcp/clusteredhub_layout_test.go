package gcp_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natslayout"
)

func accountLayoutArgs() *gcp.ClusteredNatsHubArgs {
	args := withoutTailnet(clusteredArgs())
	args.Users = append(args.Users, authServiceUser())
	args.AuthCallout = authCallout()
	operator := args.Users[1].Permissions
	operator.Publish.Deny = append(operator.Publish.Deny, bus.CatchupSessionSubjects)
	return args
}

func listenerWithoutTailnet() *gcp.ClusteredHubListenerArgs {
	listener := *clusteredArgs().Tailnet.Listener
	listener.MachineID = pulumi.StringRef("example-listener")
	return &listener
}

// accountLayout set to first-hold puts the step's server tag and its accounts block, every static
// user in CLIENTS and the callout's account CLIENTS, into the hub's rendered auth.conf, and rolls
// the pods: the callout annotation differs from the unset hub's. Unset, the hub renders the
// single-account text, with no accounts block and no step tag. A value that names no step, a step
// on a hub with no callout, edge machines without a step, and at native each input that starts a program
// without a place there are refused naming their input.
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
	require.NotEqual(t, unset.PodAnnotations[core.AuthCalloutAnnotation], step.PodAnnotations[core.AuthCalloutAnnotation], "a step change must change the callout pod-roll digest, so the pods roll")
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
		{"a listener at native", "listener", `accountLayout "native"`, func(a *gcp.ClusteredNatsHubArgs) {
			a.AccountLayout, a.Listener = string(natslayout.StepNative), listenerWithoutTailnet()
		}},
		{"a tailnet listener at native", "tailnet.listener", `accountLayout "native"`, func(a *gcp.ClusteredNatsHubArgs) {
			tailnet := clusteredArgs()
			a.AccountLayout, a.Tailnet, a.TailnetAuthKey = string(natslayout.StepNative), tailnet.Tailnet, tailnet.TailnetAuthKey
		}},
		{"bucket provisioning at native", "bucketProvisioning", "accountLayout", func(a *gcp.ClusteredNatsHubArgs) {
			a.AccountLayout, a.Listener = string(natslayout.StepNative), listenerWithoutTailnet()
			a.BucketProvisioning = &gcp.BucketProvisioningArgs{SeedSecretName: pulumi.String("example-seed"), SeedSecretKey: "seed"}
		}},
		{"the collector of waiting items at native", "waitingItemsMetricsImage", `accountLayout "native"`, func(a *gcp.ClusteredNatsHubArgs) {
			a.AccountLayout, a.WaitingItemsMetricsImage = string(natslayout.StepNative), listenerImage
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

func TestTheClusteredHubRendersTheLayoutOfNewServers(t *testing.T) {
	t.Parallel()
	args := accountLayoutArgs()
	args.AccountLayout = string(natslayout.StepNative)
	_, err := gcp.ResolveClusteredNatsHub(args)
	requireInputError(t, err, "accountLayout")
	require.ErrorContains(t, err, "is the only user")

	args.Users, args.SessionUser = []gcp.NATSUserArgs{authServiceUser()}, nil
	hub, err := gcp.ResolveClusteredNatsHub(args)
	require.NoError(t, err)
	require.Contains(t, hub.AuthConf, `server_tags: ["envoy-layout-native"]`+"\n")
	users, err := core.ConfUsers([]byte(hub.AuthConf))
	require.NoError(t, err)
	require.Len(t, users, 1)
	require.Empty(t, users[0].Account)
	require.Equal(t, "native", hub.PodAnnotations[natslayout.StepAnnotation])
}

func TestTheWaitingItemsCollectorCountsTheAccountThatTheLayoutDeclares(t *testing.T) {
	t.Parallel()
	for step, account := range map[natslayout.Step]string{
		natslayout.StepNone:        "$G",
		natslayout.StepFirstHold:   "JETSTREAM",
		natslayout.StepContainment: "STORE",
	} {
		t.Run("step="+string(step), func(t *testing.T) {
			t.Parallel()
			args := accountLayoutArgs()
			args.AccountLayout = string(step)
			args.WaitingItemsMetricsImage = "example.invalid/envoy@sha256:" + strings.Repeat("3", 64)
			if step == natslayout.StepContainment {
				args.Users = slices.DeleteFunc(args.Users, func(u gcp.NATSUserArgs) bool { return u.Name == "example-operator" })
			}
			values := chartValues(t, runClusteredHub(t, args))
			require.Equal(t, []any{"waiting-items-metrics", "--monitor", "http://127.0.0.1:8222", "--account", account, "--listen", ":7778"},
				dig(t, values, "podTemplate", "patch", 0, "value", "args"))
		})
	}
}

// staticPublishDeny reaches every static user the held render writes at each layout step, whatever
// account holds the user: the clustered hub hands the input to core's render, which adds it after
// the held grants. At the containment cut the hub leaves out the hand-written user that publishes
// `>`, whose stream creates the cut's verifier refuses.
func TestStaticPublishDenyReachesEveryStaticUserOfTheHeldRenderAtEachStep(t *testing.T) {
	t.Parallel()
	const deny = "notifications.envoy.deliver.registered.*"
	for _, step := range []natslayout.Step{natslayout.StepFirstHold, natslayout.StepContainment} {
		t.Run("step="+string(step), func(t *testing.T) {
			t.Parallel()
			args := accountLayoutArgs()
			args.AccountLayout, args.HeldRender, args.StaticPublishDeny = string(step), true, []string{deny}
			if step == natslayout.StepContainment {
				args.Users = slices.DeleteFunc(args.Users, func(u gcp.NATSUserArgs) bool { return u.Name == "example-operator" })
			}
			hub, err := gcp.ResolveClusteredNatsHub(args)
			require.NoError(t, err)
			users, err := core.ConfUsers([]byte(hub.AuthConf))
			require.NoError(t, err)
			require.NotEmpty(t, users)
			for _, u := range users {
				require.NotNil(t, u.Publish, "%s has no publish rules", u.Name)
				require.Contains(t, u.Publish.Deny, deny, "%s in %q lacks the static publish deny", u.Name, u.Account)
			}
		})
	}
}

// A static user that publishes `>` passes the protected-subject refusal when its four required
// denies come only through staticPublishDeny, and is refused, naming the subject left admitted,
// when one of the four is missing from it. An entry that is no subject pattern is refused naming
// staticPublishDeny.
func TestStaticPublishDenyCountsForTheProtectedSubjectsRefusal(t *testing.T) {
	t.Parallel()
	required := core.RequiredDenySubjects()
	args := accountLayoutArgs()
	args.Users[1].Permissions.Publish.Deny = nil
	args.StaticPublishDeny = required
	_, err := gcp.ResolveClusteredNatsHub(args)
	require.NoError(t, err)

	args.StaticPublishDeny = required[1:]
	_, err = gcp.ResolveClusteredNatsHub(args)
	requireInputError(t, err, "users")
	require.ErrorContains(t, err, "users[1]: its publish rules admit "+required[0]+",")

	args.StaticPublishDeny = append(slices.Clone(required), "notifications..x")
	_, err = gcp.ResolveClusteredNatsHub(args)
	requireInputError(t, err, "staticPublishDeny")
}
