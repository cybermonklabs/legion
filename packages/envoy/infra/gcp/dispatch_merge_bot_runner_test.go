package gcp_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
)

const (
	// dispatchMergeBotRunnerImage is a release's envoy-merge-bot-runner image, pinned by digest.
	dispatchMergeBotRunnerImage = "example.invalid/envoy-merge-bot-runner@sha256:fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"
	// kubeStatefulSetType is the type a StatefulSet registers under.
	kubeStatefulSetType = "kubernetes:apps/v1:StatefulSet"
	// mergeBotRunnerAccount is the one ServiceAccount both architectures' runners run under.
	mergeBotRunnerAccount = "example-dispatch-merge-bot-runner"
)

// mergeBotRunnerArches is each architecture's runner: the name its StatefulSet, Service,
// NetworkPolicy and pods' app label share, the node architecture its pod is placed on, and the
// golden that holds its three objects.
var mergeBotRunnerArches = []struct{ arch, name, node, golden string }{
	{"x86_64", "example-dispatch-merge-bot-runner-x86-64", "amd64", "dispatch-merge-bot-runner-x86_64.golden"},
	{"arm64", "example-dispatch-merge-bot-runner-arm64", "arm64", "dispatch-merge-bot-runner-arm64.golden"},
}

// mergeBotRunnerArgs is dispatchServiceIdentityArgs with the merge bot's runner on: its image,
// the repository it tests, the operator's file and the URL key by their Secrets, each
// architecture's public URL, the peer its archives are fetched through, the project token of its
// event subjects and two excluded tags. natsAudience, which the runner's NATS identity needs, is
// dispatchServiceIdentityArgs' own.
func mergeBotRunnerArgs() *gcp.DispatchArgs {
	args := dispatchServiceIdentityArgs()
	args.MergeBotRunnerImage = dispatchMergeBotRunnerImage
	args.MergeBotRunnerArm64Image = dispatchMergeBotRunnerImage
	args.MergeBotRunnerRepo = "owner-a/repo-a"
	args.MergeBotRunnerBazelrcSecret = "example-runner-bazelrc"
	args.MergeBotRunnerURLKeySecret = "example-runner-url-key"
	args.MergeBotRunnerPublicURLs = map[string]string{"x86_64": "https://runner-x86-64.example.com", "arm64": "https://runner-arm64.example.com:8443"}
	args.MergeBotRunnerArchivePeer = &gcp.DispatchMergeBotRunnerArchivePeerArgs{Namespace: "example-edge"}
	args.MergeBotRunnerProjectToken = "legion"
	args.MergeBotRunnerExcludeTags = []string{"external", "manual"}
	return args
}

// mergeBotRunnerRegistrations is every registration whose name holds merge-bot-runner, as its
// type and name.
func mergeBotRunnerRegistrations(m *pulumitest.Mocks) []string {
	var out []string
	for _, r := range m.Registrations() {
		if strings.Contains(r.Name, "merge-bot-runner") {
			out = append(out, r.Type+" "+r.Name)
		}
	}
	return out
}

// mergeBotRunnerPod is one runner's pod template, as deploymentPodTemplate reads a Deployment's.
func mergeBotRunnerPod(t *testing.T, m *pulumitest.Mocks, name string) map[string]any {
	t.Helper()
	return normalizedProperty(m.Named(t, kubeStatefulSetType, name).Inputs["spec"].ObjectValue()["template"]).(map[string]any)
}

// mergeBotRunnerEnv is one runner's container environment, as containerEnv indexes it.
func mergeBotRunnerEnv(t *testing.T, m *pulumitest.Mocks, name string) map[string]any {
	t.Helper()
	return containerEnv(t, podContainer(t, mergeBotRunnerPod(t, m, name), "merge-bot-runner"))
}

// frontDoorProxyPeers is the sources the front door's policy admits to its SOCKS5 proxy, its one
// rule's.
func frontDoorProxyPeers(t *testing.T, m *pulumitest.Mocks) []any {
	t.Helper()
	rules := m.Named(t, networkPolicyType, "example-dispatch-tailnet").Inputs.Mappable()["spec"].(map[string]any)["ingress"].([]any)
	require.Len(t, rules, 1)
	return rules[0].(map[string]any)["from"].([]any)
}

