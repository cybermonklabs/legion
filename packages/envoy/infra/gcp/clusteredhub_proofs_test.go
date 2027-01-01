package gcp_test

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	pulumirpc "github.com/pulumi/pulumi/sdk/v3/proto/go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/infra/accountgate"
	"github.com/cybermonklabs/legion/packages/envoy/infra/gcp"
	"github.com/cybermonklabs/legion/packages/envoy/infra/hubfile"
	"github.com/cybermonklabs/legion/packages/envoy/infra/internal/accountgatetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
	"github.com/cybermonklabs/legion/packages/envoy/natsproof"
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
					child.Props, child.Opts = result.Props, result.Opts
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
	for name, step := range map[string]natslayout.Step{"with accounts": natslayout.StepFirstHold, "without accounts": ""} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			kube, args := accountgatetest.NewKube(t), accountLayoutArgs()
			args.Kubeconfig, args.AccountLayout = pulumi.String(kube.Kubeconfig), string(step)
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

// On a hub that gkeCluster names, the hook asks the cluster with the kubeconfig that the component renders for
// its providers. No API answers there.
func TestAccountGateCompareTakesTheProofsAwayWhereGkeClusterNamesTheCluster(t *testing.T) {
	t.Parallel()
	withHubHooks(t, onGkeCluster(accountLayoutArgs(), "127.0.0.1", pemBase64(newGkeCA(t).cert)), func(hooks *pulumi.ResourceHookBinding) {
		require.ErrorContains(t, hooks.BeforeUpdate[0].Callback(&pulumi.ResourceHookArgs{}), natsproof.ProofsConfigMap)
	})
}

// Pulumi runs the hook in an update and not in a preview, and an update ends where the hook fails.
func TestAccountGateCompareRegistersAHookThatEndsAnUpdate(t *testing.T) {
	t.Parallel()
	engine, wait := newProdRenderEngine(), testwait.Context(t)
	var hook *pulumirpc.RegisterResourceHookRequest
	engine.mocks.RegistrationError = func(registered pulumi.MockResourceArgs) error {
		if registered.TypeToken == chartType {
			select {
			case hook = <-engine.hooks:
			case <-wait.Done():
			}
		}
		return nil
	}
	_, err := prodRenderConstruct(t, engine, prodRenderShape{typ: "envoy-infra:gcp:ClusteredNatsHub", name: "example-clustered-hub", inputs: prodRenderClusteredInputs()})
	require.NoError(t, err)
	require.NotNil(t, hook)
	require.False(t, hook.GetOnDryRun())
	require.False(t, hook.GetIgnoreErrors())
}

// The hub says itself which accounts its file declares: none where the file names none, with a login level
// or without one, and else the digest that AccountGate asks each server for. It says too which ConfigMap
// holds that file: one of its own where the file declares accounts, and else the one of the chart.
func TestAccountGateCompareIsToldTheAccountsByTheHub(t *testing.T) {
	t.Parallel()
	for name, level := range loginLevelNames() {
		for _, step := range []natslayout.Step{natslayout.StepNone, natslayout.StepFirstHold} {
			t.Run(fmt.Sprintf("level=%s/step=%s", name, step), func(t *testing.T) {
				t.Parallel()
				args := accountLayoutArgs()
				args.AccountLayout, args.LoginLevel = string(step), level
				resolved, err := gcp.ResolveClusteredNatsHub(args)
				require.NoError(t, err)
				want, file := accountgate.NoAccounts, "envoy-nats-config"
				if step != natslayout.StepNone {
					want, err = natslayout.DeclaredGraphDigestOf([]byte(resolved.AuthConf))
					require.NoError(t, err)
					file, err = hubfile.ConfigMapName("envoy-nats", []byte(resolved.AuthConf))
					require.NoError(t, err)
				}
				_, err = runClustered(t, "example-clustered-hub", args, func(h *gcp.ClusteredNatsHub) {
					require.Equal(t, want, awaitAny(t, h.Accounts))
					require.Equal(t, file, awaitAny(t, h.FileConfigMapName))
				})
				require.NoError(t, err)
			})
		}
	}
}
