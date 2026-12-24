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
	"time"

	"github.com/nats-io/nats-server/v2/conf"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/infra/internal/natschart"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
	"github.com/sjawhar/envoy/infra/nats"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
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

	clusteredHubURN      = "urn:pulumi:s::p::" + clusteredHubType + "::example-clustered-hub"
	clusteredProviderRef = "urn:pulumi:s::p::" + clusteredHubType + "$" + kubernetesProviderType + "::envoy-nats-kubernetes::"
)

var (
	clusteredHubBaseTypes     = []string{clusteredHubType, kubernetesProviderType, chartType, networkPolicyType, podMonitoringType}
	clusteredHubTailnetTypes  = []string{kubeSecretType, configMapType, serviceAccountType, deploymentType, podDisruptionBudgetType}
	clusteredHubListenerTypes = []string{serviceAccountType, deploymentType, serviceType, networkPolicyType, podDisruptionBudgetType}
	clusteredHubTypes         = slices.Concat(clusteredHubBaseTypes, clusteredHubTailnetTypes, clusteredHubListenerTypes)
)

func runClusteredHub(t *testing.T, args *gcp.ClusteredNatsHubArgs) *pulumitest.Mocks {
	t.Helper()
	m, err := runClustered(t, "example-clustered-hub", args, nil)
	require.NoError(t, err)
	return m
}

func chartValues(t *testing.T, m *pulumitest.Mocks) map[string]any {
	t.Helper()
	return normalizedProperty(m.One(t, chartType).Inputs["values"]).(map[string]any)
}

func requireClusteredKubernetesChild(t *testing.T, r pulumitest.Registration) {
	t.Helper()
	require.Equal(t, clusteredHubURN, r.RPC.GetParent(), "%s %s is the hub's child", r.Type, r.Name)
	require.Contains(t, r.RPC.GetProvider(), clusteredProviderRef, "%s %s runs on the hub's provider", r.Type, r.Name)
}

