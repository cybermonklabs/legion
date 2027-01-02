//go:build gcpautomation

package gcp_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/pulumi/pulumi/sdk/v3/go/auto"
	"github.com/pulumi/pulumi/sdk/v3/go/auto/optrefresh"
	"github.com/pulumi/pulumi/sdk/v3/go/auto/optup"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
	appsv1 "k8s.io/api/apps/v1"
	"k8s.io/client-go/kubernetes/scheme"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/infra/accountgate"
	"github.com/cybermonklabs/legion/packages/envoy/infra/gcp"
	"github.com/cybermonklabs/legion/packages/envoy/infra/hubfile"
	"github.com/cybermonklabs/legion/packages/envoy/infra/internal/accountgatetest"
	"github.com/cybermonklabs/legion/packages/envoy/infra/internal/natschart"
	"github.com/cybermonklabs/legion/packages/envoy/infra/nats"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
	"github.com/cybermonklabs/legion/packages/envoy/natsproof"
)

const (
	sharedPath      = "/api/v1/namespaces/envoy/configmaps/envoy-nats-config"
	proofsPath      = "/api/v1/namespaces/envoy/configmaps/envoy-deny-proofs"
	statefulSetPath = "/apis/apps/v1/namespaces/envoy/statefulsets/envoy-nats"

	hubAPILimit = 45 * time.Second
)

type hubAPI struct {
	mu      sync.Mutex
	objects map[string]map[string]any
	writes  []string
	closed  string
	last    string
	written chan struct{}
}

var hubAPIKinds = map[string]map[string]string{
	"v1":                           {"configmaps": "ConfigMap", "services": "Service", "namespaces": "Namespace", "pods": "Pod"},
	"apps/v1":                      {"statefulsets": "StatefulSet"},
	"batch/v1":                     {"jobs": "Job"},
	"policy/v1":                    {"poddisruptionbudgets": "PodDisruptionBudget"},
	"networking.k8s.io/v1":         {"networkpolicies": "NetworkPolicy"},
	"monitoring.googleapis.com/v1": {"podmonitorings": "PodMonitoring"},
}

func answeredDiscovery(w http.ResponseWriter, r *http.Request, served map[string]map[string]string) bool {
	answer := func(value any) bool {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(value)
		return true
	}
	switch r.URL.Path {
	case "/version":
		return answer(map[string]string{"major": "1", "minor": "35", "gitVersion": "v1.35.0"})
	case "/api":
		return answer(map[string]any{"kind": "APIVersions", "apiVersion": "v1", "versions": []string{"v1"}})
	case "/apis":
		var groups []any
		for _, version := range slices.Sorted(maps.Keys(served)) {
			if group := path.Dir(version); group != "." {
				preferred := map[string]string{"groupVersion": version, "version": "v1"}
				groups = append(groups, map[string]any{"name": group, "versions": []any{preferred}, "preferredVersion": preferred})
			}
		}
		return answer(map[string]any{"kind": "APIGroupList", "apiVersion": "v1", "groups": groups})
	case "/openapi/v2":
		w.Header().Set("Content-Type", "application/octet-stream")
		return true
	}
	version := strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, "/apis/"), "/api/")
	kinds, listed := served[version]
	if !listed {
		return false
	}
	var resources []any
	for name, kind := range kinds {
		resources = append(resources, map[string]any{"name": name, "singularName": "", "namespaced": kind != "Namespace", "kind": kind, "verbs": []string{"get", "list", "create", "update", "patch", "delete", "watch"}})
	}
	return answer(map[string]any{"kind": "APIResourceList", "apiVersion": "v1", "groupVersion": version, "resources": resources})
}

