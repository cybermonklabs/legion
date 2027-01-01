package gcp_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"maps"
	"math/big"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/conf"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
	"github.com/cybermonklabs/legion/packages/envoy/infra/gcp"
	"github.com/cybermonklabs/legion/packages/envoy/infra/internal/kubeclient"
	"github.com/cybermonklabs/legion/packages/envoy/infra/internal/natschart"
	"github.com/cybermonklabs/legion/packages/envoy/infra/internal/pulumitest"
	"github.com/cybermonklabs/legion/packages/envoy/infra/nats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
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

const (
	exampleGkeEndpoint  = "203.0.113.10"
	exampleGkeName      = "example-cluster"
	tokenKubeconfig     = "apiVersion: v1\nkind: Config\nclusters:\n- name: fixture\n  cluster:\n    server: https://example.invalid\ncontexts:\n- name: fixture\n  context:\n    cluster: fixture\n    user: fixture\ncurrent-context: fixture\nusers:\n- name: fixture\n  user:\n    token: explicit-kube-token\n"
	clientKeyKubeconfig = "apiVersion: v1\nkind: Config\nclusters:\n- name: fixture\n  cluster:\n    server: https://example.invalid\ncontexts:\n- name: fixture\n  context:\n    cluster: fixture\n    user: fixture\ncurrent-context: fixture\nusers:\n- name: fixture\n  user:\n    client-certificate-data: ZXhhbXBsZS1jZXJ0aWZpY2F0ZQ==\n    client-key-data: ZXhhbXBsZS1jbGllbnQta2V5\n"
)

func hubProviderKubeconfig(t *testing.T, m *pulumitest.Mocks) (string, bool) {
	t.Helper()
	value, secret := pulumitest.Plain(m.Named(t, kubernetesProviderType, "envoy-nats-kubernetes").Inputs["kubeconfig"])
	return value.StringValue(), secret
}

func TestClusteredNatsHubGivesItsProviderACallersKubeconfigAsASecret(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		value func() pulumi.StringInput
		want  string
	}{
		{"a plain kubeconfig holding a token", func() pulumi.StringInput { return pulumi.String(tokenKubeconfig) }, tokenKubeconfig},
		{"a plain kubeconfig holding a client key", func() pulumi.StringInput { return pulumi.String(clientKeyKubeconfig) }, clientKeyKubeconfig},
		{"a kubeconfig the caller marks secret", func() pulumi.StringInput {
			return pulumi.ToSecret(pulumi.String(tokenKubeconfig)).(pulumi.StringOutput)
		}, tokenKubeconfig},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			args := clusteredArgs()
			args.Kubeconfig = row.value()
			value, secret := hubProviderKubeconfig(t, runClusteredHub(t, args))
			require.True(t, secret, "the caller's kubeconfig reaches the hub's provider as a secret")
			require.Equal(t, row.want, value)
		})
	}
}

type gkeCA struct{ cert, key *pem.Block }

func newGkeCA(t *testing.T) gkeCA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "example-cluster-ca"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	require.NoError(t, err)
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	require.NoError(t, err)
	return gkeCA{cert: &pem.Block{Type: "CERTIFICATE", Bytes: der}, key: &pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}}
}

func pemBase64(blocks ...*pem.Block) string {
	var text []byte
	for _, block := range blocks {
		text = append(text, pem.EncodeToMemory(block)...)
	}
	return base64.StdEncoding.EncodeToString(text)
}

func clusteredGkeArgs(endpoint, ca, name pulumi.StringInput) *gcp.ClusteredNatsHubArgs {
	args := clusteredArgs()
	args.Kubeconfig = nil
	args.GkeCluster = &gcp.ClusteredHubGkeClusterArgs{Endpoint: endpoint, ClusterCaCertificate: ca, Name: name}
	return args
}

var yamlWordClusterNames = []string{"y", "n", "yes", "no", "on", "off", "true", "false", "null"}

func requireClientLoads(t *testing.T, kubeconfig, endpoint, cluster string) []byte {
	t.Helper()
	config, err := kubeclient.Config(kubeconfig)
	require.NoError(t, err, "client-go loads the kubeconfig")
	require.Equal(t, "https://"+endpoint, config.Host)
	require.NotNil(t, config.ExecProvider, "the kubeconfig's user runs a command")
	require.Equal(t, "gke-gcloud-auth-plugin", config.ExecProvider.Command)
	var fields map[string]any
	require.NoError(t, yaml.Unmarshal([]byte(kubeconfig), &fields))
	require.Equal(t, cluster, fields["current-context"], "the current context is the cluster's name, as a string")
	return config.CAData
}