// appPeer is a policy source of the pods wearing app=<app>.
func appPeer(app string) map[string]any {
	return map[string]any{"podSelector": map[string]any{"matchLabels": map[string]any{"app": app}}}
}

// Without mergeBotRunnerImage the component registers no part of the runner, and the front door's
// proxy admits the app and the listener alone, as it always did.
func TestDispatchRegistersNoMergeBotRunnerWithoutItsImage(t *testing.T) {
	t.Parallel()
	m, err := runDispatch(t, dispatchServiceIdentityArgs(), true)
	require.NoError(t, err)
	require.Empty(t, mergeBotRunnerRegistrations(m))
	require.Equal(t, []any{appPeer("example-dispatch"), appPeer("example-dispatch-listener")}, frontDoorProxyPeers(t, m))
}

// With mergeBotRunnerImage the component registers one ServiceAccount, which automounts no token,
// and for each architecture a StatefulSet, a Service and a NetworkPolicy, each whole in its
// architecture's golden: one pod on a node of that architecture, its volume from the claim
// template, the operator's file and the URL key mounted read-only from their Secrets, the
// projected token for natsAudience, the environment cmd/merge-bot-runner reads, the API port
// admitted from the app's pods alone and the public port from the archive peer alone. The front
// door's proxy admits both runners beside the app and the listener, since each publishes its
// events to the hub through it.
func TestDispatchMergeBotRunnerMatchesGoldens(t *testing.T) {
	t.Parallel()
	m, err := runDispatch(t, mergeBotRunnerArgs(), true)
	require.NoError(t, err)
	want := []string{serviceAccountType + " " + mergeBotRunnerAccount}
	for _, runner := range mergeBotRunnerArches {
		want = append(want, kubeStatefulSetType+" "+runner.name, serviceType+" "+runner.name, networkPolicyType+" "+runner.name)
	}
	require.ElementsMatch(t, want, mergeBotRunnerRegistrations(m))
	require.Equal(t, map[string]any{
		"apiVersion": "v1", "kind": "ServiceAccount",
		"metadata":                     map[string]any{"name": mergeBotRunnerAccount, "namespace": "dispatch"},
		"automountServiceAccountToken": false,
	}, m.Named(t, serviceAccountType, mergeBotRunnerAccount).Inputs.Mappable())
	for _, runner := range mergeBotRunnerArches {
		t.Run(runner.arch, func(t *testing.T) {
			object := func(typ string) any {
				return normalizedProperty(resource.NewObjectProperty(m.Named(t, typ, runner.name).Inputs))
			}
			got, err := json.MarshalIndent(map[string]any{
				"statefulSet":   object(kubeStatefulSetType),
				"service":       object(serviceType),
				"networkPolicy": object(networkPolicyType),
			}, "", "  ")
			require.NoError(t, err)
			require.Equal(t, readGolden(t, runner.golden), string(got)+"\n")
			// What differs between the two, held here too so a golden rewritten for one
			// architecture cannot hide the other's.
			spec := mergeBotRunnerPod(t, m, runner.name)["spec"].(map[string]any)
			require.Equal(t, map[string]any{"kubernetes.io/arch": runner.node}, spec["nodeSelector"])
			env := mergeBotRunnerEnv(t, m, runner.name)
			require.Equal(t, runner.arch, env["MERGE_BOT_RUNNER_ARCH"])
			require.Equal(t, mergeBotRunnerArgs().MergeBotRunnerPublicURLs[runner.arch], env["MERGE_BOT_RUNNER_PUBLIC_URL"])
		})
	}
	require.Equal(t, []any{
		appPeer("example-dispatch"), appPeer("example-dispatch-listener"),
		appPeer(mergeBotRunnerArches[0].name), appPeer(mergeBotRunnerArches[1].name),
	}, frontDoorProxyPeers(t, m))
}