func (a *hubAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()
	answer := func(code int, value any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(value)
	}
	refuse := func(code int, reason, message string) {
		answer(code, map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": reason, "message": message, "code": code})
	}
	if answeredDiscovery(w, r, hubAPIKinds) {
		return
	}
	at := r.URL.Path
	held, exists := a.objects[at]
	switch r.Method {
	case http.MethodGet:
		if !exists {
			refuse(404, "NotFound", at+" is not there")
			return
		}
		answer(200, held)
		return
	case http.MethodDelete:
		a.writes = append(a.writes, "DELETE "+at)
		delete(a.objects, at)
		answer(200, map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Success", "code": 200})
		return
	}
	body, err := io.ReadAll(r.Body)
	if err == nil && strings.Contains(r.Header.Get("Content-Type"), "protobuf") {
		body, err = fromProtobuf(body)
	}
	var object map[string]any
	if err == nil {
		err = yaml.Unmarshal(body, &object)
	}
	metadata, _ := object["metadata"].(map[string]any)
	if err != nil || metadata == nil {
		refuse(400, "BadRequest", fmt.Sprintf("no object: %v", err))
		return
	}
	if r.Method == http.MethodPost {
		at = path.Join(at, metadata["name"].(string))
		if held, exists = a.objects[at]; exists {
			refuse(409, "AlreadyExists", at+" exists")
			return
		}
	}
	if exists && held["immutable"] == true && !reflect.DeepEqual(held["data"], object["data"]) {
		refuse(422, "Invalid", at+": data: field is immutable when `immutable` is set")
		return
	}
	dryRun := r.URL.Query().Get("dryRun") != ""
	if !dryRun && at == a.closed {
		refuse(403, "Forbidden", at+" takes no write")
		return
	}
	metadata["uid"], metadata["resourceVersion"], metadata["generation"] = "uid-"+path.Base(at), fmt.Sprint(len(a.writes)+1), 1
	if !dryRun {
		if object["kind"] == "StatefulSet" {
			servers := object["spec"].(map[string]any)["replicas"]
			object["status"] = map[string]any{"observedGeneration": 1, "replicas": servers, "updatedReplicas": servers, "currentRevision": "envoy-nats-now", "updateRevision": "envoy-nats-now"}
		}
		a.writes = append(a.writes, "WRITE "+at)
		a.objects[at] = object
		if at == a.last {
			a.last = ""
			close(a.written)
			a.mu.Unlock()
			<-r.Context().Done()
			a.mu.Lock()
			return
		}
	}
	answer(200, object)
}

func fromProtobuf(body []byte) ([]byte, error) {
	object, kind, err := scheme.Codecs.UniversalDeserializer().Decode(body, nil, nil)
	if err != nil {
		return nil, err
	}
	object.GetObjectKind().SetGroupVersionKind(*kind)
	return json.Marshal(object)
}

func (a *hubAPI) held(at string) map[string]any {
	a.mu.Lock()
	defer a.mu.Unlock()
	encoded, err := json.Marshal(a.objects[at])
	if err != nil {
		panic(err)
	}
	var object map[string]any
	if err := json.Unmarshal(encoded, &object); err != nil {
		panic(err)
	}
	return object
}

func (a *hubAPI) data(at string) map[string]any {
	data, _ := a.held(at)["data"].(map[string]any)
	return data
}

func (a *hubAPI) put(at string, object map[string]any) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.objects[at] = object
}

func (a *hubAPI) close(at string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.closed = at
}

func (a *hubAPI) answersNoWriteOf(at string) (written <-chan struct{}) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.last, a.written = at, make(chan struct{})
	return a.written
}

func (a *hubAPI) remove(at string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.objects, at)
}

func (a *hubAPI) writesOf(deploy func()) []string {
	a.mu.Lock()
	before := len(a.writes)
	a.mu.Unlock()
	deploy()
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.writes[before:])
}

func (a *hubAPI) putPod(at string, set map[string]any) {
	a.put(at, map[string]any{"apiVersion": "v1", "kind": "Pod", "metadata": map[string]any{
		"name": path.Base(at), "namespace": path.Base(path.Dir(path.Dir(at))),
		"labels": map[string]any{appsv1.ControllerRevisionHashLabelKey: set["status"].(map[string]any)["updateRevision"]},
	}})
}

func newHubAPI() *hubAPI {
	return &hubAPI{objects: map[string]map[string]any{}}
}

func hubAPIKubeconfig(url string) string {
	return fmt.Sprintf(`{"apiVersion": "v1", "kind": "Config", "current-context": "hub", "contexts": [{"name": "hub", "context": {"cluster": "hub", "user": "hub"}}],
		"clusters": [{"name": "hub", "cluster": {"server": %q}}], "users": [{"name": "hub", "user": {"token": "example-token"}}]}`, url)
}