func requireClientTrusts(t *testing.T, caData []byte, certs ...*pem.Block) {
	t.Helper()
	want := x509.NewCertPool()
	for _, block := range certs {
		cert, err := x509.ParseCertificate(block.Bytes)
		require.NoError(t, err)
		want.AddCert(cert)
	}
	got := x509.NewCertPool()
	require.True(t, got.AppendCertsFromPEM(caData), "client-go finds a certificate in the CA data")
	require.True(t, want.Equal(got), "client-go trusts each certificate of the CA data, and no other")
}

func TestClusteredNatsHubRendersAPlainKubeconfigFromGkeCluster(t *testing.T) {
	t.Parallel()
	ca, other := newGkeCA(t), newGkeCA(t)
	single, one := pemBase64(ca.cert), []*pem.Block{ca.cert}
	type gkeRender struct {
		name                  string
		endpoint, ca, cluster string
		secretCA, secretRest  bool
		trusted               []*pem.Block
	}
	rows := []gkeRender{
		{"plain values", exampleGkeEndpoint, single, exampleGkeName, false, false, one},
		{"a secret CA certificate", exampleGkeEndpoint, single, exampleGkeName, true, false, one},
		{"every value secret", exampleGkeEndpoint, single, exampleGkeName, true, true, one},
		{"a host name endpoint", "example-cluster.example.com", single, exampleGkeName, false, false, one},
		{"an IPv6 endpoint in brackets", "[2001:db8::1]", single, exampleGkeName, false, false, one},
		{"a CA certificate of two certificates", exampleGkeEndpoint, pemBase64(ca.cert, other.cert), exampleGkeName, true, false, []*pem.Block{ca.cert, other.cert}},
		{"a CA certificate whose BEGIN line follows a blank line", exampleGkeEndpoint,
			base64.StdEncoding.EncodeToString(slices.Concat([]byte("\n"), pem.EncodeToMemory(ca.cert))), exampleGkeName, false, false, one},
	}
	for _, word := range yamlWordClusterNames {
		rows = append(rows, gkeRender{"a cluster named " + word, exampleGkeEndpoint, single, word, false, false, one})
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			input := func(value string, secret bool) pulumi.StringInput {
				if secret {
					return pulumi.ToSecret(pulumi.String(value)).(pulumi.StringOutput)
				}
				return pulumi.String(value)
			}
			m := runClusteredHub(t, clusteredGkeArgs(input(row.endpoint, row.secretRest), input(row.ca, row.secretCA), input(row.cluster, row.secretRest)))
			value, secret := hubProviderKubeconfig(t, m)
			require.False(t, secret, "the kubeconfig the hub renders from gkeCluster reaches its provider plain")
			require.Equal(t, gcp.DispatchKubeconfig(row.endpoint, row.ca, row.cluster), value)
			requireClientTrusts(t, requireClientLoads(t, value, row.endpoint, row.cluster), row.trusted...)
		})
	}
}

type gkeClusterRefusal struct {
	name                  string
	endpoint, ca, cluster string
	want                  string
}

func gkeClusterSeedRefusals(t *testing.T) []gkeClusterRefusal {
	t.Helper()
	cert := pemBase64(newGkeCA(t).cert)
	seed, _ := testnats.User(t)
	seeded := func(input, endpoint, ca, cluster string) gkeClusterRefusal {
		return gkeClusterRefusal{"a seed as " + input, endpoint, ca, cluster, input + " holds an nkey seed (not echoed)"}
	}
	return []gkeClusterRefusal{
		seeded("gkeCluster.endpoint", seed, cert, exampleGkeName),
		seeded("gkeCluster.clusterCaCertificate", exampleGkeEndpoint, seed, exampleGkeName),
		seeded("gkeCluster.name", exampleGkeEndpoint, cert, seed),
	}
}

