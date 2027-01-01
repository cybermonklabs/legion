//go:build natslive

package gcp_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
	"github.com/cybermonklabs/legion/packages/envoy/infra/gcp"
	"github.com/cybermonklabs/legion/packages/envoy/infra/hubfile"
	"github.com/cybermonklabs/legion/packages/envoy/infra/internal/kubeclient"
	"github.com/cybermonklabs/legion/packages/envoy/infra/nats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testport"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
	"github.com/cybermonklabs/legion/packages/envoy/testcheckout"
	"github.com/cybermonklabs/legion/packages/envoy/testgo"
)

var (
	helmTool       = liveTool{binary: "helm", variable: "CLUSTERED_HUB_HELM", version: "v3.20.2", fetch: "helm", versionArgs: []string{"version", "--template", "{{.Version}}"}}
	natsServerTool = liveTool{binary: "nats-server", variable: "CLUSTERED_HUB_NATS_SERVER", version: "v2.15.4", module: "packages/envoy", path: "github.com/nats-io/nats-server/v2", pkg: "github.com/nats-io/nats-server/v2"}
	reloaderTool   = liveTool{binary: "nats-server-config-reloader", variable: "CLUSTERED_HUB_RELOADER", version: "v0.24.0", module: ".", path: "github.com/nats-io/nack", pkg: "github.com/nats-io/nack/cmd/nats-server-config-reloader"}
	exporterTool   = liveTool{binary: "prometheus-nats-exporter", variable: "CLUSTERED_HUB_EXPORTER", version: "v0.20.2", fetch: "prometheus-nats-exporter"}
)

const (
	clusteredHubChartSHA256 = "b209c62784b1b24c714d5ff6503b4c7dd948ec187d4222beee16b579f1258cc1"
)

type liveTool struct {
	binary, variable, version, fetch, module, path, pkg string
	versionArgs                                         []string
}

var fetchedVersion = regexp.MustCompile(`(?m)^fetch-ci-tool\.sh: \S+ (\S+), the \S+ row of`)

func installTool(ctx context.Context, dir string, tool liveTool) (string, error) {
	if path := os.Getenv(tool.variable); path != "" {
		info, err := os.Stat(path)
		if err != nil {
			return "", fmt.Errorf("%s names %s: %w", tool.variable, path, err)
		}
		if !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
			return "", fmt.Errorf("%s names %s, which is no executable file", tool.variable, path)
		}
		return path, nil
	}
	if os.Getenv("TEST_SRCDIR") != "" {
		return "", fmt.Errorf("%s names no program; under Bazel run these tests as //packages/envoy/infra/gcp:gcp_natslive_test, whose clustered_hub tool sets it", tool.variable)
	}
	if tool.versionArgs != nil {
		if onPath, err := exec.LookPath(tool.binary); err == nil {
			if out, err := exec.CommandContext(ctx, onPath, tool.versionArgs...).Output(); err == nil && strings.TrimSpace(string(out)) == tool.version {
				return onPath, nil
			}
		}
	}
	pkg, err := testcheckout.Find()
	if err != nil {
		return "", err
	}
	root := filepath.Join(pkg, "..", "..", "..", "..")
	path := filepath.Join(dir, tool.binary)
	if tool.fetch != "" {
		cmd := exec.CommandContext(ctx, "bash", filepath.Join(root, "scripts", "fetch-ci-tool.sh"), tool.fetch, path)
		out, err := cmd.CombinedOutput()
		if err != nil {
			return "", fmt.Errorf("scripts/fetch-ci-tool.sh %s: %v\n%s", tool.fetch, err, out)
		}
		m := fetchedVersion.FindSubmatch(out)
		if m == nil || "v"+string(m[1]) != tool.version {
			return "", fmt.Errorf("scripts/fetch-ci-tool.sh %s fetched another version than %s:\n%s", tool.fetch, tool.version, out)
		}
		return path, nil
	}
	module := filepath.Join(root, filepath.FromSlash(tool.module))
	list := exec.CommandContext(ctx, "go", "-C", module, "list", "-m", "-f", "{{.Version}}", tool.path)
	list.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=")
	pinned, err := testgo.Output(list)
	if err != nil {
		return "", fmt.Errorf("go list -m %s in %s: %v", tool.path, tool.module, err)
	}
	if got := strings.TrimSpace(string(pinned)); got != tool.version {
		return "", fmt.Errorf("%s/go.mod pins %s %s, and this test runs %s", tool.module, tool.path, got, tool.version)
	}
	args := []string{"-C", module, "build", "-o", path}
	if tool.path == natsServerTool.path {
		stamp, err := testgo.Output(exec.CommandContext(ctx, "bash", filepath.Join(module, "scripts", "nats-server-stamp.sh")))
		if err != nil {
			return "", fmt.Errorf("the flags of nats-server's stamp: %v", err)
		}
		args = append(args, strings.Split(strings.TrimSpace(string(stamp)), "\n")...)
	}
	build := exec.CommandContext(ctx, "go", append(args, tool.pkg)...)
	build.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=")
	if _, err := testgo.Output(build); err != nil {
		return "", fmt.Errorf("go build %s in %s: %v", tool.pkg, tool.module, err)
	}
	return path, nil
}

func hubFixturePath(t *testing.T, tool liveTool) string {
	t.Helper()
	path, err := installTool(gcp.UntilTheTestDeadline(t), t.TempDir(), tool)
	require.NoError(t, err)
	return path
}

type liveHubKeys struct {
	operatorSeed, operatorKey string
	hostSeed, hostKey         string
	sessionKey                string
}

func liveHubArgs(keys liveHubKeys) *gcp.ClusteredNatsHubArgs {
	args := clusteredArgs()
	args.ServiceName = "envoy-nats-client"
	args.StorageClassName = pulumi.StringRef("premium-rwo")
	args.DiskSizeGb = pulumi.IntRef(12)
	args.MaxFileStoreGb = pulumi.IntRef(8)
	args.PriorityClassName = pulumi.StringRef("envoy-critical")
	args.NatsComputeClassName = pulumi.StringRef("example-class")
	args.Users = []gcp.NATSUserArgs{
		{Name: "live-operator", NKey: keys.operatorKey, Permissions: &gcp.PermissionsArgs{
			Publish:   nats.RulesArgs{Allow: []string{">"}, Deny: core.RequiredDenySubjects()},
			Subscribe: nats.RulesArgs{Allow: []string{">"}, Deny: []string{"$SYS.>"}},
		}},
		{Name: "live-host", NKey: keys.hostKey, MachineID: pulumi.StringRef("live-host")},
	}
	args.SessionUser = &gcp.SessionUserArgs{Name: "live-sessions", NKey: keys.sessionKey}
	return args
}

func liveAuthConf(t *testing.T, args *gcp.ClusteredNatsHubArgs) string {
	t.Helper()
	s, err := gcp.ResolveClusteredNatsHub(args)
	require.NoError(t, err)
	return s.AuthConf
}

type clusteredHubRender struct {
	keys               liveHubKeys
	settings           gcp.ClusteredNatsHubSettings
	archive            string
	release, namespace string
	manifests          []map[string]any
	natsConf, authConf string
	configMap          string
}

var (
	renderMu sync.Mutex
	rendered *clusteredHubRender
)

func renderClusteredHub(t *testing.T) *clusteredHubRender {
	t.Helper()
	renderMu.Lock()
	defer renderMu.Unlock()
	if rendered != nil {
		return rendered
	}
	keys := newLiveHubKeys(t)
	rendered = renderClusteredHubArgs(t, keys, liveHubArgs(keys))
	return rendered
}

func newLiveHubKeys(t *testing.T) liveHubKeys {
	t.Helper()
	var keys liveHubKeys
	keys.operatorSeed, keys.operatorKey = testnats.User(t)
	keys.hostSeed, keys.hostKey = testnats.User(t)
	_, keys.sessionKey = testnats.User(t)
	return keys
}

func renderClusteredHubArgs(t *testing.T, keys liveHubKeys, args *gcp.ClusteredNatsHubArgs) *clusteredHubRender {
	t.Helper()
	settings, err := gcp.ResolveClusteredNatsHub(args)
	require.NoError(t, err)

	m := runClusteredHub(t, args)
	chart := m.One(t, chartType)
	release, namespace := chart.Inputs["name"].StringValue(), chart.Inputs["namespace"].StringValue()
	archive := chart.Inputs["chart"].StringValue()
	require.True(t, filepath.IsAbs(archive), "the Kubernetes provider needs an absolute path to the bundled chart")
	require.Equal(t, clusteredHubChartSHA256, fileSHA256(t, archive), "%s is the archive the chart index publishes", archive)

	r := &clusteredHubRender{
		keys: keys, settings: settings, archive: archive, release: release, namespace: namespace,
		manifests: helmTemplate(t, archive, release, namespace, chartValues(t, m)),
	}
	r.configMap = release + "-config"
	r.natsConf = dig(t, r.one(t, "ConfigMap", r.configMap), "data", "nats.conf").(string)
	for _, made := range m.Registrations() {
		if made.Type == configMapType && made.Name == release+"-file" {
			file := inputsOf(made)
			r.manifests, r.configMap = append(r.manifests, file), dig(t, file, "metadata", "name").(string)
		}
	}
	r.authConf = dig(t, r.one(t, "ConfigMap", r.configMap), "data", clusteredHubAuthConfKey).(string)
	t.Logf("helm %s rendered release %s in namespace %s from %s (sha256 %s) with the values of the hub's chart registration: %d manifests",
		helmTool.version, release, namespace, archive, clusteredHubChartSHA256, len(r.manifests))
	return r
}