type hubStack struct {
	t                          *testing.T
	api                        *hubAPI
	stack                      auto.Stack
	kubeconfig, accounts, file string
	values                     *string
	args                       *gcp.ClusteredNatsHubArgs
	partition                  int
	previewed                  bool
	limit                      time.Duration
}

func newHubStack(t *testing.T, plugins string) *hubStack {
	t.Helper()
	api := newHubAPI()
	server := httptest.NewServer(api)
	t.Cleanup(server.Close)
	h := newHubStackOn(t, plugins, hubAPIKubeconfig(server.URL), hubAPILimit)
	h.api = api
	return h
}

func newHubStackOn(t *testing.T, plugins, kubeconfig string, limit time.Duration) *hubStack {
	t.Helper()
	h := &hubStack{t: t, limit: limit, kubeconfig: kubeconfig}
	h.stack = newPulumiStack(t, plugins, "hub-file", func(ctx *pulumi.Context) error {
		h.args.Kubeconfig = pulumi.String(kubeconfig)
		hub, err := gcp.NewClusteredNatsHub(ctx, "envoy-nats", h.args, pulumi.Transforms([]pulumi.ResourceTransform{withoutAwait, h.partitioned}))
		if err != nil {
			return err
		}
		hub.Accounts.ApplyT(func(accounts string) string { h.accounts = accounts; return accounts })
		hub.FileConfigMapName.ApplyT(func(name string) string { h.file = name; return name })
		hub.ChartValuesHash.ApplyT(func(hash *string) *string { h.values = hash; return hash })
		return nil
	})
	return h
}

func (h *hubStack) partitioned(_ context.Context, args *pulumi.ResourceTransformArgs) *pulumi.ResourceTransformResult {
	spec, ok := args.Props["spec"].(pulumi.Map)
	if !ok || args.Type != "kubernetes:apps/v1:StatefulSet" {
		return nil
	}
	spec, props := maps.Clone(spec), maps.Clone(args.Props)
	spec["updateStrategy"] = pulumi.Map{"type": pulumi.String("RollingUpdate"), "rollingUpdate": pulumi.Map{"partition": pulumi.Int(h.partition)}}
	props["spec"] = spec
	return &pulumi.ResourceTransformResult{Props: props, Opts: args.Opts}
}

func withoutAwait(_ context.Context, args *pulumi.ResourceTransformArgs) *pulumi.ResourceTransformResult {
	metadata, ok := args.Props["metadata"].(pulumi.Map)
	if !ok || args.Type != "kubernetes:apps/v1:StatefulSet" && args.Type != "kubernetes:core/v1:Service" && args.Type != "kubernetes:policy/v1:PodDisruptionBudget" && args.Type != "kubernetes:batch/v1:Job" {
		return nil
	}
	metadata, props := maps.Clone(metadata), maps.Clone(args.Props)
	annotations := pulumi.Map{}
	if given, ok := metadata["annotations"].(pulumi.Map); ok {
		annotations = maps.Clone(given)
	}
	annotations["pulumi.com/skipAwait"] = pulumi.String("true")
	metadata["annotations"], props["metadata"] = annotations, metadata
	return &pulumi.ResourceTransformResult{Props: props, Opts: args.Opts}
}

func (h *hubStack) deploy(args *gcp.ClusteredNatsHubArgs) (configMap, authConf string, writes []string) {
	h.t.Helper()
	var settings gcp.ClusteredNatsHubSettings
	writes = h.api.writesOf(func() { settings = h.apply(args) })
	name, err := hubfile.ConfigMapName("envoy-nats", []byte(settings.AuthConf))
	require.NoError(h.t, err)
	return "/api/v1/namespaces/envoy/configmaps/" + name, settings.AuthConf, writes
}

func (h *hubStack) apply(args *gcp.ClusteredNatsHubArgs) gcp.ClusteredNatsHubSettings {
	h.t.Helper()
	settings, err := gcp.ResolveClusteredNatsHub(args)
	require.NoError(h.t, err)
	h.args = args
	if h.previewed {
		require.NoError(h.t, h.preview())
	}
	require.NoError(h.t, h.up(optup.Parallel(4)))
	return settings
}

