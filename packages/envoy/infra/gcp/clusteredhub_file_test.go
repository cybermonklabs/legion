package gcp_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi/internals"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/infra/gcp"
	"github.com/cybermonklabs/legion/packages/envoy/infra/hubfile"
	"github.com/cybermonklabs/legion/packages/envoy/infra/internal/pulumitest"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
	"github.com/cybermonklabs/legion/packages/envoy/natsversion"
)

const (
	hubFileProvider = "envoy-nats-file-kubernetes"
	hubFileResource = "envoy-nats-file"
	configMapLimit  = 1048576
)

func hubWithAccounts() *gcp.ClusteredNatsHubArgs {
	args := accountLayoutArgs()
	args.AccountLayout = string(natslayout.StepFirstHold)
	return args
}

func onGkeCluster(args *gcp.ClusteredNatsHubArgs, endpoint, ca string) *gcp.ClusteredNatsHubArgs {
	gke := clusteredGkeArgs(pulumi.String(endpoint), pulumi.ToSecret(pulumi.String(ca)).(pulumi.StringOutput), pulumi.String(exampleGkeName))
	args.Kubeconfig, args.GkeCluster = nil, gke.GkeCluster
	return args
}

func resolvedAuthConf(t *testing.T, args *gcp.ClusteredNatsHubArgs) string {
	t.Helper()
	settings, err := gcp.ResolveClusteredNatsHub(args)
	require.NoError(t, err)
	return settings.AuthConf
}

// The auth.conf of a hub with accounts stands alone in a ConfigMap that nobody can change and whose name
// holds the hash of the text. An earlier text's object exists already when its deploy comes back, so a
// provider of its own takes that object over. No other object of the hub is taken over. Pulumi keeps the
// object of the text before, because a server can still start with it. The chart waits for the object.
func TestHubFileWithAccountsStandsInAConfigMapOfItsOwn(t *testing.T) {
	t.Parallel()
	args := hubWithAccounts()
	text := resolvedAuthConf(t, args)
	name, err := hubfile.ConfigMapName("envoy-nats", []byte(text))
	require.NoError(t, err)
	require.Contains(t, text, name, "the file names the ConfigMap that holds it")

	m, err := runClustered(t, "envoy-nats", args, nil)
	require.NoError(t, err)
	file := m.Named(t, configMapType, hubFileResource)
	require.Equal(t, map[string]any{
		"apiVersion": "v1", "kind": "ConfigMap", "immutable": true,
		"metadata": map[string]any{"name": name, "namespace": "envoy"},
		"data":     map[string]any{"auth.conf": text},
	}, inputsOf(file))
	require.True(t, file.RPC.GetRetainOnDelete())
	require.Contains(t, file.RPC.GetProvider(), "::"+hubFileProvider+"::")
	require.Equal(t, true, m.Named(t, kubernetesProviderType, hubFileProvider).Inputs.Mappable()["upsertExistingObjects"])
	require.NotContains(t, m.Named(t, kubernetesProviderType, "envoy-nats-kubernetes").Inputs.Mappable(), "upsertExistingObjects")

	chart := m.One(t, chartType)
	require.True(t, strings.Contains(strings.Join(chart.RPC.GetDependencies(), "\n"), "::"+hubFileResource),
		"the chart is applied after the file: %q", chart.RPC.GetDependencies())
	values := chartValues(t, m)
	encoded, err := json.Marshal(values)
	require.NoError(t, err)
	require.Empty(t, values["configMap"], "the chart's own ConfigMap gets no auth.conf")
	require.Equal(t, 1, strings.Count(string(encoded), name), "the pod template names the ConfigMap once")
}

// The provider of the file reaches the cluster of the hub's other objects, so both take one kubeconfig: a
// caller's as a secret, and the one that the hub renders from gkeCluster plain, so that a preview can use it.
func TestHubFileIsAppliedWithTheKubeconfigOfTheHub(t *testing.T) {
	t.Parallel()
	ca := pemBase64(newGkeCA(t).cert)
	callers := hubWithAccounts()
	callers.Kubeconfig = pulumi.String(tokenKubeconfig)
	for _, row := range []struct {
		name   string
		args   *gcp.ClusteredNatsHubArgs
		want   string
		secret bool
	}{
		{"a caller's kubeconfig", callers, tokenKubeconfig, true},
		{"gkeCluster", onGkeCluster(hubWithAccounts(), exampleGkeEndpoint, ca), gcp.DispatchKubeconfig(exampleGkeEndpoint, ca, exampleGkeName), false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			m, err := runClustered(t, "envoy-nats", row.args, nil)
			require.NoError(t, err)
			for _, provider := range []string{"envoy-nats-kubernetes", hubFileProvider} {
				value, secret := pulumitest.Plain(m.Named(t, kubernetesProviderType, provider).Inputs["kubeconfig"])
				require.Equal(t, row.want, value.StringValue(), provider)
				require.Equal(t, row.secret, secret, provider)
			}
		})
	}
}

// A hub without accounts has no object more, and its file stays in the chart's own ConfigMap.
func TestHubFileWithoutAccountsStaysInTheChartsConfigMap(t *testing.T) {
	t.Parallel()
	args := accountLayoutArgs()
	level := 1
	args.LoginLevel = &level
	m, err := runClustered(t, "envoy-nats", args, nil)
	require.NoError(t, err)
	require.Equal(t, recoverySwitchName, m.One(t, configMapType).Name)
	m.One(t, kubernetesProviderType)
	values := chartValues(t, m)
	data := dig(t, values, "configMap", "merge", "data").(map[string]any)
	require.ElementsMatch(t, []string{"auth.conf", "recovery.conf"}, slices.Collect(maps.Keys(data)))
	require.Equal(t, resolvedAuthConf(t, args), data["auth.conf"])
	require.Equal(t, []any{recoverySwitchVolume}, dig(t, values, "podTemplate", "patch"))
	require.NotContains(t, values["container"], "patch")
}