func helmTemplate(t *testing.T, archive, release, namespace string, values any) []map[string]any {
	t.Helper()
	dir := t.TempDir()
	encoded, err := json.Marshal(values)
	require.NoError(t, err)
	valuesFile := filepath.Join(dir, "values.json")
	require.NoError(t, os.WriteFile(valuesFile, encoded, 0o600))
	helm, err := installTool(gcp.UntilTheTestDeadline(t), dir, helmTool)
	require.NoError(t, err)
	home := filepath.Join(dir, "helm-home")
	cmd := exec.CommandContext(gcp.ScriptContext(t), helm, "template", release, archive, "-n", namespace, "-f", valuesFile)
	cmd.Env = append(os.Environ(), "HELM_CACHE_HOME="+home, "HELM_CONFIG_HOME="+home, "HELM_DATA_HOME="+home)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	require.NoError(t, err, "helm template: %s", stderr.String())
	return decodeManifests(t, out)
}

const clusteredHubAuthConfKey = "auth.conf"

func fileSHA256(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func decodeManifests(t *testing.T, out []byte) []map[string]any {
	t.Helper()
	var manifests []map[string]any
	decoder := yaml.NewDecoder(bytes.NewReader(out))
	for {
		var doc map[string]any
		err := decoder.Decode(&doc)
		if errors.Is(err, io.EOF) {
			return manifests
		}
		require.NoError(t, err)
		if doc != nil {
			manifests = append(manifests, doc)
		}
	}
}

func (r *clusteredHubRender) one(t *testing.T, kind, name string) map[string]any {
	t.Helper()
	var found []map[string]any
	for _, m := range r.manifests {
		if m["kind"] == kind && dig(t, m, "metadata", "name") == name {
			found = append(found, m)
		}
	}
	require.Len(t, found, 1, "the rendering holds one %s %s", kind, name)
	return found[0]
}

func (r *clusteredHubRender) container(t *testing.T, name string) map[string]any {
	t.Helper()
	return podContainer(t, dig(t, r.one(t, "StatefulSet", r.release), "spec", "template").(map[string]any), name)
}

func stringMap(t *testing.T, v any) map[string]string {
	t.Helper()
	out := map[string]string{}
	for key, value := range v.(map[string]any) {
		s, ok := value.(string)
		require.True(t, ok, "%s is a string", key)
		out[key] = s
	}
	return out
}

func stringList(t *testing.T, v any) []string {
	t.Helper()
	var out []string
	for _, item := range v.([]any) {
		s, ok := item.(string)
		require.True(t, ok, "%v is a string", item)
		out = append(out, s)
	}
	return out
}

func TestClusteredNatsHubChartRendersWaitingItemsMetrics(t *testing.T) {
	t.Parallel()
	keys := newLiveHubKeys(t)
	accounts := accountLayoutArgs()
	accounts.AccountLayout = string(natslayout.StepFirstHold)
	for _, row := range []struct {
		name, account, volume string
		args                  *gcp.ClusteredNatsHubArgs
	}{
		{"without accounts", "$G", "config", liveHubArgs(keys)},
		{"with accounts", "JETSTREAM", hubfile.OwnVolume, accounts},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := row.args
			args.WaitingItemsMetricsImage = "example.invalid/envoy@sha256:" + strings.Repeat("3", 64)
			render := renderClusteredHubArgs(t, keys, args)
			container := render.container(t, "waiting-items-metrics")
			require.Equal(t, args.WaitingItemsMetricsImage, container["image"])
			require.Equal(t, []string{"/usr/local/bin/envoy-infra"}, stringList(t, container["command"]))
			require.Equal(t, []string{"waiting-items-metrics", "--monitor", "http://127.0.0.1:8222", "--account", row.account, "--listen", ":7778"}, stringList(t, container["args"]))
			require.Equal(t, []any{map[string]any{"name": "waiting-metrics", "containerPort": 7778}}, container["ports"])
			require.Equal(t, "25m", dig(t, container, "resources", "requests", "cpu"))
			require.Equal(t, "64Mi", dig(t, container, "resources", "limits", "memory"))
			require.Equal(t, true, dig(t, container, "securityContext", "readOnlyRootFilesystem"))
			require.Equal(t, true, dig(t, container, "securityContext", "runAsNonRoot"))
			require.NotContains(t, container, "env")
			require.NotContains(t, container, "volumeMounts")
			requireTheChartMountsTheHubsFile(t, render, row.volume)
		})
	}
}

// hubfile finds the hub's file only by the volume's name, one for each form of the file. So the servers
// must run what that volume holds, and a chart that mounts it in another form would make each read refuse
// every hub. The test's server names each object's namespace, as the API server does and the chart does not.
func TestTheHubsFileIsTheOneThatTheChartMounts(t *testing.T) {
	t.Parallel()
	accounts := accountLayoutArgs()
	accounts.AccountLayout = string(natslayout.StepFirstHold)
	accounts.Websocket = &gcp.ClusteredHubWebsocketArgs{Hostname: "nats.internal.example", TLSSecretName: "nats-websocket-tls"}
	for _, row := range []struct {
		name   string
		volume string
		render func(t *testing.T) *clusteredHubRender
	}{
		{"without accounts", "config", renderClusteredHub},
		{"with accounts", hubfile.OwnVolume, func(t *testing.T) *clusteredHubRender { return renderClusteredHubArgs(t, liveHubKeys{}, accounts) }},
	} {
		t.Run(row.name, func(t *testing.T) { requireTheChartMountsTheHubsFile(t, row.render(t), row.volume) })
	}
}

func requireTheChartMountsTheHubsFile(t *testing.T, r *clusteredHubRender, volume string) {
	t.Helper()
	server := r.container(t, "nats")
	args := stringList(t, server["args"])
	at := slices.Index(args, "--config")
	require.True(t, at >= 0 && at+1 < len(args), "the server is given its file by --config: %q", args)
	mounted := map[string]any{"name": volume, "mountPath": path.Dir(args[at+1])}
	require.Contains(t, server["volumeMounts"], mounted, "the server's file is in the volume that hubfile reads")
	reloader := r.container(t, "reloader")
	require.Contains(t, reloader["volumeMounts"], mounted, "the reloader watches the server's file")
	watched := stringList(t, reloader["args"])
	for i, arg := range watched[:len(watched)-1] {
		if arg != "-config" {
			continue
		}
		require.True(t, slices.ContainsFunc(reloader["volumeMounts"].([]any), func(mount any) bool {
			within := strings.HasPrefix(watched[i+1], mount.(map[string]any)["mountPath"].(string)+"/")
			return within && slices.ContainsFunc(server["volumeMounts"].([]any), func(servers any) bool { return reflect.DeepEqual(mount, servers) })
		}), "the reloader has %s in the volume and at the path that the server has", watched[i+1])
	}
	served := func(kind, name string) map[string]any {
		object := maps.Clone(r.one(t, kind, name))
		metadata := maps.Clone(object["metadata"].(map[string]any))
		metadata["namespace"] = r.namespace
		object["metadata"] = metadata
		return object
	}
	objects := map[string]map[string]any{
		"/apis/apps/v1/namespaces/" + r.namespace + "/statefulsets/" + r.release: served("StatefulSet", r.release),
		"/api/v1/namespaces/" + r.namespace + "/configmaps/" + r.configMap:       served("ConfigMap", r.configMap),
	}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		object, held := objects[request.URL.Path]
		if !held {
			http.NotFound(w, request)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(object)
	}))
	t.Cleanup(api.Close)
	client, err := kubeclient.Open(fmt.Sprintf(`{"apiVersion": "v1", "kind": "Config", "current-context": "hub", "contexts": [{"name": "hub", "context": {"cluster": "hub", "user": "hub"}}],
		"clusters": [{"name": "hub", "cluster": {"server": %q}}], "users": [{"name": "hub", "user": {"token": "example-token"}}]}`, api.URL))
	require.NoError(t, err)
	file, err := hubfile.Now(testwait.Context(t), client, r.namespace, r.release)
	require.NoError(t, err)
	require.Equal(t, hubfile.File{ConfigMap: r.configMap, AuthConf: r.authConf, NatsConf: r.natsConf}, file)
}