func (h *hubStack) proofs(data map[string]any) {
	h.api.put(proofsPath, map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]any{"name": natsproof.ProofsConfigMap, "namespace": "envoy"}, "data": data})
}

func (h *hubStack) preview() error {
	return h.within("the preview", func(ctx context.Context) error {
		_, err := h.stack.Preview(ctx)
		return err
	})
}

func (h *hubStack) up(opts ...optup.Option) error {
	return h.within("the update", func(ctx context.Context) error {
		_, err := h.stack.Up(ctx, opts...)
		return err
	})
}

func (h *hubStack) refresh(opts ...optrefresh.Option) error {
	return h.within("the refresh", func(ctx context.Context) error {
		_, err := h.stack.Refresh(ctx, opts...)
		return err
	})
}

func (h *hubStack) within(what string, run func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(h.t.Context(), h.limit)
	defer cancel()
	err := run(ctx)
	if err != nil && ctx.Err() != nil {
		return fmt.Errorf("%s did not end in %s: %w", what, h.limit, err)
	}
	return err
}

func (h *hubStack) refused(args *gcp.ClusteredNatsHubArgs, wants ...string) {
	h.t.Helper()
	h.args = args
	for _, run := range []func() error{h.preview, func() error { return h.up() }} {
		err := run()
		for _, want := range wants {
			require.ErrorContains(h.t, err, want)
		}
	}
}

func (h *hubStack) refusedUnwritten(args *gcp.ClusteredNatsHubArgs, wants ...string) {
	h.t.Helper()
	require.Empty(h.t, h.api.writesOf(func() { h.refused(args, wants...) }), "a refused deploy writes nothing")
}

func flatHub(subjects ...string) *gcp.ClusteredNatsHubArgs {
	args := closedLimitHubArgs()
	args.Users[0].Permissions.Publish.Allow = append(args.Users[0].Permissions.Publish.Allow, subjects...)
	args.Users = append(args.Users, gcp.NATSUserArgs{
		Name: "example-auth", NKey: "UCNPQVMRWOOJWCD7XDVLH6MEOVFBMTV4LAQSKZYROSETYJVFAWDMNKVA",
		Permissions: &gcp.PermissionsArgs{
			Publish:   nats.RulesArgs{Allow: []string{"example-auth.>"}},
			Subscribe: nats.RulesArgs{Allow: []string{"$SYS.REQ.USER.AUTH"}},
		},
	})
	args.AuthCallout = &nats.AuthCalloutArgs{
		Issuer:      "AB2TCXFBYSIN24KFPVJARBN5CHCL4ZCV5SBWSONTZ2WYXS3XTAEK6S3G",
		XKey:        "XBVCTZK3PV5Y7TBIVYTDZBP3O2YGHUUL7MMENN4DTZIREJCPGLTAF6EL",
		ServiceUser: "example-auth",
	}
	return args
}

func accountsHub(subjects ...string) *gcp.ClusteredNatsHubArgs {
	args := flatHub(subjects...)
	args.AccountLayout = string(natslayout.StepFirstHold)
	return args
}

func before(t *testing.T, writes []string, first, second string) {
	t.Helper()
	at, then := slices.Index(writes, "WRITE "+first), slices.Index(writes, "WRITE "+second)
	require.True(t, at >= 0 && then > at, "%s is written, and before %s: %q", first, second, writes)
}

