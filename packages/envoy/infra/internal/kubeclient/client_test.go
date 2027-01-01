package kubeclient_test

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/iotest"
	"testing/synctest"

	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/cybermonklabs/legion/packages/envoy/infra/internal/kubeclient"
)

func TestExplicitKubeconfigNeverFallsBackToAmbientCredentials(t *testing.T) {
	var mutex sync.Mutex
	var faults []string
	fault := func(w http.ResponseWriter, message string) {
		mutex.Lock()
		faults = append(faults, message)
		mutex.Unlock()
		http.Error(w, message, http.StatusUnauthorized)
	}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if credentials := r.Header.Get("Authorization"); credentials != "Bearer kc-value" {
			fault(w, "the explicit server was sent credentials "+credentials)
			return
		}
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/namespaces/hub/configmaps/example" {
			fault(w, "the explicit server was sent "+r.Method+" "+r.URL.Path)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"example"},"data":{"key":"value"}}`))
	}))
	defer server.Close()
	ambientServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fault(w, "the ambient server was sent "+r.Method+" "+r.URL.Path+" with "+r.Header.Get("Authorization"))
	}))
	defer ambientServer.Close()
	kubeconfig := func(name, server, token string) string {
		return fmt.Sprintf("apiVersion: v1\nkind: Config\ncurrent-context: %[1]s\ncontexts:\n- name: %[1]s\n  context: {cluster: %[1]s, user: %[1]s}\nclusters:\n- name: %[1]s\n  cluster: {server: %[2]s, insecure-skip-tls-verify: true}\nusers:\n- name: %[1]s\n  user: {token: %[3]s}\n", name, server, token)
	}
	ambient := filepath.Join(t.TempDir(), "config")
	require.NoError(t, os.WriteFile(ambient, []byte(kubeconfig("ambient", ambientServer.URL, "ambient-value")), 0600))
	t.Setenv("KUBECONFIG", ambient)
	client, err := kubeclient.Open(kubeconfig("explicit", server.URL, "kc-value"))
	require.NoError(t, err)
	cm, err := client.CoreV1().ConfigMaps("hub").Get(t.Context(), "example", metav1.GetOptions{})
	mutex.Lock()
	seen := slices.Clone(faults)
	mutex.Unlock()
	require.Empty(t, seen)
	require.NoError(t, err)
	require.Equal(t, "value", cm.Data["key"])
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

func TestAServerAddressWithUserInformationIsRefusedAndNotPrinted(t *testing.T) {
	for _, server := range []string{"https://CANARY@127.0.0.1:1", "https://user:CANARY@127.0.0.1:1", "CANARY@127.0.0.1:1"} {
		kubeconfig := fmt.Sprintf("apiVersion: v1\nkind: Config\ncurrent-context: example\ncontexts:\n- name: example\n  context: {cluster: example, user: example}\nclusters:\n- name: example\n  cluster: {server: %q}\nusers:\n- name: example\n  user: {token: example-token}\n", server)
		_, err := kubeclient.Open(kubeconfig)
		require.ErrorContains(t, err, "user information", server)
		require.NotContains(t, err.Error(), "CANARY")
		_, err = kubeclient.Config(kubeconfig)
		require.ErrorContains(t, err, "user information", server)
	}
	for _, server := range []string{"https://127.0.0.1:1", "127.0.0.1:1", "https://hub.example/path"} {
		_, err := kubeclient.Config(fmt.Sprintf("apiVersion: v1\nkind: Config\ncurrent-context: example\ncontexts:\n- name: example\n  context: {cluster: example, user: example}\nclusters:\n- name: example\n  cluster: {server: %q}\nusers:\n- name: example\n  user: {token: example-token}\n", server))
		require.NoError(t, err, server)
	}
}

type roundTrip func() (*http.Response, error)

func (r roundTrip) RoundTrip(*http.Request) (*http.Response, error) { return r() }

// A request got no whole answer where its connection fails before the answer or within it. A refusal is an
// answer.
func TestARequestWithoutAWholeAnswerIsUnanswered(t *testing.T) {
	t.Parallel()
	answer := func(code int, body io.Reader) roundTrip {
		return func() (*http.Response, error) {
			return &http.Response{StatusCode: code, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(body)}, nil
		}
	}
	for name, row := range map[string]struct {
		transport  roundTrip
		unanswered bool
	}{
		"connection refused":        {func() (*http.Response, error) { return nil, syscall.ECONNREFUSED }, true},
		"connection lost within it": {answer(http.StatusOK, iotest.ErrReader(io.ErrUnexpectedEOF)), true},
		"forbidden":                 {answer(http.StatusForbidden, strings.NewReader("{}")), false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			client, err := kubernetes.NewForConfig(&rest.Config{Host: "http://hub.example", Transport: row.transport})
			require.NoError(t, err)
			_, err = kubeclient.StatefulSet(t.Context(), client, "hub", "example")
			require.Error(t, err)
			require.Equal(t, row.unanswered, kubeclient.Unanswered(err), err)
		})
	}
	require.NoError(t, kubeclient.WithoutAddress(nil))
}

// client-go sends a read again after a reset, and gives the next error in a wrapper of its own.
func TestAReadThatWasSentAgainDoesNotPrintTheAddress(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		faults := []error{syscall.ECONNRESET, syscall.ECONNREFUSED}
		client, err := kubernetes.NewForConfig(&rest.Config{Host: "http://hub.example/CANARY", Transport: roundTrip(func() (*http.Response, error) {
			fault := faults[0]
			faults = faults[1:]
			return nil, fault
		})})
		require.NoError(t, err)
		_, err = client.CoreV1().ConfigMaps("hub").Get(t.Context(), "example", metav1.GetOptions{})
		require.Empty(t, faults)
		require.ErrorContains(t, err, "CANARY")
		bare := kubeclient.WithoutAddress(err)
		require.ErrorIs(t, bare, syscall.ECONNREFUSED)
		require.NotContains(t, bare.Error(), "CANARY")
	})
}
