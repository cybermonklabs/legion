package gcp_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"slices"
	"testing"

	"github.com/nats-io/nats-server/v2/conf"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/infra/internal/natschart"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/startgate"
	"github.com/sjawhar/envoy/topology"
)

func TestMain(m *testing.M) {
	code := cmdtest.Main(m)
	if err := natschart.Close(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		if code == 0 {
			code = 1
		}
	}
	os.Exit(code)
}

const (
	kubernetesProviderType = "pulumi:providers:kubernetes"
	chartType              = "kubernetes:helm.sh/v4:Chart"
	networkPolicyType      = "kubernetes:networking.k8s.io/v1:NetworkPolicy"
	podMonitoringType      = "kubernetes:monitoring.googleapis.com/v1:PodMonitoring"
	kubeSecretType         = "kubernetes:core/v1:Secret"
	configMapType          = "kubernetes:core/v1:ConfigMap"
	serviceAccountType     = "kubernetes:core/v1:ServiceAccount"
	serviceType            = "kubernetes:core/v1:Service"
	deploymentType         = "kubernetes:apps/v1:Deployment"

	clusteredHubURN = "urn:pulumi:s::p::" + clusteredHubType + "::example-clustered-hub"
	// clusteredProviderRef starts the reference to the provider the hub builds, which every
	// Kubernetes child names.
	clusteredProviderRef = "urn:pulumi:s::p::" + clusteredHubType + "$" + kubernetesProviderType + "::envoy-nats-kubernetes::"
)

var (
	// clusteredHubBaseTypes are what a hub registers without tailnet or a priority class: itself,
	// its Kubernetes provider, the chart, the hub pods' NetworkPolicy and their PodMonitoring.
	clusteredHubBaseTypes = []string{clusteredHubType, kubernetesProviderType, chartType, networkPolicyType, podMonitoringType}
	// clusteredHubTailnetTypes are what tailnet adds: the tailnet hosts' auth key Secret, serve
	// ConfigMap, ServiceAccount, Deployment and budget.
	clusteredHubTailnetTypes = []string{kubeSecretType, configMapType, serviceAccountType, deploymentType, podDisruptionBudgetType}
	// clusteredHubListenerTypes are what the session listener's own workload adds: its
	// ServiceAccount, Deployment, the Service the tailnet hosts forward to, its NetworkPolicy and
	// its budget.
	clusteredHubListenerTypes = []string{serviceAccountType, deploymentType, serviceType, networkPolicyType, podDisruptionBudgetType}
	// clusteredHubTypes are what clusteredArgs' hub registers: with tailnet, without a priority
	// class. Mocks.Types() holds one entry per registration, so these lists are multisets.
	clusteredHubTypes = slices.Concat(clusteredHubBaseTypes, clusteredHubTailnetTypes, clusteredHubListenerTypes)
)

// runClusteredHub constructs a clustered hub named example-clustered-hub from args under the
// mocks, failing the test on an error.
func runClusteredHub(t *testing.T, args *gcp.ClusteredNatsHubArgs) *pulumitest.Mocks {
	t.Helper()
	m, err := runClustered(t, "example-clustered-hub", args, nil)
	require.NoError(t, err)
	return m
}

// chartValues is the values the hub gives the chart, as the mocks recorded them.
func chartValues(t *testing.T, m *pulumitest.Mocks) map[string]any {
	t.Helper()
	return normalizedProperty(m.One(t, chartType).Inputs["values"]).(map[string]any)
}

// requireClusteredKubernetesChild asserts that r is a child of the hub on the provider the hub
// built, and on no other.
func requireClusteredKubernetesChild(t *testing.T, r pulumitest.Registration) {
	t.Helper()
	require.Equal(t, clusteredHubURN, r.RPC.GetParent(), "%s %s is the hub's child", r.Type, r.Name)
	require.Contains(t, r.RPC.GetProvider(), clusteredProviderRef, "%s %s runs on the hub's provider", r.Type, r.Name)
}

// The hub builds its own Kubernetes provider, the component's child, from kubeconfig, kept
// secret: server-side apply, and mutable ConfigMaps, so a users change updates the chart's
// ConfigMap in place rather than deleting and recreating it under the running pods. Every
// Kubernetes child, the chart and the priority class read among them, runs on that provider.
func TestClusteredNatsHubBuildsItsOwnKubernetesProvider(t *testing.T) {
	t.Parallel()
	args := clusteredArgs()
	args.PriorityClassName = pulumi.StringRef("envoy-critical")
	m := runClusteredHub(t, args)

	provider := m.Named(t, kubernetesProviderType, "envoy-nats-kubernetes")
	require.Equal(t, clusteredHubURN, provider.RPC.GetParent())
	inputs := provider.Inputs.Mappable()
	require.Equal(t, true, inputs["enableServerSideApply"])
	require.Equal(t, true, inputs["enableConfigMapMutable"])
	value, secret := pulumitest.Plain(provider.Inputs["kubeconfig"])
	require.True(t, secret, "the kubeconfig stays secret")
	require.Equal(t, kubeconfig, value.StringValue())

	for _, r := range m.Registrations() {
		switch r.Type {
		case clusteredHubType, kubernetesProviderType:
		case chartType:
			// The chart's children take the kubernetes entry of its providers.
			requireClusteredKubernetesChild(t, r)
			require.Len(t, r.RPC.GetProviders(), 1)
			require.Contains(t, r.RPC.GetProviders()["kubernetes"], clusteredProviderRef)
		case priorityClassType:
			require.Equal(t, clusteredHubURN, r.ReadRPC.GetParent())
			require.Contains(t, r.ReadRPC.GetProvider(), clusteredProviderRef)
		default:
			requireClusteredKubernetesChild(t, r)
		}
	}
	require.ElementsMatch(t, slices.Concat(clusteredHubTypes, []string{priorityClassType}), m.Types())
}

