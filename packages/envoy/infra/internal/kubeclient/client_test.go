package kubeclient_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/sjawhar/envoy/infra/internal/kubeclient"
)

func TestExplicitKubeconfigNeverFallsBackToAmbientCredentials(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, http.MethodGet, r.Method)
		require.Equal(t, "/api/v1/namespaces/hub/configmaps/envoy-layout-step", r.URL.Path)
		require.Equal(t, "Bearer kc-value", r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"envoy-layout-step"},"data":{"step":"first-hold"}}`))
	}))
	defer server.Close()
	content := fmt.Sprintf("apiVersion: v1\nkind: Config\ncurrent-context: explicit\ncontexts:\n- name: explicit\n  context: {cluster: explicit, user: explicit}\nclusters:\n- name: explicit\n  cluster: {server: %s, insecure-skip-tls-verify: true}\nusers:\n- name: explicit\n  user: {token: kc-value}\n", server.URL)
	ambient := filepath.Join(t.TempDir(), "config")
	require.NoError(t, os.WriteFile(ambient, []byte(content), 0600))
	t.Setenv("KUBECONFIG", ambient)
	client, err := kubeclient.Open(content)
	require.NoError(t, err)
	cm, err := client.CoreV1().ConfigMaps("hub").Get(t.Context(), "envoy-layout-step", metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, "first-hold", cm.Data["step"])
	for _, invalid := range []string{"", "private-fixture-token: [", "apiVersion: v1\nkind: Config\n"} {
		_, err := kubeclient.Open(invalid)
		require.ErrorContains(t, err, "kubeconfig")
		require.NotContains(t, err.Error(), "private-fixture-token")
	}
	config, err := kubeclient.Config("apiVersion: v1\nkind: Config\ncurrent-context: explicit\ncontexts:\n- name: explicit\n  context: {cluster: explicit, user: explicit}\nclusters:\n- name: explicit\n  cluster: {server: https://example.invalid, certificate-authority-data: Zml4dHVyZS1jYQ==}\nusers:\n- name: explicit\n  user:\n    exec:\n      apiVersion: client.authentication.k8s.io/v1\n      command: fixture-exec-auth\n      interactiveMode: Never\n      args: [explicit-argument]\n")
	require.NoError(t, err)
	require.Equal(t, "https://example.invalid", config.Host)
	require.Equal(t, []byte("fixture-ca"), config.CAData)
	require.NotNil(t, config.ExecProvider)
	require.Equal(t, "fixture-exec-auth", config.ExecProvider.Command)
	require.Equal(t, []string{"explicit-argument"}, config.ExecProvider.Args)
}
