package gcp_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/infra/accountgate"
	"github.com/cybermonklabs/legion/packages/envoy/infra/gcp"
	"github.com/cybermonklabs/legion/packages/envoy/infra/hubfile"
	"github.com/cybermonklabs/legion/packages/envoy/infra/internal/accountgatetest"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
	"github.com/cybermonklabs/legion/packages/envoy/natsproof"
)

const (
	hubNamespace    = "envoy"
	statefulSetType = "kubernetes:apps/v1:StatefulSet"
	hubStatefulSet  = "envoy-nats:envoy/envoy-nats"
	hubSharedConfig = "envoy-nats:envoy/envoy-nats-config"
)

func stackTransform(_ context.Context, args *pulumi.ResourceTransformArgs) *pulumi.ResourceTransformResult {
	props := maps.Clone(args.Props)
	props["example"] = pulumi.String("changed")
	opts := args.Opts
	opts.CustomTimeouts = &pulumi.CustomTimeouts{Update: "45m"}
	return &pulumi.ResourceTransformResult{Props: props, Opts: opts}
}

func chartChild(chart pulumi.MockResourceArgs, typ, name string, given pulumi.ResourceOptions) pulumi.ResourceOptions {
	child := pulumi.ResourceTransformArgs{Custom: true, Type: typ, Name: name, Props: pulumi.Map{}, Opts: given}
	for _, transform := range append(slices.Clone(chart.Transforms), stackTransform) {
		if result := transform(context.Background(), &child); result != nil {
			child.Props, child.Opts = result.Props, result.Opts
		}
	}
	return child.Opts
}

func withChartChildren(t *testing.T, args *gcp.ClusteredNatsHubArgs, use func(of func(typ, name string, given pulumi.ResourceOptions) pulumi.ResourceOptions)) {
	t.Helper()
	used := false
	m := newMocks()
	m.RegistrationError = func(registered pulumi.MockResourceArgs) error {
		if registered.TypeToken != chartType {
			return nil
		}
		used = true
		use(func(typ, name string, given pulumi.ResourceOptions) pulumi.ResourceOptions {
			return chartChild(registered, typ, name, given)
		})
		return nil
	}
	require.NoError(t, m.Run(func(ctx *pulumi.Context) error {
		_, err := gcp.NewClusteredNatsHub(ctx, "example-clustered-hub", args)
		return err
	}))
	require.True(t, used, "the hub registered its chart")
}

func withProofsHook(t *testing.T, args *gcp.ClusteredNatsHubArgs, use func(hook *pulumi.ResourceHook)) {
	t.Helper()
	withChartChildren(t, args, func(of func(typ, name string, given pulumi.ResourceOptions) pulumi.ResourceOptions) {
		opts := of(statefulSetType, hubStatefulSet, pulumi.ResourceOptions{})
		require.True(t, opts.Protect)
		require.NotNil(t, opts.Hooks)
		require.Len(t, opts.Hooks.BeforeCreate, 1)
		require.Same(t, opts.Hooks.BeforeCreate[0], opts.Hooks.BeforeUpdate[len(opts.Hooks.BeforeUpdate)-1])
		use(opts.Hooks.BeforeCreate[0])
	})
}

func firstHoldArgs() *gcp.ClusteredNatsHubArgs {
	args := accountLayoutArgs()
	args.AccountLayout = string(natslayout.StepFirstHold)
	return args
}

// The StatefulSet of a hub with accounts has a hook that takes the proof away before each create and each
// update of it. A transform of the stack that passes the options on keeps it. Where the ConfigMap cannot be written, the hook fails, and the deploy with it, before the write.
func TestAccountGateCompareTakesTheProofsAwayBeforeTheStatefulSetIsWritten(t *testing.T) {
	t.Parallel()
	kube, args := accountgatetest.NewKube(t), firstHoldArgs()
	args.Kubeconfig = pulumi.String(kube.Kubeconfig)
	withProofsHook(t, args, func(hook *pulumi.ResourceHook) {
		require.NoError(t, hook.Callback(&pulumi.ResourceHookArgs{}), "a hub without the ConfigMap")
		proofs := map[string]string{natsproof.LayoutKey: "example", "other": "kept"}
		kube.SetProofs(hubNamespace, proofs)
		require.NoError(t, hook.Callback(&pulumi.ResourceHookArgs{}))
		require.Equal(t, map[string]string{"other": "kept"}, kube.Proofs(hubNamespace))

		kube.SetProofs(hubNamespace, proofs)
		kube.Refuse(http.MethodPut, "configmaps", hubNamespace, natsproof.ProofsConfigMap, http.StatusForbidden)
		require.ErrorContains(t, hook.Callback(&pulumi.ResourceHookArgs{}), natsproof.ProofsConfigMap)
	})
}

