package gcp_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/infra/gcp"
	"github.com/cybermonklabs/legion/packages/envoy/infra/internal/pulumitest"
)

func clusteredRender(t *testing.T, m *pulumitest.Mocks) string {
	t.Helper()
	var lines []string
	for _, r := range m.Registrations() {
		if r.RPC == nil {
			lines = append(lines, fmt.Sprintf("read %s %s id=%s", r.Type, r.Name, r.ID))
			continue
		}
		deps := slices.Clone(r.RPC.GetDependencies())
		slices.Sort(deps)
		propertyDeps := map[string][]string{}
		for input, urns := range r.RPC.GetPropertyDependencies() {
			sorted := slices.Clone(urns.GetUrns())
			slices.Sort(sorted)
			propertyDeps[input] = sorted
		}
		inputs, err := json.Marshal(r.RPC.GetObject().AsMap())
		require.NoError(t, err)
		propertyDepsJSON, err := json.Marshal(propertyDeps)
		require.NoError(t, err)
		lines = append(lines, fmt.Sprintf("%s %s parent=%s provider=%s deps=%v propertyDeps=%s inputs=%s",
			r.Type, r.Name, r.RPC.GetParent(), r.RPC.GetProvider(), deps, propertyDepsJSON, inputs))
	}
	require.NotEmpty(t, lines, "the hub registered its children")
	slices.Sort(lines)
	return strings.Join(lines, "\n")
}

func listenerCredentialProblem(env map[string]any, accounts string) string {
	for _, want := range [][2]string{
		{"ENVOY_OIDC_ISSUER", clusteredListenerIssuer},
		{"ENVOY_OIDC_AUDIENCE", clusteredListenerAudience},
		{"ENVOY_OIDC_ACCOUNTS", accounts},
	} {
		if env[want[0]] != want[1] {
			return fmt.Sprintf("%s is %v, want %q", want[0], env[want[0]], want[1])
		}
	}
	for _, name := range []string{"ENVOY_API_ALLOW_UNAUTHENTICATED", "ENVOY_ALLOWED_HOSTS", "ENVOY_API_TOKEN"} {
		if value, ok := env[name]; ok {
			return fmt.Sprintf("%s is rendered as %v", name, value)
		}
	}
	return ""
}

func withoutListenerDeployment(render string) (string, int) {
	var kept []string
	removed := 0
	for _, line := range strings.Split(render, "\n") {
		if strings.HasPrefix(line, "kubernetes:apps/v1:Deployment "+clusteredListenerName+" ") {
			removed++
			continue
		}
		kept = append(kept, line)
	}
	return strings.Join(kept, "\n"), removed
}

// If this test fails because it is brittle, delete it.
func TestClusteredNatsHubListenerOutsideTheTailnetEntryRequiresACredential(t *testing.T) {
	t.Parallel()
	insideHub := runClusteredHub(t, clusteredArgs())
	args := clusteredArgs()
	ownListener(args)
	require.Nil(t, args.Tailnet.Listener, "the listener is declared outside the tailnet entry alone")
	outsideHub := runClusteredHub(t, args)

	inside, insideRemoved := withoutListenerDeployment(clusteredRender(t, insideHub))
	outside, outsideRemoved := withoutListenerDeployment(clusteredRender(t, outsideHub))
	require.Equal(t, 1, insideRemoved)
	require.Equal(t, 1, outsideRemoved)
	require.Equal(t, inside, outside, "only the listener's Deployment differs")

	insideEnv := containerEnv(t, podContainer(t, deploymentPodTemplate(t, insideHub, clusteredListenerName), "listener"))
	outsideEnv := containerEnv(t, podContainer(t, deploymentPodTemplate(t, outsideHub, clusteredListenerName), "listener"))
	require.Empty(t, listenerCredentialProblem(outsideEnv, clusteredListenerAccount))
	require.Equal(t, "1", insideEnv["ENVOY_API_ALLOW_UNAUTHENTICATED"], "tailnet.listener keeps serving the tailnet hosts with no credential")
	require.Equal(t, "envoy-hub.example-tailnet.ts.net", insideEnv["ENVOY_ALLOWED_HOSTS"])
	for _, name := range []string{"ENVOY_OIDC_ISSUER", "ENVOY_OIDC_AUDIENCE", "ENVOY_OIDC_ACCOUNTS"} {
		require.NotContains(t, insideEnv, name)
	}
	shared := func(env map[string]any, drop ...string) map[string]any {
		kept := maps.Clone(env)
		for _, name := range drop {
			delete(kept, name)
		}
		return kept
	}
	require.Equal(t, shared(insideEnv, "ENVOY_API_ALLOW_UNAUTHENTICATED", "ENVOY_ALLOWED_HOSTS"),
		shared(outsideEnv, "ENVOY_OIDC_ISSUER", "ENVOY_OIDC_AUDIENCE", "ENVOY_OIDC_ACCOUNTS"))

	forced := maps.Clone(outsideEnv)
	forced["ENVOY_API_ALLOW_UNAUTHENTICATED"] = "1"
	require.Equal(t, "ENVOY_API_ALLOW_UNAUTHENTICATED is rendered as 1", listenerCredentialProblem(forced, clusteredListenerAccount))
	require.Contains(t, listenerCredentialProblem(shared(outsideEnv, "ENVOY_OIDC_ACCOUNTS"), clusteredListenerAccount), "ENVOY_OIDC_ACCOUNTS is <nil>")
}