// If this test fails because it is brittle, delete it.
func TestClusteredNatsHubChart(t *testing.T) {
	t.Parallel()
	r := renderClusteredHub(t)
	s := r.settings
	t.Logf("chart archive %s sha256 %s", r.archive, clusteredHubChartSHA256)

	var kinds []string
	for _, m := range r.manifests {
		kinds = append(kinds, fmt.Sprintf("%s %s", m["kind"], dig(t, m, "metadata", "name")))
	}
	t.Logf("rendered: %s", strings.Join(kinds, ", "))
	require.ElementsMatch(t, []string{
		"StatefulSet " + s.Name, "Service " + s.ServiceName, "Service " + s.Name + "-headless",
		"ConfigMap " + s.Name + "-config", "PodDisruptionBudget " + s.Name,
	}, kinds, "no nats-box Deployment, no test Pod, nothing else")

	statefulSet := r.one(t, "StatefulSet", s.Name)
	require.EqualValues(t, 3, dig(t, statefulSet, "spec", "replicas"))
	require.Equal(t, s.PodSelector, stringMap(t, dig(t, statefulSet, "spec", "selector", "matchLabels")),
		"the hub's selector is the StatefulSet's")
	configMap := r.one(t, "ConfigMap", s.Name+"-config")
	require.Contains(t, dig(t, configMap, "data").(map[string]any), "auth.conf")
	require.Contains(t, dig(t, configMap, "data").(map[string]any), "nats.conf")
	require.Equal(t, "/namespaces/"+r.namespace+"/ConfigMap/"+s.Name+"-config",
		dig(t, statefulSet, "metadata", "annotations", "config.kubernetes.io/depends-on"),
		"the StatefulSet is applied after the ConfigMap holding nats.conf and auth.conf")
	pod := dig(t, statefulSet, "spec", "template")
	spread := dig(t, pod, "spec", "topologySpreadConstraints").([]any)
	require.Len(t, spread, 1)
	require.Equal(t, "topology.kubernetes.io/zone", dig(t, spread[0], "topologyKey"))
	require.EqualValues(t, 1, dig(t, spread[0], "maxSkew"))
	require.EqualValues(t, 3, dig(t, spread[0], "minDomains"))
	require.Equal(t, "DoNotSchedule", dig(t, spread[0], "whenUnsatisfiable"))
	require.Equal(t, s.PodSelector, stringMap(t, dig(t, spread[0], "labelSelector", "matchLabels")))

	claims := dig(t, statefulSet, "spec", "volumeClaimTemplates").([]any)
	require.Len(t, claims, 1)
	require.Equal(t, fmt.Sprintf("%dGi", s.DiskSizeGb), dig(t, claims[0], "spec", "resources", "requests", "storage"))
	require.Equal(t, s.StorageClassName, dig(t, claims[0], "spec", "storageClassName"))

	var names []string
	for _, c := range dig(t, pod, "spec", "containers").([]any) {
		names = append(names, c.(map[string]any)["name"].(string))
	}
	require.Equal(t, []string{"nats", "reloader", "prom-exporter"}, names)
	require.Equal(t, s.NatsImage, r.container(t, "nats")["image"])
	require.Equal(t, s.ReloaderImage, r.container(t, "reloader")["image"])
	require.Equal(t, s.ExporterImage, r.container(t, "prom-exporter")["image"])
	require.Equal(t, "2Gi", s.NatsMemory)
	require.Equal(t, "2Gi", dig(t, r.container(t, "nats"), "resources", "limits", "memory"))
	require.Contains(t, r.container(t, "nats")["env"], map[string]any{"name": "GOMEMLIMIT", "value": "1638MiB"})
	require.Equal(t, []string{
		"-pid", "/var/run/nats/nats.pid", "-config", "/etc/nats-config/nats.conf", "-config", "/etc/nats-config/auth.conf",
	}, stringList(t, r.container(t, "reloader")["args"]), "the reloader watches auth.conf beside nats.conf")
	require.Equal(t, []any{map[string]any{"name": "prom-metrics", "containerPort": 7777}},
		r.container(t, "prom-exporter")["ports"], "the exporter's port is the one the PodMonitoring scrapes")

	annotations := dig(t, pod, "metadata", "annotations").(map[string]any)
	require.NotContains(t, annotations, "checksum/config")
	denyRender, err := core.DenyRenderDigestOf([]byte(s.AuthConf))
	require.NoError(t, err)
	require.Equal(t, map[string]any{
		"envoy-infra.sjawhar.dev/no-auth-user":   r.keys.sessionKey,
		"envoy-infra.sjawhar.dev/max-file-store": fmt.Sprintf("%dGi", s.MaxFileStoreGb),
		"envoy-infra.sjawhar.dev/deny-render":    denyRender,
	}, annotations, "the values nats-server cannot reload, and the render's denies, roll the pods")
	require.Equal(t, s.PriorityClassName, dig(t, pod, "spec", "priorityClassName"))
	require.Equal(t, map[string]any{"cloud.google.com/compute-class": "example-class"}, dig(t, pod, "spec", "nodeSelector"))
	require.Equal(t, map[string]any{
		"httpGet":             map[string]any{"path": "/healthz", "port": "monitor"},
		"initialDelaySeconds": 10, "timeoutSeconds": 5, "periodSeconds": 10, "successThreshold": 1, "failureThreshold": 540,
	}, r.container(t, "nats")["startupProbe"])

	require.Equal(t, s.AuthConf, r.authConf, "the ConfigMap's auth.conf is the hub's rendering")
	require.Regexp(t, `(?m)^\s*include auth\.conf;$`, r.natsConf)
	compact := strings.Join(strings.Fields(r.natsConf), "")
	var routes []string
	for i := range 3 {
		routes = append(routes, fmt.Sprintf(`"nats://%s-%d.%s-headless:6222"`, s.Name, i, s.Name))
	}
	require.Contains(t, compact, fmt.Sprintf(`"cluster":{"name":%q,"no_advertise":true,"port":6222,"routes":[%s]}`, s.Name, strings.Join(routes, ",")))
	require.Contains(t, compact, fmt.Sprintf(`"jetstream":{"max_file_store":%dGi,"max_memory_store":0,"store_dir":"/data"}`, s.MaxFileStoreGb))
	t.Logf("nats.conf:\n%s", r.natsConf)

	values := chartValues(t, runClusteredHub(t, liveHubArgs(r.keys)))
	values["config"].(map[string]any)["jetstream"].(map[string]any)["merge"] = map[string]any{"domain": "hub"}
	var domainConf string
	for _, manifest := range helmTemplate(t, r.archive, r.release, r.namespace, values) {
		if manifest["kind"] == "ConfigMap" && dig(t, manifest, "metadata", "name") == r.release+"-config" {
			domainConf = dig(t, manifest, "data", "nats.conf").(string)
		}
	}
	require.Contains(t, strings.Join(strings.Fields(domainConf), ""), `"domain":"hub"`, "the fixture's domain reaches nats.conf:\n%s", domainConf)

	budget := r.one(t, "PodDisruptionBudget", s.Name)
	require.EqualValues(t, 1, dig(t, budget, "spec", "maxUnavailable"))
	require.Equal(t, s.PodSelector, stringMap(t, dig(t, budget, "spec", "selector", "matchLabels")), "the hub's selector is the budget's")

	service := r.one(t, "Service", s.ServiceName)
	require.Equal(t, s.PodSelector, stringMap(t, dig(t, service, "spec", "selector")), "the hub's selector is the client Service's")
	ports := dig(t, service, "spec", "ports").([]any)
	require.Len(t, ports, 1, "the client Service exposes one port")
	require.Equal(t, "nats", dig(t, ports[0], "name"))
	require.EqualValues(t, 4222, dig(t, ports[0], "port"))
}

type hubServer struct {
	name                   string
	dir                    string
	host                   string
	client, monitor, route int
	binary                 string
	podArgs, env           []string
	peers                  []*hubServer
	routeURLs              []string
	proc                   *cmdtest.Process
	reloader               *cmdtest.Process
}

func (r *clusteredHubRender) newHubServer(t *testing.T, name, binary, natsConf, host string, ports []int) *hubServer {
	t.Helper()
	s := &hubServer{name: name, dir: t.TempDir(), binary: binary, host: host, client: ports[0], monitor: ports[1], route: ports[2]}
	storeDir := `"store_dir": "/data"`
	require.Equal(t, 1, strings.Count(natsConf, storeDir), "the rendered nats.conf sets %s once", storeDir)
	natsConf = strings.Replace(natsConf, storeDir, fmt.Sprintf(`"store_dir": %q`, filepath.Join(s.dir, "data")), 1)
	require.NoError(t, os.WriteFile(filepath.Join(s.dir, "nats.conf"), []byte(natsConf), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(s.dir, clusteredHubAuthConfKey), []byte(r.authConf), 0o600))
	s.podArgs = podArgs(t, stringList(t, r.container(t, "nats")["args"]), map[string]string{"/etc/nats-config/": s.dir + "/"})
	require.Contains(t, r.container(t, "nats")["env"], map[string]any{"name": "SERVER_NAME", "value": "$(POD_NAME)"},
		"each server is named after its pod")
	s.env = []string{"SERVER_NAME=" + s.name}
	return s
}