// TestHubFileByPulumi deploys hubs with the pinned Pulumi plugin, against an API that refuses what
// Kubernetes refuses: an object whose name exists, and new data in an immutable ConfigMap.
//
// A hub starts with a file A with accounts and goes to B, back to A and to B again, each by an ordinary
// deploy. A's object stands from its first deploy, or somebody has deleted it. The pod template of A is the
// same each time, so a server that runs A does not restart for it. Pulumi deletes no file. A partition that
// the stack sets on the StatefulSet holds in each roll. Each of these deploys takes the proof of the accounts
// away before it writes the StatefulSet. The chart's own ConfigMap never holds auth.conf.
//
// Where the object of the file in use is gone, a deploy alone does not bring it back. A refresh and a deploy
// do, and the pod template stays the same.
//
// A hub that runs without accounts gets none, and one that runs with them keeps them: the deploy fails in the
// preview and in an update that no preview came before. The old ConfigMap of the chart and the StatefulSet stay
// as they were, so a server that restarts finds its file, and the next deploy of the hub's own form passes. An
// update of the StatefulSet alone fails too.
//
// Where Pulumi's record of that ConfigMap shows the other form, the hub's own form is refused too. The record comes
// to that where somebody took auth.conf out of the ConfigMap, and where the ConfigMap was deleted and an update
// without a preview would then have given the hub accounts. To put the text back does not help, since a refresh takes
// only the keys that the record has. To delete the ConfigMap, refresh it and deploy does.
//
// On a hub without accounts, nats.conf counts too in the limit of one ConfigMap: over it, the preview fails,
// and an update starts no server.
func TestHubFileByPulumi(t *testing.T) {
	t.Cleanup(func() { require.NoError(t, natschart.Close()) })
	plugins := pulumiPlugins(t)
	for name, run := range map[string]func(*testing.T, string){
		"forward, back and forward again":                      hubFileForwardBackAndForwardAgain,
		"a file that somebody deleted while a server needs it": hubFileDeletedWhileInUse,
		"a running hub would get accounts, or lose them":       hubFileKeepsItsForm,
		"a wrong record is put right":                          hubFileRecordIsPutRight,
		"two files over the limit of one ConfigMap":            hubFileOverTheLimitWithNatsConf,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run(t, plugins)
		})
	}
}

func hubFileForwardBackAndForwardAgain(t *testing.T, plugins string) {
	h := newHubStack(t, plugins)
	templates, files := map[string]any{}, map[string]string{}
	for i, step := range []struct {
		file    string
		deleted bool
	}{{"example.a", false}, {"example.b", false}, {"example.a", false}, {"example.b", true}, {"example.a", true}} {
		if step.deleted {
			h.api.remove(files[step.file])
		}
		h.partition = 2 - i%3
		h.proofs(map[string]any{natsproof.LayoutKey: "example", "other": "kept"})
		configMap, authConf, writes := h.deploy(accountsHub(step.file))
		require.Equal(t, map[string]any{"auth.conf": authConf}, h.api.data(configMap))
		require.Equal(t, true, h.api.held(configMap)["immutable"])
		before(t, writes, configMap, statefulSetPath)
		before(t, writes, proofsPath, statefulSetPath)
		require.NotContains(t, h.api.data(proofsPath), natsproof.LayoutKey)
		require.Equal(t, "kept", h.api.data(proofsPath)["other"])
		require.Contains(t, h.api.data(sharedPath), "nats.conf")
		require.NotContains(t, h.api.data(sharedPath), "auth.conf")
		for _, write := range writes {
			require.NotContains(t, write, "DELETE")
		}
		spec := h.api.held(statefulSetPath)["spec"].(map[string]any)
		require.Equal(t, map[string]any{"type": "RollingUpdate", "rollingUpdate": map[string]any{"partition": float64(h.partition)}}, spec["updateStrategy"], "deploy %d holds the roll where the stack says", i)
		if first, seen := templates[step.file]; seen {
			require.Equal(t, first, spec["template"])
		}
		templates[step.file], files[step.file] = spec["template"], configMap
	}
	h.partition++
	h.proofs(map[string]any{natsproof.LayoutKey: "example"})
	_, _, writes := h.deploy(h.args)
	before(t, writes, proofsPath, statefulSetPath)
	require.NotContains(t, h.api.data(proofsPath), natsproof.LayoutKey, "a deploy that changes the partition alone takes the proof away too")
	require.Equal(t, templates["example.a"], h.api.held(statefulSetPath)["spec"].(map[string]any)["template"])
	require.NotEqual(t, files["example.a"], files["example.b"])
	for _, file := range files {
		require.NotEmpty(t, h.api.data(file), "the object of each text stays")
	}
}