func gkeClusterRefusals(t *testing.T) []gkeClusterRefusal {
	t.Helper()
	ca := newGkeCA(t)
	cert, certPEM := pemBase64(ca.cert), pem.EncodeToMemory(ca.cert)
	endpoint := func(name, value string) gkeClusterRefusal {
		return gkeClusterRefusal{name, value, cert, exampleGkeName, "gkeCluster.endpoint must be the cluster's endpoint as GKE gives it"}
	}
	certificate := func(name, value, why string) gkeClusterRefusal {
		return gkeClusterRefusal{name, exampleGkeEndpoint, value, exampleGkeName,
			"gkeCluster.clusterCaCertificate must be base64 of PEM CERTIFICATE blocks and nothing else, as GKE gives masterAuth.clusterCaCertificate, but " + why + " (not echoed)"}
	}
	cluster := func(name, value string) gkeClusterRefusal {
		return gkeClusterRefusal{name, exampleGkeEndpoint, cert, value, "gkeCluster.name must be a GKE cluster name"}
	}
	return append([]gkeClusterRefusal{
		endpoint("an endpoint with a scheme", "https://"+exampleGkeEndpoint),
		endpoint("an endpoint with user info", "admin:example-password@"+exampleGkeEndpoint),
		endpoint("an endpoint with a path", exampleGkeEndpoint+"/api"),
		endpoint("an endpoint with a query", exampleGkeEndpoint+"?token=example-token"),
		endpoint("an endpoint with a fragment", exampleGkeEndpoint+"#example"),
		endpoint("an endpoint with a port", exampleGkeEndpoint+":443"),
		endpoint("an endpoint with whitespace", " "+exampleGkeEndpoint),
		endpoint("an endpoint that adds a YAML line", exampleGkeEndpoint+"\n    token: example-token"),
		endpoint("an IPv6 endpoint without brackets", "2001:db8::1"),
		endpoint("an endpoint whose last label is a number", "203.0.113.999"),
		endpoint("an endpoint with an uppercase letter", "Example-cluster.example.com"),
		endpoint("a blank endpoint", ""),
		certificate("a CA certificate beside its PRIVATE KEY", pemBase64(ca.cert, ca.key), "block 2 is not a CERTIFICATE"),
		certificate("a PRIVATE KEY alone", pemBase64(ca.key), "block 1 is not a CERTIFICATE"),
		certificate("a CERTIFICATE block that holds no certificate", pemBase64(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("example")}), "block 1 is not an X.509 certificate"),
		certificate("a certificate with PEM headers", pemBase64(&pem.Block{Type: "CERTIFICATE", Headers: map[string]string{"Proc-Type": "4,ENCRYPTED"}, Bytes: ca.cert.Bytes}), "block 1 carries PEM headers"),
		certificate("PEM text, not base64", string(certPEM), "it is not base64"),
		certificate("base64 that breaks its line", cert[:16]+"\n"+cert[16:], "it is not base64"),
		certificate("base64 of text that is no PEM", base64.StdEncoding.EncodeToString([]byte("example-ca")), "it holds bytes outside a PEM block before block 1"),
		certificate("a certificate and trailing bytes", base64.StdEncoding.EncodeToString(slices.Concat(certPEM, []byte("example"))), "it holds bytes outside a PEM block before block 2"),
		certificate("base64 of whitespace alone", base64.StdEncoding.EncodeToString([]byte(" \n")), "it holds no PEM block"),
		certificate("a certificate with a space before its BEGIN line", base64.StdEncoding.EncodeToString(slices.Concat([]byte(" "), certPEM)),
			"block 1 does not start a line, so a PEM reader skips it"),
		certificate("a second certificate with a tab before its BEGIN line", base64.StdEncoding.EncodeToString(slices.Concat(certPEM, []byte("\t"), certPEM)),
			"block 2 does not start a line, so a PEM reader skips it"),
		cluster("a name with an uppercase letter", "Example-cluster"),
		cluster("a name ending in a hyphen", "example-cluster-"),
		cluster("a 41-character name", "a"+strings.Repeat("b", 40)),
		cluster("a name with an underscore", "example_cluster"),
		cluster("a blank name", ""),
	}, gkeClusterSeedRefusals(t)...)
}

func requireNoGkeClusterValue(t *testing.T, err error, row gkeClusterRefusal) {
	t.Helper()
	for _, value := range []string{row.ca, row.endpoint, row.cluster, "example-password", "example-token"} {
		if value != "" && value != exampleGkeEndpoint && value != exampleGkeName {
			require.NotContains(t, err.Error(), value)
		}
	}
}