// If this test fails because it is brittle, delete it.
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
	require.Equal(t, true, inputs["enableSecretMutable"], "the hub's provider updates Secrets in place")
	value, secret := pulumitest.Plain(provider.Inputs["kubeconfig"])
	require.True(t, secret, "the kubeconfig stays secret")
	require.Equal(t, kubeconfig, value.StringValue())

	for _, r := range m.Registrations() {
		switch r.Type {
		case clusteredHubType, kubernetesProviderType:
		case chartType:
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

func wantChartValues(t *testing.T, authConf string) map[string]any {
	t.Helper()
	denyRender, err := core.DenyRenderDigestOf([]byte(authConf))
	require.NoError(t, err)
	ports := map[string]any{}
	for _, port := range []string{"nats", "leafnodes", "websocket", "mqtt", "cluster", "gateway", "monitor", "profiling"} {
		ports[port] = map[string]any{"enabled": port == "nats"}
	}
	return map[string]any{
		"fullnameOverride": "envoy-nats",
		"natsBox":          map[string]any{"enabled": false},
		"config": map[string]any{
			"cluster": map[string]any{"enabled": true, "replicas": 3.0, "noAdvertise": true},
			"jetstream": map[string]any{
				"enabled":     true,
				"fileStore":   map[string]any{"pvc": map[string]any{"size": "10Gi"}, "maxSize": "9Gi"},
				"memoryStore": map[string]any{"enabled": false},
			},
			"monitor": map[string]any{"enabled": true, "port": 8222.0},
			"merge":   map[string]any{"$include": "auth.conf", "write_deadline": "10s", "debug": false, "trace": false},
		},
		"configMap": map[string]any{"merge": map[string]any{"data": map[string]any{"auth.conf": authConf}}},
		"container": map[string]any{
			"image":     map[string]any{"fullImageName": natsImage},
			"resources": appResources("1", "2Gi"),
			"env":       map[string]any{"GOMEMLIMIT": "1638MiB"},
			"livenessProbe": map[string]any{
				"httpGet":       map[string]any{"path": "/healthz?js-enabled-only=true"},
				"periodSeconds": 30.0, "timeoutSeconds": 5.0, "failureThreshold": 3.0,
			},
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
			"configChecksumAnnotation":      false,
			"terminationGracePeriodSeconds": 60.0,
			"topologySpreadConstraints": map[string]any{"topology.kubernetes.io/zone": map[string]any{
				"maxSkew": 1.0, "whenUnsatisfiable": "DoNotSchedule", "minDomains": 3.0,
			}},
			"merge": map[string]any{"metadata": map[string]any{"annotations": map[string]any{
				"envoy-infra.sjawhar.dev/max-file-store": "9Gi",
				"envoy-infra.sjawhar.dev/no-auth-user":   keySessions,
				"envoy-infra.sjawhar.dev/deny-render":    denyRender,
			}}},
		},
		"podDisruptionBudget": map[string]any{"enabled": true},
		"statefulSet": map[string]any{"merge": map[string]any{"metadata": map[string]any{"annotations": map[string]any{
			"config.kubernetes.io/depends-on": "/namespaces/envoy/ConfigMap/envoy-nats-config",
		}}}},
	}
}

// If this test fails because it is brittle, delete it.
func TestClusteredNatsHubChartValues(t *testing.T) {
	t.Parallel()
	s, err := gcp.ResolveClusteredNatsHub(clusteredArgs())
	require.NoError(t, err)
	values := chartValues(t, runClusteredHub(t, clusteredArgs()))
	require.Equal(t, wantChartValues(t, s.AuthConf), values)
	require.NotEmpty(t, s.AuthConf)
}

// The hub renders the settings catch-up's margin M rests on rather than take the chart's defaults:
// the nats container's liveness probe on /healthz?js-enabled-only=true every 30 seconds, with a
// timeout of 5 and a failure threshold of 3, the pods' terminationGracePeriodSeconds of 60,
// nats-server's write_deadline at 10 seconds, and neither debug nor trace logging.
func TestTheHubRendersTheSettingsTheMarginRestsOn(t *testing.T) {
	t.Parallel()
	values := chartValues(t, runClusteredHub(t, clusteredArgs()))
	require.Equal(t, "/healthz?js-enabled-only=true", dig(t, values, "container", "livenessProbe", "httpGet", "path"))
	require.Equal(t, 30.0, dig(t, values, "container", "livenessProbe", "periodSeconds"))
	require.Equal(t, 5.0, dig(t, values, "container", "livenessProbe", "timeoutSeconds"))
	require.Equal(t, 3.0, dig(t, values, "container", "livenessProbe", "failureThreshold"))
	require.Equal(t, 60.0, dig(t, values, "podTemplate", "terminationGracePeriodSeconds"))
	require.Equal(t, "10s", dig(t, values, "config", "merge", "write_deadline"))
	require.Equal(t, false, dig(t, values, "config", "merge", "debug"))
	require.Equal(t, false, dig(t, values, "config", "merge", "trace"))
}

// A hub whose render breaks a term of catch-up's margin is refused before anything registers, as
// a core.InputError naming the setting: a stall term, periodSeconds × failureThreshold +
// timeoutSeconds + terminationGracePeriodSeconds, above 155 seconds, named by a setting above the
// value M was derived from, a write deadline other than 10 seconds, and debug or trace logging.
// The control row's stall term is 155 seconds from other terms, which renders.
func TestAHubWhoseMarginTermsBreakIsRefused(t *testing.T) {
	// Not parallel: gcp.RenderClusteredHubMargin changes the margin terms every hub of the package renders.
	for _, row := range []struct {
		name    string
		edit    func(*gcp.ClusteredHubMargin)
		setting string
	}{
		{"a liveness period of 60", func(m *gcp.ClusteredHubMargin) { m.LivenessPeriodSeconds = 60 }, "container.livenessProbe.periodSeconds"},
		{"a liveness timeout of 6", func(m *gcp.ClusteredHubMargin) { m.LivenessTimeoutSeconds = 6 }, "container.livenessProbe.timeoutSeconds"},
		{"a failure threshold of 4", func(m *gcp.ClusteredHubMargin) { m.LivenessFailureThreshold = 4 }, "container.livenessProbe.failureThreshold"},
		{"a grace period of 120", func(m *gcp.ClusteredHubMargin) { m.TerminationGracePeriodSeconds = 120 }, "podTemplate.terminationGracePeriodSeconds"},
		{"a grace period of 61", func(m *gcp.ClusteredHubMargin) { m.TerminationGracePeriodSeconds = 61 }, "podTemplate.terminationGracePeriodSeconds"},
		{"a write deadline of 30s", func(m *gcp.ClusteredHubMargin) { m.WriteDeadline = 30 * time.Second }, "config.merge.write_deadline"},
		{"a write deadline of 5s", func(m *gcp.ClusteredHubMargin) { m.WriteDeadline = 5 * time.Second }, "config.merge.write_deadline"},
		{"debug logging", func(m *gcp.ClusteredHubMargin) { m.Debug = true }, "config.merge.debug"},
		{"trace logging", func(m *gcp.ClusteredHubMargin) { m.Trace = true }, "config.merge.trace"},
	} {
		t.Run(row.name, func(t *testing.T) {
			gcp.RenderClusteredHubMargin(t, row.edit)
			_, err := gcp.ResolveClusteredNatsHub(clusteredArgs())
			var refused *core.InputError
			require.ErrorAs(t, err, &refused)
			require.Equal(t, row.setting, refused.Input, "%v", err)
			m, err := runClustered(t, "example-clustered-hub", clusteredArgs(), nil)
			require.ErrorContains(t, err, "envoy-infra:gcp:ClusteredNatsHub example-clustered-hub: "+row.setting+" ")
			require.Empty(t, m.Types(), "nothing registered")
		})
	}
	t.Run("control: a stall term of 155 seconds from other terms", func(t *testing.T) {
		gcp.RenderClusteredHubMargin(t, func(m *gcp.ClusteredHubMargin) {
			m.LivenessPeriodSeconds, m.TerminationGracePeriodSeconds = 20, 90
		})
		values := chartValues(t, runClusteredHub(t, clusteredArgs()))
		require.Equal(t, 20.0, dig(t, values, "container", "livenessProbe", "periodSeconds"))
		require.Equal(t, 90.0, dig(t, values, "podTemplate", "terminationGracePeriodSeconds"))
	})
}

// If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
func TestClusteredNatsHubChartValuesFollowTheSizes(t *testing.T) {
	t.Parallel()
	args := clusteredArgs()
	args.StorageClassName = pulumi.StringRef("premium-rwo")
	args.DiskSizeGb = pulumi.IntRef(40)
	args.MaxFileStoreGb = pulumi.IntRef(30)
	args.NatsCpu = pulumi.StringRef("2")
	args.NatsMemory = pulumi.StringRef("4Gi")
	values := chartValues(t, runClusteredHub(t, args))

	s, err := gcp.ResolveClusteredNatsHub(clusteredArgs())
	require.NoError(t, err)
	want := wantChartValues(t, s.AuthConf)
	want["config"].(map[string]any)["jetstream"].(map[string]any)["fileStore"] = map[string]any{
		"pvc": map[string]any{"size": "40Gi", "storageClassName": "premium-rwo"}, "maxSize": "30Gi",
	}
	want["container"].(map[string]any)["resources"] = appResources("2", "4Gi")
	want["container"].(map[string]any)["env"] = map[string]any{"GOMEMLIMIT": "3276MiB"}
	podAnnotations(want)["envoy-infra.sjawhar.dev/max-file-store"] = "30Gi"
	require.Equal(t, want, values)
}

// If this test fails because it is brittle, delete it.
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
			want := wantChartValues(t, s.AuthConf)
			want["config"].(map[string]any)["jetstream"].(map[string]any)["fileStore"] = map[string]any{
				"pvc": map[string]any{"size": "53Gi"}, "maxSize": "47Gi",
			}
			want["container"].(map[string]any)["resources"] = appResources("1", row.memory)
			want["container"].(map[string]any)["env"] = map[string]any{"GOMEMLIMIT": row.goMemLimit}
			podAnnotations(want)["envoy-infra.sjawhar.dev/max-file-store"] = "47Gi"
			require.Equal(t, want, chartValues(t, runClusteredHub(t, args)))
		})
	}
}