func (s *hubServer) commandArgs() []string {
	routes := s.routeURLs
	if routes == nil {
		for _, peer := range s.peers {
			routes = append(routes, "nats://"+net.JoinHostPort(peer.host, strconv.Itoa(peer.route)))
		}
	}
	return append(slices.Clone(s.podArgs),
		"-D",
		"-a", s.host,
		"-p", strconv.Itoa(s.client),
		"-m", strconv.Itoa(s.monitor),
		"--cluster", "nats://"+net.JoinHostPort(s.host, strconv.Itoa(s.route)),
		"--routes", strings.Join(routes, ","),
		"-P", filepath.Join(s.dir, "nats.pid"),
	)
}

func routeRemotesAt(host string, monitor int) (map[string]bool, error) {
	var routez struct {
		Routes []struct {
			RemoteName string `json:"remote_name"`
		} `json:"routes"`
	}
	if err := getJSON("http://"+net.JoinHostPort(host, strconv.Itoa(monitor))+"/routez", &routez); err != nil {
		return nil, err
	}
	remotes := map[string]bool{}
	for _, route := range routez.Routes {
		remotes[route.RemoteName] = true
	}
	return remotes, nil
}

func (s *hubServer) routeRemotes() (map[string]bool, error) { return routeRemotesAt(s.host, s.monitor) }

func (s *hubServer) start(t *testing.T) {
	t.Helper()
	require.NoError(t, s.tryStart(t))
}

func (s *hubServer) tryStart(t *testing.T) error {
	t.Helper()
	cmd := exec.Command(s.binary, s.commandArgs()...)
	cmd.Env = append(os.Environ(), s.env...)
	var err error
	s.proc, err = startReady(t, s.name, cmd, func(p *cmdtest.Process) error {
		if !strings.Contains(p.Output.String(), "Listening for route connections on "+net.JoinHostPort(s.host, strconv.Itoa(s.route))) {
			return errors.New("not listening yet")
		}
		return nil
	})
	return err
}

func startHubServers(t *testing.T, what, host string, n int, build func(ports []int) []*hubServer) []*hubServer {
	t.Helper()
	var servers []*hubServer
	startFirstTime(t, what, func() ([]*cmdtest.Process, error) {
		servers = build(reservePortsOn(t, host, 3*n))
		started := make([]*cmdtest.Process, 0, len(servers))
		for _, s := range servers {
			err := s.tryStart(t)
			started = append(started, s.proc)
			if err != nil {
				return started, err
			}
		}
		return started, nil
	})
	return servers
}

func (r *clusteredHubRender) newHubCluster(t *testing.T, natsServer, host string, ports []int) []*hubServer {
	t.Helper()
	servers := make([]*hubServer, 3)
	for i := range servers {
		servers[i] = r.newHubServer(t, fmt.Sprintf("%s-%d", r.release, i), natsServer, r.natsConf, host, ports[3*i:3*i+3])
		servers[i].peers = servers
	}
	return servers
}

func startLogged(t *testing.T, name string, cmd *exec.Cmd) *cmdtest.Process {
	t.Helper()
	p := cmdtest.Start(t, name, cmd)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("%s output:\n%s", name, p.Output.String())
		}
	})
	return p
}

func reservePorts(t *testing.T, n int) []int {
	t.Helper()
	requireNoAutobindReuse(t)
	ports := make([]int, n)
	for i := range ports {
		ports[i] = reservePort(t)
	}
	return ports
}

const autobindReuseSetting = "/proc/sys/net/ipv4/ip_autobind_reuse"

func requireNoAutobindReuse(t *testing.T) {
	t.Helper()
	require.NoError(t, autobindReuseOff(autobindReuseSetting))
}

func autobindReuseOff(path string) error {
	value, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read net.ipv4.ip_autobind_reuse, which a port reservation depends on: %w", err)
	}
	if setting := strings.TrimSpace(string(value)); setting != "0" {
		return fmt.Errorf("net.ipv4.ip_autobind_reuse is %q. It must be 0 to exclude reserved endpoints from port-0 binds (see reservePorts)", setting)
	}
	return nil
}

func TestTheReservationsCheckReadsAMissingAutobindSettingAsZero(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	setting := func(name, value string) string {
		path := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(path, []byte(value), 0o600))
		return path
	}
	for _, row := range []struct {
		name, path, refusal string
	}{
		{"absent", filepath.Join(dir, "absent"), ""},
		{"0", setting("zero", "0\n"), ""},
		{"1", setting("one", "1\n"), `net.ipv4.ip_autobind_reuse is "1"`},
		{"unreadable", dir, "read net.ipv4.ip_autobind_reuse"},
	} {
		t.Run(row.name, func(t *testing.T) {
			err := autobindReuseOff(row.path)
			if row.refusal == "" {
				require.NoError(t, err, "the setting at %s", row.path)
				return
			}
			require.ErrorContains(t, err, row.refusal, "the setting at %s", row.path)
		})
	}
}

func reservePort(t *testing.T) int {
	t.Helper()
	fd, port, err := testport.Reserve(&syscall.SockaddrInet6{}, func(fd int) error {
		return syscall.SetsockoptInt(fd, syscall.IPPROTO_IPV6, syscall.IPV6_V6ONLY, 0)
	})
	require.NoError(t, err, "reserve a port the kernel chooses on every address")
	t.Cleanup(func() { _ = syscall.Close(fd) })
	return port
}

func reservePortsOn(t *testing.T, host string, n int) []int {
	t.Helper()
	requireNoAutobindReuse(t)
	ip := net.ParseIP(host).To4()
	require.NotNil(t, ip, "%q is no IPv4 address", host)
	addr := &syscall.SockaddrInet4{}
	copy(addr.Addr[:], ip)
	ports := make([]int, n)
	for i := range ports {
		fd, port, err := testport.Reserve(addr)
		require.NoError(t, err, "reserve a port the kernel chooses on %s", host)
		t.Cleanup(func() { _ = syscall.Close(fd) })
		ports[i] = port
	}
	return ports
}

func startReady(t *testing.T, name string, cmd *exec.Cmd, ready func(*cmdtest.Process) error) (*cmdtest.Process, error) {
	t.Helper()
	p := startLogged(t, name, cmd)
	if err := awaitReady(t, name, p, ready); err != nil {
		return p, fmt.Errorf("%s did not start: %w\n%s", name, err, p.Output.String())
	}
	return p, nil
}

func startFirstTime(t *testing.T, what string, attempt func() ([]*cmdtest.Process, error)) {
	t.Helper()
	err := testport.RetryAddressInUse(func() error {
		started, err := attempt()
		if err != nil {
			for _, p := range started {
				_ = p.Cmd.Process.Kill()
			}
			for _, p := range started {
				p.WaitExit(t, "the kill of a failed first start of "+what)
			}
		}
		return err
	})
	require.NoError(t, err, "the first start of %s", what)
}

func awaitReady(t *testing.T, name string, p *cmdtest.Process, ready func(*cmdtest.Process) error) error {
	t.Helper()
	return testwait.Until(t, name+" to be ready", func() (error, bool) {
		select {
		case <-p.Exited:
			return errors.New("the process exited"), true
		default:
		}
		err := ready(p)
		return err, err == nil
	})
}

func (s *hubServer) kill(t *testing.T) {
	t.Helper()
	require.NoError(t, s.proc.Cmd.Process.Signal(syscall.SIGKILL))
	s.proc.WaitExit(t, "SIGKILL")
}

func (s *hubServer) url() string { return "nats://" + net.JoinHostPort(s.host, strconv.Itoa(s.client)) }

func (s *hubServer) monitorJSON(path string, into any) error {
	return getJSON("http://"+net.JoinHostPort(s.host, strconv.Itoa(s.monitor))+path, into)
}

var monitorClient = &http.Client{
	Transport: http.DefaultTransport.(*http.Transport).Clone(),
	Timeout:   2 * time.Second,
}

func getJSON(url string, into any) error { return getJSONFrom(monitorClient, url, into) }

func requireJSON(t *testing.T, url string, into any) {
	t.Helper()
	client := &http.Client{Transport: monitorClient.Transport, Timeout: testwait.UntilGiveUp(t)}
	require.NoError(t, getJSONFrom(client, url, into))
}

func getJSONFrom(client *http.Client, url string, into any) error {
	resp, err := client.Get(url)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s: %s", url, resp.Status)
	}
	return json.NewDecoder(resp.Body).Decode(into)
}

