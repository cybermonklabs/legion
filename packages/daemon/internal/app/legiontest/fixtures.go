package legiontest

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/registry"
)

// HookNaming is a `hooks:` block of one hook that reads its words from promptFile.
func HookNaming(promptFile string) string {
	return "hooks:\n  - name: stuck\n    on: work_back\n    every: 5\n    roles: [implementer]\n    prompt_file: " + promptFile + "\n"
}

// TLSTimeoutStamps is where no record of these tests keeps a stamp: a path with no directory,
// which the record cannot make, so it records nothing (tlstimeout.Recorder.Record).
const TLSTimeoutStamps = "/nonexistent/legion-test-names-no-tls-timeout-stamps"

// SharedTransport is http.DefaultTransport in this package's tests (TestMain): the default
// transport under a type whose one method is RoundTrip. httptest.Server.Close closes the idle
// connections of http.DefaultTransport only when it has a CloseIdleConnections method
// (net/http/httptest's Server.Close), so no test server's Close reaches a request on the default
// transport (TestAnotherServersCloseLeavesTheDefaultTransportsConnectionOpen). It is no
// *http.Transport: code that reads http.DefaultTransport as one after TestMain sets it panics.
// internal/workspace's bucketClient and k8s.io/apimachinery's util/net read it so in a package
// variable's initializer, which Go runs before TestMain. cloud.google.com/go/auth reads it so
// when it loads a GDCH or an X.509 workload credential, which no test here does.
type SharedTransport struct{ http.RoundTripper }

// LegionState points the registry at a directory of this test's own, so nothing here reads or
// writes the box's real record of running legions.
func LegionState(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("XDG_STATE_HOME", home)
	return registry.Path(nil, home)
}

// LegionConfig writes a configuration whose Postgres is deliberately unreachable: every test
// here is about the claim on the team, which `start` settles before it opens a store.
func LegionConfig(t *testing.T, project string, port int) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "legion.yaml")
	body := fmt.Sprintf("project: %s\nport: %d\npostgres_dsn: postgres://127.0.0.1:1/legion\nstate_dir: %s\n",
		project, port, filepath.Join(dir, "state"))
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write the config: %v", err)
	}
	return path
}

// AppendTo appends text to the file at path.
func AppendTo(t *testing.T, path, text string) {
	t.Helper()
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	if _, err := file.WriteString(text); err != nil {
		_ = file.Close()
		t.Fatalf("write %s: %v", path, err)
	}
	if err := file.Close(); err != nil {
		t.Fatalf("close %s: %v", path, err)
	}
}

// KubernetesCheckKeys are the same for a kubernetes legion.yaml: the keys every pod needs,
// without `state_dir`, without `projects` and without the `runtime` block, which is
// KubernetesCheckRuntime and is written last so a caller's own four-space line extends it.
const KubernetesCheckKeys = `project: DEMO
postgres_dsn: postgres://127.0.0.1:1/legion
bind: 10.0.0.5
daemon_url: http://10.0.0.5:13370
envoy_url: http://envoy-listener.internal.example:9020
envoy_token_file: ./envoy-token
operator_token_file: ./operator-token
dispatch_url: https://dispatch.internal.example
dispatch_token_file: ./dispatch-token
nats_urls: [nats://nats.internal.example:4222]
github_apps:
  implement: { app_id: "1", private_key_command: "exit 1" }
  review: { app_id: "2", private_key_command: "exit 1" }
`

// KubernetesCheckRuntime is the `runtime.kubernetes` block those keys go with.
const KubernetesCheckRuntime = `runtime:
  kubernetes:
    namespace: legion
    image: ghcr.io/cybermonklabs/legion-worker@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef
    storage_class: gp2
    session_store: postgres
    session_dsn_secret: SESSION_DSN
    kubeconfig: ./kubeconfig
    context: legion-daemon
`

// CheckConfigKubeconfig is the kubeconfig that block names: the context it names, and a server
// no check dials.
const CheckConfigKubeconfig = `apiVersion: v1
kind: Config
clusters: [{name: example, cluster: {server: "https://192.0.2.20:6443"}}]
users: [{name: legion-daemon, user: {token: placeholder}}]
contexts: [{name: legion-daemon, context: {cluster: example, user: legion-daemon, namespace: legion}}]
current-context: legion-daemon
`

// KubernetesCheckConfig is a kubernetes configuration `legion config check` passes: the
// keys every pod needs (KubernetesCheckKeys, KubernetesCheckRuntime), a kubeconfig naming a
// context the check never dials, and extra appended at the top level (a four-space-indented
// line extends the runtime.kubernetes block, which comes last before it).
func KubernetesCheckConfig(t *testing.T, extra string) string {
	t.Helper()
	dir := t.TempDir()
	body := fmt.Sprintf("state_dir: %s\n%sprojects:\n  DEMO: {}\n%s%s",
		filepath.Join(dir, "state"), KubernetesCheckKeys, KubernetesCheckRuntime, extra)
	config := filepath.Join(dir, "legion.yaml")
	for name, contents := range map[string]string{
		config: body, "envoy-token": "envoy\n", "operator-token": "operator\n", "dispatch-token": "dispatch\n",
		"kubeconfig": CheckConfigKubeconfig,
	} {
		if !filepath.IsAbs(name) {
			name = filepath.Join(dir, name)
		}
		if err := os.WriteFile(name, []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return config
}