func requireGkeClusterRefusal(t *testing.T, m *pulumitest.Mocks, err error, row gkeClusterRefusal) {
	t.Helper()
	require.ErrorContains(t, err, clusteredHubType+" example-clustered-hub: "+row.want)
	require.NotContains(t, m.Types(), kubernetesProviderType, "no provider is built from it")
	requireNoGkeClusterValue(t, err, row)
}

func TestRefuseGkeClusterNamesTheInputAndNoValue(t *testing.T) {
	t.Parallel()
	for _, row := range gkeClusterRefusals(t) {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			err := gcp.RefuseGkeCluster(row.endpoint, row.ca, row.cluster)
			require.ErrorContains(t, err, row.want)
			var refused *core.InputError
			require.ErrorAs(t, err, &refused)
			require.Equal(t, strings.Fields(row.want)[0], refused.Input)
			requireNoGkeClusterValue(t, err, row)
		})
	}
}

func TestClusteredNatsHubRefusesGkeClusterDataBeforeItRendersAKubeconfig(t *testing.T) {
	t.Parallel()
	for _, row := range gkeClusterSeedRefusals(t) {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ca := pulumi.ToSecret(pulumi.String(row.ca)).(pulumi.StringOutput)
			m, err := runClustered(t, "example-clustered-hub", clusteredGkeArgs(pulumi.String(row.endpoint), ca, pulumi.String(row.cluster)), nil)
			requireGkeClusterRefusal(t, m, err, row)
		})
	}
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
			"merge":   map[string]any{"$include": "auth.conf"},
		},
		"configMap": map[string]any{"merge": map[string]any{"data": map[string]any{"auth.conf": authConf}}},
		"container": map[string]any{
			"startupProbe": map[string]any{
				"periodSeconds": 10.0, "failureThreshold": 540.0,
			},
			"image":     map[string]any{"fullImageName": natsImage},
			"resources": appResources("1", "2Gi"),
			"env":       map[string]any{"GOMEMLIMIT": "1638MiB"},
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
		"service": map[string]any{"enabled": true, "name": "example-nats", "ports": ports},
		"podTemplate": map[string]any{
			"configChecksumAnnotation": false,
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

// With syncAlways on, every server's JetStream block takes sync_interval always, which a server
// reads only at its start, so the pods also carry it in a restart annotation; off, nothing names
// sync_interval and nats-server keeps its default.
func TestClusteredHubChartValuesSyncAlways(t *testing.T) {
	t.Parallel()
	on := clusteredArgs()
	on.SyncAlways = true
	values := chartValues(t, runClusteredHub(t, on))
	jetstream := values["config"].(map[string]any)["jetstream"].(map[string]any)
	require.Equal(t, map[string]any{"sync_interval": "always"}, jetstream["merge"], "with syncAlways on, config.jetstream.merge sets sync_interval always")
	require.Equal(t, "always", podAnnotations(values)["envoy-infra.sjawhar.dev/sync-interval"], "with syncAlways on, the pods roll for the setting")

	rendered, err := json.Marshal(chartValues(t, runClusteredHub(t, clusteredArgs())))
	require.NoError(t, err)
	require.NotContains(t, string(rendered), "sync_interval", "with syncAlways off, its default, the values set no sync_interval")
	require.NotContains(t, string(rendered), "envoy-infra.sjawhar.dev/sync-interval", "with syncAlways off, no annotation rolls the pods for it")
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
		name, natsMemory, memory, goMemLimit, claimSize string
		diskSizeGb                                      *int
	}{
		{"default natsMemory", "", "5Gi", "4096MiB", "53Gi", nil},
		{"natsMemory 4.5Gi", "4.5Gi", "4.5Gi", "3686MiB", "53Gi", nil},
		{"preallocated disk", "", "5Gi", "4096MiB", "90Gi", pulumi.IntRef(90)},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := clusteredArgs()
			args.StreamMaxBytes = pulumi.IntRef(infra546StreamMaxBytes)
			args.DiskSizeGb = row.diskSizeGb
			if row.natsMemory != "" {
				args.NatsMemory = pulumi.StringRef(row.natsMemory)
			}
			want := wantChartValues(t, s.AuthConf)
			want["config"].(map[string]any)["jetstream"].(map[string]any)["fileStore"] = map[string]any{
				"pvc": map[string]any{"size": row.claimSize}, "maxSize": "47Gi",
			}
			want["container"].(map[string]any)["resources"] = appResources("1", row.memory)
			want["container"].(map[string]any)["env"] = map[string]any{"GOMEMLIMIT": row.goMemLimit}
			podAnnotations(want)["envoy-infra.sjawhar.dev/max-file-store"] = "47Gi"
			require.Equal(t, want, chartValues(t, runClusteredHub(t, args)))
		})
	}
}

