//go:build gcpautomation

package gcp_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	kubernetes "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes"
	"github.com/pulumi/pulumi/sdk/v3/go/auto"
	"github.com/pulumi/pulumi/sdk/v3/go/auto/optpreview"
	"github.com/pulumi/pulumi/sdk/v3/go/auto/optup"
	"github.com/pulumi/pulumi/sdk/v3/go/common/tokens"
	"github.com/pulumi/pulumi/sdk/v3/go/common/workspace"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/cybermonklabs/legion/packages/envoy/infra/gcp"
	"github.com/cybermonklabs/legion/packages/envoy/infra/internal/natschart"
	"github.com/cybermonklabs/legion/packages/envoy/infra/nats"
)

func TestFinalHelmConfigMapRefusesUnsafeClosedLimitBeforeAPI(t *testing.T) {
	t.Cleanup(func() { require.NoError(t, natschart.Close()) })
	plugins := pulumiPlugins(t)
	for _, location := range []string{"nats.conf", "auth.conf"} {
		t.Run(location, func(t *testing.T) {
			t.Parallel()
			fixture := &closedLimitAPI{objects: map[string]map[string]any{}}
			api := httptest.NewServer(fixture)
			defer api.Close()
			unsafe := false
			program := func(ctx *pulumi.Context) error {
				provider, err := kubernetes.NewProvider(ctx, "fixture", &kubernetes.ProviderArgs{
					Kubeconfig:            pulumi.String(fmt.Sprintf("apiVersion: v1\nkind: Config\nclusters:\n- name: fixture\n  cluster:\n    server: %s\ncontexts:\n- name: fixture\n  context:\n    cluster: fixture\n    user: fixture\ncurrent-context: fixture\nusers:\n- name: fixture\n  user:\n    token: fixture\n", api.URL)),
					EnableServerSideApply: pulumi.Bool(true), EnableConfigMapMutable: pulumi.Bool(true),
				})
				if err != nil {
					return err
				}
				return gcp.RegisterClusteredHubChart(ctx, closedLimitHubArgs(), func(values pulumi.Map) {
					if unsafe {
						if location == "nats.conf" {
							values["config"].(pulumi.Map)["merge"].(pulumi.Map)["max_closed_clients"] = pulumi.Int(9999)
						} else {
							data := values["configMap"].(pulumi.Map)["merge"].(pulumi.Map)["data"].(pulumi.Map)
							data["auth.conf"] = pulumi.String(string(data["auth.conf"].(pulumi.String)) + "max_closed_clients: 9999\n")
						}
					}
					for _, key := range []string{"statefulSet", "service", "headlessService", "configMap", "podDisruptionBudget"} {
						entry := values[key]
						if entry == nil {
							entry = pulumi.Map{}
							values[key] = entry
						}
						m := entry.(pulumi.Map)
						merge, _ := m["merge"].(pulumi.Map)
						if merge == nil {
							merge = pulumi.Map{}
							m["merge"] = merge
						}
						metadata, _ := merge["metadata"].(pulumi.Map)
						if metadata == nil {
							metadata = pulumi.Map{}
							merge["metadata"] = metadata
						}
						annotations, _ := metadata["annotations"].(pulumi.Map)
						if annotations == nil {
							annotations = pulumi.Map{}
							metadata["annotations"] = annotations
						}
						annotations["pulumi.com/skipAwait"] = pulumi.String("true")
					}
				}, pulumi.Providers(provider))
			}
			stack := newPulumiStack(t, plugins, "closed-limit", program)
			_, err := stack.Up(t.Context(), optup.Parallel(1))
			require.NoError(t, err, "the safe real Chart must reach the API before refusal can prove a boundary")
			fixture.mu.Lock()
			safeWrites := fixture.configWrites
			fixture.mu.Unlock()
			require.Positive(t, safeWrites)
			unsafe = true
			_, err = stack.Preview(t.Context(), optpreview.Diff())
			require.ErrorContains(t, err, "max_closed_clients")
			require.ErrorContains(t, err, "9999")
			_, err = stack.Up(t.Context(), optup.Parallel(1))
			require.ErrorContains(t, err, "max_closed_clients")
			require.ErrorContains(t, err, "9999")
			fixture.mu.Lock()
			defer fixture.mu.Unlock()
			require.Equal(t, safeWrites, fixture.configWrites, "neither preview nor update may forward the unsafe ConfigMap")
			require.Zero(t, fixture.unsafeWrites)
		})
	}
}