// wantStartGate is the start gate of the hub whose release is release, on clusteredArgs' nats
// image: an init container that runs startgate.Script, the one copy of the gate, under the nats
// image's /bin/sh, with the store directory /data, its pod's name for the server's, its pod's
// release file and the bootstrap release file, at a fixed 50m and 64Mi, request and limit, and
// mounting the pod's claim, release-js, at /data and the two release volumes, each read-only.
func wantStartGate(release string) map[string]any {
	mount := func(name, dir string) map[string]any {
		return map[string]any{"name": name, "mountPath": dir, "readOnly": true}
	}
	return map[string]any{
		"name":  "start-gate",
		"image": natsImage,
		"command": []any{
			"/bin/sh", "-c", startgate.Script, "start-gate",
			"/data", "$(POD_NAME)", "/etc/start-gate/pod/envoy-start-gate-release", "/etc/start-gate/bootstrap/bootstrap-release",
		},
		"env": []any{map[string]any{
			"name": "POD_NAME", "valueFrom": map[string]any{"fieldRef": map[string]any{"fieldPath": "metadata.name"}},
		}},
		"resources": appResources("50m", "64Mi"),
		"volumeMounts": []any{
			mount(release+"-js", "/data"),
			mount("start-gate-pod-release", "/etc/start-gate/pod"),
			mount("start-gate-bootstrap-release", "/etc/start-gate/bootstrap"),
		},
	}
}

// wantStartGateVolumes is the pod template's patch for the hub whose release is release: the start
// gate's two release volumes, each added at the end of the chart's own volumes. The pod's release
// is a downward API file of its envoy-start-gate-release annotation, and the hub's bootstrap
// release the key bootstrap-release of the chart's ConfigMap release-config, optional, so the
// volume mounts while the key is absent.
func wantStartGateVolumes(release string) []any {
	add := func(volume map[string]any) map[string]any {
		return map[string]any{"op": "add", "path": "/spec/volumes/-", "value": volume}
	}
	return []any{
		add(map[string]any{"name": "start-gate-pod-release", "downwardAPI": map[string]any{"items": []any{map[string]any{
			"path": "envoy-start-gate-release", "fieldRef": map[string]any{"fieldPath": "metadata.annotations['envoy-start-gate-release']"},
		}}}}),
		add(map[string]any{"name": "start-gate-bootstrap-release", "configMap": map[string]any{
			"name": release + "-config", "optional": true,
			"items": []any{map[string]any{"key": "bootstrap-release", "path": "bootstrap-release"}},
		}}),
	}
}

