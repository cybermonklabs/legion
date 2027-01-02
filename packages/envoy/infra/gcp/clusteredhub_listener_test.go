package gcp_test

import (
	"slices"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
)

const clusteredListenerName = "envoy-nats-listener"

var listenerPodLabels = map[string]any{
	"app.kubernetes.io/name":      "nats-listener",
	"app.kubernetes.io/instance":  "envoy-nats",
	"app.kubernetes.io/component": "listener",
}

func clusteredListenerSpec(t *testing.T, m *pulumitest.Mocks) map[string]any {
	t.Helper()
	return m.Named(t, deploymentType, clusteredListenerName).Inputs.Mappable()["spec"].(map[string]any)
}

func clusteredListenerPodSpec(t *testing.T, m *pulumitest.Mocks) map[string]any {
	t.Helper()
	return deploymentPodTemplate(t, m, clusteredListenerName)["spec"].(map[string]any)
}

// With streamsOperatorMade the session listener's pod matches its golden, which differs from the
// committed one by the one ENVOY_STREAMS_OPERATOR_MADE line alone.
func TestClusteredNatsHubListenerPodWithStreamsOperatorMadeMatchesGolden(t *testing.T) {
	t.Parallel()
	const golden = "clustered-hub-listener-pod-with-streams-operator-made.golden"
	args := clusteredArgs()
	args.StreamsOperatorMade = pulumi.BoolRef(true)
	m := runClusteredHub(t, args)
	requirePodGolden(t, m, clusteredListenerName, golden)
	require.Equal(t, []string{`"name": "ENVOY_STREAMS_OPERATOR_MADE",`, `"value": "1"`},
		addedLines(readGolden(t, "clustered-hub-listener-pod.golden"), readGolden(t, golden)))
}

// If this test fails because it is brittle, delete it.
func TestClusteredNatsHubListenerDeployment(t *testing.T) {
	t.Parallel()
	m := runClusteredHub(t, clusteredArgs())
	r := m.Named(t, deploymentType, clusteredListenerName)
	requireClusteredKubernetesChild(t, r)
	require.Equal(t, map[string]any{"name": clusteredListenerName, "namespace": "envoy"}, r.Inputs.Mappable()["metadata"])

	spec := clusteredListenerSpec(t, m)
	require.Equal(t, 1.0, spec["replicas"], "the component keeps one listener; raising the count is the deployment's change")
	require.Equal(t, map[string]any{
		"type": "RollingUpdate", "rollingUpdate": map[string]any{"maxUnavailable": 0.0, "maxSurge": 1.0},
	}, spec["strategy"])
	require.Equal(t, map[string]any{"matchLabels": listenerPodLabels}, spec["selector"])
	require.Equal(t, map[string]any{"labels": listenerPodLabels}, spec["template"].(map[string]any)["metadata"])

	pod := clusteredListenerPodSpec(t, m)
	require.Equal(t, 40.0, pod["terminationGracePeriodSeconds"])
	require.Equal(t, clusteredListenerName, pod["serviceAccountName"])
	require.Equal(t, false, pod["enableServiceLinks"])
	require.NotContains(t, pod, "priorityClassName")
	require.Contains(t, r.RPC.GetDependencies(), clusteredChildURN(serviceAccountType, clusteredListenerName))

	args := clusteredArgs()
	args.PriorityClassName = pulumi.StringRef("envoy-critical")
	m = runClusteredHub(t, args)
	require.Equal(t, "envoy-critical", clusteredListenerPodSpec(t, m)["priorityClassName"])
	require.Subset(t, m.Named(t, deploymentType, clusteredListenerName).RPC.GetDependencies(), []string{
		clusteredChildURN(serviceAccountType, clusteredListenerName),
		clusteredChildURN(priorityClassType, "envoy-nats-priority-class"),
	})
}

// If this test fails because it is brittle, delete it.
func TestClusteredNatsHubListenerServiceAccount(t *testing.T) {
	t.Parallel()
	r := runClusteredHub(t, clusteredArgs()).Named(t, serviceAccountType, clusteredListenerName)
	requireClusteredKubernetesChild(t, r)
	require.Equal(t, map[string]any{
		"apiVersion": "v1", "kind": "ServiceAccount",
		"metadata":                     map[string]any{"name": clusteredListenerName, "namespace": "envoy"},
		"automountServiceAccountToken": false,
	}, r.Inputs.Mappable())
}

