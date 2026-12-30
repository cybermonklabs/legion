package gcp_test

import (
	"context"
	"maps"
	"net/http"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/infra/internal/accountgatetest"
	"github.com/sjawhar/envoy/natsproof"
)

const hubNamespace = "envoy"

func stackTransform(_ context.Context, args *pulumi.ResourceTransformArgs) *pulumi.ResourceTransformResult {
	props := maps.Clone(args.Props)
	props["example"] = pulumi.String("changed")
	opts := args.Opts
	opts.CustomTimeouts = &pulumi.CustomTimeouts{Update: "45m"}
	return &pulumi.ResourceTransformResult{Props: props, Opts: opts}
}

func withHubHooks(t *testing.T, args *gcp.ClusteredNatsHubArgs, use func(hooks *pulumi.ResourceHookBinding)) {
	t.Helper()
	used := false
	m := newMocks()
	m.RegistrationError = func(registered pulumi.MockResourceArgs) error {
		if registered.TypeToken != chartType {
			return nil
		}
		used = true
		of := func(typ string) pulumi.ResourceOptions {
			child := pulumi.ResourceTransformArgs{Custom: true, Type: typ, Name: "example", Props: pulumi.Map{}}
			for _, transform := range append(registered.Transforms, stackTransform) {
				if result := transform(context.Background(), &child); result != nil {
					child.Props, child.Opts = result.Props.(pulumi.Map), result.Opts
				}
			}
			return child.Opts
		}
		require.Nil(t, of("kubernetes:core/v1:ConfigMap").Hooks)
		opts := of("kubernetes:apps/v1:StatefulSet")
		require.NotNil(t, opts.Hooks)
		require.True(t, opts.Protect)
		require.Len(t, opts.Hooks.BeforeCreate, 1)
		require.Equal(t, opts.Hooks.BeforeCreate, opts.Hooks.BeforeUpdate)
		use(opts.Hooks)
		return nil
	}
	require.NoError(t, m.Run(func(ctx *pulumi.Context) error {
		_, err := gcp.NewClusteredNatsHub(ctx, "example-clustered-hub", args)
		return err
	}))
	require.True(t, used, "the hub registered its chart")
}

// The hub's StatefulSet has a hook that takes both proofs away before each create and each update of it,
// and no other object of the chart has one. A transform of the stack that passes the options on keeps it.
// Where the ConfigMap cannot be written, the hook fails, and the deploy with it, before the write.
func TestAccountGateCompareTakesTheProofsAwayBeforeTheStatefulSetIsWritten(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*gcp.ClusteredNatsHubArgs){
		"with accounts":    func(args *gcp.ClusteredNatsHubArgs) { args.AccountLayout = pulumi.StringRef("first-hold") },
		"without accounts": func(*gcp.ClusteredNatsHubArgs) {},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			kube, args := accountgatetest.NewKube(t), clusteredArgs()
			args.Kubeconfig = pulumi.String(kube.Kubeconfig)
			change(args)
			withHubHooks(t, args, func(hooks *pulumi.ResourceHookBinding) {
				hook := hooks.BeforeUpdate[0]
				require.NoError(t, hook.Callback(&pulumi.ResourceHookArgs{}), "a hub without the ConfigMap")
				proofs := map[string]string{natsproof.LayoutKey: "example", natsproof.ApartKey: "example", "other": "kept"}
				kube.SetProofs(hubNamespace, proofs)
				require.NoError(t, hook.Callback(&pulumi.ResourceHookArgs{}))
				require.Equal(t, map[string]string{"other": "kept"}, kube.Proofs(hubNamespace))

				kube.SetProofs(hubNamespace, proofs)
				kube.Refuse(http.MethodPut, "configmaps", hubNamespace, natsproof.ProofsConfigMap, http.StatusForbidden)
				require.ErrorContains(t, hook.Callback(&pulumi.ResourceHookArgs{}), natsproof.ProofsConfigMap)
			})
		})
	}
}