// If this test fails because it is brittle, delete it.
func TestClusteredNatsHubRunsItsOwnListenerWithoutTailnet(t *testing.T) {
	t.Parallel()
	args := clusteredArgs()
	standaloneListener(args).ClientNamespaces = []string{"legion", "agents"}
	args.Listener.OidcAccounts = []string{clusteredListenerAccount, "system:serviceaccount:agents:envoy-client"}
	var tailnetNatsURL, tailnetEnvoyURL any
	m, err := runClustered(t, "example-clustered-hub", args, func(h *gcp.ClusteredNatsHub) {
		tailnetNatsURL, tailnetEnvoyURL = awaitAny(t, h.TailnetNatsUrl), awaitAny(t, h.TailnetEnvoyUrl)
	})
	require.NoError(t, err)
	require.ElementsMatch(t, slices.Concat(clusteredHubBaseTypes, clusteredHubListenerTypes), m.Types())
	require.Equal(t, (*string)(nil), tailnetNatsURL)
	require.Equal(t, (*string)(nil), tailnetEnvoyURL)

	rules := m.Named(t, networkPolicyType, clusteredListenerName).Inputs.Mappable()["spec"].(map[string]any)["ingress"].([]any)
	require.Equal(t, []any{namespaceRule(9020, "legion", "agents")}, rules, "the client namespaces alone reach the listener")

	env := containerEnv(t, podContainer(t, deploymentPodTemplate(t, m, clusteredListenerName), "listener"))
	require.Equal(t, "envoy-hub", env["ENVOY_MACHINE_ID"])
	require.Equal(t, "nats://example-nats.envoy.svc.cluster.local:4222", env["NATS_URLS"])
	require.Empty(t, listenerCredentialProblem(env, clusteredListenerAccount+",system:serviceaccount:agents:envoy-client"))

	hubRules := m.Named(t, networkPolicyType, "envoy-nats").Inputs.Mappable()["spec"].(map[string]any)["ingress"].([]any)
	require.Contains(t, hubRules, podRule(4222, listenerPodLabels), "the listener reaches NATS")
	require.NotContains(t, hubRules, podRule(4222, tailnetPodLabels), "no tailnet host exists to admit")

	s, err := gcp.ResolveClusteredNatsHub(args)
	require.NoError(t, err)
	require.Contains(t, s.AuthConf, keyListener, "the hub renders the listener's user")
	require.Nil(t, s.Tailnet)
}

// If this test fails because it is brittle, delete it.
func TestClusteredNatsHubTailnetListenerWithClientNamespacesRequiresACredential(t *testing.T) {
	t.Parallel()
	args := clusteredArgs()
	withCredential(listener(args)).ClientNamespaces = []string{"legion"}
	m := runClusteredHub(t, args)

	rules := m.Named(t, networkPolicyType, clusteredListenerName).Inputs.Mappable()["spec"].(map[string]any)["ingress"].([]any)
	require.Equal(t, []any{podRule(9020, tailnetPodLabels), namespaceRule(9020, "legion")}, rules)
	env := containerEnv(t, podContainer(t, deploymentPodTemplate(t, m, clusteredListenerName), "listener"))
	require.Empty(t, listenerCredentialProblem(env, clusteredListenerAccount))
}