// If this test fails because it is brittle, delete it.
func TestClusteredNatsHubListenerService(t *testing.T) {
	t.Parallel()
	r := runClusteredHub(t, clusteredArgs()).Named(t, serviceType, clusteredListenerName)
	requireClusteredKubernetesChild(t, r)
	inputs := r.Inputs.Mappable()
	require.Equal(t, map[string]any{
		"apiVersion": "v1", "kind": "Service",
		"metadata": map[string]any{"name": clusteredListenerName, "namespace": "envoy"},
		"spec": map[string]any{
			"selector": listenerPodLabels,
			"ports":    []any{map[string]any{"port": 9020.0, "targetPort": 9020.0}},
		},
	}, inputs)
}

// If this test fails because it is brittle, delete it.
func TestClusteredNatsHubListenerNetworkPolicy(t *testing.T) {
	t.Parallel()
	r := runClusteredHub(t, clusteredArgs()).Named(t, networkPolicyType, clusteredListenerName)
	requireClusteredKubernetesChild(t, r)
	inputs := r.Inputs.Mappable()
	require.Equal(t, map[string]any{"name": clusteredListenerName, "namespace": "envoy"}, inputs["metadata"])
	spec := inputs["spec"].(map[string]any)
	require.Equal(t, []any{"Ingress"}, spec["policyTypes"])
	require.Equal(t, map[string]any{"matchLabels": listenerPodLabels}, spec["podSelector"])

	rules := spec["ingress"].([]any)
	require.Len(t, rules, 1, "one rule, and no other source reaches the listener")
	require.Equal(t, podRule(9020, tailnetPodLabels), rules[0])
}

var exampleFrontPeer = map[string]any{
	"namespaceSelector": map[string]any{"matchLabels": map[string]any{"kubernetes.io/metadata.name": "envoy-front"}},
	"podSelector":       map[string]any{"matchLabels": map[string]any{"app": "envoy-listener-front"}},
}

func frontRule(peer map[string]any) map[string]any {
	return map[string]any{"from": []any{peer}, "ports": []any{map[string]any{"port": 9020.0}}}
}

func behindFront(l *gcp.ClusteredHubListenerArgs, mode string) *gcp.ClusteredHubListenerArgs {
	l.ClientNamespaces = []string{"legion"}
	l.RoleFront, l.RoleGroup, l.RolePrincipalPrefix = mode, exampleListenerRoleGroup, exampleListenerPrincipalPrefix
	l.RoleFrontNamespace, l.RoleFrontPods = "envoy-front", map[string]string{"app": "envoy-listener-front"}
	return l
}

func clusteredListenerIngress(t *testing.T, args *gcp.ClusteredNatsHubArgs) []any {
	t.Helper()
	rules, _ := runClusteredHub(t, args).Named(t, networkPolicyType, clusteredListenerName).Inputs.Mappable()["spec"].(map[string]any)["ingress"].([]any)
	return rules
}

func TestClusteredNatsHubListenerUnderAnEnforcingRoleFrontAdmitsTheFrontAlone(t *testing.T) {
	t.Parallel()
	placements := map[string]func(*gcp.ClusteredNatsHubArgs) *gcp.ClusteredHubListenerArgs{
		"listener":         ownListener,
		"tailnet.listener": func(a *gcp.ClusteredNatsHubArgs) *gcp.ClusteredHubListenerArgs { return withCredential(listener(a)) },
	}
	for path, place := range placements {
		args := clusteredArgs()
		behindFront(place(args), "enforce")
		rules := clusteredListenerIngress(t, args)
		require.Contains(t, rules, frontRule(exampleFrontPeer), path)
		for _, rule := range rules {
			from, _ := rule.(map[string]any)["from"].([]any)
			require.NotEmpty(t, from, "%s: a rule with no peer admits every source", path)
			for _, peer := range from {
				require.Equal(t, exampleFrontPeer, peer, "%s: every port of the listener's pod serves its API, which no peer but the front may reach", path)
			}
		}
	}
}

func TestClusteredNatsHubListenerAdmitsItsRoleFrontBesideItsDirectPeersUntilEnforce(t *testing.T) {
	t.Parallel()
	direct := []any{podRule(9020, tailnetPodLabels), namespaceRule(9020, "legion")}
	inHubNamespace := map[string]any{
		"namespaceSelector": map[string]any{"matchLabels": map[string]any{"kubernetes.io/metadata.name": "envoy"}},
		"podSelector":       exampleFrontPeer["podSelector"],
	}
	for _, tc := range []struct {
		name string
		edit func(*gcp.ClusteredHubListenerArgs)
		want []any
	}{
		{"off with no pods", func(l *gcp.ClusteredHubListenerArgs) {
			l.RoleFront, l.RoleFrontNamespace, l.RoleFrontPods = "off", "", nil
		}, direct},
		{"unset with pods", func(l *gcp.ClusteredHubListenerArgs) { l.RoleFront = "" }, slices.Concat(direct, []any{frontRule(exampleFrontPeer)})},
		{"off with pods in the hub's namespace", func(l *gcp.ClusteredHubListenerArgs) { l.RoleFront, l.RoleFrontNamespace = "off", "" },
			slices.Concat(direct, []any{frontRule(inHubNamespace)})},
	} {
		args := clusteredArgs()
		tc.edit(behindFront(ownListener(args), "enforce"))
		require.Equal(t, tc.want, clusteredListenerIngress(t, args), tc.name)
	}
}

