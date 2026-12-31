package gcp_test

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"testing"
	"time"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	pulumirpc "github.com/pulumi/pulumi/sdk/v3/proto/go"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/sjawhar/envoy/infra/accountgate"
	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/infra/hubfile"
	"github.com/sjawhar/envoy/infra/internal/accountgatetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natslayout"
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

// While a kind of client is to change over at a time that lies ahead, the hook fails and the proof stands. A
// file without accounts waits for a time of the way back too.
func TestAccountGateKindsKeepTheProofBeforeTheStatefulSetWhileATimeLiesAhead(t *testing.T) {
	t.Parallel()
	ahead := func(back string) string {
		return `[{"kind":"dispatch","at":"` + time.Now().Add(time.Hour).UTC().Format(time.RFC3339) + `"` + back + `}]`
	}
	args := accountLayoutArgs()
	args.AccountLayout = string(natslayout.StepFirstHold)
	resolved, err := gcp.ResolveClusteredNatsHub(args)
	require.NoError(t, err)
	accounts, err := accountgate.AccountsOf([]byte(resolved.AuthConf))
	require.NoError(t, err)
	file, err := hubfile.ConfigMapName("envoy-nats", []byte(resolved.AuthConf))
	require.NoError(t, err)
	for name, row := range map[string]struct {
		step   natslayout.Step
		times  string
		passes bool
	}{
		"the way there": {natslayout.StepFirstHold, ahead(""), false},
		"the way back":  {natslayout.StepFirstHold, ahead(`,"back":true`), true},
		"the way back, and a file without accounts": {natslayout.StepNone, ahead(`,"back":true`), false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			kube, args := accountgatetest.NewKube(t), accountLayoutArgs()
			args.Kubeconfig, args.AccountLayout = pulumi.String(kube.Kubeconfig), string(row.step)
			kube.Put(&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: file, Namespace: hubNamespace}, Data: map[string]string{"auth.conf": resolved.AuthConf}})
			kube.Put(&appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: "envoy-nats", Namespace: hubNamespace}, Spec: appsv1.StatefulSetSpec{Template: accountgatetest.Template(file)}})
			held := map[string]string{natsproof.LayoutKey: accounts, "times-ahead": row.times}
			kube.SetProofs(hubNamespace, held)
			withHubHooks(t, args, func(hooks *pulumi.ResourceHookBinding) {
				err := hooks.BeforeUpdate[0].Callback(&pulumi.ResourceHookArgs{})
				if row.passes {
					require.NoError(t, err)
					require.Equal(t, map[string]string{"times-ahead": row.times}, kube.Proofs(hubNamespace))
					return
				}
				require.ErrorContains(t, err, "dispatch at ")
				require.Equal(t, held, kube.Proofs(hubNamespace))
			})
		})
	}
}

// The hub's hooks ask one time in a deploy whether its own listener may make streams, since the one before
// the StatefulSet takes the proof away. So the listener starts in the deploy that changes a proved file.
// Without the proof, the hook fails and takes nothing away. A listener that makes no stream is not asked for.
func TestAccountGateKindsAsksForTheListenerBeforeItTakesTheProofsAway(t *testing.T) {
	t.Parallel()
	for name, operatorMade := range map[string]bool{"the listener makes streams": false, "the operator makes them": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			kube, args := accountgatetest.NewKube(t), accountLayoutArgs()
			args.Tailnet = clusteredArgs().Tailnet
			standaloneListener(args)
			args.Kubeconfig, args.AccountLayout, args.StreamsOperatorMade = pulumi.String(kube.Kubeconfig), string(natslayout.StepFirstHold), pulumi.BoolRef(operatorMade)
			resolved, err := gcp.ResolveClusteredNatsHub(args)
			require.NoError(t, err)
			accounts, err := accountgate.AccountsOf([]byte(resolved.AuthConf))
			require.NoError(t, err)
			file, err := hubfile.ConfigMapName("envoy-nats", []byte(resolved.AuthConf))
			require.NoError(t, err)
			kube.Put(&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: file, Namespace: hubNamespace}, Data: map[string]string{"auth.conf": resolved.AuthConf}})
			kube.Put(&appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: "envoy-nats", Namespace: hubNamespace, Generation: 2}, Spec: appsv1.StatefulSetSpec{Template: accountgatetest.Template(file)}})
			unfit := map[string]string{natsproof.LayoutKey: "example", "other": "kept"}
			kube.SetProofs(hubNamespace, unfit)
			withHubHooks(t, args, func(hooks *pulumi.ResourceHookBinding) {
				err := hooks.BeforeUpdate[0].Callback(&pulumi.ResourceHookArgs{})
				if operatorMade {
					require.NoError(t, err)
					require.Equal(t, map[string]string{"other": "kept"}, kube.Proofs(hubNamespace))
					return
				}
				require.ErrorContains(t, err, "streamsOperatorMade")
				require.Equal(t, unfit, kube.Proofs(hubNamespace))
			})
			kube.SetProofs(hubNamespace, map[string]string{natsproof.LayoutKey: accounts, "other": "kept"})
			withHubHooks(t, args, func(hooks *pulumi.ResourceHookBinding) {
				require.NoError(t, hooks.BeforeUpdate[0].Callback(&pulumi.ResourceHookArgs{}))
				require.Equal(t, map[string]string{"other": "kept"}, kube.Proofs(hubNamespace))
				require.NoError(t, hooks.BeforeUpdate[0].Callback(&pulumi.ResourceHookArgs{}), "the answer of this deploy stands")
			})
			asked, m := false, newMocks()
			m.RegistrationError = func(registered pulumi.MockResourceArgs) error {
				if registered.TypeToken == "kubernetes:apps/v1:Deployment" {
					hooks := registered.RegisterRPC.GetHooks()
					require.Equal(t, hooks.GetBeforeCreate(), hooks.GetBeforeUpdate())
					asked = len(hooks.GetBeforeUpdate()) == 1
				}
				return nil
			}
			require.NoError(t, m.Run(func(ctx *pulumi.Context) error {
				_, err := gcp.NewClusteredNatsHub(ctx, "example-clustered-hub", args)
				return err
			}))
			require.Equal(t, !operatorMade, asked, "the listener's Deployment waits for the answer too")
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