func TestClusteredNatsHubReadsAndAppliesThePriorityClass(t *testing.T) {
	t.Parallel()
	defaults := runClusteredHub(t, clusteredArgs())
	require.Zero(t, countRegistrations(defaults, priorityClassType))
	require.NotContains(t, chartValues(t, defaults)["podTemplate"].(map[string]any)["merge"], "spec")

	args := clusteredArgs()
	args.PriorityClassName = pulumi.StringRef("envoy-critical")
	m := runClusteredHub(t, args)
	read := m.Named(t, priorityClassType, "envoy-nats-priority-class")
	require.Equal(t, "envoy-critical", read.ID)
	require.Nil(t, read.RPC, "the PriorityClass is read, never registered")
	require.Contains(t, m.One(t, chartType).RPC.GetDependencies(),
		"urn:pulumi:s::p::"+clusteredHubType+"$"+priorityClassType+"::envoy-nats-priority-class")

	want := chartValues(t, defaults)
	want["podTemplate"].(map[string]any)["merge"].(map[string]any)["spec"] = map[string]any{"priorityClassName": "envoy-critical"}
	require.Equal(t, want, chartValues(t, m))
}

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
	denyRenderPath   = []string{"podTemplate", "merge", "metadata", "annotations", "envoy-infra.sjawhar.dev/deny-render"}
	storeMaxSizePath = []string{"config", "jetstream", "fileStore", "maxSize"}
)

