package gcp_test

import (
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
	require.Equal(t, 1.0, spec["replicas"], "one listener: a second copy would wait the first's durable out for ever")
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

// If this test fails because it is brittle, delete it.
func TestClusteredNatsHubListenerBudget(t *testing.T) {
	t.Parallel()
	r := runClusteredHub(t, clusteredArgs()).Named(t, podDisruptionBudgetType, clusteredListenerName)
	requireClusteredKubernetesChild(t, r)
	require.Equal(t, map[string]any{
		"apiVersion": "policy/v1", "kind": "PodDisruptionBudget",
		"metadata": map[string]any{"name": clusteredListenerName, "namespace": "envoy"},
		"spec":     map[string]any{"maxUnavailable": 1.0, "selector": map[string]any{"matchLabels": listenerPodLabels}},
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
	served := []any{"/bin/sh", "-c", "curl -fsS --max-time 5 http://127.0.0.1:9020/metrics | grep -q '^envoy_active_interests '"}
	want := map[string]any{
		"startupProbe": map[string]any{
			"exec": map[string]any{"command": served}, "periodSeconds": 10.0, "timeoutSeconds": 6.0, "failureThreshold": 60.0,
		},
		"livenessProbe": map[string]any{
			"exec": map[string]any{"command": blind}, "periodSeconds": 10.0, "timeoutSeconds": 9.0, "failureThreshold": 6.0,
		},
		"readinessProbe": map[string]any{
			"exec": map[string]any{"command": blind}, "periodSeconds": 10.0, "timeoutSeconds": 9.0, "failureThreshold": 3.0,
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
	require.Less(t, grace, listenerDurableBindDeadlineSeconds, "the grace stays under the deadline a starting listener waits the durable out for")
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