func configMapsNamedIn(value any) []string {
	var named []string
	switch value := value.(type) {
	case map[string]any:
		for key, inner := range value {
			if source, ok := inner.(map[string]any); ok && strings.HasPrefix(key, "configMap") {
				named = append(named, fmt.Sprint(source["name"]))
			}
			named = append(named, configMapsNamedIn(inner)...)
		}
	case []any:
		for _, inner := range value {
			named = append(named, configMapsNamedIn(inner)...)
		}
	}
	return named
}

// A deploy from a file A to a file B that ends before the StatefulSet is written changes no object that the
// pod template of A names. So a server that restarts after it comes back on A,
// and a proof of A stays true.
//
// A deploy to B that is killed or cancelled after it has written the StatefulSet leaves a record of Pulumi
// that says A. The way back to A then writes no StatefulSet, and the servers finish the roll to B. So Gate
// fails that deploy, with the names that the hub gives it. After a refresh of the StatefulSet, a deploy gives
// the StatefulSet A, and Gate passes. B has other accounts, or another user's right, another nats.conf or
// another image alone.
func TestAccountGateCompareAfterADeployThatWasCutOff(t *testing.T) {
	t.Cleanup(func() { require.NoError(t, natschart.Close()) })
	plugins := pulumiPlugins(t)
	t.Run("before it wrote the servers", func(t *testing.T) {
		t.Parallel()
		hubFileOfADeployThatEndsBeforeTheServers(t, plugins)
	})
	containment := func() *gcp.ClusteredNatsHubArgs {
		args := accountsHub("example.a")
		args.AccountLayout = string(natslayout.StepContainment)
		return args
	}
	syncAlways, otherImage := accountsHub("example.a"), accountsHub("example.a")
	syncAlways.SyncAlways = true
	otherImage.NatsImage = otherImage.NatsImage[:len(otherImage.NatsImage)-4] + "abcd"
	for name, row := range map[string]struct {
		back, ended  *gcp.ClusteredNatsHubArgs
		sameAccounts bool
		signal       syscall.Signal
	}{
		"other accounts":                 {accountsHub("example.a"), containment(), false, syscall.SIGKILL},
		"another right of a user":        {accountsHub("example.a"), accountsHub("example.b"), true, syscall.SIGKILL},
		"another nats.conf alone":        {accountsHub("example.a"), syncAlways, true, syscall.SIGKILL},
		"another image alone":            {accountsHub("example.a"), otherImage, true, syscall.SIGKILL},
		"other accounts, after a cancel": {accountsHub("example.a"), containment(), false, syscall.SIGINT},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, row.sameAccounts, accountsOf(t, row.ended) == accountsOf(t, row.back))
			h := newHubStack(t, plugins)
			h.args = row.back
			require.NoError(t, h.up())
			wanted := h.api.held(statefulSetPath)

			h.endAfterItWrote(row.signal, statefulSetPath, row.ended)
			require.NotEqual(t, wanted, h.api.held(statefulSetPath))
			h.args = row.back
			require.NotContains(t, h.api.writesOf(func() { require.NoError(t, h.up()) }), "WRITE "+statefulSetPath, "Pulumi does not know the file of now")
			require.ErrorContains(t, h.gate(), "pulumi refresh --target")

			require.NoError(t, h.refresh(optrefresh.Target([]string{h.urnOf("kubernetes:apps/v1:StatefulSet", "envoy-nats")})))
			require.Contains(t, h.api.writesOf(func() { require.NoError(t, h.up()) }), "WRITE "+statefulSetPath)
			require.Equal(t, wanted["spec"], h.api.held(statefulSetPath)["spec"])
			require.NoError(t, h.gate())
		})
	}
}

func hubFileOfADeployThatEndsBeforeTheServers(t *testing.T, plugins string) {
	h := newHubStack(t, plugins)
	h.deploy(accountsHub("example.a"))
	servers := h.api.held(statefulSetPath)
	named := map[string]map[string]any{}
	for _, name := range configMapsNamedIn(servers["spec"]) {
		at := path.Join(path.Dir(sharedPath), name)
		named[at] = h.api.held(at)
		require.NotEmpty(t, named[at])
	}
	require.NotEmpty(t, named, "the pod template names the file")
	h.api.close(statefulSetPath)
	h.args = accountsHub("example.b")
	var ended error
	writes := h.api.writesOf(func() { ended = h.up() })
	for at, object := range named {
		require.Equal(t, object, h.api.held(at), "%s, after %q", at, writes)
	}
	require.ErrorContains(t, ended, "takes no write")
	require.NotEmpty(t, writes, "the deploy ends on its way")
	require.Equal(t, servers, h.api.held(statefulSetPath))
}