func podAnnotations(values map[string]any) map[string]any {
	return values["podTemplate"].(map[string]any)["merge"].(map[string]any)["metadata"].(map[string]any)["annotations"].(map[string]any)
}

// chartAuthConf is the auth.conf the chart's values put in its ConfigMap.
func chartAuthConf(values map[string]any) string {
	return values["configMap"].(map[string]any)["merge"].(map[string]any)["data"].(map[string]any)["auth.conf"].(string)
}

// If this test fails because it is brittle, delete it.
func TestClusteredNatsHubRollsThePodsOnlyForASessionUserOrStoreChange(t *testing.T) {
	t.Parallel()
	before := chartValues(t, runClusteredHub(t, clusteredArgs()))
	require.Equal(t, "9Gi", podAnnotations(before)["envoy-infra.sjawhar.dev/max-file-store"])
	require.NotEmpty(t, podAnnotations(before)["envoy-infra.sjawhar.dev/deny-render"])

	_, added := testnats.User(t)
	args := clusteredArgs()
	args.Users = append(args.Users, gcp.NATSUserArgs{Name: "example-host-b", NKey: added, MachineID: pulumi.StringRef("example-host-b")})
	denied := chartValues(t, runClusteredHub(t, args))
	require.Contains(t, chartAuthConf(denied), added, "the added user reaches auth.conf")
	require.NotEqual(t, podAnnotations(before)["envoy-infra.sjawhar.dev/deny-render"], podAnnotations(denied)["envoy-infra.sjawhar.dev/deny-render"],
		"a user added with denies rolls the pods")
	require.Equal(t, withoutKeys(chartValues(t, runClusteredHub(t, clusteredArgs())), authConfPath, denyRenderPath),
		withoutKeys(denied, authConfPath, denyRenderPath))

	_, reader := testnats.User(t)
	args = clusteredArgs()
	args.Users = append(args.Users, gcp.NATSUserArgs{Name: "example-reader", NKey: reader, Permissions: &gcp.PermissionsArgs{
		Publish: nats.RulesArgs{Allow: []string{"$JS.API.INFO"}}, Subscribe: nats.RulesArgs{Allow: []string{"_INBOX_reader.>"}},
	}})
	allowOnly := chartValues(t, runClusteredHub(t, args))
	require.Contains(t, chartAuthConf(allowOnly), reader, "the added user reaches auth.conf")
	require.Equal(t, withoutKeys(chartValues(t, runClusteredHub(t, clusteredArgs())), authConfPath), withoutKeys(allowOnly, authConfPath),
		"a user added with no deny changes auth.conf alone")

	_, session := testnats.User(t)
	args = clusteredArgs()
	args.SessionUser.NKey = session
	changed := chartValues(t, runClusteredHub(t, args))
	require.Equal(t, session, podAnnotations(changed)["envoy-infra.sjawhar.dev/no-auth-user"])
	require.NotEqual(t, before["configMap"], changed["configMap"])
	require.Equal(t, withoutKeys(chartValues(t, runClusteredHub(t, clusteredArgs())), authConfPath, noAuthUserPath),
		withoutKeys(changed, authConfPath, noAuthUserPath))

	args = clusteredArgs()
	args.MaxFileStoreGb = pulumi.IntRef(8)
	lowered := chartValues(t, runClusteredHub(t, args))
	require.Equal(t, "8Gi", lowered["config"].(map[string]any)["jetstream"].(map[string]any)["fileStore"].(map[string]any)["maxSize"])
	require.Equal(t, "8Gi", podAnnotations(lowered)["envoy-infra.sjawhar.dev/max-file-store"], "a lower store rolls the pods")
	require.Equal(t, withoutKeys(chartValues(t, runClusteredHub(t, clusteredArgs())), storeMaxSizePath, maxFileStorePath),
		withoutKeys(lowered, storeMaxSizePath, maxFileStorePath))

	args = clusteredArgs()
	args.SessionUser = nil
	noSession := chartValues(t, runClusteredHub(t, args))
	denyRender, err := core.DenyRenderDigestOf([]byte(chartAuthConf(noSession)))
	require.NoError(t, err)
	require.Equal(t, map[string]any{"metadata": map[string]any{"annotations": map[string]any{
		"envoy-infra.sjawhar.dev/max-file-store": "9Gi",
		"envoy-infra.sjawhar.dev/deny-render":    denyRender,
	}}}, noSession["podTemplate"].(map[string]any)["merge"], "no session user: the store's annotation and the deny digest, and no priority class")
	require.Equal(t, before["statefulSet"], noSession["statefulSet"], "the StatefulSet is applied after the ConfigMap without a session user")
}