func TestClusteredNatsHubChartValuesKeepTheClaimWhenStoreGrows(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		storeGb   int
		wantStore string
	}{
		{"existing quota", 47, "47Gi"},
		{"increased quota", 74, "74Gi"},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := clusteredArgs()
			args.StreamMaxBytes = pulumi.IntRef(infra546StreamMaxBytes)
			args.DiskSizeGb = pulumi.IntRef(90)
			args.MaxFileStoreGb = pulumi.IntRef(row.storeGb)

			values := chartValues(t, runClusteredHub(t, args))
			fileStore := dig(t, values, "config", "jetstream", "fileStore")
			require.Equal(t, "90Gi", dig(t, fileStore, "pvc", "size"))
			require.Equal(t, row.wantStore, dig(t, fileStore, "maxSize"))
			require.Equal(t, row.wantStore, podAnnotations(values)["envoy-infra.sjawhar.dev/max-file-store"])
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

	want := chartValues(t, defaults)
	want["podTemplate"].(map[string]any)["merge"].(map[string]any)["spec"] = map[string]any{"priorityClassName": "envoy-critical"}
	require.Equal(t, want, chartValues(t, m))
}

func TestAHubOnNamedMachinesHolds48GiBAt5CPUs(t *testing.T) {
	t.Parallel()
	args := clusteredArgs()
	args.PriorityClassName = pulumi.StringRef("envoy-critical")
	want := chartValues(t, runClusteredHub(t, args))
	want["podTemplate"].(map[string]any)["merge"].(map[string]any)["spec"] = map[string]any{
		"priorityClassName": "envoy-critical",
		"nodeSelector":      map[string]any{"cloud.google.com/compute-class": "example-class"},
	}
	want["container"].(map[string]any)["resources"] = appResources("5", "48Gi")
	want["container"].(map[string]any)["env"] = map[string]any{"GOMEMLIMIT": "39321MiB"}

	args.NatsComputeClassName = pulumi.StringRef("example-class")
	args.NatsCpu, args.NatsMemory = pulumi.StringRef("5"), pulumi.StringRef("48Gi")
	require.Equal(t, want, chartValues(t, runClusteredHub(t, args)))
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
	require.Len(t, m.One(t, chartType).RPC.GetTransforms(), 2)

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

func TestClusteredNatsHubWaitingItemsMetricsWiring(t *testing.T) {
	t.Parallel()
	args := clusteredArgs()
	args.WaitingItemsMetricsImage = "example.invalid/envoy@sha256:" + strings.Repeat("3", 64)
	m := runClusteredHub(t, args)
	values := chartValues(t, m)
	patches := dig(t, values, "podTemplate", "patch").([]any)
	require.Len(t, patches, 1)
	require.Equal(t, "add", dig(t, patches[0], "op"))
	require.Equal(t, "/spec/containers/-", dig(t, patches[0], "path"))
	container := dig(t, patches[0], "value").(map[string]any)
	require.Equal(t, args.WaitingItemsMetricsImage, container["image"])
	require.Equal(t, []any{"/usr/local/bin/envoy-infra"}, container["command"])
	require.Equal(t, []any{"waiting-items-metrics", "--monitor", "http://127.0.0.1:8222", "--account", "$G", "--listen", ":7778"}, container["args"])
	require.Equal(t, appResources("25m", "64Mi"), container["resources"])
	require.Equal(t, []any{map[string]any{"name": "waiting-metrics", "containerPort": 7778.0}}, container["ports"])
	require.NotContains(t, container, "env")
	require.NotContains(t, container, "volumeMounts")
	monitor := m.Named(t, podMonitoringType, "envoy-nats").Inputs.Mappable()
	endpoints := dig(t, monitor, "spec", "endpoints").([]any)
	require.Len(t, endpoints, 2)
	require.Equal(t, map[string]any{"port": "waiting-metrics", "interval": "30s"}, endpoints[1])
	rules := clusteredPolicyRules(t, m)
	require.Contains(t, rules, namespaceRule(7778, "gmp-system", "gke-gmp-system"))
	require.Contains(t, rules, namespaceRule(7777, "gmp-system", "gke-gmp-system"))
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