// wantChartValues is the chart's values for clusteredArgs, given no storage class, no priority
// class and its session user: three clustered servers that advertise no pod address, JetStream
// on a claim of the volume that holds the topology table's file store at 70% (volumeFor), holding
// at most that store (tableStore), its store_dir the chart's /data, set by the hub, no memory
// store, monitoring on 8222, auth.conf included and held in the chart's ConfigMap, the three
// images by digest, the sizes, nats-server's GOMEMLIMIT at 80% of its 2Gi (⌊1638.4⌋ MiB), its
// startup probe failing only after 360 tries, the client Service with the nats port alone, one
// server per zone, the start gate before nats-server with its two release volumes added after the
// chart's own, the session user's key on the pods, the budget, no nats-box, and the StatefulSet
// applied after the ConfigMap envoy-nats-config in namespace envoy, so a pod a session-user change
// rolls mounts the auth.conf naming the new session user.
func wantChartValues(authConf string) map[string]any {
	ports := map[string]any{}
	for _, port := range []string{"nats", "leafnodes", "websocket", "mqtt", "cluster", "gateway", "monitor", "profiling"} {
		ports[port] = map[string]any{"enabled": port == "nats"}
	}
	store := tableStore(topology.Declared())
	return map[string]any{
		"fullnameOverride": "envoy-nats",
		"natsBox":          map[string]any{"enabled": false},
		"config": map[string]any{
			"cluster": map[string]any{"enabled": true, "replicas": 3.0, "noAdvertise": true},
			"jetstream": map[string]any{
				"enabled":     true,
				"fileStore":   map[string]any{"dir": "/data", "pvc": map[string]any{"size": fmt.Sprintf("%dGi", volumeFor(store))}, "maxSize": fmt.Sprintf("%dGi", store)},
				"memoryStore": map[string]any{"enabled": false},
			},
			"monitor": map[string]any{"enabled": true, "port": 8222.0},
			"merge":   map[string]any{"$include": "auth.conf"},
		},
		"configMap": map[string]any{"merge": map[string]any{"data": map[string]any{"auth.conf": authConf}}},
		"container": map[string]any{
			"image":        map[string]any{"fullImageName": natsImage},
			"resources":    appResources("1", "2Gi"),
			"env":          map[string]any{"GOMEMLIMIT": "1638MiB"},
			"startupProbe": map[string]any{"failureThreshold": 360.0},
		},
		"reloader": map[string]any{
			"image": map[string]any{"fullImageName": reloaderImage},
			"merge": map[string]any{"resources": appResources("50m", "64Mi")},
		},
		"promExporter": map[string]any{
			"enabled":    true,
			"image":      map[string]any{"fullImageName": exporterImage},
			"podMonitor": map[string]any{"enabled": false},
			"merge":      map[string]any{"resources": appResources("50m", "128Mi")},
		},
		"service": map[string]any{"enabled": true, "name": "envoy-nats", "ports": ports},
		"podTemplate": map[string]any{
			"configChecksumAnnotation": false,
			"topologySpreadConstraints": map[string]any{"topology.kubernetes.io/zone": map[string]any{
				"maxSkew": 1.0, "whenUnsatisfiable": "DoNotSchedule", "minDomains": 3.0,
			}},
			"merge": map[string]any{
				"metadata": map[string]any{"annotations": map[string]any{
					"envoy-infra.sjawhar.dev/max-file-store": fmt.Sprintf("%dGi", store),
					"envoy-infra.sjawhar.dev/no-auth-user":   keySessions,
				}},
				"spec": map[string]any{"initContainers": []any{wantStartGate("envoy-nats")}},
			},
			"patch": wantStartGateVolumes("envoy-nats"),
		},
		"podDisruptionBudget": map[string]any{"enabled": true},
		"statefulSet": map[string]any{"merge": map[string]any{"metadata": map[string]any{"annotations": map[string]any{
			"config.kubernetes.io/depends-on": "/namespaces/envoy/ConfigMap/envoy-nats-config",
		}}}},
	}
}

// The chart's values, whole: wantChartValues says what each is for. auth.conf is the resolver's
// rendering, the one TestClusteredNatsHubRendersTheVMHubsAuthorization holds to gcp:NatsHub's.
func TestClusteredNatsHubChartValues(t *testing.T) {
	t.Parallel()
	s, err := gcp.ResolveClusteredNatsHub(clusteredArgs())
	require.NoError(t, err)
	values := chartValues(t, runClusteredHub(t, clusteredArgs()))
	require.Equal(t, wantChartValues(s.AuthConf), values)
	require.NotEmpty(t, s.AuthConf)
}

func TestClusteredNatsHubWebsocketChartValues(t *testing.T) {
	t.Parallel()
	args := calloutClusteredHub()
	err := json.Unmarshal([]byte(`{"websocket":{"hostname":"nats.internal.example","tlsSecretName":"nats-websocket-tls"}}`), args)
	require.NoError(t, err)

	m := runClusteredHub(t, args)
	values := chartValues(t, m)
	config := values["config"].(map[string]any)
	require.Contains(t, config, "websocket", "configured websocket must be rendered")
	ws := config["websocket"].(map[string]any)
	require.Equal(t, true, ws["enabled"])
	require.EqualValues(t, 8080, ws["port"])
	tls := ws["tls"].(map[string]any)
	require.Equal(t, true, tls["enabled"])
	require.Equal(t, "nats-websocket-tls", tls["secretName"])
	merge := ws["merge"].(map[string]any)
	require.Equal(t, "nats.internal.example:443", merge["advertise"])
	require.Equal(t, "2s", merge["handshake_timeout"], "an incomplete TLS or WebSocket handshake must have a deadline")
	require.Equal(t, keySessions, merge["no_auth_user"])
	ports := values["service"].(map[string]any)["ports"].(map[string]any)
	require.Equal(t, true, ports["nats"].(map[string]any)["enabled"])
	require.Equal(t, true, ports["websocket"].(map[string]any)["enabled"])

	require.Equal(t, []any{
		namespaceRule(4222, "envoy", "dispatch"),
		map[string]any{"ports": []any{map[string]any{"port": float64(8080)}}},
		podRule(6222, hubPodLabels),
		namespaceRule(7777, "gmp-system", "gke-gmp-system"),
	}, clusteredPolicyRules(t, m))
}