func TestClusteredNatsHubStaticPublishDenyChangesAuthConfAndRollsThePods(t *testing.T) {
	t.Parallel()
	const deny = "notifications.envoy.deliver.registered.*"
	args := clusteredArgs()
	service := authServiceUser()
	args.Users = append(args.Users, service)
	args.Users[1].Permissions.Publish.Deny = append(core.RequiredDenySubjects(), "fixture.already-denied")
	args.AuthCallout = authCallout()
	args.Websocket = &gcp.ClusteredHubWebsocketArgs{Hostname: "nats.internal.example", TLSSecretName: "nats-websocket-tls"}
	before := chartValues(t, runClusteredHub(t, args))
	args.StaticPublishDeny = []string{deny, deny}
	after := chartValues(t, runClusteredHub(t, args))

	parse := func(values map[string]any) map[string]any {
		t.Helper()
		raw := values["configMap"].(map[string]any)["merge"].(map[string]any)["data"].(map[string]any)["auth.conf"].(string)
		config, err := conf.Parse(raw)
		require.NoError(t, err)
		return config
	}
	want := parse(before)
	users := want["authorization"].(map[string]any)["users"].([]any)
	var keys []string
	for _, entry := range users {
		user := entry.(map[string]any)
		keys = append(keys, user["nkey"].(string))
		require.Equal(t, []any{"STANDARD"}, user["allowed_connection_types"])
		publish := user["permissions"].(map[string]any)["publish"].(map[string]any)
		denies, _ := publish["deny"].([]any)
		require.NotContains(t, denies, deny)
		publish["deny"] = append(denies, deny)
	}
	require.ElementsMatch(t, []string{keyA, keyB, keyC, keyD, service.NKey, keyListener, keySessions}, keys)
	require.Equal(t, want, parse(after), "auth.conf must change only by adding one publish deny per static user")
	require.NotEqual(t, podAnnotations(before)[core.DenyRenderAnnotation], podAnnotations(after)[core.DenyRenderAnnotation],
		"a static publish deny changes the deny digest, which rolls the pods")
	require.Equal(t, withoutKeys(before, authConfPath, denyRenderPath), withoutKeys(after, authConfPath, denyRenderPath))
}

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