func pulumiPlugins(t *testing.T) string {
	t.Helper()
	plugin := os.Getenv("ENVOY_INFRA_KUBERNETES_PLUGIN")
	require.NotEmpty(t, plugin, "the target must declare the pinned Kubernetes v4.35.0 provider")
	if runfiles := os.Getenv("TEST_SRCDIR"); runfiles != "" && !filepath.IsAbs(plugin) {
		plugin = filepath.Join(runfiles, plugin)
	}
	home := t.TempDir()
	install := exec.CommandContext(t.Context(), "pulumi", "plugin", "install", "resource", "kubernetes", "v4.35.0", "--file", plugin)
	install.Env = append(os.Environ(), "PULUMI_HOME="+home, "PULUMI_DISABLE_AUTOMATIC_PLUGIN_ACQUISITION=true", "PULUMI_SKIP_UPDATE_CHECK=true")
	output, err := install.CombinedOutput()
	require.NoError(t, err, "%s", output)
	return filepath.Join(home, "plugins")
}

func newPulumiStack(t *testing.T, plugins, project string, program pulumi.RunFunc) auto.Stack {
	t.Helper()
	home := t.TempDir()
	require.NoError(t, os.Symlink(plugins, filepath.Join(home, "plugins")))
	command, err := auto.NewPulumiCommand(nil)
	require.NoError(t, err)
	ws, err := auto.NewLocalWorkspace(t.Context(), auto.Pulumi(withoutOutputsAndHistory{command}), auto.Program(program), auto.WorkDir(t.TempDir()),
		auto.Project(workspace.Project{Name: tokens.PackageName(project), Runtime: workspace.NewProjectRuntimeInfo("go", nil)}),
		auto.EnvVars(map[string]string{
			"PULUMI_HOME": home, "PULUMI_BACKEND_URL": "file://" + t.TempDir(), "PULUMI_CONFIG_PASSPHRASE": "test",
			"PULUMI_DISABLE_AUTOMATIC_PLUGIN_ACQUISITION": "true", "PULUMI_DISABLE_REGISTRY_RESOLVE": "true",
			"PULUMI_IGNORE_AMBIENT_PLUGINS": "true", "PULUMI_SKIP_UPDATE_CHECK": "true",
		}))
	require.NoError(t, err)
	stack, err := auto.NewStack(t.Context(), "test", ws)
	require.NoError(t, err)
	return stack
}

type withoutOutputsAndHistory struct{ auto.PulumiCommand }

func (c withoutOutputsAndHistory) Run(ctx context.Context, dir string, stdin io.Reader, stdout, stderr []io.Writer, env []string, args ...string) (string, string, int, error) {
	if len(args) > 1 && args[0] == "stack" {
		switch args[1] {
		case "output":
			return "{}", "", 0, nil
		case "history":
			return "[]", "", 0, nil
		}
	}
	return c.PulumiCommand.Run(ctx, dir, stdin, stdout, stderr, env, args...)
}

type closedLimitAPI struct {
	mu           sync.Mutex
	objects      map[string]map[string]any
	configWrites int
	unsafeWrites int
}

