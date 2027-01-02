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

	"github.com/cybermonklabs/legion/packages/daemon/internal/app/legiontest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/shellprefix"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testport"
)

//nolint:paralleltest // legiontest.LegionState changes the process environment.
func TestProbeBootRefusesAClusterWithoutAgentSandboxAndRunsNoKeyCommand(t *testing.T) {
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

//nolint:paralleltest // legiontest.LegionState changes the process environment.
func TestProbeBootRefusesAHooksMissingOrEmptyPromptFile(t *testing.T) {
	legiontest.LegionState(t)
	for _, tc := range []struct {
		name, extra, file, key string
		empty                  bool
	}{
		{"a hook's missing file", legiontest.HookNaming("stuck.md"), "stuck.md", "hook stuck prompt_file", false},
		{"a hook's empty file", legiontest.HookNaming("stuck.md"), "stuck.md", "hook stuck prompt_file", true},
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

//nolint:paralleltest // legiontest.LegionState changes the process environment.
func TestProbeBootWritesARefusalWithNoUserNameOfTheURLItFailedToRead(t *testing.T) {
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