func (s *hubServer) streamLastSeq(stream string) (uint64, error) {
	var jsz struct {
		Accounts []struct {
			Streams []struct {
				Name  string `json:"name"`
				State struct {
					LastSeq uint64 `json:"last_seq"`
				} `json:"state"`
			} `json:"stream_detail"`
		} `json:"account_details"`
	}
	if err := s.monitorJSON("/jsz?accounts=true&streams=true", &jsz); err != nil {
		return 0, err
	}
	for _, a := range jsz.Accounts {
		for _, st := range a.Streams {
			if st.Name == stream {
				return st.State.LastSeq, nil
			}
		}
	}
	return 0, fmt.Errorf("%s holds no copy of %s", s.name, stream)
}

func (s *hubServer) metaCluster() (leader string, size int, err error) {
	var jsz struct {
		Meta struct {
			Leader string `json:"leader"`
			Size   int    `json:"cluster_size"`
		} `json:"meta_cluster"`
	}
	if err := s.monitorJSON("/jsz", &jsz); err != nil {
		return "", 0, err
	}
	return jsz.Meta.Leader, jsz.Meta.Size, nil
}

func agreedMetaLeader(servers []*hubServer) (string, error) {
	agreed := ""
	for _, s := range servers {
		l, _, err := s.metaCluster()
		if err != nil {
			return "", err
		}
		if l == "" {
			return "", fmt.Errorf("%s names no JetStream meta leader", s.name)
		}
		if agreed != "" && l != agreed {
			return "", fmt.Errorf("the servers name the JetStream meta leaders %s and %s", agreed, l)
		}
		agreed = l
	}
	return agreed, nil
}

func (s *hubServer) authorizedUser(t *testing.T, conn *natsgo.Conn) string {
	t.Helper()
	cid, err := conn.GetClientID()
	require.NoError(t, err)
	var connz struct {
		Connections []struct {
			AuthorizedUser string `json:"authorized_user"`
		} `json:"connections"`
	}
	require.NoError(t, s.monitorJSON(fmt.Sprintf("/connz?auth=true&cid=%d", cid), &connz))
	require.Len(t, connz.Connections, 1, "%s has the connection %d", s.name, cid)
	return connz.Connections[0].AuthorizedUser
}

func (s *hubServer) count(text string) int { return strings.Count(s.proc.Output.String(), text) }

func within(t *testing.T, what string, check func() error) time.Duration {
	t.Helper()
	start := time.Now()
	_ = testwait.Until(t, what, func() (error, bool) {
		err := check()
		return err, err == nil
	})
	return time.Since(start)
}

func stepDownStreamLeader(conn *natsgo.Conn, stream, preferred string) (string, error) {
	body, err := json.Marshal(map[string]any{"placement": map[string]string{"preferred": preferred}})
	if err != nil {
		return "", err
	}
	msg, err := conn.Request("$JS.API.STREAM.LEADER.STEPDOWN."+stream, body, 2*time.Second)
	if err != nil {
		return "", err
	}
	return string(msg.Data), nil
}

func podArgs(t *testing.T, rendered []string, replace map[string]string) []string {
	t.Helper()
	args := slices.Clone(rendered)
	for old, local := range replace {
		found := false
		for i := range args {
			if strings.Contains(args[i], old) {
				args[i], found = strings.ReplaceAll(args[i], old, local), true
			}
		}
		require.True(t, found, "%q is in the rendered arguments %q", old, rendered)
	}
	return args
}

func seedOption(t *testing.T, seed string) natsgo.Option {
	t.Helper()
	user, err := nkeys.FromSeed([]byte(seed))
	require.NoError(t, err)
	public, err := user.PublicKey()
	require.NoError(t, err)
	return natsgo.Nkey(public, user.Sign)
}

func connectHub(t *testing.T, urls []string, seed string, opts ...natsgo.Option) *natsgo.Conn {
	t.Helper()
	servers := strings.Join(urls, ",")
	options := append([]natsgo.Option{
		seedOption(t, seed), natsgo.Timeout(time.Second), natsgo.MaxReconnects(-1), natsgo.ReconnectWait(100 * time.Millisecond),
	}, opts...)
	var conn *natsgo.Conn
	err := testwait.Until(t, "a connection to "+servers, func() (error, bool) {
		var err error
		conn, err = natsgo.Connect(servers, options...)
		var netErr net.Error
		late := (errors.As(err, &netErr) && netErr.Timeout()) || (err != nil && strings.Contains(strings.ToLower(err.Error()), "authentication timeout"))
		return err, !late
	})
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	return conn
}

func awaitViolation(t *testing.T, errs <-chan error, want string) {
	t.Helper()
	err := testwait.Receive(t, "the server's permissions violation for "+want, errs)
	require.ErrorIs(t, err, natsgo.ErrPermissionViolation)
	require.EqualError(t, err, "nats: permissions violation: Permissions Violation for "+want)
}

func writeAtomically(t *testing.T, path, text string) {
	t.Helper()
	tmp := path + ".new"
	require.NoError(t, os.WriteFile(tmp, []byte(text), 0o600))
	require.NoError(t, os.Rename(tmp, path))
}

var promLabel = regexp.MustCompile(`([a-zA-Z_][a-zA-Z0-9_]*)="((?:[^"\\]|\\.)*)"`)

func scrape(port int) ([]promSeries, error) {
	resp, err := monitorClient.Get(fmt.Sprintf("http://127.0.0.1:%d/metrics", port))
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	var series []promSeries
	for _, line := range strings.Split(string(body), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		s := promSeries{labels: map[string]string{}}
		var rest string
		if open := strings.IndexByte(line, '{'); open >= 0 {
			end := strings.LastIndexByte(line, '}')
			s.name, rest = line[:open], line[end+1:]
			for _, m := range promLabel.FindAllStringSubmatch(line[open+1:end], -1) {
				s.labels[m[1]] = m[2]
			}
		} else {
			s.name, rest, _ = strings.Cut(line, " ")
		}
		if s.value, err = strconv.ParseFloat(strings.Fields(rest)[0], 64); err != nil {
			return nil, fmt.Errorf("%q: %w", line, err)
		}
		series = append(series, s)
	}
	return series, nil
}

const lastSeqMetric = "nats_stream_last_seq"

func streamSeries(ports []int, stream string) ([]promSeries, error) {
	var out []promSeries
	for _, port := range ports {
		series, err := scrape(port)
		if err != nil {
			return nil, err
		}
		for _, s := range series {
			if s.labels["stream_name"] == stream {
				out = append(out, s)
			}
		}
	}
	return out, nil
}

func lastSeqs(series []promSeries) map[string]float64 {
	out := map[string]float64{}
	for _, s := range series {
		if s.name == lastSeqMetric {
			out[s.labels["server_name"]] = s.value
		}
	}
	return out
}

func seriesNames(series []promSeries) []string {
	var names []string
	for _, s := range series {
		if !slices.Contains(names, s.name) {
			names = append(names, s.name)
		}
	}
	sort.Strings(names)
	return names
}

func awaitLastSeqs(t *testing.T, ports []int, stream string, want int, value float64) map[string]float64 {
	t.Helper()
	var got map[string]float64
	within(t, fmt.Sprintf("%d %s series of %s at %v", want, lastSeqMetric, stream, value), func() error {
		series, err := streamSeries(ports, stream)
		if err != nil {
			return err
		}
		got = lastSeqs(series)
		if len(got) != want {
			return fmt.Errorf("%d series: %v", len(got), got)
		}
		for server, v := range got {
			if v != value {
				return fmt.Errorf("%s reports %v", server, v)
			}
		}
		return nil
	})
	return got
}

func startRenderedHub(t *testing.T, r *clusteredHubRender) ([]*hubServer, []string) {
	t.Helper()
	natsServer := hubFixturePath(t, natsServerTool)
	host := testport.LoopbackIP().String()
	servers := startHubServers(t, "the hub's three servers", host, 3, func(ports []int) []*hubServer {
		return r.newHubCluster(t, natsServer, host, ports)
	})
	for _, s := range servers {
		t.Logf("%s: nats-server %s", s.name, strings.Join(s.commandArgs(), " "))
	}
	urls := make([]string, len(servers))
	for i, s := range servers {
		urls[i] = s.url()
	}
	return servers, urls
}