func closedLimitHubArgs() *gcp.ClusteredNatsHubArgs {
	return &gcp.ClusteredNatsHubArgs{
		Kubeconfig: pulumi.String("apiVersion: v1\nkind: Config\n"),
		Namespace:  "envoy", Name: "envoy-nats", ServiceName: "envoy-nats",
		NatsImage:        "example.invalid/nats@sha256:" + strings.Repeat("1", 64),
		ReloaderImage:    "example.invalid/reloader@sha256:" + strings.Repeat("2", 64),
		ExporterImage:    "example.invalid/exporter@sha256:" + strings.Repeat("3", 64),
		ClientNamespaces: []string{"envoy"},
		Users: []gcp.NATSUserArgs{{
			Name: "example-user",
			NKey: "UD5BKU3BU7COAOUCXHGXWOSLNVLL4TEXCWPJHDUQE4C47ZNOYFOZVKUN",
			Permissions: &gcp.PermissionsArgs{
				Publish:   nats.RulesArgs{Allow: []string{"example.>"}},
				Subscribe: nats.RulesArgs{Allow: []string{"_INBOX.>"}},
			},
		}},
	}
}

func (a *closedLimitAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	write := func(value any) { _ = json.NewEncoder(w).Encode(value) }
	switch r.URL.Path {
	case "/version":
		write(map[string]string{"major": "1", "minor": "35", "gitVersion": "v1.35.0"})
		return
	case "/api":
		write(map[string]any{"kind": "APIVersions", "apiVersion": "v1", "versions": []string{"v1"}})
		return
	case "/apis":
		var groups []any
		for _, group := range []string{"apps", "policy"} {
			groups = append(groups, map[string]any{"name": group, "versions": []any{map[string]string{"groupVersion": group + "/v1", "version": "v1"}}, "preferredVersion": map[string]string{"groupVersion": group + "/v1", "version": "v1"}})
		}
		write(map[string]any{"kind": "APIGroupList", "apiVersion": "v1", "groups": groups})
		return
	case "/api/v1", "/apis/apps/v1", "/apis/policy/v1":
		group := strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, "/apis/"), "/api/")
		kinds := map[string]string{"configmaps": "ConfigMap", "services": "Service", "namespaces": "Namespace", "pods": "Pod", "persistentvolumeclaims": "PersistentVolumeClaim"}
		if group == "apps/v1" {
			kinds = map[string]string{"statefulsets": "StatefulSet"}
		}
		if group == "policy/v1" {
			kinds = map[string]string{"poddisruptionbudgets": "PodDisruptionBudget"}
		}
		var resources []any
		for name, kind := range kinds {
			resources = append(resources, map[string]any{"name": name, "singularName": "", "namespaced": kind != "Namespace", "kind": kind, "verbs": []string{"get", "list", "create", "update", "patch", "delete", "watch"}})
		}
		write(map[string]any{"kind": "APIResourceList", "apiVersion": "v1", "groupVersion": group, "resources": resources})
		return
	case "/openapi/v2":
		w.Header().Set("Content-Type", "application/octet-stream")
		return
	}
	if r.Method == http.MethodDelete {
		delete(a.objects, r.URL.Path)
		write(map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Success", "code": 200})
		return
	}
	if r.Method == http.MethodPost || r.Method == http.MethodPatch || r.Method == http.MethodPut {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		var object map[string]any
		if err := json.Unmarshal(body, &object); err != nil {
			if err := yaml.Unmarshal(body, &object); err != nil {
				http.Error(w, err.Error(), 400)
				return
			}
		}
		metadata, _ := object["metadata"].(map[string]any)
		if metadata == nil {
			http.Error(w, "missing metadata", 400)
			return
		}
		name, _ := metadata["name"].(string)
		metadata["uid"], metadata["resourceVersion"], metadata["generation"] = "fixture-"+name, "1", 1
		path := r.URL.Path
		if r.Method == http.MethodPost {
			path += "/" + name
		}
		if object["kind"] == "ConfigMap" {
			a.configWrites++
			if strings.Contains(string(body), "9999") {
				a.unsafeWrites++
			}
		}
		a.objects[path] = object
		write(object)
		return
	}
	if object, ok := a.objects[r.URL.Path]; ok {
		write(object)
		return
	}
	if r.Method == http.MethodGet && !strings.Contains(r.URL.Path, "-config") && strings.HasSuffix(r.URL.Path, "s") {
		write(map[string]any{"apiVersion": "v1", "kind": "List", "items": []any{}})
		return
	}
	w.WriteHeader(http.StatusNotFound)
	write(map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "NotFound", "code": 404})
}
