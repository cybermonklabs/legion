package admincmd

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/app/legiontest"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/testport"
)

// probe-boot names its configuration only by --config: an argument is refused as start refuses it.
func TestProbeBootRefusesAnArgument(t *testing.T) {
	t.Parallel()
	var out, errb bytes.Buffer
	code := run(context.Background(), []string{"legion", "probe-boot", "legion.yaml"}, &out, &errb)
	if code != 2 || !strings.Contains(errb.String(), `unexpected argument "legion.yaml"`) {
		t.Fatalf("exit code = %d, stderr %q; want 2 naming the argument", code, errb.String())
	}
}

// probe-boot over a cluster without Agent Sandbox refuses as boot does, naming the CRD, after
// reading the configuration without running either App's private_key_command; it only reads the
// cluster, and prints no OK line.
//
//nolint:paralleltest // it sets environment variables of the whole process (legionState).
func TestProbeBootRefusesAClusterWithoutAgentSandboxAndRunsNoKeyCommand(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (legiontest.LegionState).
	legiontest.LegionState(t)
	var mu sync.Mutex
	var requested []string
	apiServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requested = append(requested, r.Method+" "+r.URL.Path)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "NotFound", "code": 404})
	}))
	defer apiServer.Close()
	config := legiontest.KubernetesCheckConfig(t, "")
	dir := filepath.Dir(config)
	marker := filepath.Join(dir, "private-key-command-ran")
	body, err := os.ReadFile(config)
	if err != nil {
		t.Fatal(err)
	}
	body = bytes.ReplaceAll(body, []byte(`private_key_command: "exit 1"`), []byte("private_key_command: "+strconv.Quote("touch "+shellprefix.Literal(marker)+"; exit 1")))
	if err := os.WriteFile(config, body, 0o600); err != nil {
		t.Fatal(err)
	}
	kubeconfig := "apiVersion: v1\nkind: Config\n" +
		"clusters: [{name: example, cluster: {server: \"" + apiServer.URL + "\"}}]\n" +
		"users: [{name: legion-daemon, user: {token: placeholder}}]\n" +
		"contexts: [{name: legion-daemon, context: {cluster: example, user: legion-daemon, namespace: legion}}]\n" +
		"current-context: legion-daemon\n"
	if err := os.WriteFile(filepath.Join(dir, "kubeconfig"), []byte(kubeconfig), 0o600); err != nil {
		t.Fatal(err)
	}

	var out, errb bytes.Buffer
	code := run(context.Background(), []string{"legion", "probe-boot", "--config", config}, &out, &errb)

	if code != 1 || out.Len() != 0 || !strings.HasPrefix(errb.String(), "legion probe-boot: ") || !strings.Contains(errb.String(), "sandboxes.agents.x-k8s.io") {
		t.Fatalf("exit code = %d, stdout %q, stderr %q; want 1, no OK line, and a refusal naming the Sandbox CRD", code, out.String(), errb.String())
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("a private_key_command ran (marker stat: %v)", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(requested) == 0 {
		t.Fatal("probe-boot asked the cluster nothing")
	}
	for _, request := range requested {
		if !strings.HasPrefix(request, "GET ") {
			t.Errorf("probe-boot sent %s; its cluster check may only read", request)
		}
	}
}

// probe-boot reads a role's prompt file as boot reads a hook's (internal/daemon's readBoot, through
// the one reader of a prompt file): a missing or an empty one is refused in a hook's words, naming
// the key and the path beside the file, before anything of the cluster is read, and no OK line
// is printed.
//
//nolint:paralleltest // it sets environment variables of the whole process (legionState).
func TestProbeBootRefusesARolesPromptFileAsAHooksIsRefused(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (legiontest.LegionState).
	legiontest.LegionState(t)
	const checker = "roles: {checker: {type: testing, prompt_file: checker.md}}\n"
	for _, tc := range []struct {
		name, extra, file, key string
		empty                  bool
	}{
		{"a hook's missing file", legiontest.HookNaming("stuck.md"), "stuck.md", "hook stuck prompt_file", false},
		{"a hook's empty file", legiontest.HookNaming("stuck.md"), "stuck.md", "hook stuck prompt_file", true},
		{"a role's missing file", checker, "checker.md", "roles.checker.prompt_file", false},
		{"a role's empty file", checker, "checker.md", "roles.checker.prompt_file", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config := legiontest.KubernetesCheckConfig(t, tc.extra)
			path := filepath.Join(filepath.Dir(config), tc.file)
			want := tc.key + " " + path + " could not be read: open " + path + ": no such file or directory"
			if tc.empty {
				if err := os.WriteFile(path, []byte(" \n"), 0o600); err != nil {
					t.Fatal(err)
				}
				want = tc.key + " " + path + " is empty"
			}
			var out, errb bytes.Buffer
			code := run(context.Background(), []string{"legion", "probe-boot", "--config", config}, &out, &errb)
			if code != 1 || out.Len() != 0 || errb.String() != "legion probe-boot: "+want+"\n" {
				t.Fatalf("exit code = %d, stdout %q, stderr %q; want 1, no OK line, and %q", code, out.String(), errb.String(), want)
			}
		})
	}
}

// A cluster read that never reaches the API server fails with a *url.Error, whose text keeps the
// server URL's user name (Go's client masks only a password). probe-boot writes its refusal to
// stderr through the URL rule (redact.URLCredentials): the refusal names the CRD and the server's
// address, and no part of the URL's userinfo. The address is one the test holds bound and never
// listening (testport.Refused), so no other program on the machine can take it and answer the read.
//
//nolint:paralleltest // it sets environment variables of the whole process (legionState).
func TestProbeBootWritesARefusalWithNoUserNameOfTheURLItFailedToRead(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (legiontest.LegionState).
	legiontest.LegionState(t)
	address := testport.Refused(t)
	config := legiontest.KubernetesCheckConfig(t, "")
	const user = "legion-reader"
	kubeconfig := "apiVersion: v1\nkind: Config\n" +
		"clusters: [{name: example, cluster: {server: \"http://" + user + "@" + address + "\"}}]\n" +
		"users: [{name: legion-daemon, user: {token: placeholder}}]\n" +
		"contexts: [{name: legion-daemon, context: {cluster: example, user: legion-daemon, namespace: legion}}]\n" +
		"current-context: legion-daemon\n"
	if err := os.WriteFile(filepath.Join(filepath.Dir(config), "kubeconfig"), []byte(kubeconfig), 0o600); err != nil {
		t.Fatal(err)
	}

	var out, errb bytes.Buffer
	code := run(context.Background(), []string{"legion", "probe-boot", "--config", config}, &out, &errb)

	if code != 1 || out.Len() != 0 || !strings.HasPrefix(errb.String(), "legion probe-boot: ") ||
		!strings.Contains(errb.String(), "sandboxes.agents.x-k8s.io") || !strings.Contains(errb.String(), address) {
		t.Fatalf("exit code = %d, stdout %q, stderr %q; want 1, no OK line, and a refusal naming the Sandbox CRD and %s", code, out.String(), errb.String(), address)
	}
	if strings.Contains(errb.String(), user) {
		t.Fatalf("stderr = %q, want no part of the API server URL's user name %q", errb.String(), user)
	}
}