func TestClusteredNatsHubRefusesARoleFrontWithoutThePodsOfTheFront(t *testing.T) {
	t.Parallel()
	type A = gcp.ClusteredNatsHubArgs
	front := func(a *A) *gcp.ClusteredHubListenerArgs { return behindFront(ownListener(a), "enforce") }
	for _, tc := range []struct {
		name, input, refusal string
		edit                 func(*A)
	}{
		{"enforce with no pods", "listener.roleFrontPods", "listener.roleFrontPods is required when listener.roleFront is enforce", func(a *A) {
			l := front(a)
			l.RoleFrontNamespace, l.RoleFrontPods = "", nil
		}},
		{"enforce among spaces with no pods", "listener.roleFrontPods", "listener.roleFrontPods is required", func(a *A) {
			l := front(a)
			l.RoleFront, l.RoleFrontNamespace, l.RoleFrontPods = " enforce ", "", nil
		}},
		{"a namespace with no pods", "listener.roleFrontNamespace", "listener.roleFrontNamespace needs listener.roleFrontPods", func(a *A) { front(a).RoleFrontPods = nil }},
		{"a namespace that is no DNS label", "listener.roleFrontNamespace", "must be a DNS label", func(a *A) { front(a).RoleFrontNamespace = "Envoy" }},
		{"a label value that is no label", "listener.roleFrontPods", "must be a Kubernetes label", func(a *A) { front(a).RoleFrontPods = map[string]string{"app": "front door"} }},
		{"a label prefix that is no DNS subdomain", "listener.roleFrontPods", "must be a Kubernetes label", func(a *A) {
			front(a).RoleFrontPods = map[string]string{"Example.com/app": "front"}
		}},
		{"pods on a tailnet listener with no client namespace", "tailnet.listener.roleFrontPods", "tailnet.listener.roleFrontPods is given on a tailnet.listener with no clientNamespaces", func(a *A) {
			listener(a).RoleFrontPods = map[string]string{"app": "envoy-listener-front"}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			args := clusteredArgs()
			tc.edit(args)
			_, err := gcp.ResolveClusteredNatsHub(args)
			requireInputError(t, err, tc.input)
			require.ErrorContains(t, err, tc.refusal)
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestClusteredNatsHubListenerBudget(t *testing.T) {
	t.Parallel()
	r := runClusteredHub(t, clusteredArgs()).Named(t, podDisruptionBudgetType, clusteredListenerName)
	requireClusteredKubernetesChild(t, r)
	require.Equal(t, map[string]any{
		"apiVersion": "policy/v1", "kind": "PodDisruptionBudget",
		"metadata": map[string]any{"name": clusteredListenerName, "namespace": "envoy"},
		"spec":     map[string]any{"maxUnavailable": 0.0, "selector": map[string]any{"matchLabels": listenerPodLabels}},
	}, r.Inputs.Mappable())
}

// If this test fails because it is brittle, delete it.
func TestClusteredNatsHubListenerEnvironment(t *testing.T) {
	t.Parallel()
	args := clusteredArgs()
	args.Tailnet.Listener.AllowedHosts = []string{"envoy.example.com"}
	template := deploymentPodTemplate(t, runClusteredHub(t, args), clusteredListenerName)
	listener := podContainer(t, template, "listener")

	env := containerEnv(t, listener)
	require.Equal(t, map[string]any{
		"PORT":                            "9020",
		"ENVOY_MACHINE_ID":                "envoy-hub",
		"ENVOY_LISTEN_HOST":               "0.0.0.0",
		"ENVOY_ALLOWED_HOSTS":             "envoy-hub.example-tailnet.ts.net,envoy.example.com",
		"NATS_URLS":                       "nats://example-nats.envoy.svc.cluster.local:4222",
		"ENVOY_ALLOW_REMOTE_NATS":         "1",
		"NATS_NKEY_SEED_FILE":             "/var/run/secrets/envoy/nats-seed",
		"ENVOY_API_ALLOW_UNAUTHENTICATED": "1",
	}, env)

	require.Equal(t, []any{map[string]any{"name": "nats-seed", "mountPath": "/var/run/secrets/envoy", "readOnly": true}}, listener["volumeMounts"])
	volumes := template["spec"].(map[string]any)["volumes"].([]any)
	var seed any
	for _, v := range volumes {
		if v.(map[string]any)["name"] == "nats-seed" {
			seed = v
		}
	}
	require.Equal(t, map[string]any{"name": "nats-seed", "secret": map[string]any{
		"secretName": "envoy-hub-listener-seed", "defaultMode": float64(0o440), "items": []any{map[string]any{"key": "seed", "path": "nats-seed"}},
	}}, seed)
}

// If this test fails because it is brittle, delete it.
func TestClusteredNatsHubListenerProbes(t *testing.T) {
	t.Parallel()
	template := deploymentPodTemplate(t, runClusteredHub(t, clusteredArgs()), clusteredListenerName)
	listener := podContainer(t, template, "listener")

	blind := []any{"curl", "-sS", "-o", "/dev/null", "--max-time", "8", "http://127.0.0.1:9020/livez"}
	want := map[string]any{
		"startupProbe": map[string]any{
			"exec": map[string]any{"command": blind}, "periodSeconds": 5.0, "timeoutSeconds": 9.0, "failureThreshold": 24.0,
		},
		"livenessProbe": map[string]any{
			"exec": map[string]any{"command": blind}, "periodSeconds": 10.0, "timeoutSeconds": 9.0, "failureThreshold": 6.0,
		},
		"readinessProbe": map[string]any{
			"exec":          map[string]any{"command": []any{"curl", "-fsS", "http://127.0.0.1:9020/healthz"}},
			"periodSeconds": 5.0, "timeoutSeconds": 6.0, "failureThreshold": 2.0,
		},
	}
	read := 0
	for _, name := range []string{"startupProbe", "livenessProbe", "readinessProbe"} {
		probe, ok := listener[name]
		require.True(t, ok, "%s is rendered", name)
		require.NotNil(t, probe, name)
		require.Equal(t, want[name], probe, name)
		read++
	}
	t.Logf("%d probe(s) examined on the listener container", read)
}

// If this test fails because it is brittle, delete it.
func TestClusteredNatsHubListenerStopFitsItsGrace(t *testing.T) {
	t.Parallel()
	template := deploymentPodTemplate(t, runClusteredHub(t, clusteredArgs()), clusteredListenerName)
	grace := template["spec"].(map[string]any)["terminationGracePeriodSeconds"].(float64)
	require.Equal(t, float64(gcp.ClusteredHubListenerGraceSeconds), grace, "the pod renders the grace the package holds its stop within")

	wait := preStopSeconds(t, podContainer(t, template, "listener"))
	require.Equal(t, 5.0, wait, "the endpoint removal's reach")
	require.Equal(t, 28, gcp.ClusteredHubListenerShutdownSeconds)
	require.LessOrEqual(t, wait+float64(gcp.ClusteredHubListenerShutdownSeconds), grace, "the listener's wait and its shutdown")
}

func TestClusteredNatsHubSelectorsSelectNoOtherWorkload(t *testing.T) {
	t.Parallel()
	s, err := gcp.ResolveClusteredNatsHub(clusteredArgs())
	require.NoError(t, err)
	hub := map[string]any{}
	for key, value := range s.PodSelector {
		hub[key] = value
	}
	require.Equal(t, hubPodLabels, hub, "the hub's podSelector output is the selector the policy fences")

	selectors := []struct {
		name   string
		labels map[string]any
	}{
		{"the hub pods", hub},
		{"the tailnet entry's pods", tailnetPodLabels},
		{"the listener's pod", listenerPodLabels},
	}
	pairs := 0
	for i, a := range selectors {
		for j, b := range selectors {
			if i == j {
				continue
			}
			pairs++
			require.NotEmpty(t, a.labels, "%s has a selector", a.name)
			distinct := false
			for key, value := range a.labels {
				if other, ok := b.labels[key]; !ok || other != value {
					distinct = true
				}
			}
			require.True(t, distinct, "%s's selector selects %s", a.name, b.name)
		}
	}
	require.Equal(t, 6, pairs, "the three selectors were compared in both orders")
}

// If this test fails because it is brittle, delete it.
func TestClusteredNatsHubWithoutTailnetRegistersNoListener(t *testing.T) {
	t.Parallel()
	m := runClusteredHub(t, withoutTailnet(clusteredArgs()))
	registrations := m.Registrations()
	require.NotEmpty(t, registrations, "the hub registers its own children")
	for _, r := range registrations {
		require.NotEqual(t, clusteredListenerName, r.Name, "%s %s", r.Type, r.Name)
	}
	require.ElementsMatch(t, clusteredHubBaseTypes, m.Types())
}