func TestClusteredNatsHubWebsocketRestrictsStaticUsers(t *testing.T) {
	t.Parallel()
	render := func(args *gcp.ClusteredNatsHubArgs) map[string]map[string]any {
		settings, err := gcp.ResolveClusteredNatsHub(args)
		require.NoError(t, err)
		config, err := conf.Parse(settings.AuthConf)
		require.NoError(t, err)
		users := config["authorization"].(map[string]any)["users"].([]any)
		require.NotEmpty(t, users)
		result := make(map[string]map[string]any, len(users))
		for _, entry := range users {
			user := entry.(map[string]any)
			result[user["nkey"].(string)] = user
		}
		return result
	}
	for _, sessionUser := range []bool{true, false} {
		t.Run(fmt.Sprintf("sessionUser=%t", sessionUser), func(t *testing.T) {
			args := calloutClusteredHub()
			if !sessionUser {
				args.SessionUser = nil
			}
			control := render(args)
			require.Contains(t, control, keyA)
			require.NotContains(t, control[keyA], "allowed_connection_types")
			require.NoError(t, json.Unmarshal([]byte(`{"websocket":{"hostname":"nats.internal.example","tlsSecretName":"nats-websocket-tls"}}`), args))
			enabled := render(args)
			require.Equal(t, len(control), len(enabled))
			for key := range control {
				require.Contains(t, enabled, key)
				require.Contains(t, enabled[key], "allowed_connection_types", "static user %s must exclude WebSocket", key)
				require.Equal(t, []any{"STANDARD"}, enabled[key]["allowed_connection_types"])
			}
		})
	}
}

func TestClusteredNatsHubWebsocketWithoutSessionFallback(t *testing.T) {
	t.Parallel()
	args := calloutClusteredHub()
	args.SessionUser = nil
	require.NoError(t, json.Unmarshal([]byte(`{"websocket":{"hostname":"nats.internal.example","tlsSecretName":"nats-websocket-tls"}}`), args))
	values := chartValues(t, runClusteredHub(t, args))
	ws := values["config"].(map[string]any)["websocket"].(map[string]any)
	require.NotContains(t, ws["merge"].(map[string]any), "no_auth_user")
}

func TestClusteredNatsHubWebsocketRollsOnEndpointChanges(t *testing.T) {
	t.Parallel()
	render := func(host, secret string) map[string]any {
		args := calloutClusteredHub()
		input, err := json.Marshal(map[string]any{"websocket": map[string]string{"hostname": host, "tlsSecretName": secret}})
		require.NoError(t, err)
		require.NoError(t, json.Unmarshal(input, args))
		return chartValues(t, runClusteredHub(t, args))
	}
	annotation := func(values map[string]any) any {
		return podAnnotations(values)["envoy-infra.sjawhar.dev/websocket"]
	}
	digest := func(block any) string {
		encoded, err := json.Marshal(block)
		require.NoError(t, err)
		sum := sha256.Sum256(encoded)
		return hex.EncodeToString(sum[:])
	}
	values := render("nats.internal.example", "nats-websocket-tls")
	first := annotation(values)
	require.NotNil(t, first)
	require.NotEqual(t, first, annotation(render("other.internal.example", "nats-websocket-tls")))
	require.NotEqual(t, first, annotation(render("nats.internal.example", "other-websocket-tls")))

	// The annotation is the digest of the whole rendered block, so a change to one of its
	// constants, such as the handshake timeout, rolls the pods too.
	ws := values["config"].(map[string]any)["websocket"].(map[string]any)
	require.Equal(t, digest(ws), first)
	changed := maps.Clone(ws)
	merge := maps.Clone(ws["merge"].(map[string]any))
	merge["handshake_timeout"] = "3s"
	changed["merge"] = merge
	require.NotEqual(t, digest(ws), digest(changed), "a changed websocket constant must change the annotation")
}

func TestClusteredNatsHubWebsocketRefusesInvalidInputs(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, input, want string
		noCallout         bool
	}{
		{"empty host", `{"hostname":"","tlsSecretName":"nats-tls"}`, "websocket.hostname", false},
		{"IP address", `{"hostname":"192.0.2.1","tlsSecretName":"nats-tls"}`, "websocket.hostname", false},
		{"host with scheme", `{"hostname":"https://nats.internal.example","tlsSecretName":"nats-tls"}`, "websocket.hostname", false},
		{"host with port", `{"hostname":"nats.internal.example:443","tlsSecretName":"nats-tls"}`, "websocket.hostname", false},
		{"empty secret", `{"hostname":"nats.internal.example","tlsSecretName":""}`, "websocket.tlsSecretName", false},
		{"invalid secret", `{"hostname":"nats.internal.example","tlsSecretName":"bad/name"}`, "websocket.tlsSecretName", false},
		{"no callout", `{"hostname":"nats.internal.example","tlsSecretName":"nats-tls"}`, "websocket", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := calloutClusteredHub()
			if row.noCallout {
				args.AuthCallout = nil
			}
			require.NoError(t, json.Unmarshal([]byte(`{"websocket":`+row.input+`}`), args))
			m, err := runClustered(t, "example-clustered-hub", args, nil)
			require.ErrorContains(t, err, row.want)
			require.Empty(t, m.Registrations())
		})
	}
}

