//go:build gcpautomation

package gcp_test

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"k8s.io/client-go/kubernetes"

	"github.com/sjawhar/envoy/infra/internal/kubeclient"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

const podMonitoringDefinition = `{
  "apiVersion": "apiextensions.k8s.io/v1", "kind": "CustomResourceDefinition",
  "metadata": {"name": "podmonitorings.monitoring.googleapis.com"},
  "spec": {
    "group": "monitoring.googleapis.com", "scope": "Namespaced",
    "names": {"kind": "PodMonitoring", "listKind": "PodMonitoringList", "plural": "podmonitorings", "singular": "podmonitoring"},
    "versions": [{"name": "v1", "served": true, "storage": true,
      "schema": {"openAPIV3Schema": {"type": "object", "x-kubernetes-preserve-unknown-fields": true}}}]
  }
}`

type kubernetesServer struct {
	kubeconfig string
	client     kubernetes.Interface
}

func declaredFile(t *testing.T, variable string) string {
	t.Helper()
	path := os.Getenv(variable)
	require.NotEmpty(t, path, "the target must declare the file that %s names", variable)
	if runfiles := os.Getenv("TEST_SRCDIR"); runfiles != "" && !filepath.IsAbs(path) {
		path = filepath.Join(runfiles, path)
	}
	return path
}

func startKubernetes(t *testing.T) kubernetesServer {
	t.Helper()
	host, err := testport.Claim(testport.ClaimDir(), os.Getpid())
	require.NoError(t, err)
	t.Cleanup(func() { _ = testport.Release(testport.ClaimDir(), host, os.Getpid()) })
	dir := t.TempDir()
	file := func(name string, data []byte) string {
		path := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(path, data, 0o600))
		return path
	}
	start := func(variable string, args ...string) {
		var output bytes.Buffer
		program := exec.CommandContext(t.Context(), declaredFile(t, variable), args...)
		program.Stdout, program.Stderr = &output, &output
		require.NoError(t, program.Start())
		t.Cleanup(func() {
			_ = program.Process.Kill()
			_ = program.Wait()
			if t.Failed() {
				t.Logf("%s:\n%s", filepath.Base(program.Path), output.Bytes()[max(0, output.Len()-4096):])
			}
		})
	}

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	der, err := x509.MarshalECPrivateKey(key)
	require.NoError(t, err)
	accountKey := file("service-account.key", pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der}))

	etcd := "http://" + host + ":2379"
	start("ENVOY_INFRA_ETCD", "--data-dir", filepath.Join(dir, "etcd"), "--unsafe-no-fsync",
		"--listen-client-urls", etcd, "--advertise-client-urls", etcd, "--listen-peer-urls", "http://"+host+":2380")
	start("ENVOY_INFRA_KUBE_APISERVER", "--etcd-servers", etcd, "--bind-address", host, "--secure-port", "6443",
		"--cert-dir", filepath.Join(dir, "certificates"), "--service-cluster-ip-range", "10.0.0.0/24",
		"--token-auth-file", file("tokens", []byte("fixture,fixture,fixture,system:masters\n")),
		"--service-account-issuer", "https://kubernetes.default.svc",
		"--service-account-key-file", accountKey, "--service-account-signing-key-file", accountKey,
		"--disable-admission-plugins", "ServiceAccount")

	server := kubernetesServer{kubeconfig: fmt.Sprintf("apiVersion: v1\nkind: Config\nclusters:\n- name: fixture\n  cluster:\n    server: https://%s:6443\n    insecure-skip-tls-verify: true\ncontexts:\n- name: fixture\n  context:\n    cluster: fixture\n    user: fixture\ncurrent-context: fixture\nusers:\n- name: fixture\n  user:\n    token: fixture\n", host)}
	server.client, err = kubeclient.Open(server.kubeconfig)
	require.NoError(t, err)
	api := server.client.Discovery().RESTClient()
	answers := func(path string) func() bool {
		return func() bool { return api.Get().AbsPath(path).Do(testwait.ReadingContext(t)).Error() == nil }
	}
	testwait.Eventually(t, "the API server to be ready", answers("/readyz"))
	start("ENVOY_INFRA_KUBE_CONTROLLER_MANAGER", "--kubeconfig", file("kubeconfig", []byte(server.kubeconfig)),
		"--controllers", "statefulset-controller", "--leader-elect=false", "--secure-port", "0")
	require.NoError(t, api.Post().AbsPath("/apis/apiextensions.k8s.io/v1/customresourcedefinitions").
		SetHeader("Content-Type", "application/json").Body([]byte(podMonitoringDefinition)).Do(t.Context()).Error())
	testwait.Eventually(t, "the API server to serve PodMonitoring", answers("/apis/monitoring.googleapis.com/v1/podmonitorings"))
	return server
}
