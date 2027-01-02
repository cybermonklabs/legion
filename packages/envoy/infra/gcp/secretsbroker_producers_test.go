package gcp_test

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nkeys"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/stretchr/testify/require"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"

	"github.com/sjawhar/envoy/infra/internal/pulumitest"
	"github.com/sjawhar/envoy/internal/cipher/config"
)

func googleTrustedProducerInputs() map[string]property.Value {
	inputs := googleBrokerInputs()
	delete(inputs, "ingressClassName")
	inputs["podTlsImage"] = property.New("containers.example/nginx@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	inputs["trustedProxy"] = property.New(property.NewMap(map[string]property.Value{
		"namespace": property.New("fixture-entrance"),
		"podLabels": property.New(property.NewMap(map[string]property.Value{"app": property.New("fixture-front-door"), "role": property.New("producer")})),
	}))
	return inputs
}

func TestGoogleSecretsBrokerAdoptsATrustedProducer(t *testing.T) {
	inputs := googleTrustedProducerInputs()
	inputs["names"] = property.New(property.NewMap(map[string]property.Value{"service": property.New("kept-broker")}))
	inputs["certificateIssuer"] = property.New("fixture-issuer")
	inputs["certificateIssuerKind"] = property.New("Issuer")
	inputs["certificatePrivateKeyRotationPolicy"] = property.New("Always")
	m, _, err := constructGoogleBroker(t, inputs)
	require.NoError(t, err)
	service := m.One(t, "kubernetes:core/v1:Service")
	require.Equal(t, "kept-broker", service.Inputs["metadata"].ObjectValue()["name"].StringValue())
	ports := normalizedProperty(service.Inputs["spec"]).(map[string]any)["ports"].([]any)
	var trustedPort bool
	for _, raw := range ports {
		port := raw.(map[string]any)
		if port["port"] == float64(8444) {
			require.Equal(t, port["port"], port["targetPort"])
			trustedPort = true
		}
	}
	require.True(t, trustedPort, "the producer keeps its established service port")
	certificate := m.One(t, "kubernetes:cert-manager.io/v1:Certificate")
	certSpec := certificate.Inputs["spec"].ObjectValue()
	require.Equal(t, "Issuer", certSpec["issuerRef"].ObjectValue()["kind"].StringValue())
	require.Equal(t, "Always", certSpec["privateKey"].ObjectValue()["rotationPolicy"].StringValue())
	require.Equal(t, "sample-tenant", certificate.Inputs["metadata"].ObjectValue()["namespace"].StringValue())

	policy := m.Named(t, "kubernetes:networking.k8s.io/v1:NetworkPolicy", "sample-broker-ingress-policy")
	encoded, err := json.Marshal(normalizedProperty(policy.Inputs["spec"]))
	require.NoError(t, err)
	var spec networkingv1.NetworkPolicySpec
	require.NoError(t, json.Unmarshal(encoded, &spec))
	for _, client := range []struct {
		namespace, app, role string
		allowed              bool
	}{
		{"fixture-entrance", "fixture-front-door", "producer", true},
		{"fixture-entrance", "rogue-client", "producer", false},
		{"fixture-entrance", "fixture-front-door", "client", false},
		{"foreign", "fixture-front-door", "producer", false},
		{"sample-ingress", "fixture-front-door", "producer", false},
	} {
		t.Run(client.namespace+"/"+client.app+"/"+client.role, func(t *testing.T) {
			namespace := labels.Set{"kubernetes.io/metadata.name": client.namespace}
			pod := labels.Set{"app": client.app, "role": client.role}
			source := netip.MustParseAddr("198.51.100.101")
			require.Equal(t, client.allowed, googleBrokerIngressAllows(t, spec, 8444, namespace, pod, source))
			require.False(t, googleBrokerIngressAllows(t, spec, 13380, namespace, pod, source))
		})
	}
}