func TestClusteredNatsHubWebsocketRefusesSeedsWithoutEcho(t *testing.T) {
	t.Parallel()
	seed, _ := testnats.User(t)
	for _, field := range []string{"hostname", "tlsSecretName"} {
		t.Run(field, func(t *testing.T) {
			args := calloutClusteredHub()
			values := map[string]string{"hostname": "nats.internal.example", "tlsSecretName": "nats-tls"}
			values[field] = seed
			input, err := json.Marshal(map[string]any{"websocket": values})
			require.NoError(t, err)
			require.NoError(t, json.Unmarshal(input, args))
			m, err := runClustered(t, "example-clustered-hub", args, nil)
			require.ErrorContains(t, err, "websocket."+field)
			require.NotContains(t, err.Error(), seed)
			require.Empty(t, m.Registrations())
		})
	}
}

// storageClassName names the claims' class, beside their size, and the sizes follow diskSizeGb,
// maxFileStoreGb, natsCpu and natsMemory, GOMEMLIMIT following natsMemory (⌊0.8 × 4096⌋ MiB);
// unset, the claim names no class (the cluster's default), as TestClusteredNatsHubChartValues
// pins. The explicit store is above the topology table's, which the resolver refuses to go below.
func TestClusteredNatsHubChartValuesFollowTheSizes(t *testing.T) {
	t.Parallel()
	store := tableStore(topology.Declared()) + 8
	disk := volumeFor(store) + 10
	args := clusteredArgs()
	args.StorageClassName = pulumi.StringRef("premium-rwo")
	args.DiskSizeGb = pulumi.IntRef(disk)
	args.MaxFileStoreGb = pulumi.IntRef(store)
	args.NatsCpu = pulumi.StringRef("2")
	args.NatsMemory = pulumi.StringRef("4Gi")
	values := chartValues(t, runClusteredHub(t, args))

	s, err := gcp.ResolveClusteredNatsHub(clusteredArgs())
	require.NoError(t, err)
	want := wantChartValues(s.AuthConf)
	want["config"].(map[string]any)["jetstream"].(map[string]any)["fileStore"] = map[string]any{
		"dir": "/data", "pvc": map[string]any{"size": fmt.Sprintf("%dGi", disk), "storageClassName": "premium-rwo"}, "maxSize": fmt.Sprintf("%dGi", store),
	}
	want["container"].(map[string]any)["resources"] = appResources("2", "4Gi")
	want["container"].(map[string]any)["env"] = map[string]any{"GOMEMLIMIT": "3276MiB"}
	podAnnotations(want)["envoy-infra.sjawhar.dev/max-file-store"] = fmt.Sprintf("%dGi", store)
	require.Equal(t, want, values)
}

// With the measured streamMaxBytes the chart takes the memory it gives
// (TestClusteredNatsHubSizingFollowsStreamMaxBytes): nats-server at 5Gi under a GOMEMLIMIT of 80%
// of it, 4096MiB; an explicit natsMemory of 4.5Gi gives ⌊0.8 × 4608⌋ = 3686MiB. The claim and the
// file store stay the topology table's, as without streamMaxBytes, where
// TestClusteredNatsHubChartValues pins 1638MiB for 2Gi.
func TestClusteredNatsHubChartValuesFollowStreamMaxBytes(t *testing.T) {
	t.Parallel()
	s, err := gcp.ResolveClusteredNatsHub(clusteredArgs())
	require.NoError(t, err)
	for _, row := range []struct {
		name, natsMemory, memory, goMemLimit string
	}{
		{"default natsMemory", "", "5Gi", "4096MiB"},
		{"natsMemory 4.5Gi", "4.5Gi", "4.5Gi", "3686MiB"},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := clusteredArgs()
			args.StreamMaxBytes = pulumi.IntRef(infra546StreamMaxBytes)
			if row.natsMemory != "" {
				args.NatsMemory = pulumi.StringRef(row.natsMemory)
			}
			want := wantChartValues(s.AuthConf)
			want["container"].(map[string]any)["resources"] = appResources("1", row.memory)
			want["container"].(map[string]any)["env"] = map[string]any{"GOMEMLIMIT": row.goMemLimit}
			require.Equal(t, want, chartValues(t, runClusteredHub(t, args)))
		})
	}
}

// priorityClassName reaches the hub's pods through the chart's pod template, beside the start gate,
// and the hub reads the class first, on its own provider, with the chart waiting on the read, so a
// class the cluster lacks fails the preview. Unset, nothing is read and the pods name no class.
func TestClusteredNatsHubReadsAndAppliesThePriorityClass(t *testing.T) {
	t.Parallel()
	defaults := runClusteredHub(t, clusteredArgs())
	require.Zero(t, countRegistrations(defaults, priorityClassType))
	podSpec := func(values map[string]any) map[string]any {
		return values["podTemplate"].(map[string]any)["merge"].(map[string]any)["spec"].(map[string]any)
	}
	require.NotContains(t, podSpec(chartValues(t, defaults)), "priorityClassName")

	args := clusteredArgs()
	args.PriorityClassName = pulumi.StringRef("envoy-critical")
	m := runClusteredHub(t, args)
	read := m.Named(t, priorityClassType, "envoy-nats-priority-class")
	require.Equal(t, "envoy-critical", read.ID)
	require.Nil(t, read.RPC, "the PriorityClass is read, never registered")
	require.Contains(t, m.One(t, chartType).RPC.GetDependencies(),
		"urn:pulumi:s::p::"+clusteredHubType+"$"+priorityClassType+"::envoy-nats-priority-class")

	want := chartValues(t, defaults)
	podSpec(want)["priorityClassName"] = "envoy-critical"
	require.Equal(t, want, chartValues(t, m))
}