func TestClusteredNatsHubListenerTokenCheckFollowsWhereItIsDeclared(t *testing.T) {
	t.Parallel()
	type resolved struct {
		env              []string
		issuer, audience string
		accounts         []string
	}
	resolve := func(args *gcp.ClusteredNatsHubArgs, path string) (resolved, error) {
		env, issuer, audience, accounts, err := gcp.ClusteredHubListenerNamed(args, path)
		return resolved{env, issuer, audience, accounts}, err
	}
	for _, row := range []struct {
		name   string
		args   func() *gcp.ClusteredNatsHubArgs
		path   string
		checks bool
	}{
		{"tailnet.listener with no clientNamespaces", clusteredArgs, "tailnet.listener", false},
		{"tailnet.listener with clientNamespaces", func() *gcp.ClusteredNatsHubArgs {
			args := clusteredArgs()
			withCredential(listener(args)).ClientNamespaces = []string{"legion"}
			return args
		}, "tailnet.listener", true},
		{"the hub's own listener", func() *gcp.ClusteredNatsHubArgs {
			args := clusteredArgs()
			ownListener(args)
			return args
		}, "listener", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			want, err := resolve(row.args(), row.path)
			require.NoError(t, err)
			require.Equal(t, row.checks, want.issuer != "", "%+v", want)
			for _, other := range []string{"listener", "tailnet.listener", "example.renamed"} {
				got, err := resolve(row.args(), other)
				require.NoError(t, err, "named %q", other)
				require.Equal(t, want, got, "named %q", other)
			}
		})
	}
}

func TestClusteredNatsHubTakesNatsReplicasBesideItsOwnListener(t *testing.T) {
	t.Parallel()
	args := clusteredArgs()
	standaloneListener(args)
	args.NatsReplicas = pulumi.IntRef(3)
	s, err := gcp.ResolveClusteredNatsHub(args)
	require.NoError(t, err)
	require.Contains(t, s.Listener.Env, "ENVOY_NATS_REPLICAS=3")
}

// streamsOperatorMade is the session listener's too: true renders ENVOY_STREAMS_OPERATOR_MADE=1 last
// in its environment, so its start beside the auth service reads its streams and makes none, and
// false or unset renders nothing, the environment it always had, on the tailnet listener and on the
// hub's own alike.
func TestClusteredNatsHubRendersStreamsOperatorMadeOnItsListener(t *testing.T) {
	t.Parallel()
	const made = "ENVOY_STREAMS_OPERATOR_MADE=1"
	for _, row := range []struct {
		name string
		args func() *gcp.ClusteredNatsHubArgs
	}{
		{"the tailnet listener", clusteredArgs},
		{"the hub's own listener", func() *gcp.ClusteredNatsHubArgs {
			args := clusteredArgs()
			standaloneListener(args)
			return args
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			unset, err := gcp.ResolveClusteredNatsHub(row.args())
			require.NoError(t, err)
			require.NotContains(t, unset.Listener.Env, made)
			off := row.args()
			off.StreamsOperatorMade = pulumi.BoolRef(false)
			resolved, err := gcp.ResolveClusteredNatsHub(off)
			require.NoError(t, err)
			require.Equal(t, unset.Listener.Env, resolved.Listener.Env, "streamsOperatorMade false changed the listener's environment")
			on := row.args()
			on.StreamsOperatorMade = pulumi.BoolRef(true)
			resolved, err = gcp.ResolveClusteredNatsHub(on)
			require.NoError(t, err)
			require.Equal(t, append(slices.Clone(unset.Listener.Env), made), resolved.Listener.Env)
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestConstructClusteredHubWithItsOwnListener(t *testing.T) {
	t.Parallel()
	inputs := clusteredPlainInputs()
	delete(inputs, "tailnet")
	inputs["kubeconfig"] = property.New(kubeconfig).WithSecret(true)
	inputs["listener"] = property.New(property.NewMap(map[string]property.Value{
		"image":            property.New(listenerImage),
		"machineId":        property.New("envoy-hub"),
		"nkey":             property.New(keyListener),
		"seedSecretName":   property.New("envoy-hub-listener-seed"),
		"seedSecretKey":    property.New("seed"),
		"clientNamespaces": stringArray("legion"),
		"oidcIssuer":       property.New(clusteredListenerIssuer),
		"oidcAudience":     property.New(clusteredListenerAudience),
		"oidcAccounts":     stringArray(clusteredListenerAccount),
	}))
	m, resp, err := constructClustered(t, inputs, false)
	require.NoError(t, err)
	requireClusteredOutputs(t, resp, false)
	env := containerEnv(t, podContainer(t, deploymentPodTemplate(t, m, clusteredListenerName), "listener"))
	require.Empty(t, listenerCredentialProblem(env, clusteredListenerAccount))
	for _, r := range m.Registrations() {
		require.NotContains(t, r.Name, "tailnet", "%s %s", r.Type, r.Name)
	}
}