func googleBrokerIngressAllows(t *testing.T, spec networkingv1.NetworkPolicySpec, port int, namespace, pod labels.Set, source netip.Addr) bool {
	t.Helper()
	for _, rule := range spec.Ingress {
		reachesPort := len(rule.Ports) == 0
		for _, p := range rule.Ports {
			if p.Protocol != nil && string(*p.Protocol) != "TCP" {
				continue
			}
			if p.Port == nil || p.Port.IntValue() == port || p.EndPort != nil && p.Port.IntValue() < port && int(*p.EndPort) >= port {
				reachesPort = true
			}
		}
		if !reachesPort {
			continue
		}
		if len(rule.From) == 0 {
			return true
		}
		for _, peer := range rule.From {
			if peer.IPBlock != nil {
				excluded := false
				for _, block := range peer.IPBlock.Except {
					excluded = excluded || netip.MustParsePrefix(block).Contains(source)
				}
				if netip.MustParsePrefix(peer.IPBlock.CIDR).Contains(source) && !excluded {
					return true
				}
				continue
			}
			if peer.NamespaceSelector == nil && peer.PodSelector == nil {
				return true
			}
			if peer.NamespaceSelector != nil {
				selector, err := metav1.LabelSelectorAsSelector(peer.NamespaceSelector)
				require.NoError(t, err)
				if !selector.Matches(namespace) {
					continue
				}
			} else if namespace["kubernetes.io/metadata.name"] != "sample-tenant" {
				continue
			}
			if peer.PodSelector == nil {
				return true
			}
			selector, err := metav1.LabelSelectorAsSelector(peer.PodSelector)
			require.NoError(t, err)
			if selector.Matches(pod) {
				return true
			}
		}
	}
	return false
}

func TestGoogleSecretsBrokerRenderedProxyClientAddress(t *testing.T) {
	nginx, err := exec.LookPath("nginx")
	if err != nil {
		t.Skip("run this check with NGINX on PATH")
	}
	m, _, err := constructGoogleBroker(t, googleTrustedProducerInputs())
	require.NoError(t, err)
	configMap := m.Named(t, "kubernetes:core/v1:ConfigMap", "sample-broker-tls-config")
	config := configMap.Inputs["data"].ObjectValue()["nginx.conf"].StringValue()
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	certPath, keyPath := filepath.Join(t.TempDir(), "cert.pem"), filepath.Join(t.TempDir(), "key.pem")
	cert := upstream.TLS.Certificates[0]
	upstream.Close()
	key, err := x509.MarshalPKCS8PrivateKey(cert.PrivateKey)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Certificate[0]}), 0o600))
	require.NoError(t, os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key}), 0o600))
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, r.Header.Get("X-Forwarded-For"))
	}))
	defer backend.Close()

	reserve := func() net.Listener {
		listener, err := net.Listen("tcp4", "127.0.0.1:0")
		require.NoError(t, err)
		return listener
	}
	direct, trusted := reserve(), reserve()
	directAddr, trustedAddr := direct.Addr().String(), trusted.Addr().String()
	dir := t.TempDir()
	configPath := filepath.Join(dir, "nginx.conf")
	config = strings.NewReplacer("/certs/tls.crt", certPath, "/certs/tls.key", keyPath, "/tmp/broker-", filepath.Join(dir, "broker-"),
		"listen 8443", "listen "+directAddr, "listen 8444", "listen "+trustedAddr, "http://127.0.0.1:13380", backend.URL).Replace(config)
	require.NoError(t, os.WriteFile(configPath, []byte(config), 0o600))
	require.NoError(t, direct.Close())
	require.NoError(t, trusted.Close())
	cmd := exec.CommandContext(t.Context(), nginx, "-c", configPath, "-g", "daemon off;")
	log, err := os.Create(filepath.Join(dir, "nginx.log"))
	require.NoError(t, err)
	defer log.Close()
	cmd.Stdout, cmd.Stderr = log, log
	require.NoError(t, cmd.Start())
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		if t.Failed() {
			data, _ := os.ReadFile(log.Name())
			t.Log(string(data))
		}
	}()
	require.Eventually(t, func() bool {
		c, err := net.DialTimeout("tcp", directAddr, 100*time.Millisecond)
		if err != nil {
			return false
		}
		return c.Close() == nil
	}, 5*time.Second, 50*time.Millisecond)
	roots := x509.NewCertPool()
	require.True(t, roots.AppendCertsFromPEM(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Certificate[0]})))
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, ServerName: "example.com"}}, Timeout: 2 * time.Second}
	const forwarded = "198.51.100.71"
	for _, request := range []struct{ addr, want string }{{directAddr, "127.0.0.1"}, {trustedAddr, forwarded}} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://"+request.addr+"/test", nil)
		require.NoError(t, err)
		req.Header.Set("X-Forwarded-For", forwarded)
		resp, err := client.Do(req)
		require.NoError(t, err)
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, resp.StatusCode)
		require.Equal(t, request.want, string(body))
	}
}

func googleBrokerPlainEnvironment(t *testing.T, m *pulumitest.Mocks) map[string]string {
	t.Helper()
	env := map[string]string{}
	for _, raw := range googleBrokerEnv(t, m) {
		entry := raw.(map[string]any)
		if value, ok := entry["value"].(string); ok {
			env[entry["name"].(string)] = strings.ReplaceAll(value, "$$", "$")
		}
	}
	return env
}