// withoutKeys is values with each of paths removed, a path being the keys from the top.
func withoutKeys(values map[string]any, paths ...[]string) map[string]any {
	for _, path := range paths {
		parent := values
		for _, key := range path[:len(path)-1] {
			parent = parent[key].(map[string]any)
		}
		delete(parent, path[len(path)-1])
	}
	return values
}

var (
	authConfPath     = []string{"configMap", "merge", "data", "auth.conf"}
	noAuthUserPath   = []string{"podTemplate", "merge", "metadata", "annotations", "envoy-infra.sjawhar.dev/no-auth-user"}
	maxFileStorePath = []string{"podTemplate", "merge", "metadata", "annotations", "envoy-infra.sjawhar.dev/max-file-store"}
	storeMaxSizePath = []string{"config", "jetstream", "fileStore", "maxSize"}
)

// podAnnotations is the hub pods' annotations in the chart's values.
func podAnnotations(values map[string]any) map[string]any {
	return values["podTemplate"].(map[string]any)["merge"].(map[string]any)["metadata"].(map[string]any)["annotations"].(map[string]any)
}

// A users change that keeps the session user rewrites auth.conf alone, which the reloader applies
// without a restart: every other value, the pod template's among them, stays as it was, so the
// StatefulSet does not roll. Two changes nats-server refuses to reload change the pods' annotations
// too, which rolls them: a session-user change (no_auth_user), and a change of maxFileStoreGb
// (a lower max_file_store, refused, would block every later reload, a users change's included),
// here between two stores the resolver takes, the topology table's and a GiB above it, on one
// volume that holds both. Without a session user the pods carry the store's annotation alone.
func TestClusteredNatsHubRollsThePodsOnlyForASessionUserOrStoreChange(t *testing.T) {
	t.Parallel()
	store := tableStore(topology.Declared())
	before := chartValues(t, runClusteredHub(t, clusteredArgs()))
	require.Equal(t, fmt.Sprintf("%dGi", store), podAnnotations(before)["envoy-infra.sjawhar.dev/max-file-store"])

	_, added := testnats.User(t)
	args := clusteredArgs()
	args.Users = append(args.Users, gcp.NATSUserArgs{Name: "example-host-b", NKey: added, MachineID: pulumi.StringRef("example-host-b")})
	users := chartValues(t, runClusteredHub(t, args))
	require.NotEqual(t, before["configMap"], users["configMap"], "the added user reaches auth.conf")
	require.Contains(t, users["configMap"].(map[string]any)["merge"].(map[string]any)["data"].(map[string]any)["auth.conf"], added)
	require.Equal(t, withoutKeys(chartValues(t, runClusteredHub(t, clusteredArgs())), authConfPath), withoutKeys(users, authConfPath))

	_, session := testnats.User(t)
	args = clusteredArgs()
	args.SessionUser.NKey = session
	changed := chartValues(t, runClusteredHub(t, args))
	require.Equal(t, session, podAnnotations(changed)["envoy-infra.sjawhar.dev/no-auth-user"])
	require.NotEqual(t, before["configMap"], changed["configMap"])
	require.Equal(t, withoutKeys(chartValues(t, runClusteredHub(t, clusteredArgs())), authConfPath, noAuthUserPath),
		withoutKeys(changed, authConfPath, noAuthUserPath))

	shared := volumeFor(store + 1)
	args = clusteredArgs()
	args.DiskSizeGb = pulumi.IntRef(shared)
	tableStored := chartValues(t, runClusteredHub(t, args))
	args = clusteredArgs()
	args.DiskSizeGb, args.MaxFileStoreGb = pulumi.IntRef(shared), pulumi.IntRef(store+1)
	raised := chartValues(t, runClusteredHub(t, args))
	require.Equal(t, fmt.Sprintf("%dGi", store), podAnnotations(tableStored)["envoy-infra.sjawhar.dev/max-file-store"])
	require.Equal(t, fmt.Sprintf("%dGi", store+1), raised["config"].(map[string]any)["jetstream"].(map[string]any)["fileStore"].(map[string]any)["maxSize"])
	require.Equal(t, fmt.Sprintf("%dGi", store+1), podAnnotations(raised)["envoy-infra.sjawhar.dev/max-file-store"], "a changed store rolls the pods")
	require.Equal(t, withoutKeys(tableStored, storeMaxSizePath, maxFileStorePath), withoutKeys(raised, storeMaxSizePath, maxFileStorePath))

	args = clusteredArgs()
	args.SessionUser = nil
	noSession := chartValues(t, runClusteredHub(t, args))
	require.Equal(t, map[string]any{
		"metadata": map[string]any{"annotations": map[string]any{"envoy-infra.sjawhar.dev/max-file-store": fmt.Sprintf("%dGi", store)}},
		"spec":     map[string]any{"initContainers": []any{wantStartGate("envoy-nats")}},
	}, noSession["podTemplate"].(map[string]any)["merge"], "no session user: the store's annotation alone beside the start gate, and no priority class")
	// The store's roll needs the StatefulSet after the ConfigMap as the session user's does, so the
	// order holds without a session user too.
	require.Equal(t, before["statefulSet"], noSession["statefulSet"], "the StatefulSet is applied after the ConfigMap without a session user")
}

