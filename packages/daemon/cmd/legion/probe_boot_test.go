package main

//ci:reads packages/contracts/fixtures/dispatch-privacy/*.json TestTheProbeBootCommandRefusesAClosingOrPrivateProject serves captured project-state answers

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestProbeBootRefusesAnArgument(t *testing.T) {
	t.Parallel()
	var out, errb bytes.Buffer
	code := run(context.Background(), []string{"legion", "probe-boot", "legion.yaml"}, &out, &errb)
	if code != 2 || !strings.Contains(errb.String(), `unexpected argument "legion.yaml"`) {
		t.Fatalf("exit code = %d, stderr %q; want 2 naming the argument", code, errb.String())
	}
}

func TestProbeBootRefusesAClusterWithoutAgentSandboxAndRunsNoKeyCommand(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (legionState).
	legionState(t)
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
	config := kubernetesCheckConfig(t, "")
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

func TestProbeBootRefusesARolesPromptFileAsAHooksIsRefused(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (legionState).
	legionState(t)
	const checker = "roles: {checker: {type: testing, prompt_file: checker.md}}\n"
	for _, tc := range []struct {
		name, extra, file, key string
		empty                  bool
	}{
		{"a hook's missing file", hookNaming("stuck.md"), "stuck.md", "hook stuck prompt_file", false},
		{"a hook's empty file", hookNaming("stuck.md"), "stuck.md", "hook stuck prompt_file", true},
		{"a role's missing file", checker, "checker.md", "roles.checker.prompt_file", false},
		{"a role's empty file", checker, "checker.md", "roles.checker.prompt_file", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config := kubernetesCheckConfig(t, tc.extra)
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

// Go's client masks a URL's password but keeps its user name in *url.Error.
// Holding the refused address prevents another process from answering that read.
func TestProbeBootWritesARefusalWithNoUserNameOfTheURLItFailedToRead(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (legionState).
	legionState(t)
	address := testport.Refused(t)
	config := kubernetesCheckConfig(t, "")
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

func TestTheProbeBootCommandRefusesAClosingOrPrivateProject(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (legionState).
	legionState(t)
	const ownCredential = "probe-boot-own-dispatch"
	const sandboxes = "/apis/agents.x-k8s.io/v1beta1/namespaces/legion/sandboxes"
	addresses, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatalf("read this machine's interface addresses: %v", err)
	}
	dispatchHost := ""
	for _, address := range addresses {
		network, ok := address.(*net.IPNet)
		if ok && !network.IP.IsLoopback() && !network.IP.IsUnspecified() && network.IP.To4() != nil {
			dispatchHost = network.IP.String()
			break
		}
	}
	if dispatchHost == "" {
		t.Fatalf("no non-loopback IPv4 interface address for Dispatch: %v", addresses)
	}
	for _, state := range []string{"closing", "private"} {
		t.Run(state, func(t *testing.T) {
			data, err := os.ReadFile(filepath.Join("..", "..", "..", "contracts", "fixtures", "dispatch-privacy", state+".json"))
			if err != nil {
				t.Fatal(err)
			}
			var answer struct {
				Status int             `json:"status"`
				Body   json.RawMessage `json:"body"`
			}
			if err := json.Unmarshal(data, &answer); err != nil {
				t.Fatal(err)
			}
			var project struct {
				Project string `json:"project"`
				State   string `json:"state"`
			}
			if err := json.Unmarshal(answer.Body, &project); err != nil || answer.Status != http.StatusOK || project.Project == "" || project.State != state {
				t.Fatalf("privacy fixture %s is not a readable %s project: status %d, project %+v, error %v", state, state, answer.Status, project, err)
			}
			var privacyReads atomic.Int32
			listener, err := net.Listen("tcp4", net.JoinHostPort(dispatchHost, "0"))
			if err != nil {
				t.Fatalf("listen for Dispatch on this machine's non-loopback address: %v", err)
			}
			dispatch := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				privacyReads.Add(1)
				if r.Method != http.MethodGet || r.URL.Path != "/api/v2/projects/"+project.Project+"/privacy" {
					t.Errorf("unexpected Dispatch request %s %s", r.Method, r.URL)
					http.NotFound(w, r)
					return
				}
				if got := r.Header.Get("Authorization"); got != "Bearer "+ownCredential {
					t.Errorf("Dispatch credential = %q, want the daemon's own file credential", got)
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(answer.Status)
				_, _ = w.Write(answer.Body)
			}))
			_ = dispatch.Listener.Close()
			dispatch.Listener = listener
			dispatch.Start()
			t.Cleanup(dispatch.Close)

			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			var probeCreates atomic.Int32
			var mu sync.Mutex
			var requested []string
			cluster := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				requested = append(requested, r.Method+" "+r.URL.Path)
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				if r.Method == http.MethodPost && r.URL.Path == sandboxes {
					probeCreates.Add(1)
					// End a bypass at its first create, not at a wait for a pod that must never exist.
					cancel()
					w.WriteHeader(http.StatusCreated)
					_ = json.NewEncoder(w).Encode(map[string]any{
						"apiVersion": "agents.x-k8s.io/v1beta1", "kind": "Sandbox",
						"metadata": map[string]any{"name": "unexpected-probe", "uid": "unexpected-probe"},
					})
					return
				}
				if r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, sandboxes+"/") && probeCreates.Load() > 0 {
					_ = json.NewEncoder(w).Encode(map[string]any{
						"apiVersion": "v1", "kind": "Status", "status": "Success",
					})
					return
				}
				if r.Method != http.MethodGet {
					t.Errorf("unexpected cluster write %s %s", r.Method, r.URL)
					http.NotFound(w, r)
					return
				}
				var body map[string]any
				switch r.URL.Path {
				case "/apis/apiextensions.k8s.io/v1/customresourcedefinitions/sandboxes.agents.x-k8s.io":
					body = map[string]any{"apiVersion": "apiextensions.k8s.io/v1", "kind": "CustomResourceDefinition",
						"metadata": map[string]any{"name": "sandboxes.agents.x-k8s.io"},
						"spec":     map[string]any{"versions": []any{map[string]any{"name": "v1beta1", "served": true}}}}
				case "/apis/apps/v1/namespaces/agent-sandbox-system/deployments/agent-sandbox-controller":
					body = map[string]any{"apiVersion": "apps/v1", "kind": "Deployment",
						"metadata": map[string]any{"name": "agent-sandbox-controller", "namespace": "agent-sandbox-system"},
						"status":   map[string]any{"availableReplicas": 1}}
				case sandboxes, "/api/v1/namespaces/legion/pods", "/api/v1/namespaces/legion/services":
					version, kind := "v1", "Pod"
					switch r.URL.Path {
					case sandboxes:
						version, kind = "agents.x-k8s.io/v1beta1", "Sandbox"
					case "/api/v1/namespaces/legion/services":
						kind = "Service"
					}
					if r.URL.Query().Get("watch") == "true" {
						if r.URL.Query().Get("sendInitialEvents") == "true" {
							_ = json.NewEncoder(w).Encode(map[string]any{
								"type": "BOOKMARK",
								"object": map[string]any{"apiVersion": version, "kind": kind,
									"metadata": map[string]any{"resourceVersion": "1", "annotations": map[string]string{"k8s.io/initial-events-end": "true"}}},
							})
						}
						w.(http.Flusher).Flush()
						<-r.Context().Done()
						return
					}
					body = map[string]any{"apiVersion": version, "kind": kind + "List",
						"metadata": map[string]any{"resourceVersion": "1"}, "items": []any{}}
				default:
					t.Errorf("unexpected cluster read %s %s", r.Method, r.URL)
					http.NotFound(w, r)
					return
				}
				_ = json.NewEncoder(w).Encode(body)
			}))
			t.Cleanup(cluster.Close)

			config := kubernetesCheckConfig(t, "")
			dir := filepath.Dir(config)
			body, err := os.ReadFile(config)
			if err != nil {
				t.Fatal(err)
			}
			body = bytes.ReplaceAll(body, []byte("DEMO"), []byte(project.Project))
			body = bytes.ReplaceAll(body, []byte("https://dispatch.internal.example"), []byte(dispatch.URL))
			kubeconfig := strings.Replace(checkConfigKubeconfig, "https://192.0.2.20:6443", cluster.URL, 1)
			for path, contents := range map[string][]byte{
				config:                               body,
				filepath.Join(dir, "kubeconfig"):     []byte(kubeconfig),
				filepath.Join(dir, "dispatch-token"): []byte(ownCredential + "\n"),
			} {
				if err := os.WriteFile(path, contents, 0o600); err != nil {
					t.Fatal(err)
				}
			}

			var out, errb bytes.Buffer
			code := run(ctx, []string{"legion", "probe-boot", "--config", config}, &out, &errb)

			if code != 1 || out.Len() != 0 || errb.Len() == 0 {
				t.Errorf("exit code = %d, stdout %q, stderr %q; want a refusal and no OK line", code, out.String(), errb.String())
			}
			if privacyReads.Load() == 0 {
				t.Errorf("no project privacy read with the daemon's own credential; stderr %q", errb.String())
			}
			if n := probeCreates.Load(); n != 0 {
				t.Errorf("%s project sent %d probe Sandbox creates, want none", state, n)
			} else if err := ctx.Err(); err != nil {
				t.Errorf("probe-boot returned on its context instead of refusing project privacy: %v", err)
			}
			mu.Lock()
			defer mu.Unlock()
			for _, want := range []string{
				"GET /apis/apiextensions.k8s.io/v1/customresourcedefinitions/sandboxes.agents.x-k8s.io",
				"GET /apis/apps/v1/namespaces/agent-sandbox-system/deployments/agent-sandbox-controller",
				"GET " + sandboxes,
			} {
				if !slices.Contains(requested, want) {
					t.Errorf("cluster prerequisite %s was not checked; requests %v; stderr %q", want, requested, errb.String())
				}
			}
		})
	}
}