// Kubernetes takes 1 MiB in one ConfigMap, over all its values together, so the recovery file counts with
// the files it stands beside. One byte more fails while the component is built, so in a preview, and the
// error names both sizes.
func TestHubFileOverTheLimitIsRefused(t *testing.T) {
	t.Parallel()
	padded := func(text string, size int) string { return text + "#" + strings.Repeat("x", size-len(text)-1) }

	text := resolvedAuthConf(t, hubWithAccounts())
	require.NoError(t, gcp.RefuseClusteredHubFile(padded(text, configMapLimit), natsImage, natsversion.HubRule{}))
	err := gcp.RefuseClusteredHubFile(padded(text, configMapLimit+1), natsImage, natsversion.HubRule{})
	require.ErrorContains(t, err, "1048577 bytes")
	require.ErrorContains(t, err, "at most 1048576")

	large := hubWithAccounts()
	operator := large.Users[1].Permissions
	for i := range 12000 {
		operator.Publish.Allow = append(operator.Publish.Allow, fmt.Sprintf("example.%s.%d", strings.Repeat("x", 90), i))
	}
	_, err = gcp.ResolveClusteredNatsHub(large)
	require.ErrorContains(t, err, "at most 1048576", "the component asks before it makes anything")

	const natsConf, recoveryConf = "server_name: $SERVER_NAME\ninclude auth.conf;\n", "port: 4322\n"
	transform := gcp.ClusteredHubChartTransform("envoy-nats")
	for _, row := range []struct {
		name string
		size int
		want string
	}{{"at the limit", configMapLimit, ""}, {"one byte over it", configMapLimit + 1, "1048577 bytes"}} {
		t.Run("without accounts/"+row.name, func(t *testing.T) {
			require.NoError(t, newMocks().Run(func(ctx *pulumi.Context) error {
				got := transform(context.Background(), &pulumi.ResourceTransformArgs{
					Custom: true, Type: configMapType, Name: "envoy-nats:envoy/envoy-nats-config",
					Props: pulumi.Map{"data": pulumi.Map{
						"nats.conf": pulumi.String(natsConf), "recovery.conf": pulumi.String(recoveryConf),
						"auth.conf": pulumi.String(padded("max_closed_clients: 10000\n", row.size-len(natsConf)-len(recoveryConf))),
					}},
				})
				_, err := internals.UnsafeAwaitOutput(ctx.Context(), pulumi.ToOutput(got.Props["data"]))
				if row.want == "" {
					require.NoError(t, err)
					return nil
				}
				require.ErrorContains(t, err, row.want)
				require.ErrorContains(t, err, "at most 1048576")
				return nil
			}))
		})
	}
}

// NATS's own nats-server does not start with a file that declares $G. So such a file needs an image that
// our own tag or the list of natsversion vouches for, and the refusal names both ways. A file without $G
// starts with each build.
func TestHubFileWithTheGlobalAccountNeedsAnImageThatTakesIt(t *testing.T) {
	t.Parallel()
	build := natsversion.HubBuild{Version: "2.15.4", GitCommit: "abc1234"}
	other := natsversion.HubBuild{Version: "2.15.4", GitCommit: "def5678"}
	ours, without := "sha256:"+strings.Repeat("a", 64), "sha256:"+strings.Repeat("b", 64)
	unknown := "sha256:" + strings.Repeat("c", 64)
	rule := natsversion.HubRule{Patched: []natsversion.HubBuild{build, other}, Marks: []natsversion.HubBuildMark{
		{Build: build, Members: []string{natsversion.MemberGlobalAccount}, Images: []string{ours}},
		{Build: other, Members: []string{"fix-example"}, Images: []string{without}},
	}}
	require.NoError(t, rule.Invalid())
	plain := resolvedAuthConf(t, hubWithAccounts())
	global := strings.Replace(plain, "accounts {\n", "accounts {\n  \"$G\" {\n    jetstream: enabled\n  }\n", 1)
	require.NotEqual(t, plain, global)
	for _, row := range []struct {
		name, text, image string
		refused           bool
	}{
		{"$G and a listed image", global, "example.com/nats@" + ours, false},
		{"$G and NATS's own image", global, natsImage, true},
		{"$G and NATS's own image with its tag", global, "example.com/nats:2.15.6-alpine@" + unknown, true},
		{"$G and our tag beside a digest that is not listed", global, "example.com/nats:2.15.4-legion.5@" + unknown, false},
		{"$G and our tag with a further number", global, "example.com/nats:2.15.4-legion.6.1@" + unknown, false},
		{"$G and an earlier tag of ours", global, "example.com/nats:2.15.4-legion.4@" + unknown, true},
		{"$G and a digest that is not listed", global, "example.com/nats@" + unknown, true},
		{"$G and an image of a build that does not take it", global, "example.com/nats@" + without, true},
		{"no $G and NATS's own image", plain, natsImage, false},
		{"no $G and a listed image", plain, "example.com/nats@" + ours, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			err := gcp.RefuseClusteredHubFile(row.text, row.image, rule)
			if !row.refused {
				require.NoError(t, err)
				return
			}
			requireInputError(t, err, "natsImage")
			require.ErrorContains(t, err, row.image)
			require.ErrorContains(t, err, "$G")
			require.ErrorContains(t, err, "2.15.4-legion.5 or a later one")
			require.ErrorContains(t, err, "list the digest in natsversion")
		})
	}
}