// startGateBootstrapRelease is the chart ConfigMap's key bootstrap-release, which every hub pod's
// start gate mounts as the hub's bootstrap release (wantStartGateVolumes), only when it is set. By
// default the ConfigMap holds auth.conf alone, so the gate finds no bootstrap file and holds a
// server whose store holds no data until its own pod's release. Set, the key holds the value as
// given, and nothing else of the values changes, the pod template included, so setting it or
// removing it rolls no pod. Before the input existed the test does not build, and a hub that took
// the input but did not render it fails the set case.
func TestTheBootstrapReleaseIsRenderedOnlyWhenSet(t *testing.T) {
	t.Parallel()
	data := func(values map[string]any) map[string]any {
		return values["configMap"].(map[string]any)["merge"].(map[string]any)["data"].(map[string]any)
	}
	unset := chartValues(t, runClusteredHub(t, clusteredArgs()))
	require.Equal(t, []string{"auth.conf"}, slices.Sorted(maps.Keys(data(unset))), "unset, the ConfigMap holds no bootstrap-release key")

	const release = "bootstrap-2026-12-10T15:04:05Z"
	args := clusteredArgs()
	args.StartGateBootstrapRelease = release
	set := chartValues(t, runClusteredHub(t, args))
	require.Equal(t, release, data(set)["bootstrap-release"], "set, the key holds the release as given")
	require.Equal(t, unset, withoutKeys(set, []string{"configMap", "merge", "data", "bootstrap-release"}),
		"the key is the one value the release changes")
}

// The chart takes one transform, which protects the chart's StatefulSet, so a change that would
// replace it, and stop all three servers at once, fails the preview; it leaves every other child,
// the chart's ConfigMap, Services and budget, as the chart renders it. Chart children are not
// registered under the mocks, so the transform is called directly.
func TestClusteredNatsHubProtectsTheStatefulSetAlone(t *testing.T) {
	t.Parallel()
	m := runClusteredHub(t, clusteredArgs())
	require.Len(t, m.One(t, chartType).RPC.GetTransforms(), 1)

	props := pulumi.Map{"metadata": pulumi.Map{"name": pulumi.String("envoy-nats")}}
	got := gcp.ProtectClusteredHubStatefulSet(context.Background(), &pulumi.ResourceTransformArgs{
		Custom: true, Type: "kubernetes:apps/v1:StatefulSet", Name: "envoy-nats:envoy/envoy-nats", Props: props,
		Opts: pulumi.ResourceOptions{IgnoreChanges: []string{"example"}},
	})
	require.NotNil(t, got)
	require.True(t, got.Opts.Protect)
	require.Equal(t, props, got.Props)
	require.Equal(t, []string{"example"}, got.Opts.IgnoreChanges, "the chart's own options stay")

	for _, typ := range []string{
		configMapType, serviceType, podDisruptionBudgetType, deploymentType,
	} {
		require.Nil(t, gcp.ProtectClusteredHubStatefulSet(context.Background(), &pulumi.ResourceTransformArgs{
			Custom: true, Type: typ, Name: "envoy-nats:envoy/envoy-nats", Props: props,
		}), typ)
	}
}

// clusteredPolicyRules is the hub's NetworkPolicy's ingress rules, failing unless the policy is
// an Ingress policy on the hub pods alone.
func clusteredPolicyRules(t *testing.T, m *pulumitest.Mocks) []any {
	t.Helper()
	r := m.Named(t, networkPolicyType, "envoy-nats")
	spec := r.Inputs.Mappable()["spec"].(map[string]any)
	require.Equal(t, map[string]any{"name": "envoy-nats", "namespace": "envoy"}, r.Inputs.Mappable()["metadata"])
	require.Equal(t, map[string]any{
		"app.kubernetes.io/name": "nats", "app.kubernetes.io/instance": "envoy-nats", "app.kubernetes.io/component": "nats",
	}, spec["podSelector"].(map[string]any)["matchLabels"])
	require.Equal(t, []any{"Ingress"}, spec["policyTypes"])
	return spec["ingress"].([]any)
}

// namespaceRule is an ingress rule admitting each of namespaces to port.
func namespaceRule(port float64, namespaces ...string) map[string]any {
	from := make([]any, len(namespaces))
	for i, namespace := range namespaces {
		from[i] = map[string]any{"namespaceSelector": map[string]any{"matchLabels": map[string]any{"kubernetes.io/metadata.name": namespace}}}
	}
	return map[string]any{"from": from, "ports": []any{map[string]any{"port": port}}}
}