// Without mergeBotRunnerArm64Image the component registers the x86_64 runner alone: no arm64
// StatefulSet, Service or NetworkPolicy, so no arm64 pod rolls an image whose arm64 build nothing
// proved, and the front door's proxy admits the x86_64 runner alone beside the app and the
// listener. mergeBotRunnerPublicURLs then names x86_64 alone, and an arm64 URL is refused, since
// nothing reads it.
func TestDispatchRunsNoArm64RunnerWithoutItsImage(t *testing.T) {
	t.Parallel()
	args := mergeBotRunnerArgs()
	args.MergeBotRunnerArm64Image = ""
	args.MergeBotRunnerPublicURLs = map[string]string{"x86_64": args.MergeBotRunnerPublicURLs["x86_64"]}
	m, err := runDispatch(t, args, true)
	require.NoError(t, err)
	x86 := mergeBotRunnerArches[0]
	require.Equal(t, "x86_64", x86.arch)
	require.ElementsMatch(t, []string{
		serviceAccountType + " " + mergeBotRunnerAccount,
		kubeStatefulSetType + " " + x86.name, serviceType + " " + x86.name, networkPolicyType + " " + x86.name,
	}, mergeBotRunnerRegistrations(m))
	require.Equal(t, []any{appPeer("example-dispatch"), appPeer("example-dispatch-listener"), appPeer(x86.name)}, frontDoorProxyPeers(t, m))

	withArm64URL := mergeBotRunnerArgs()
	withArm64URL.MergeBotRunnerArm64Image = ""
	_, err = gcp.ResolveDispatch(withArm64URL)
	require.EqualError(t, err, "mergeBotRunnerPublicURLs names arm64, whose runner runs only with mergeBotRunnerArm64Image: set it, or unset that URL")
	requireInputError(t, err, "mergeBotRunnerPublicURLs")
}

// The arm64 runner runs the image mergeBotRunnerArm64Image names, and the x86_64 runner the one
// mergeBotRunnerImage names, each in its own pod.
func TestEachRunnerRunsItsArchitecturesImage(t *testing.T) {
	t.Parallel()
	args := mergeBotRunnerArgs()
	args.MergeBotRunnerArm64Image = "example.invalid/envoy-merge-bot-runner@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	m, err := runDispatch(t, args, true)
	require.NoError(t, err)
	for _, runner := range mergeBotRunnerArches {
		want := map[string]string{"x86_64": args.MergeBotRunnerImage, "arm64": args.MergeBotRunnerArm64Image}[runner.arch]
		require.Equal(t, want, podContainer(t, mergeBotRunnerPod(t, m, runner.name), "merge-bot-runner")["image"], runner.arch)
	}
}

// With natsInCluster the runners dial the hub's in-cluster Service themselves: no proxy, as the
// app and the listener name none in that mode, and the front door's policy admits nobody.
func TestDispatchMergeBotRunnerDialsAnInClusterHubItself(t *testing.T) {
	t.Parallel()
	args := mergeBotRunnerArgs()
	setInClusterNats(args)
	m, err := runDispatch(t, args, true)
	require.NoError(t, err)
	for _, runner := range mergeBotRunnerArches {
		env := mergeBotRunnerEnv(t, m, runner.name)
		require.Equal(t, inClusterNatsURL, env["NATS_URLS"], runner.arch)
		require.NotContains(t, env, "ENVOY_NATS_SOCKS5_PROXY", "%s dials the hub itself", runner.arch)
	}
	require.Empty(t, m.Named(t, networkPolicyType, "example-dispatch-tailnet").Inputs.Mappable()["spec"].(map[string]any)["ingress"])
}

// The three sizes render where they are read: the claim template's request, the container's CPU
// and memory, and the spool's limit at half the volume. Unset excluded tags render no variable,
// which the runner reads as no tag left out.
func TestDispatchMergeBotRunnerSizesRenderWhereTheyAreRead(t *testing.T) {
	t.Parallel()
	args := mergeBotRunnerArgs()
	args.MergeBotRunnerVolumeGiB = pulumi.IntRef(301)
	args.MergeBotRunnerCPU = pulumi.IntRef(8)
	args.MergeBotRunnerMemoryGiB = pulumi.IntRef(32)
	args.MergeBotRunnerExcludeTags = nil
	m, err := runDispatch(t, args, true)
	require.NoError(t, err)
	for _, runner := range mergeBotRunnerArches {
		spec := m.Named(t, kubeStatefulSetType, runner.name).Inputs.Mappable()["spec"].(map[string]any)
		claim := spec["volumeClaimTemplates"].([]any)[0].(map[string]any)["spec"].(map[string]any)
		require.Equal(t, map[string]any{"requests": map[string]any{"storage": "301Gi"}}, claim["resources"], runner.arch)
		container := podContainer(t, mergeBotRunnerPod(t, m, runner.name), "merge-bot-runner")
		require.Equal(t, sizedResources("8", "32Gi", "4Gi"), container["resources"], runner.arch)
		env := mergeBotRunnerEnv(t, m, runner.name)
		require.Equal(t, "150", env["MERGE_BOT_RUNNER_SPOOL_LIMIT_GIB"], runner.arch)
		require.NotContains(t, env, "MERGE_BOT_RUNNER_EXCLUDE_TAGS", runner.arch)
	}
}