// A hub without accounts takes no proof away, with a login level or without one: a proof in its namespace is
// another hub's.
func TestAccountGateCompareTakesNoProofAwayOnAHubWithoutAccounts(t *testing.T) {
	t.Parallel()
	for name, level := range loginLevelNames() {
		t.Run("level="+name, func(t *testing.T) {
			t.Parallel()
			args := accountLayoutArgs()
			args.LoginLevel = level
			withChartChildren(t, args, func(of func(typ, name string, given pulumi.ResourceOptions) pulumi.ResourceOptions) {
				hooks := of(statefulSetType, hubStatefulSet, pulumi.ResourceOptions{}).Hooks
				require.NotNil(t, hooks)
				require.Empty(t, hooks.BeforeCreate)
				require.Len(t, hooks.BeforeUpdate, 1, "the hook on the hub's form alone")
			})
		})
	}
}

// The hub's own session listener starts with the servers, so before AccountGate can compare them. Beside
// accounts the preview refuses it, in its own setting and in that of the tailnet, whoever makes the streams.
// The same hub without accounts is right, and one with accounts keeps its websocket.
func TestAccountGateCompareRefusesAListenerBesideAccounts(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		setting string
		move    func(*gcp.ClusteredNatsHubArgs)
	}{
		"listener":                    {"listener", func(args *gcp.ClusteredNatsHubArgs) { standaloneListener(args) }},
		"listener-beside-the-tailnet": {"listener", func(args *gcp.ClusteredNatsHubArgs) { ownListener(args) }},
		"listener-of-the-tailnet":     {"tailnet.listener", func(*gcp.ClusteredNatsHubArgs) {}},
	} {
		for _, step := range []natslayout.Step{natslayout.StepFirstHold, natslayout.StepContainment, natslayout.StepNative} {
			for streams, operatorMade := range map[string]*bool{"streams-of-the-listener": nil, "streams-of-an-operator": pulumi.BoolRef(true)} {
				t.Run(fmt.Sprintf("%s/%s/%s", name, step, streams), func(t *testing.T) {
					t.Parallel()
					args, tailnet := accountLayoutArgs(), clusteredArgs()
					args.Users = slices.DeleteFunc(args.Users, func(u gcp.NATSUserArgs) bool { return u.Name == "example-operator" })
					args.Tailnet, args.TailnetAuthKey, args.StreamsOperatorMade = tailnet.Tailnet, tailnet.TailnetAuthKey, operatorMade
					row.move(args)
					_, err := gcp.ResolveClusteredNatsHub(args)
					require.NoError(t, err, "without accounts the hub is right")

					args.AccountLayout = string(step)
					registered, err := runClustered(t, "example-clustered-hub", args, nil)
					requireInputError(t, err, row.setting)
					require.ErrorContains(t, err, "accountLayout")
					require.Empty(t, registered.Types())
				})
			}
		}
	}
	for _, step := range []natslayout.Step{natslayout.StepFirstHold, natslayout.StepContainment} {
		args := accountLayoutArgs()
		args.Users = slices.DeleteFunc(args.Users, func(u gcp.NATSUserArgs) bool { return u.Name == "example-operator" })
		args.AccountLayout = string(step)
		args.Websocket = &gcp.ClusteredHubWebsocketArgs{Hostname: "nats.internal.example", TLSSecretName: "nats-websocket-tls"}
		_, err := gcp.ResolveClusteredNatsHub(args)
		require.NoError(t, err, "the websocket at %s", step)
	}
}