func accountsOf(t *testing.T, args *gcp.ClusteredNatsHubArgs) string {
	t.Helper()
	settings, err := gcp.ResolveClusteredNatsHub(args)
	require.NoError(t, err)
	accounts, err := accountgate.AccountsOf([]byte(settings.AuthConf))
	require.NoError(t, err)
	return accounts
}

func (h *hubStack) endAfterItWrote(signal syscall.Signal, at string, args *gcp.ClusteredNatsHubArgs) {
	h.t.Helper()
	written := h.api.answersNoWriteOf(at)
	h.args = args
	ended := make(chan error, 1)
	go func() { ended <- h.up() }()
	select {
	case <-written:
	case err := <-ended:
		require.FailNow(h.t, "the update ended before it wrote "+at, "%v", err)
	}
	home := h.stack.Workspace().GetEnvVars()["PULUMI_HOME"]
	require.NotEmpty(h.t, home)
	processes, err := filepath.Glob("/proc/[0-9]*/environ")
	require.NoError(h.t, err)
	for _, process := range processes {
		held, err := os.ReadFile(process)
		if err != nil || !slices.Contains(strings.Split(string(held), "\x00"), "PULUMI_HOME="+home) {
			continue
		}
		name, err := os.ReadFile(filepath.Join(filepath.Dir(process), "comm"))
		if err != nil || signal == syscall.SIGINT && strings.TrimSpace(string(name)) != "pulumi" {
			continue
		}
		pid, err := strconv.Atoi(filepath.Base(filepath.Dir(process)))
		require.NoError(h.t, err)
		if err := syscall.Kill(pid, signal); !errors.Is(err, syscall.ESRCH) {
			require.NoError(h.t, err)
		}
	}
	if signal == syscall.SIGINT {
		require.ErrorContains(h.t, <-ended, "cancel")
		return
	}
	require.ErrorContains(h.t, <-ended, "killed")
	require.NoError(h.t, h.stack.Cancel(h.t.Context()))
}

func (h *hubStack) urnOf(typ, object string) string {
	h.t.Helper()
	state, err := h.stack.Export(h.t.Context())
	require.NoError(h.t, err)
	var held struct{ Resources []struct{ URN, Type string } }
	require.NoError(h.t, json.Unmarshal(state.Deployment, &held))
	var urns []string
	for _, resource := range held.Resources {
		if resource.Type == typ && strings.HasSuffix(resource.URN, "/"+object) {
			urns = append(urns, resource.URN)
		}
	}
	require.Len(h.t, urns, 1)
	return urns[0]
}

func (h *hubStack) gate() error {
	h.t.Helper()
	set := h.api.held(statefulSetPath)
	for i := range int(set["spec"].(map[string]any)["replicas"].(float64)) {
		h.api.putPod(fmt.Sprintf("/api/v1/namespaces/envoy/pods/envoy-nats-%d", i), set)
	}
	const run = "example-run"
	h.proofs(map[string]any{natsproof.LayoutKey: h.accounts, natsproof.LayoutRunKey: run})
	metadata := set["metadata"].(map[string]any)
	_, err := accountgate.Gate(h.t.Context(), h.kubeconfig, accountgate.Request{
		Hub:      accountgate.Hub{Namespace: "envoy", StatefulSet: "envoy-nats", Service: "envoy-nats"},
		Accounts: h.accounts, FileConfigMap: h.file, ChartValues: *h.values, Job: accountgate.Job{Image: accountgatetest.Image},
	}, accountgate.Passed{UID: metadata["uid"].(string), Generation: int64(metadata["generation"].(float64)), Run: run}, clock.Real(), func(string) {})
	return err
}