// An archive peer of CIDRs, a load balancer's ranges, renders one ipBlock source each on the
// public port, and the API port keeps admitting the app's pods alone.
func TestDispatchMergeBotRunnerArchivePeerTakesCIDRs(t *testing.T) {
	t.Parallel()
	args := mergeBotRunnerArgs()
	args.MergeBotRunnerArchivePeer = &gcp.DispatchMergeBotRunnerArchivePeerArgs{Cidrs: []string{"130.211.0.0/22", "35.191.0.0/16"}}
	m, err := runDispatch(t, args, true)
	require.NoError(t, err)
	for _, runner := range mergeBotRunnerArches {
		require.Equal(t, []any{
			map[string]any{"from": []any{appPeer("example-dispatch")}, "ports": []any{map[string]any{"port": 8790.0}}},
			map[string]any{"from": []any{
				map[string]any{"ipBlock": map[string]any{"cidr": "130.211.0.0/22"}},
				map[string]any{"ipBlock": map[string]any{"cidr": "35.191.0.0/16"}},
			}, "ports": []any{map[string]any{"port": 8791.0}}},
		}, m.Named(t, networkPolicyType, runner.name).Inputs.Mappable()["spec"].(map[string]any)["ingress"], runner.arch)
	}
}

// The runner's inputs are refused before anything registers: any of them without
// mergeBotRunnerImage, an image not pinned by digest, the image without natsAudience or without
// any input the runner cannot start without, and each value the runner, Kubernetes or the
// broker would refuse later. No refusal quotes a public URL, which could carry a credential.
func TestDispatchRefusesMergeBotRunnerInputsItCannotRun(t *testing.T) {
	t.Parallel()
	notImage := []struct {
		input string
		set   func(*gcp.DispatchArgs)
	}{
		{"mergeBotRunnerArm64Image", func(a *gcp.DispatchArgs) { a.MergeBotRunnerArm64Image = dispatchMergeBotRunnerImage }},
		{"mergeBotRunnerRepo", func(a *gcp.DispatchArgs) { a.MergeBotRunnerRepo = "owner-a/repo-a" }},
		{"mergeBotRunnerBazelrcSecret", func(a *gcp.DispatchArgs) { a.MergeBotRunnerBazelrcSecret = "example-runner-bazelrc" }},
		{"mergeBotRunnerURLKeySecret", func(a *gcp.DispatchArgs) { a.MergeBotRunnerURLKeySecret = "example-runner-url-key" }},
		{"mergeBotRunnerPublicURLs", func(a *gcp.DispatchArgs) {
			a.MergeBotRunnerPublicURLs = map[string]string{"x86_64": "https://a.example.com", "arm64": "https://b.example.com"}
		}},
		{"mergeBotRunnerArchivePeer", func(a *gcp.DispatchArgs) {
			a.MergeBotRunnerArchivePeer = &gcp.DispatchMergeBotRunnerArchivePeerArgs{Namespace: "example-edge"}
		}},
		{"mergeBotRunnerProjectToken", func(a *gcp.DispatchArgs) { a.MergeBotRunnerProjectToken = "legion" }},
		{"mergeBotRunnerExcludeTags", func(a *gcp.DispatchArgs) { a.MergeBotRunnerExcludeTags = []string{"external"} }},
		{"mergeBotRunnerVolumeGiB", func(a *gcp.DispatchArgs) { a.MergeBotRunnerVolumeGiB = pulumi.IntRef(200) }},
		{"mergeBotRunnerCPU", func(a *gcp.DispatchArgs) { a.MergeBotRunnerCPU = pulumi.IntRef(16) }},
		{"mergeBotRunnerMemoryGiB", func(a *gcp.DispatchArgs) { a.MergeBotRunnerMemoryGiB = pulumi.IntRef(48) }},
	}
	for _, row := range notImage {
		t.Run(row.input+" without the image", func(t *testing.T) {
			t.Parallel()
			args := dispatchServiceIdentityArgs()
			row.set(args)
			_, err := gcp.ResolveDispatch(args)
			require.EqualError(t, err, row.input+" configures the merge bot's runner, which only mergeBotRunnerImage runs: set mergeBotRunnerImage, or unset "+row.input)
			requireInputError(t, err, row.input)
		})
	}
	peer := func(p gcp.DispatchMergeBotRunnerArchivePeerArgs) func(*gcp.DispatchArgs) {
		return func(a *gcp.DispatchArgs) { a.MergeBotRunnerArchivePeer = &p }
	}
	publicURL := func(arch, url string) func(*gcp.DispatchArgs) {
		return func(a *gcp.DispatchArgs) { a.MergeBotRunnerPublicURLs[arch] = url }
	}
	for _, row := range []struct {
		name, input string
		edit        func(*gcp.DispatchArgs)
		err         []string
	}{
		{"an unpinned image", "mergeBotRunnerImage", func(a *gcp.DispatchArgs) { a.MergeBotRunnerImage = "example.invalid/envoy-merge-bot-runner:latest" },
			[]string{`mergeBotRunnerImage "example.invalid/envoy-merge-bot-runner:latest" must be pinned by digest`}},
		{"an unpinned arm64 image", "mergeBotRunnerArm64Image", func(a *gcp.DispatchArgs) {
			a.MergeBotRunnerArm64Image = "example.invalid/envoy-merge-bot-runner:latest"
		},
			[]string{`mergeBotRunnerArm64Image "example.invalid/envoy-merge-bot-runner:latest" must be pinned by digest`}},
		{"no NATS audience", "natsAudience", func(a *gcp.DispatchArgs) {
			a.NatsAudience = ""
			a.NatsSeedSecret = pulumi.String("projects/example-project/secrets/example-nats-seed")
		}, []string{"natsAudience is required when mergeBotRunnerImage is set", "projected token"}},
		{"no repository", "mergeBotRunnerRepo", func(a *gcp.DispatchArgs) { a.MergeBotRunnerRepo = "" },
			[]string{"mergeBotRunnerRepo is required when mergeBotRunnerImage is set"}},
		{"no operator's file", "mergeBotRunnerBazelrcSecret", func(a *gcp.DispatchArgs) { a.MergeBotRunnerBazelrcSecret = "" },
			[]string{"mergeBotRunnerBazelrcSecret is required when mergeBotRunnerImage is set"}},
		{"no URL key", "mergeBotRunnerURLKeySecret", func(a *gcp.DispatchArgs) { a.MergeBotRunnerURLKeySecret = "" },
			[]string{"mergeBotRunnerURLKeySecret is required when mergeBotRunnerImage is set"}},
		{"no public URLs", "mergeBotRunnerPublicURLs", func(a *gcp.DispatchArgs) { a.MergeBotRunnerPublicURLs = nil },
			[]string{"mergeBotRunnerPublicURLs is required when mergeBotRunnerImage is set"}},
		{"no archive peer", "mergeBotRunnerArchivePeer", func(a *gcp.DispatchArgs) { a.MergeBotRunnerArchivePeer = nil },
			[]string{"mergeBotRunnerArchivePeer is required when mergeBotRunnerImage is set"}},
		{"no project token", "mergeBotRunnerProjectToken", func(a *gcp.DispatchArgs) { a.MergeBotRunnerProjectToken = "" },
			[]string{"mergeBotRunnerProjectToken is required when mergeBotRunnerImage is set"}},
		{"a repository without its owner", "mergeBotRunnerRepo", func(a *gcp.DispatchArgs) { a.MergeBotRunnerRepo = "repo-a" },
			[]string{`mergeBotRunnerRepo "repo-a"`, "owner/name"}},
		{"an operator's file Secret that is no Kubernetes name", "mergeBotRunnerBazelrcSecret", func(a *gcp.DispatchArgs) { a.MergeBotRunnerBazelrcSecret = "Runner_Bazelrc" },
			[]string{`mergeBotRunnerBazelrcSecret "Runner_Bazelrc" must be a DNS subdomain`}},
		{"a URL key Secret that is no Kubernetes name", "mergeBotRunnerURLKeySecret", func(a *gcp.DispatchArgs) { a.MergeBotRunnerURLKeySecret = "url key" },
			[]string{`mergeBotRunnerURLKeySecret "url key" must be a DNS subdomain`}},
		{"no public URL for arm64", "mergeBotRunnerPublicURLs", func(a *gcp.DispatchArgs) { delete(a.MergeBotRunnerPublicURLs, "arm64") },
			[]string{"mergeBotRunnerPublicURLs names no URL for arm64"}},
		{"a public URL for another architecture", "mergeBotRunnerPublicURLs", publicURL("aarch64", "https://c.example.com"),
			[]string{`mergeBotRunnerPublicURLs names "aarch64", which is no runner's architecture: x86_64 or arm64`}},
		{"a public URL over http", "mergeBotRunnerPublicURLs", publicURL("arm64", "http://runner-arm64.example.com"),
			[]string{"mergeBotRunnerPublicURLs[arm64] must be an https URL with a host", "(not echoed)"}},
		{"a public URL with no host", "mergeBotRunnerPublicURLs", publicURL("arm64", "https:///a"),
			[]string{"mergeBotRunnerPublicURLs[arm64] must be an https URL with a host"}},
		{"a public URL with a user and password", "mergeBotRunnerPublicURLs", publicURL("x86_64", "https://user:example-pass@runner.example.com"),
			[]string{"mergeBotRunnerPublicURLs[x86_64]", "no user, password, query or fragment", "(not echoed)"}},
		{"a public URL with a query", "mergeBotRunnerPublicURLs", publicURL("x86_64", "https://runner.example.com?token=example-pass"),
			[]string{"mergeBotRunnerPublicURLs[x86_64]", "no user, password, query or fragment"}},
		{"a public URL with an empty fragment", "mergeBotRunnerPublicURLs", publicURL("x86_64", "https://runner.example.com#"),
			[]string{"mergeBotRunnerPublicURLs[x86_64]", "no user, password, query or fragment"}},
		{"a public URL with a path", "mergeBotRunnerPublicURLs", publicURL("arm64", "https://runners.example.com/arm64"),
			[]string{"mergeBotRunnerPublicURLs[arm64] must have no path", "(not echoed)"}},
		{"a public URL ending in a slash", "mergeBotRunnerPublicURLs", publicURL("arm64", "https://runner-arm64.example.com/"),
			[]string{"mergeBotRunnerPublicURLs[arm64] must have no path"}},
		{"a public URL holding a space", "mergeBotRunnerPublicURLs", publicURL("arm64", "https://runner arm64.example.com"),
			[]string{"mergeBotRunnerPublicURLs[arm64] must be an https URL with a host"}},
		{"one public URL for both", "mergeBotRunnerPublicURLs", publicURL("arm64", "https://runner-x86-64.example.com"),
			[]string{"mergeBotRunnerPublicURLs gives x86_64 and arm64 the same URL"}},
		{"an archive peer naming nothing", "mergeBotRunnerArchivePeer", peer(gcp.DispatchMergeBotRunnerArchivePeerArgs{}),
			[]string{"mergeBotRunnerArchivePeer must set exactly one of namespace and cidrs"}},
		{"an archive peer naming both", "mergeBotRunnerArchivePeer", peer(gcp.DispatchMergeBotRunnerArchivePeerArgs{Namespace: "example-edge", Cidrs: []string{"130.211.0.0/22"}}),
			[]string{"mergeBotRunnerArchivePeer must set exactly one of namespace and cidrs"}},
		{"an archive peer's namespace that is no DNS label", "mergeBotRunnerArchivePeer.namespace", peer(gcp.DispatchMergeBotRunnerArchivePeerArgs{Namespace: "Edge"}),
			[]string{`mergeBotRunnerArchivePeer.namespace "Edge" must be a DNS label`}},
		{"an archive peer's CIDR that is none", "mergeBotRunnerArchivePeer.cidrs", peer(gcp.DispatchMergeBotRunnerArchivePeerArgs{Cidrs: []string{"130.211.0.0/22", "edge"}}),
			[]string{`mergeBotRunnerArchivePeer.cidrs[1] "edge" must be a CIDR`}},
		{"an archive peer's CIDR not written as its network", "mergeBotRunnerArchivePeer.cidrs", peer(gcp.DispatchMergeBotRunnerArchivePeerArgs{Cidrs: []string{"130.211.1.2/22"}}),
			[]string{`mergeBotRunnerArchivePeer.cidrs[0] "130.211.1.2/22" must be written as the network it names, 130.211.0.0/22`}},
		{"an archive peer of every address", "mergeBotRunnerArchivePeer.cidrs", peer(gcp.DispatchMergeBotRunnerArchivePeerArgs{Cidrs: []string{"0.0.0.0/0"}}),
			[]string{`mergeBotRunnerArchivePeer.cidrs[0] "0.0.0.0/0" admits every address`}},
		{"a project token in capitals", "mergeBotRunnerProjectToken", func(a *gcp.DispatchArgs) { a.MergeBotRunnerProjectToken = "Legion" },
			[]string{`mergeBotRunnerProjectToken "Legion" must be a Legion project token: lowercase letters and digits`}},
		{"a project token with a dot", "mergeBotRunnerProjectToken", func(a *gcp.DispatchArgs) { a.MergeBotRunnerProjectToken = "legion.x" },
			[]string{`mergeBotRunnerProjectToken "legion.x" must be a Legion project token`}},
		{"an excluded tag holding a comma", "mergeBotRunnerExcludeTags", func(a *gcp.DispatchArgs) { a.MergeBotRunnerExcludeTags = []string{"external", "a,b"} },
			[]string{`mergeBotRunnerExcludeTags[1] "a,b" must be one Bazel tag`}},
		{"an empty excluded tag", "mergeBotRunnerExcludeTags", func(a *gcp.DispatchArgs) { a.MergeBotRunnerExcludeTags = []string{""} },
			[]string{`mergeBotRunnerExcludeTags[0] "" must be one Bazel tag`}},
		{"an excluded tag holding a space", "mergeBotRunnerExcludeTags", func(a *gcp.DispatchArgs) { a.MergeBotRunnerExcludeTags = []string{"no remote"} },
			[]string{`mergeBotRunnerExcludeTags[0] "no remote" must be one Bazel tag`}},
		{"a volume too small for a spool", "mergeBotRunnerVolumeGiB", func(a *gcp.DispatchArgs) { a.MergeBotRunnerVolumeGiB = pulumi.IntRef(1) },
			[]string{"mergeBotRunnerVolumeGiB 1 must be from 2 to 65536"}},
		{"a volume above a persistent disk's largest", "mergeBotRunnerVolumeGiB", func(a *gcp.DispatchArgs) { a.MergeBotRunnerVolumeGiB = pulumi.IntRef(65537) },
			[]string{"mergeBotRunnerVolumeGiB 65537 must be from 2 to 65536"}},
		{"no CPU", "mergeBotRunnerCPU", func(a *gcp.DispatchArgs) { a.MergeBotRunnerCPU = pulumi.IntRef(0) },
			[]string{"mergeBotRunnerCPU 0 is below 1"}},
		{"no memory", "mergeBotRunnerMemoryGiB", func(a *gcp.DispatchArgs) { a.MergeBotRunnerMemoryGiB = pulumi.IntRef(0) },
			[]string{"mergeBotRunnerMemoryGiB 0 is below 1"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			args := mergeBotRunnerArgs()
			row.edit(args)
			_, err := gcp.ResolveDispatch(args)
			require.Error(t, err)
			for _, want := range row.err {
				require.ErrorContains(t, err, want)
			}
			require.NotContains(t, err.Error(), "example-pass", "a refusal never quotes a public URL")
			requireInputError(t, err, row.input)
		})
	}
	// The runner's own arguments resolve, as the control of every row above.
	_, err := gcp.ResolveDispatch(mergeBotRunnerArgs())
	require.NoError(t, err)
}