func TestGoogleSecretsBrokerFeedsTheRealCalloutReceiver(t *testing.T) {
	inputs := googleBrokerInputs()
	delete(inputs, "signIn")
	inputs["existingKmsKey"] = property.New("projects/sample-secrets/locations/global/keyRings/fixture/cryptoKeys/fixture")
	inputs["kubernetesIssuer"] = property.New("https://issuer.example.org")
	inputs["kubernetesAudience"] = property.New("test-broker")
	const seedSecret = "projects/sample-secrets/secrets/fixture-user/versions/latest"
	inputs["nats"] = property.New(property.NewMap(map[string]property.Value{
		"urls":              stringArray("nats://fixture-hub.example.org:4222"),
		"seedVersion":       property.New(seedSecret).WithDependencies([]resource.URN{upstream}),
		"issuerSeedVersion": property.New("projects/sample-secrets/secrets/fixture-issuer/versions/2"),
		"xkeySeedVersion":   property.New("projects/sample-secrets/secrets/fixture-curve/versions/3"),
	}))
	inputs["settings"] = property.New(property.NewMap(map[string]property.Value{
		"nats": property.New(property.NewMap(map[string]property.Value{
			"legionProjects": stringArray("TEST"), "listenerMachineIds": stringArray("fixture-listener"), "k8sAudience": property.New("fixture-nats"),
			"services": stringArray("listener/fixture-listener/*=system:serviceaccount:fixture:nats-listener"),
		})),
	}))
	inputs["runtimeEnvironment"] = property.New(property.NewMap(map[string]property.Value{"BROKER_AZURE_LOGIN_SECRET": property.New("AZURE_LOGIN")}))
	m, _, err := constructGoogleBroker(t, inputs)
	require.NoError(t, err)
	class := m.One(t, "kubernetes:secrets-store.csi.x-k8s.io/v1:SecretProviderClass")
	selection := class.Inputs["spec"].ObjectValue()["parameters"].ObjectValue()["secrets"].StringValue()
	require.Contains(t, class.RPC.GetPropertyDependencies()["spec"].GetUrns(), string(upstream))
	pod := googleBrokerPodTemplate(t, m)["spec"].(map[string]any)
	container := pod["containers"].([]any)[0].(map[string]any)
	mounted := map[string]string{}
	for _, raw := range container["volumeMounts"].([]any) {
		mount := raw.(map[string]any)
		if mount["readOnly"] == true {
			mounted[mount["mountPath"].(string)] = mount["name"].(string)
		}
	}
	dir := t.TempDir()
	env := googleBrokerPlainEnvironment(t, m)
	env["BROKER_DATABASE_URL"] = "postgres://fixture:fixture@127.0.0.1:5432/fixture?sslmode=disable"
	for i, seed := range []struct {
		setting string
		makeKey func() (nkeys.KeyPair, error)
	}{
		{"BROKER_NATS_SEED_FILE", nkeys.CreateUser},
		{"BROKER_NATS_ISSUER_SEED_FILE", nkeys.CreateAccount},
		{"BROKER_NATS_XKEY_SEED_FILE", nkeys.CreateCurveKeys},
	} {
		file := env[seed.setting]
		require.NotEmpty(t, mounted[filepath.Dir(file)], "the callout reads a mounted file for %s", seed.setting)
		require.Contains(t, selection, filepath.Base(file))
		key, err := seed.makeKey()
		require.NoError(t, err)
		content, err := key.Seed()
		require.NoError(t, err)
		env[seed.setting] = filepath.Join(dir, strconv.Itoa(i))
		require.NoError(t, os.WriteFile(env[seed.setting], content, 0o600))
		key.Wipe()
	}
	cfg, err := config.Load(func(name string) string { return env[name] })
	require.NoError(t, err)
	require.True(t, cfg.NATS.Enabled())
	require.Equal(t, []string{"fixture-listener"}, cfg.NATS.Protected.ListenerMachineIDs())
	require.Len(t, cfg.NATS.Services, 1)
	require.Equal(t, "system:serviceaccount:fixture:nats-listener", cfg.NATS.Services[0].Account.Address)
	require.Equal(t, "AZURE_LOGIN", cfg.PolicyConfiguration.AzureLoginSecret)
	require.NotEmpty(t, mounted[filepath.Dir(cfg.AzureTokenFile)])
	delete(env, "BROKER_NATS_ISSUER_SEED_FILE")
	_, err = config.Load(func(name string) string { return env[name] })
	require.Error(t, err)
}