func TestClusteredNatsHubCluster(t *testing.T) {
	t.Parallel()
	r := renderClusteredHub(t)
	servers, urls := startRenderedHub(t, r)
	exporter := hubFixturePath(t, exporterTool)
	byName := map[string]*hubServer{}
	for _, s := range servers {
		byName[s.name] = s
	}

	clusterName := regexp.MustCompile(`"cluster":\{"name":"([^"]+)"`).FindStringSubmatch(strings.Join(strings.Fields(r.natsConf), ""))
	require.Len(t, clusterName, 2, "the rendered nats.conf names its cluster")

	var metaLeader string
	formed := within(t, "the three servers form one cluster with a meta leader", func() error {
		leaders := map[string]bool{}
		for _, s := range servers {
			var varz struct {
				ServerName string `json:"server_name"`
				Cluster    struct {
					Name string `json:"name"`
				} `json:"cluster"`
			}
			if err := s.monitorJSON("/varz", &varz); err != nil {
				return err
			}
			if varz.ServerName != s.name || varz.Cluster.Name != clusterName[1] {
				return fmt.Errorf("%s's /varz names server %q in cluster %q", s.name, varz.ServerName, varz.Cluster.Name)
			}
			remotes, err := s.routeRemotes()
			if err != nil {
				return err
			}
			if len(remotes) != 2 || remotes[s.name] {
				return fmt.Errorf("%s routes to %v", s.name, remotes)
			}
			leader, size, err := s.metaCluster()
			if err != nil {
				return err
			}
			if leader == "" || size != 3 {
				return fmt.Errorf("%s's meta cluster: leader %q, size %d", s.name, leader, size)
			}
			leaders[leader] = true
			metaLeader = leader
		}
		if len(leaders) != 1 {
			return fmt.Errorf("the servers name meta leaders %v", leaders)
		}
		return nil
	})
	t.Logf("(a) cluster %q (from the rendered nats.conf, as each /varz reports it) formed in %s: each server routes to the other two; JetStream meta leader %s",
		clusterName[1], formed.Round(time.Millisecond), metaLeader)

	for _, s := range servers {
		conn, err := testnats.AwaitConnectSeed(t, s.url(), r.keys.hostSeed)
		require.NoError(t, err)
		require.Equal(t, r.keys.hostKey, s.authorizedUser(t, conn))
		conn.Close()
		t.Logf("(a) the keyed user live-host (core.HostPermissions) connected to %s as %s", s.name, r.keys.hostKey)
	}
	session := core.SessionPermissions().Publish.Allow
	allowed := strings.NewReplacer("*", "live", ">", "live").Replace(session[0])
	require.True(t, bus.SubjectContains(session[0], allowed))
	refused := "notifications.live"
	for _, pattern := range session {
		require.False(t, bus.SubjectContains(pattern, refused), "%s is outside core.SessionPermissions' publish grant", refused)
	}
	relay := bus.DeliverSubject("live")
	for _, s := range servers {
		errs := make(chan error, 16)
		conn, err := testnats.AwaitConnectSeed(t, s.url(), "", natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) { errs <- err }))
		require.NoError(t, err)
		require.Equal(t, r.keys.sessionKey, s.authorizedUser(t, conn), "a client with no credential is the session user")
		_, err = conn.SubscribeSync(relay)
		require.NoError(t, err)
		require.NoError(t, conn.Publish(allowed, nil))
		require.NoError(t, conn.Publish(refused, nil))
		awaitViolation(t, errs, fmt.Sprintf("Publish to %q", refused))
		_, err = conn.SubscribeSync(bus.NotificationTopicPrefix + ">")
		require.NoError(t, err)
		awaitViolation(t, errs, `Subscription to "`+bus.NotificationTopicPrefix+`>"`)
		conn.Close()
		t.Logf("(a) a client with no credential on %s became the session user %s, subscribed to %s, published to %s, and was refused a publish to %s and a subscribe to %s>",
			s.name, r.keys.sessionKey, relay, allowed, refused, bus.NotificationTopicPrefix)
	}

	const r3, messages = "LIVE_R3", 1000
	operator := connectHub(t, urls, r.keys.operatorSeed)
	js, err := operator.JetStream(natsgo.MaxWait(2 * time.Second))
	require.NoError(t, err)
	checks, err := operator.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	within(t, "the R3 stream is created", func() error {
		_, err := js.AddStream(&natsgo.StreamConfig{Name: r3, Subjects: []string{"live.r3"}, Replicas: 3, Storage: natsgo.FileStorage})
		return err
	})
	poll, err := operator.JetStream(natsgo.MaxWait(500 * time.Millisecond))
	require.NoError(t, err)
	streamLeaderOn := func(on natsgo.JetStreamContext) (string, error) {
		info, err := on.StreamInfo(r3)
		if err != nil {
			return "", err
		}
		if info.Cluster == nil || info.Cluster.Leader == "" {
			return "", errors.New("the stream has no leader")
		}
		return info.Cluster.Leader, nil
	}
	awaitCurrent := func(what string) time.Duration {
		return within(t, what, func() error {
			info, err := js.StreamInfo(r3)
			if err != nil {
				return err
			}
			if info.Cluster == nil || info.Cluster.Leader == "" || len(info.Cluster.Replicas) != 2 {
				return fmt.Errorf("cluster %+v", info.Cluster)
			}
			for _, p := range info.Cluster.Replicas {
				if !p.Current || p.Offline || p.Lag != 0 {
					return fmt.Errorf("the copy on %s: current %t, offline %t, lag %d", p.Name, p.Current, p.Offline, p.Lag)
				}
			}
			for _, s := range servers {
				last, err := s.streamLastSeq(r3)
				if err != nil {
					return err
				}
				if last != info.State.LastSeq {
					return fmt.Errorf("%s's copy ends at %d, the stream at %d", s.name, last, info.State.LastSeq)
				}
			}
			return nil
		})
	}

	forceCoLocated := func(what string) (meta string) {
		var first, answer string
		took := within(t, what, func() error {
			var err error
			meta, err = agreedMetaLeader(servers)
			if err != nil {
				return err
			}
			stream, err := streamLeaderOn(poll)
			if err != nil {
				return err
			}
			if first == "" {
				first = stream
			}
			if stream == meta {
				return nil
			}
			reply, err := stepDownStreamLeader(operator, r3, meta)
			if err != nil {
				return fmt.Errorf("%s leads %s and %s leads the JetStream meta group; the stepdown to %s got %v",
					stream, r3, meta, meta, err)
			}
			answer = reply
			return fmt.Errorf("%s leads %s and %s leads the JetStream meta group; the stepdown to %s answered %s",
				stream, r3, meta, meta, reply)
		})
		stepdown := "no stepdown was needed"
		if answer != "" {
			stepdown = "the last stepdown answered " + answer
		}
		t.Logf("(b) %s: %s led %s at the first look; %s leads the JetStream meta group and now leads %s too; %s; the loop took %s",
			what, first, r3, meta, r3, stepdown, took.Round(time.Millisecond))
		return meta
	}
	forceCoLocated("the JetStream meta leader leads " + r3 + " before the publisher starts")

	r3Info, err := checks.StreamInfo(r3)
	require.NoError(t, err)
	require.NotNil(t, r3Info.Cluster, "%s reports its cluster", r3)
	require.NotEmpty(t, r3Info.Cluster.RaftGroup, "%s names its Raft group", r3)
	group := r3Info.Cluster.RaftGroup

	publisher := connectHub(t, urls, r.keys.operatorSeed)
	pubJS, err := publisher.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	var acked, retries atomic.Int64
	published := make(chan error, 1)
	outstanding, resume := make(chan struct{}), make(chan struct{})
	const pauseAt = 200
	var firstAnswer atomic.Value
	var secondDuplicate atomic.Bool
	ctx := testwait.Context(t)
	go func() {
		for i := 1; i <= pauseAt+1; i++ {
			id := strconv.Itoa(i)
			if i == pauseAt+1 {
				msg := natsgo.NewMsg("live.r3")
				msg.Data = []byte(id)
				first, err := pubJS.PublishMsgAsync(msg, natsgo.MsgId(id))
				if err != nil {
					published <- fmt.Errorf("message %s could not be sent ahead of the kill: %w", id, err)
					return
				}
				close(outstanding)
				select {
				case <-resume:
				case <-ctx.Done():
					published <- fmt.Errorf("the publisher was never released past message %d", pauseAt)
					return
				}
				select {
				case <-first.Ok():
					firstAnswer.Store("acknowledged")
				case err := <-first.Err():
					firstAnswer.Store("refused: " + err.Error())
				default:
					firstAnswer.Store("unanswered")
				}
			}
			for {
				msg := natsgo.NewMsg("live.r3")
				msg.Data = []byte(id)
				ack, err := pubJS.PublishMsg(msg, natsgo.MsgId(id), natsgo.AckWait(2*time.Second))
				if err == nil {
					if i == pauseAt+1 {
						secondDuplicate.Store(ack.Duplicate)
					}
					break
				}
				if ctx.Err() != nil {
					published <- fmt.Errorf("message %s was unacknowledged when this binary ran out of time: %w", id, err)
					return
				}
				retries.Add(1)
				time.Sleep(50 * time.Millisecond)
			}
			acked.Store(int64(i))
		}
		var pending [messages - pauseAt - 1]natsgo.PubAckFuture
		for i := range pending {
			id := strconv.Itoa(pauseAt + 2 + i)
			future, err := pubJS.PublishAsync("live.r3", []byte(id), natsgo.MsgId(id))
			if err != nil {
				published <- fmt.Errorf("message %s could not be sent after recovery: %w", id, err)
				return
			}
			pending[i] = future
		}
		for i, future := range pending {
			select {
			case <-future.Ok():
				acked.Add(1)
			case err := <-future.Err():
				published <- fmt.Errorf("message %d was unacknowledged after recovery: %w", pauseAt+2+i, err)
				return
			case <-ctx.Done():
				published <- fmt.Errorf("%d of %d messages were acknowledged when the wait ended: %w", acked.Load(), messages, ctx.Err())
				return
			}
		}
		published <- nil
	}()
	select {
	case <-outstanding:
	case err := <-published:
		t.Fatalf("the publisher ended before message %d was outstanding: %v", pauseAt+1, err)
	case <-ctx.Done():
		t.Fatalf("message %d was not outstanding before this binary's waits gave up; %d acknowledged", pauseAt+1, acked.Load())
	}
	meta := forceCoLocated("the JetStream meta leader still leads " + r3 + " at the kill")
	leader, err := streamLeaderOn(checks)
	require.NoError(t, err)
	require.Equal(t, meta, leader, "the server about to be killed leads both %s and the JetStream meta group", r3)
	killed := byName[leader]
	require.NotNil(t, killed, "the stream leader %s is one of the servers", leader)
	const selfElected = "Self is new JetStream cluster metadata leader"
	survivors := make([]*hubServer, 0, len(servers)-1)
	elections := map[string]int{}
	for _, s := range servers {
		if s == killed {
			continue
		}
		survivors = append(survivors, s)
		elections[s.name] = s.count(selfElected)
	}
	killed.kill(t)
	killedAt := time.Now()
	t.Logf("(b) SIGKILL to %s, which led %s's Raft group %s, at %s",
		killed.name, r3, group, killedAt.Format("2006/01/02 15:04:05.000000"))
	atKill := acked.Load()
	require.EqualValues(t, pauseAt, atKill, "the leader dies mid-run: the publisher is held at message %d, with %d of %d acknowledged, while its leader is killed",
		pauseAt+1, atKill, messages)
	close(resume)
	for _, s := range survivors {
		l, _, err := s.metaCluster()
		since := time.Since(killedAt).Round(time.Millisecond)
		if err != nil {
			t.Logf("(b) %s's /jsz, read %s after the kill: %v", s.name, since, err)
			continue
		}
		t.Logf("(b) %s names the JetStream meta leader %q, read %s after the kill", s.name, l, since)
	}
	var newLeader string
	within(t, "a new stream leader after the SIGKILL", func() error {
		l, err := streamLeaderOn(poll)
		if err != nil {
			return err
		}
		if l == leader {
			return fmt.Errorf("the leader is still %s", l)
		}
		newLeader = l
		return nil
	})
	elected := time.Since(killedAt)
	var newMeta *hubServer
	within(t, "a new JetStream meta leader after the SIGKILL, with its own election in its log", func() error {
		name, err := agreedMetaLeader(survivors)
		if err != nil {
			return err
		}
		if name == killed.name {
			return fmt.Errorf("the survivors still name the killed %s the JetStream meta leader", name)
		}
		newMeta = byName[name]
		if newMeta == nil {
			return fmt.Errorf("the survivors name the JetStream meta leader %s, which is no server of the cluster", name)
		}
		if newMeta.count(selfElected) == elections[name] {
			return fmt.Errorf("%s, which the survivors name the new JetStream meta leader, has not logged %q since the kill", name, selfElected)
		}
		return nil
	})
	metaElected := time.Since(killedAt)
	t.Logf("(b) SIGKILL of %s (pid %d), which led both %s and the JetStream meta group, after %d of %d messages acknowledged; %s leads %s %s later, and %s leads the meta group %s after the kill",
		leader, killed.proc.Cmd.Process.Pid, r3, atKill, messages, newLeader, r3, elected.Round(time.Millisecond),
		newMeta.name, metaElected.Round(time.Millisecond))
	require.NoError(t, testwait.Receive(t, "the publisher to finish its run", published))
	require.EqualValues(t, messages, acked.Load(), "the publisher acknowledged every message")
	info, err := checks.StreamInfo(r3)
	require.NoError(t, err)
	require.EqualValues(t, messages, info.State.Msgs)
	ids := map[string]int{}
	for seq := info.State.FirstSeq; seq <= info.State.LastSeq; seq++ {
		msg, err := checks.GetMsg(r3, seq)
		require.NoError(t, err)
		ids[msg.Header.Get(natsgo.MsgIdHdr)]++
	}
	for i := 1; i <= messages; i++ {
		require.Equal(t, 1, ids[strconv.Itoa(i)], "message %d is in the stream exactly once", i)
	}
	require.Len(t, ids, messages, "the stream holds no message that was not published")
	t.Logf("(b) the stream holds each of the %d acknowledged messages exactly once (sequences %d-%d; %d publish attempts retried); message %d's first publish was %v when the publisher resumed, and the stream answered its second as a duplicate: %v",
		messages, info.State.FirstSeq, info.State.LastSeq, retries.Load(), pauseAt+1, firstAnswer.Load(), secondDuplicate.Load())
	killed.start(t)
	caughtUp := awaitCurrent("all three copies current after the killed server restarts on its store")
	t.Logf("(b) %s restarted on its store (pid %d); all three copies current at sequence %d %s later",
		killed.name, killed.proc.Cmd.Process.Pid, info.State.LastSeq, caughtUp.Round(time.Millisecond))

	exporterArgs := stringList(t, r.container(t, "prom-exporter")["args"])
	exporterPorts := make([]int, len(servers))
	for i, s := range servers {
		var args []string
		startFirstTime(t, s.name+" exporter", func() ([]*cmdtest.Process, error) {
			exporterPorts[i] = reservePorts(t, 1)[0]
			args = podArgs(t, exporterArgs, map[string]string{
				"-port=7777":     fmt.Sprintf("-port=%d", exporterPorts[i]),
				"localhost:8222": net.JoinHostPort(s.host, strconv.Itoa(s.monitor)),
			})
			p, err := startReady(t, s.name+" exporter", exec.Command(exporter, args...), func(*cmdtest.Process) error {
				_, err := scrape(exporterPorts[i])
				return err
			})
			return []*cmdtest.Process{p}, err
		})
		t.Logf("%s: prometheus-nats-exporter %s", s.name, strings.Join(args, " "))
	}
	atRest := awaitLastSeqs(t, exporterPorts, r3, 3, float64(messages))
	series, err := streamSeries(exporterPorts, r3)
	require.NoError(t, err)
	t.Logf("(c) the exporters' series of %s: %s", r3, strings.Join(seriesNames(series), ", "))
	t.Logf("(c) %s at rest: %d %s series, equal: %v", r3, len(atRest), lastSeqMetric, atRest)

	leader, err = streamLeaderOn(checks)
	require.NoError(t, err)
	var down *hubServer
	for _, s := range servers {
		if s.name != leader {
			down = s
			break
		}
	}
	down.kill(t)
	whileDown := awaitLastSeqs(t, exporterPorts, r3, 2, float64(messages))
	require.NotContains(t, whileDown, down.name)
	t.Logf("(c) while %s is down: %d %s series of %s: %v", down.name, len(whileDown), lastSeqMetric, r3, whileDown)
	down.start(t)
	awaitCurrent("all three copies current after " + down.name + " restarts")
	awaitLastSeqs(t, exporterPorts, r3, 3, float64(messages))

	const r1 = "LIVE_R1"
	within(t, "the R1 stream is created", func() error {
		_, err := js.AddStream(&natsgo.StreamConfig{Name: r1, Subjects: []string{"live.r1"}, Replicas: 1, Storage: natsgo.FileStorage})
		return err
	})
	for i := range 5 {
		_, err := checks.Publish("live.r1", []byte(strconv.Itoa(i)))
		require.NoError(t, err)
	}
	single := awaitLastSeqs(t, exporterPorts, r1, 1, 5)
	t.Logf("(c) the R1 stream %s: %d %s series: %v", r1, len(single), lastSeqMetric, single)
}

