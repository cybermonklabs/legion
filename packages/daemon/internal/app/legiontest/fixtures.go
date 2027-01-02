package legiontest

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/config/configtest"
	"github.com/sjawhar/legion/daemon/internal/registry"
	"github.com/sjawhar/legion/daemon/internal/testnkeys"
)

// HookNaming is a `hooks:` block of one hook that reads its words from promptFile.
func HookNaming(promptFile string) string {
	return "hooks:\n  - name: stuck\n    on: work_back\n    every: 5\n    roles: [implementer]\n    prompt_file: " + promptFile + "\n"
}

// TLSTimeoutStamps is where no record of these tests keeps a stamp: a path with no directory,
// which the record cannot make, so it records nothing (tlstimeout.Recorder.Record).
const TLSTimeoutStamps = "/nonexistent/legion-test-names-no-tls-timeout-stamps"

// ServiceAccount is the account of ServiceToken, which `legion config check` prints.
const ServiceAccount = "system:serviceaccount:legion-example:legion-daemon"

// ServiceToken is the content of the file that nats_daemon_service_token_file names.
func ServiceToken() string {
	return testnkeys.ServiceToken(ServiceAccount, time.Now().Add(time.Hour)) + "\n"
}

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
	body := fmt.Sprintf("project: %s\nport: %d\npostgres_dsn: postgres://127.0.0.1:1/legion\nstate_dir: %s\n%s",
		project, port, filepath.Join(dir, "state"), configtest.Workflow(project))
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

// KubernetesCheckKeys are the top-level keys of a kubernetes legion.yaml: the keys every pod needs,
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
dispatch_token_broker: true
nats_urls: [nats://nats.internal.example:4222]
scoped_nats_intake: true
nats_daemon_service_token_file: ./nats-service-token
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
    agent_secrets: {url: https://secrets.internal.example, token_file: /var/run/legion/agent-secrets-token/token, exchange_audience: legion-broker-exchange}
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
		"kubeconfig": CheckConfigKubeconfig, "nats-service-token": ServiceToken(),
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