// On a hub that gkeCluster names, the hook asks the cluster with the kubeconfig that the component renders for
// its providers. That kubeconfig's user runs a command, and where the machine lacks it, the error names it.
func TestAccountGateCompareTakesTheProofsAwayWhereGkeClusterNamesTheCluster(t *testing.T) {
	// Not parallel: t.Setenv.
	t.Setenv("PATH", t.TempDir())
	withProofsHook(t, onGkeCluster(firstHoldArgs(), "127.0.0.1", pemBase64(newGkeCA(t).cert)), func(hook *pulumi.ResourceHook) {
		err := hook.Callback(&pulumi.ResourceHookArgs{})
		require.ErrorContains(t, err, natsproof.ProofsConfigMap)
		require.ErrorContains(t, err, "gke-gcloud-auth-plugin")
	})
}

// Pulumi runs the hook that takes the proof away in an update and not in a preview, and the one on the hub's
// form in both. Each ends the deploy where it fails.
func TestAccountGateCompareRegistersHooksThatEndADeploy(t *testing.T) {
	t.Parallel()
	engine, wait := newProdRenderEngine(), testwait.Context(t)
	onDryRun := map[string]bool{}
	engine.mocks.RegistrationError = func(registered pulumi.MockResourceArgs) error {
		for registered.TypeToken == chartType && len(onDryRun) < 2 {
			select {
			case hook := <-engine.hooks:
				onDryRun[path.Base(strings.ReplaceAll(hook.GetName(), "::", "/"))] = hook.GetOnDryRun()
				require.False(t, hook.GetIgnoreErrors())
			case <-wait.Done():
				return wait.Err()
			}
		}
		return nil
	}
	inputs := prodRenderClusteredInputs()
	inputs["accountLayout"] = prodRenderString(string(natslayout.StepFirstHold))
	inputs["authCallout"] = prodRenderObject(map[string]property.Value{
		"issuer": prodRenderString(calloutIssuer), "xkey": prodRenderString(calloutXKey), "serviceUser": prodRenderString("example-auth"),
	})
	inputs["users"] = property.New(property.NewArray([]property.Value{prodRenderObject(map[string]property.Value{
		"name": prodRenderString("example-auth"), "nkey": prodRenderString(keyAuth),
		"permissions": prodRenderPermissions([]string{"$SYS._INBOX.>"}, []string{"$SYS.REQ.USER.AUTH"}),
	})}))
	_, err := prodRenderConstruct(t, engine, prodRenderShape{typ: "envoy-infra:gcp:ClusteredNatsHub", name: "example-clustered-hub", inputs: inputs})
	require.NoError(t, err)
	require.Equal(t, map[string]bool{"proofs": false, "accounts": true}, onDryRun)
}

// The hub says itself which accounts its file declares: none where the file names none, with a login level
// or without one, and else the digest that AccountGate asks each server for. It says too which ConfigMap
// holds that file: one of its own where the file declares accounts, and else the one of the chart. Where the
// file declares accounts, it gives the hash that its StatefulSet shows outside the pod template. That hash is of
// the chart's file, by the name that holds its version, and of every value that the chart is given.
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
				var hash *string
				m, err := runClustered(t, "example-clustered-hub", args, func(h *gcp.ClusteredNatsHub) {
					require.Equal(t, want, awaitAny(t, h.Accounts))
					require.Equal(t, file, awaitAny(t, h.FileConfigMapName))
					hash, _ = awaitAny(t, h.ChartValuesHash).(*string)
				})
				require.NoError(t, err)
				given := chartValues(t, m)
				annotationsOf := func(object string) map[string]any {
					merge := given[object].(map[string]any)["merge"].(map[string]any)
					return merge["metadata"].(map[string]any)["annotations"].(map[string]any)
				}
				require.NotContains(t, annotationsOf("podTemplate"), accountgate.ChartValuesAnnotation, "a new hash restarts no server")
				shown, shows := annotationsOf("statefulSet")[accountgate.ChartValuesAnnotation]
				require.Equal(t, step != natslayout.StepNone, shows)
				if !shows {
					require.Nil(t, hash)
					return
				}
				require.Equal(t, shown, *hash)
				delete(annotationsOf("statefulSet"), accountgate.ChartValuesAnnotation)
				archive := filepath.Base(normalizedProperty(m.One(t, chartType).Inputs["chart"]).(string))
				hashed, err := json.Marshal(map[string]any{"chart": archive, "values": given})
				require.NoError(t, err)
				require.Equal(t, fmt.Sprintf("%x", sha256.Sum256(hashed)), *hash)
			})
		}
	}
}