func TestClusteredNatsHubReload(t *testing.T) {
	t.Parallel()
	r := renderClusteredHub(t)
	servers, urls := startRenderedHub(t, r)
	reloader := hubFixturePath(t, reloaderTool)

	reloaderArgs := stringList(t, r.container(t, "reloader")["args"])
	startReloader := func(s *hubServer) {
		t.Helper()
		pid := s.proc.Cmd.Process.Pid
		args := podArgs(t, reloaderArgs, map[string]string{"/var/run/nats/": s.dir + "/", "/etc/nats-config/": s.dir + "/"})
		s.reloader = startLogged(t, s.name+" reloader", exec.Command(reloader, args...))
		t.Logf("%s: nats-server-config-reloader %s, watching pid %d", s.name, strings.Join(args, " "), pid)
	}
	awaitReloader := func(s *hubServer) {
		t.Helper()
		s.reloader.WaitForOutput(t, fmt.Sprintf("Live, ready to kick pid %d", s.proc.Cmd.Process.Pid))
	}
	pids := make([]int, len(servers))
	for i, s := range servers {
		pids[i] = s.proc.Cmd.Process.Pid
		startReloader(s)
	}
	for _, s := range servers {
		awaitReloader(s)
	}
	restartPod := func(s *hubServer) {
		t.Helper()
		s.reloader.Terminate(t)
		s.reloader.WaitExit(t, "SIGTERM before the pod's server stops")
		s.proc.Terminate(t)
		s.proc.WaitExit(t, "SIGTERM")
		s.start(t)
		startReloader(s)
		awaitReloader(s)
	}
	var disconnects atomic.Int64
	throughout := connectHub(t, urls[:1], r.keys.operatorSeed,
		natsgo.DisconnectErrHandler(func(*natsgo.Conn, error) { disconnects.Add(1) }))
	serverID := throughout.ConnectedServerId()
	cid, err := throughout.GetClientID()
	require.NoError(t, err)
	t.Logf("(d) a client connected throughout: server_id %s, cid %d", serverID, cid)

	reloaded := "Reloaded server configuration"
	writeAll := func(authConf string) []int {
		before := make([]int, len(servers))
		for i, s := range servers {
			before[i] = s.count(reloaded)
			writeAtomically(t, filepath.Join(s.dir, clusteredHubAuthConfKey), authConf)
		}
		return before
	}
	addedSeed, addedKey := testnats.User(t)
	withAdded := liveHubArgs(r.keys)
	withAdded.Users = append(withAdded.Users, gcp.NATSUserArgs{Name: "live-added", NKey: addedKey, Permissions: &gcp.PermissionsArgs{
		Publish: nats.RulesArgs{Allow: []string{"live.added.>"}}, Subscribe: nats.RulesArgs{Allow: []string{"_INBOX.>"}},
	}})
	before := writeAll(liveAuthConf(t, withAdded))
	for i, s := range servers {
		took := within(t, "the added user connects to "+s.name, func() error {
			if s.count(reloaded) == before[i] {
				return errors.New("no reload yet")
			}
			conn, err := testnats.ConnectSeed(t, s.url(), addedSeed)
			if err != nil {
				return err
			}
			conn.Close()
			return nil
		})
		t.Logf("(d) %s reloaded the auth.conf adding live-added (%q in its log) and admits it, %s after the rename",
			s.name, reloaded, took.Round(time.Millisecond))
	}
	before = writeAll(r.authConf)
	for i, s := range servers {
		took := within(t, "the removed user is refused by "+s.name, func() error {
			if s.count(reloaded) == before[i] {
				return errors.New("no reload yet")
			}
			conn, err := testnats.ConnectSeed(t, s.url(), addedSeed)
			if err == nil {
				conn.Close()
				return errors.New("still admitted")
			}
			if !errors.Is(err, natsgo.ErrAuthorization) {
				return err
			}
			return nil
		})
		t.Logf("(d) %s reloaded the auth.conf without live-added and refuses it (authorization violation), %s after the rename",
			s.name, took.Round(time.Millisecond))
	}
	require.NoError(t, throughout.FlushWithContext(testnats.Context(t)))
	require.True(t, throughout.IsConnected())
	require.Equal(t, serverID, throughout.ConnectedServerId())
	stillCID, err := throughout.GetClientID()
	require.NoError(t, err)
	require.Equal(t, cid, stillCID)
	require.Zero(t, throughout.Stats().Reconnects)
	require.Zero(t, disconnects.Load())
	for i, s := range servers {
		require.Equal(t, pids[i], s.proc.Cmd.Process.Pid)
		select {
		case <-s.proc.Exited:
			t.Fatalf("%s exited", s.name)
		default:
		}
		pidFile, err := os.ReadFile(filepath.Join(s.dir, "nats.pid"))
		require.NoError(t, err)
		require.Equal(t, strconv.Itoa(pids[i]), string(pidFile))
	}
	t.Logf("(d) through both changes the client kept server_id %s and cid %d with 0 reconnects and 0 disconnects; server pids unchanged: %v",
		serverID, cid, pids)

	_, newSessionKey := testnats.User(t)
	withNewSession := liveHubArgs(r.keys)
	withNewSession.SessionUser.NKey = newSessionKey
	refusal := "config reload not supported for NoAuthUser"
	refusals := make([]int, len(servers))
	for i, s := range servers {
		refusals[i] = s.count(refusal)
	}
	before = writeAll(liveAuthConf(t, withNewSession))
	for i, s := range servers {
		within(t, s.name+" refuses the session-user change", func() error {
			if s.count(refusal) == refusals[i] {
				return errors.New("no refusal yet")
			}
			return nil
		})
		var line string
		for _, l := range strings.Split(s.proc.Output.String(), "\n") {
			if strings.Contains(l, refusal) {
				line = l
			}
		}
		require.Contains(t, line, fmt.Sprintf("old=%s, new=%s", r.keys.sessionKey, newSessionKey))
		require.Equal(t, before[i], s.count(reloaded), "%s applied nothing", s.name)
		t.Logf("(e) %s refused the reload; its log: %s", s.name, strings.TrimSpace(line))

		conn, err := testnats.AwaitConnectSeed(t, s.url(), "")
		require.NoError(t, err)
		require.Equal(t, r.keys.sessionKey, s.authorizedUser(t, conn), "the previous session user stays in force")
		conn.Close()
		conn, err = testnats.AwaitConnectSeed(t, s.url(), r.keys.hostSeed)
		require.NoError(t, err)
		conn.Close()
		t.Logf("(e) %s still makes a client with no credential the previous session user %s and admits live-host", s.name, r.keys.sessionKey)
	}
	restarted := servers[0]
	restartPod(restarted)
	var user string
	within(t, restarted.name+" admits a client with no credential after its restart", func() error {
		conn, err := testnats.ConnectSeed(t, restarted.url(), "")
		if err != nil {
			return err
		}
		defer conn.Close()
		user = restarted.authorizedUser(t, conn)
		return nil
	})
	require.Equal(t, newSessionKey, user)
	t.Logf("(e) %s restarted (pid %d) makes a client with no credential the new session user %s", restarted.name, restarted.proc.Cmd.Process.Pid, user)

	natsConfPath := filepath.Join(restarted.dir, "nats.conf")
	natsConf, err := os.ReadFile(natsConfPath)
	require.NoError(t, err)
	storeLine := fmt.Sprintf(`"max_file_store": %dGi`, r.settings.MaxFileStoreGb)
	require.Equal(t, 1, strings.Count(string(natsConf), storeLine), "the rendered nats.conf sets %s once", storeLine)
	lowered := strings.Replace(string(natsConf), storeLine, fmt.Sprintf(`"max_file_store": %dGi`, r.settings.MaxFileStoreGb-1), 1)
	withAddedNewSession := liveHubArgs(r.keys)
	withAddedNewSession.SessionUser.NKey = newSessionKey
	withAddedNewSession.Users = withAdded.Users
	storeRefusal := "config reload not supported for decreasing jetstream max memory and store"
	storeRefusals := restarted.count(storeRefusal)
	writeAtomically(t, natsConfPath, lowered)
	writeAtomically(t, filepath.Join(restarted.dir, clusteredHubAuthConfKey), liveAuthConf(t, withAddedNewSession))
	require.NoError(t, restarted.proc.Cmd.Process.Signal(syscall.SIGHUP))
	within(t, restarted.name+" refuses the lower max_file_store", func() error {
		if restarted.count(storeRefusal) == storeRefusals {
			return errors.New("no refusal yet")
		}
		return nil
	})
	storeRefusals = restarted.count(storeRefusal)
	require.NoError(t, restarted.proc.Cmd.Process.Signal(syscall.SIGHUP))
	within(t, restarted.name+" refuses the lower max_file_store with both files replaced", func() error {
		if restarted.count(storeRefusal) <= storeRefusals {
			return errors.New("no later refusal yet")
		}
		return nil
	})
	conn, err := testnats.AwaitConnectSeed(t, restarted.url(), addedSeed)
	if err == nil {
		conn.Close()
	}
	require.ErrorIs(t, err, natsgo.ErrAuthorization, "the users change written beside the lower store is not applied")
	t.Logf("(f) %s refused the reload of a lower max_file_store (%q) and with it the users change beside it: live-added is refused", restarted.name, storeRefusal)
	restartPod(restarted)
	within(t, restarted.name+" admits live-added after its restart", func() error {
		conn, err := testnats.ConnectSeed(t, restarted.url(), addedSeed)
		if err != nil {
			return err
		}
		conn.Close()
		return nil
	})
	t.Logf("(f) %s restarted (pid %d) on the lower max_file_store admits live-added", restarted.name, restarted.proc.Cmd.Process.Pid)
}