func namespaceRule(port float64, namespaces ...string) map[string]any {
	from := make([]any, len(namespaces))
	for i, namespace := range namespaces {
		from[i] = map[string]any{"namespaceSelector": map[string]any{"matchLabels": map[string]any{"kubernetes.io/metadata.name": namespace}}}
	}
	return map[string]any{"from": from, "ports": []any{map[string]any{"port": port}}}
}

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

// If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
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

// The hub registers its chart only from values the JetStream domain rule passes
// (core.ChartJetStreamDomainRefusal), checked on the values it passes to the chart: the ordinary
// values register, and values that set a domain by a merge into the jetstream block or into the
// whole configuration, a patch that sets one, and a value still unknown before the chart renders
// it are each refused with no chart registered, naming the path, the domain where the rule reads
// one, and for the unknown value its Go type, the one fact the rule has of it.
func TestTheRendersCheckRefusesAJetStreamDomain(t *testing.T) {
	t.Parallel()
	config := func(values pulumi.Map) pulumi.Map { return values["config"].(pulumi.Map) }
	jetstream := func(values pulumi.Map) pulumi.Map { return config(values)["jetstream"].(pulumi.Map) }
	for _, row := range []struct {
		name    string
		edit    func(pulumi.Map)
		refusal []string
	}{
		{"ordinary", func(pulumi.Map) {}, nil},
		{"jetstream-merge-domain", func(values pulumi.Map) {
			jetstream(values)["merge"] = pulumi.Map{"domain": pulumi.String("hub")}
		}, []string{"config.jetstream.merge.domain", `"hub"`}},
		{"whole-config-domain-merge", func(values pulumi.Map) {
			config(values)["merge"] = pulumi.Map{"$include": pulumi.String("auth.conf"), "jetstream": pulumi.Map{"domain": pulumi.String("hub")}}
		}, []string{"config.merge.jetstream.domain", `"hub"`}},
		{"domain-patch", func(values pulumi.Map) {
			jetstream(values)["patch"] = pulumi.Array{pulumi.Map{"op": pulumi.String("add"), "path": pulumi.String("/domain"), "value": pulumi.String("hub")}}
		}, []string{"config.jetstream.patch"}},
		{"opaque-merge", func(values pulumi.Map) {
			config(values)["merge"] = pulumi.Map{"$include": pulumi.String("auth.conf").ToStringOutput()}
		}, []string{"config.merge.$include", "pulumi.StringOutput"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			m := newMocks()
			err := m.Run(func(ctx *pulumi.Context) error {
				return gcp.RegisterClusteredHubChart(ctx, clusteredArgs(), row.edit)
			})
			if row.refusal == nil {
				require.NoError(t, err)
				require.Equal(t, 1, countRegistrations(m, chartType), "the ordinary values register the chart")
				return
			}
			require.Error(t, err)
			for _, part := range row.refusal {
				require.ErrorContains(t, err, part)
			}
			require.Zero(t, countRegistrations(m, chartType), "a refused chart registers nothing")
		})
	}
}