func hubFileDeletedWhileInUse(t *testing.T, plugins string) {
	h := newHubStack(t, plugins)
	configMap, authConf, _ := h.deploy(accountsHub())
	template := h.api.held(statefulSetPath)["spec"].(map[string]any)["template"]

	h.api.remove(configMap)
	h.deploy(accountsHub())
	require.Empty(t, h.api.data(configMap), "a deploy alone does not see that the object is gone")
	require.NoError(t, h.refresh())
	h.deploy(accountsHub())
	require.Equal(t, map[string]any{"auth.conf": authConf}, h.api.data(configMap))
	require.Equal(t, template, h.api.held(statefulSetPath)["spec"].(map[string]any)["template"], "no server restarts")
}

func hubFileKeepsItsForm(t *testing.T, plugins string) {
	flat := newHubStack(t, plugins)
	flat.deploy(flatHub())
	shared, servers := flat.api.held(sharedPath), flat.api.held(statefulSetPath)
	require.Contains(t, shared["data"], "auth.conf")
	flat.refused(accountsHub(), "accountLayout", "shows this hub without accounts", "envoy/envoy-nats-config")
	require.Equal(t, shared, flat.api.held(sharedPath))
	require.Equal(t, servers, flat.api.held(statefulSetPath))
	_, authConf, _ := flat.deploy(flatHub("example.later"))
	require.Equal(t, authConf, flat.api.data(sharedPath)["auth.conf"])

	h := newHubStack(t, plugins)
	h.deploy(accountsHub())
	h.refusedUnwritten(flatHub(), "accountLayout", "runs with accounts", "envoy/envoy-nats-config")
	require.ErrorContains(t, h.up(optup.Target([]string{h.urnOf("kubernetes:apps/v1:StatefulSet", "envoy-nats")})), "the StatefulSet envoy/envoy-nats")
	h.args = accountsHub("example.later")
	require.NoError(t, h.preview())
	h.deploy(h.args)
	require.NotContains(t, h.api.data(sharedPath), "auth.conf")
}

func hubFileRecordIsPutRight(t *testing.T, plugins string) {
	flat := newHubStack(t, plugins)
	flat.deploy(flatHub())
	urn := flat.urnOf("kubernetes:core/v1:ConfigMap", "envoy-nats-config")
	refresh := func() {
		t.Helper()
		require.NoError(t, flat.refresh(optrefresh.Target([]string{urn})))
	}
	repair := func() {
		t.Helper()
		flat.refusedUnwritten(flatHub(), "runs with accounts", "the ConfigMap envoy/envoy-nats-config")
		flat.api.remove(sharedPath)
		refresh()
		_, authConf, _ := flat.deploy(flatHub())
		require.Equal(t, authConf, flat.api.data(sharedPath)["auth.conf"])
	}

	whole, cut := flat.api.held(sharedPath), flat.api.held(sharedPath)
	delete(cut["data"].(map[string]any), "auth.conf")
	flat.api.put(sharedPath, cut)
	refresh()
	flat.api.put(sharedPath, whole)
	refresh()
	repair()

	flat.api.remove(sharedPath)
	refresh()
	flat.args = accountsHub()
	require.ErrorContains(t, flat.up(), "the StatefulSet envoy/envoy-nats")
	require.NotContains(t, flat.api.data(sharedPath), "auth.conf")
	repair()
}

func hubFileOverTheLimitWithNatsConf(t *testing.T, plugins string) {
	h := newHubStack(t, plugins)
	resolved := func(args *gcp.ClusteredNatsHubArgs) int {
		settings, err := gcp.ResolveClusteredNatsHub(args)
		require.NoError(t, err)
		return len(settings.AuthConf)
	}
	const limit = 1 << 20
	args := flatHub()
	one := resolved(flatHub("example."+strings.Repeat("x", 100))) - resolved(args)
	for i := range (limit - resolved(args)) / one {
		subject := fmt.Sprintf("example.%06d", i)
		args.Users[0].Permissions.Publish.Allow = append(args.Users[0].Permissions.Publish.Allow, subject+strings.Repeat("x", 108-len(subject)))
	}
	require.LessOrEqual(t, resolved(args), limit, "auth.conf alone is within the limit")
	writes := h.api.writesOf(func() { h.refused(args, "at most 1048576") })
	require.NotContains(t, writes, "WRITE "+sharedPath)
	require.NotContains(t, writes, "WRITE "+statefulSetPath)
}