// podRule is an ingress rule admitting the pods of the policy's namespace wearing labels to port.
func podRule(port float64, labels map[string]any) map[string]any {
	return map[string]any{
		"from":  []any{map[string]any{"podSelector": map[string]any{"matchLabels": labels}}},
		"ports": []any{map[string]any{"port": port}},
	}
}

var (
	hubPodLabels     = map[string]any{"app.kubernetes.io/name": "nats", "app.kubernetes.io/instance": "envoy-nats", "app.kubernetes.io/component": "nats"}
	tailnetPodLabels = map[string]any{"app.kubernetes.io/name": "nats-tailnet", "app.kubernetes.io/instance": "envoy-nats", "app.kubernetes.io/component": "tailnet"}
)

// The hub pods admit NATS's client port from each client namespace, from the hub's own tailnet
// hosts, which forward the tailnet's port to it, and from the session listener's own pod, which
// dials the hub as a client of its own; the route port from the hub pods alone, since routes
// carry no credential unless routeAuthorization has reached authorization; the monitoring port
// from the monitor namespaces; and the exporter's port
// from the metrics namespaces, GMP's by default. Nothing else reaches them.
func TestClusteredNatsHubNetworkPolicy(t *testing.T) {
	t.Parallel()
	args := clusteredArgs()
	args.MonitorNamespaces = []string{"monitoring"}
	require.Equal(t, []any{
		namespaceRule(4222, "envoy", "dispatch"),
		podRule(4222, tailnetPodLabels),
		podRule(4222, listenerPodLabels),
		podRule(6222, hubPodLabels),
		namespaceRule(8222, "monitoring"),
		namespaceRule(7777, "gmp-system", "gke-gmp-system"),
	}, clusteredPolicyRules(t, runClusteredHub(t, args)))
}

// With no monitor namespace the policy has no monitoring rule, since a rule with an empty from
// admits every source; without tailnet no pod but the clients' reaches NATS's client port.
func TestClusteredNatsHubNetworkPolicyWithoutMonitorsOrTailnet(t *testing.T) {
	t.Parallel()
	require.Equal(t, []any{
		namespaceRule(4222, "envoy", "dispatch"),
		podRule(4222, tailnetPodLabels),
		podRule(4222, listenerPodLabels),
		podRule(6222, hubPodLabels),
		namespaceRule(7777, "gmp-system", "gke-gmp-system"),
	}, clusteredPolicyRules(t, runClusteredHub(t, clusteredArgs())))

	args := withoutTailnet(clusteredArgs())
	args.MetricsNamespaces = []string{"example-metrics"}
	require.Equal(t, []any{
		namespaceRule(4222, "envoy", "dispatch"),
		podRule(6222, hubPodLabels),
		namespaceRule(7777, "example-metrics"),
	}, clusteredPolicyRules(t, runClusteredHub(t, args)))
}

// Google Managed Prometheus scrapes the exporter of each hub pod: the PodMonitoring selects the
// hub pods by the chart's selector labels, scrapes the exporter's named port every 30 s, and its
// metricRelabeling is exactly three rules, in order: a replace that marks each series of the OSS
// Verify find-index runner's one consumer, ossv-find-builder, with __tmp_kept_consumer, a drop of
// each consumer series without that mark, and a labeldrop of the mark and consumer_desc.
// TestTheHubsScrapeKeepsTheFindIndexConsumersSeriesAlone applies them to
// written series and TestTheHubsScrapeKeepsTheFindIndexConsumersSeriesAloneOnEveryRender to what
// the exporter serves.
func TestClusteredNatsHubPodMonitoring(t *testing.T) {
	t.Parallel()
	m := runClusteredHub(t, clusteredArgs())
	r := m.Named(t, podMonitoringType, "envoy-nats")
	requireClusteredKubernetesChild(t, r)
	require.Equal(t, map[string]any{
		"apiVersion": "monitoring.googleapis.com/v1",
		"kind":       "PodMonitoring",
		"metadata":   map[string]any{"name": "envoy-nats", "namespace": "envoy"},
		"spec": map[string]any{
			"selector": map[string]any{"matchLabels": hubPodLabels},
			"endpoints": []any{map[string]any{
				"port": "prom-metrics", "interval": "30s",
				"metricRelabeling": []any{
					map[string]any{
						"action": "replace", "sourceLabels": []any{"__name__", "consumer_name"},
						"regex":       "nats_consumer_[^;]+;ossv-find-builder",
						"targetLabel": "__tmp_kept_consumer", "replacement": "kept",
					},
					map[string]any{
						"action": "drop", "sourceLabels": []any{"__name__", "__tmp_kept_consumer"}, "regex": "nats_consumer_.+;",
					},
					map[string]any{
						"action": "labeldrop", "regex": "__tmp_kept_consumer|consumer_desc",
					},
				},
			}},
		},
	}, r.Inputs.Mappable())
}
