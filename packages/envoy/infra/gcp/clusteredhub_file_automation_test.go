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

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/infra/accountgate"
	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/infra/hubfile"
	"github.com/sjawhar/envoy/infra/internal/natschart"
	"github.com/sjawhar/envoy/infra/nats"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/natsproof"
)

const (
	sharedPath      = "/api/v1/namespaces/envoy/configmaps/envoy-nats-config"
	proofsPath      = "/api/v1/namespaces/envoy/configmaps/envoy-deny-proofs"
	statefulSetPath = "/apis/apps/v1/namespaces/envoy/statefulsets/envoy-nats"
	listenerPath    = "/apis/apps/v1/namespaces/envoy/deployments/envoy-nats-listener"

	hubAPILimit = 20 * time.Second
)

type hubAPI struct {
	mu      sync.Mutex
	objects map[string]map[string]any
	created map[string]bool
	writes  []string
	closed  string
	last    string
	written chan struct{}
}

var hubAPIKinds = map[string]map[string]string{
	"v1":                           {"configmaps": "ConfigMap", "services": "Service", "serviceaccounts": "ServiceAccount", "namespaces": "Namespace", "pods": "Pod"},
	"apps/v1":                      {"statefulsets": "StatefulSet", "deployments": "Deployment"},
	"policy/v1":                    {"poddisruptionbudgets": "PodDisruptionBudget"},
	"networking.k8s.io/v1":         {"networkpolicies": "NetworkPolicy"},
	"monitoring.googleapis.com/v1": {"podmonitorings": "PodMonitoring"},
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
	at := r.URL.Path
	switch {
	case at == "/version":
		answer(200, map[string]string{"major": "1", "minor": "35", "gitVersion": "v1.35.0"})
		return
	case at == "/api":
		answer(200, map[string]any{"kind": "APIVersions", "apiVersion": "v1", "versions": []string{"v1"}})
		return
	case at == "/apis":
		var groups []any
		for _, version := range slices.Sorted(maps.Keys(hubAPIKinds)) {
			if group := path.Dir(version); group != "." {
				served := map[string]string{"groupVersion": version, "version": "v1"}
				groups = append(groups, map[string]any{"name": group, "versions": []any{served}, "preferredVersion": served})
			}
		}
		answer(200, map[string]any{"kind": "APIGroupList", "apiVersion": "v1", "groups": groups})
		return
	case at == "/openapi/v2":
		w.Header().Set("Content-Type", "application/octet-stream")
		return
	}
	if kinds, listed := hubAPIKinds[strings.TrimPrefix(strings.TrimPrefix(at, "/apis/"), "/api/")]; listed {
		var resources []any
		for name, kind := range kinds {
			resources = append(resources, map[string]any{"name": name, "namespaced": kind != "Namespace", "kind": kind, "verbs": []string{"get", "list", "create", "update", "patch", "delete", "watch"}})
		}
		answer(200, map[string]any{"kind": "APIResourceList", "apiVersion": "v1", "groupVersion": strings.TrimPrefix(strings.TrimPrefix(at, "/apis/"), "/api/"), "resources": resources})
		return
	}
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
	if dryRun && a.created[at] {
		before := volumeKinds(held)
		for name, kind := range volumeKinds(object) {
			if was, there := before[name]; there && was != kind {
				refuse(422, "Invalid", fmt.Sprintf("%s: the volume %q: may not specify more than 1 volume type: %s and %s", at, name, was, kind))
				return
			}
		}
	}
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
		a.objects[at], a.created[at] = object, r.Method == http.MethodPost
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

func volumeKinds(object map[string]any) map[string]string {
	spec, _ := object["spec"].(map[string]any)
	template, _ := spec["template"].(map[string]any)
	pod, _ := template["spec"].(map[string]any)
	volumes, _ := pod["volumes"].([]any)
	kinds := map[string]string{}
	for _, volume := range volumes {
		for key := range volume.(map[string]any) {
			if key != "name" {
				kinds[volume.(map[string]any)["name"].(string)] = key
			}
		}
	}
	return kinds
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

type hubStack struct {
	t                          *testing.T
	api                        *hubAPI
	stack                      auto.Stack
	kubeconfig, accounts, file string
	args                       *gcp.ClusteredNatsHubArgs
	partition                  int
	previewed                  bool
	limit                      time.Duration
}

func newHubStack(t *testing.T, plugins string) *hubStack {
	t.Helper()
	api := &hubAPI{objects: map[string]map[string]any{}, created: map[string]bool{}}
	server := httptest.NewServer(api)
	t.Cleanup(server.Close)
	h := newHubStackOn(t, plugins, fmt.Sprintf(`{"apiVersion": "v1", "kind": "Config", "current-context": "hub", "contexts": [{"name": "hub", "context": {"cluster": "hub", "user": "hub"}}],
		"clusters": [{"name": "hub", "cluster": {"server": %q}}], "users": [{"name": "hub", "user": {"token": "example-token"}}]}`, server.URL), hubAPILimit)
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
	awaited := []string{"kubernetes:apps/v1:StatefulSet", "kubernetes:apps/v1:Deployment", "kubernetes:core/v1:Service", "kubernetes:policy/v1:PodDisruptionBudget"}
	if !ok || !slices.Contains(awaited, args.Type) {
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
	ctx, cancel := context.WithTimeout(h.t.Context(), h.limit)
	defer cancel()
	_, err := h.stack.Preview(ctx)
	return h.within(ctx, "the preview", err)
}

func (h *hubStack) up(opts ...optup.Option) error {
	ctx, cancel := context.WithTimeout(h.t.Context(), h.limit)
	defer cancel()
	_, err := h.stack.Up(ctx, opts...)
	return h.within(ctx, "the update", err)
}

func (h *hubStack) refresh(opts ...optrefresh.Option) error {
	ctx, cancel := context.WithTimeout(h.t.Context(), h.limit)
	defer cancel()
	_, err := h.stack.Refresh(ctx, opts...)
	return h.within(ctx, "the refresh", err)
}

func (h *hubStack) within(ctx context.Context, what string, err error) error {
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
// Kubernetes refuses: an object whose name exists, new data in an immutable ConfigMap, and another kind for
// a volume of the same name in the preview of the first change after an object's creation. The plugin
// creates an object under one field manager and previews that change under another, so the API server keeps
// the volume's old source beside the new one. So the first change after the hub's creation has a preview
// before its deploy, once to a file with accounts and once to one without, and so has each refused deploy.
// The other deploys have none: this API refuses nothing else in a preview alone.
//
// A hub goes from no accounts to a file A with accounts, to B, back to A and to B again, each by an
// ordinary deploy. A's object stands from its first deploy, or somebody has deleted it. The pod template
// of A is the same each time, so a server that runs A does not restart for it. Pulumi deletes no file. A
// partition that the stack sets on the StatefulSet holds in the first roll and in each later one. Each of
// these deploys takes the proofs of the accounts away before it writes the StatefulSet. The old
// place keeps its data from before the first accounts, through a changed value of the chart too.
//
// Where the object of the file in use is gone, a deploy alone does not bring it back. A refresh and a deploy
// do, and the pod template stays the same.
//
// The setting takes auth.conf out of the old place in the deploy after the comparison that wrote the
// key, and no later deploy needs the key. A file without accounts brings it back there before the first
// server restarts.
//
// A hub that begins with accounts never has auth.conf in the old place, until a file without accounts comes,
// which can be the first change after the hub's creation. On a hub without accounts, nats.conf counts too
// in the limit of one ConfigMap: over it, the preview fails, and an update starts no server.
func TestHubFileByPulumi(t *testing.T) {
	t.Cleanup(func() { require.NoError(t, natschart.Close()) })
	plugins := pulumiPlugins(t)
	for name, run := range map[string]func(*testing.T, string){
		"forward, back and forward again":                      hubFileForwardBackAndForwardAgain,
		"a file that somebody deleted while a server needs it": hubFileDeletedWhileInUse,
		"the old place after the comparison":                   hubFileLeavesTheOldPlaceAfterTheComparison,
		"a new hub":                                            hubFileOfANewHub,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run(t, plugins)
		})
	}
}

func hubFileForwardBackAndForwardAgain(t *testing.T, plugins string) {
	h := newHubStack(t, plugins)
	_, _, writes := h.deploy(flatHub())
	before(t, writes, sharedPath, statefulSetPath)
	old := h.api.held(sharedPath)
	require.Contains(t, h.api.data(sharedPath), "auth.conf")

	standing, err := gcp.ResolveClusteredNatsHub(flatHub())
	require.NoError(t, err)
	templates := map[string]any{}
	files := map[string]string{}
	for i, step := range []struct {
		file    string
		deleted bool
	}{{"example.a", false}, {"example.b", false}, {"example.a", false}, {"example.b", true}, {"example.a", true}} {
		args := accountsHub(step.file)
		if i > 0 {
			args.MaxFileStoreGb = pulumi.IntRef(standing.MaxFileStoreGb - 1)
		}
		if step.deleted {
			h.api.remove(files[step.file])
		}
		h.partition, h.previewed = 2-i%3, i == 0
		h.proofs(map[string]any{natsproof.LayoutKey: "example", "other": "kept"})
		configMap, authConf, writes := h.deploy(args)
		require.Equal(t, map[string]any{"auth.conf": authConf}, h.api.data(configMap))
		require.Equal(t, true, h.api.held(configMap)["immutable"])
		before(t, writes, configMap, statefulSetPath)
		before(t, writes, proofsPath, statefulSetPath)
		require.NotContains(t, h.api.data(proofsPath), natsproof.LayoutKey)
		require.Equal(t, "kept", h.api.data(proofsPath)["other"])
		require.Equal(t, old["data"], h.api.data(sharedPath), "deploy %d leaves the old place as it is", i)
		for _, write := range writes {
			require.NotContains(t, write, "DELETE")
		}
		spec := h.api.held(statefulSetPath)["spec"].(map[string]any)
		require.Equal(t, map[string]any{"type": "RollingUpdate", "rollingUpdate": map[string]any{"partition": float64(h.partition)}}, spec["updateStrategy"], "deploy %d holds the roll where the stack says", i)
		template := spec["template"]
		if first, seen := templates[step.file]; seen && i > 1 {
			require.Equal(t, first, template)
		}
		if i > 0 {
			templates[step.file] = template
		}
		files[step.file] = configMap
	}
	h.partition++
	h.proofs(map[string]any{natsproof.LayoutKey: "example", natsproof.ApartKey: "example"})
	_, _, writes = h.deploy(h.args)
	before(t, writes, proofsPath, statefulSetPath)
	require.Empty(t, h.api.data(proofsPath), "a deploy that changes the partition alone takes the proofs away too")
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

// A deploy from a file A that ends before the StatefulSet is written, to a file without accounts or to B,
// changes no object that the pod template of A names. So a server that restarts after it comes back on A,
// and a proof of A stays true.
//
// A deploy to B that is killed or cancelled after it has written the StatefulSet leaves a record of Pulumi
// that says A. The way back to A then writes no StatefulSet, and the servers finish the roll to B. So Gate
// fails that deploy, with the names that the hub gives it. After a refresh of the StatefulSet, a deploy gives
// the StatefulSet A, and Gate passes. B has other accounts, or another user's right alone, or A has no
// accounts.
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
	for name, row := range map[string]struct {
		back, ended  *gcp.ClusteredNatsHubArgs
		sameAccounts bool
		signal       syscall.Signal
	}{
		"other accounts":                 {accountsHub("example.a"), containment(), false, syscall.SIGKILL},
		"another right of a user":        {accountsHub("example.a"), accountsHub("example.b"), true, syscall.SIGKILL},
		"no accounts":                    {flatHub(), accountsHub("example.a"), false, syscall.SIGKILL},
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

			require.NoError(t, h.refresh(optrefresh.Target([]string{h.urnOf("kubernetes:apps/v1:StatefulSet")})))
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
	for _, step := range []struct {
		to   string
		args *gcp.ClusteredNatsHubArgs
	}{
		{"no accounts", flatHub()},
		{"other accounts", accountsHub("example.b")},
	} {
		h.args = step.args
		var ended error
		writes := h.api.writesOf(func() { ended = h.up() })
		for at, object := range named {
			require.Equal(t, object, h.api.held(at), "to %s: %s, after %q", step.to, at, writes)
		}
		require.ErrorContains(t, ended, "takes no write", "to %s", step.to)
		require.NotEmpty(t, writes, "to %s: the deploy ends on its way", step.to)
		require.Equal(t, servers, h.api.held(statefulSetPath), "to %s", step.to)
	}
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

// The first deploy that gives accounts to a hub whose own listener makes the streams that it misses ends
// before it writes the StatefulSet or the listener's Deployment, and it takes no proof away. With
// streamsOperatorMade it goes through. A hub whose accounts are proved takes the listener without that
// setting, also in the deploy that changes its file and so takes the proof away.
func TestAccountGateKindsGivesNoAccountsBesideAListenerThatMakesStreams(t *testing.T) {
	t.Cleanup(func() { require.NoError(t, natschart.Close()) })
	h := newHubStack(t, pulumiPlugins(t))
	listening := func(args *gcp.ClusteredNatsHubArgs, operatorMade bool) *gcp.ClusteredNatsHubArgs {
		args.StreamsOperatorMade = pulumi.BoolRef(operatorMade)
		args.Listener = &gcp.ClusteredHubListenerArgs{
			Image: "example.invalid/envoy@sha256:" + strings.Repeat("4", 64), MachineID: pulumi.StringRef("envoy-hub"), ClientNamespaces: []string{"legion"},
			NKey: "UBZEZDPQNFYMZ4J4XOLTB2IN5PBPZ6FZEGY55R623A4GPBPZLTQFKDYV", SeedSecretName: "example-seed", SeedSecretKey: "seed",
			OidcIssuer: "https://issuer.example", OidcAudience: "envoy", OidcAccounts: []string{"system:serviceaccount:legion:legion-worker"},
		}
		return args
	}
	h.deploy(listening(flatHub(), false))
	require.NotEmpty(t, h.api.held(listenerPath))
	proofs := map[string]any{natsproof.LayoutKey: "example", natsproof.ApartKey: "example"}
	h.proofs(proofs)
	h.args = listening(accountsHub("example.a"), false)
	h.args.Listener.Image = "example.invalid/envoy@sha256:" + strings.Repeat("5", 64)
	var refused error
	writes := h.api.writesOf(func() { refused = h.up() })
	require.ErrorContains(t, refused, "streamsOperatorMade")
	require.NotContains(t, writes, "WRITE "+statefulSetPath)
	require.NotContains(t, writes, "WRITE "+listenerPath)
	require.Equal(t, proofs, h.api.data(proofsPath))

	_, _, writes = h.deploy(listening(accountsHub("example.a"), true))
	require.Contains(t, writes, "WRITE "+statefulSetPath)
	require.Contains(t, writes, "WRITE "+listenerPath)
	h.proofs(map[string]any{natsproof.LayoutKey: h.accounts})
	_, _, writes = h.deploy(listening(accountsHub("example.b"), false))
	require.Contains(t, writes, "WRITE "+statefulSetPath)
	require.Contains(t, writes, "WRITE "+listenerPath)
	require.Empty(t, h.api.data(proofsPath))
}

func (h *hubStack) urnOf(typ string) string {
	h.t.Helper()
	state, err := h.stack.Export(h.t.Context())
	require.NoError(h.t, err)
	var held struct{ Resources []struct{ URN, Type string } }
	require.NoError(h.t, json.Unmarshal(state.Deployment, &held))
	var urns []string
	for _, resource := range held.Resources {
		if resource.Type == typ {
			urns = append(urns, resource.URN)
		}
	}
	require.Len(h.t, urns, 1)
	return urns[0]
}

func (h *hubStack) gate() error {
	h.t.Helper()
	set := h.api.held(statefulSetPath)
	revision := set["status"].(map[string]any)["updateRevision"]
	object := func(kind, name string, rest map[string]any) map[string]any {
		object := map[string]any{"apiVersion": "v1", "kind": kind, "metadata": map[string]any{"name": name, "namespace": "envoy", "labels": map[string]any{appsv1.ControllerRevisionHashLabelKey: revision}}}
		maps.Copy(object, rest)
		return object
	}
	for i := range int(set["spec"].(map[string]any)["replicas"].(float64)) {
		name := fmt.Sprintf("envoy-nats-%d", i)
		h.api.put("/api/v1/namespaces/envoy/pods/"+name, object("Pod", name, nil))
	}
	h.api.put(proofsPath, object("ConfigMap", natsproof.ProofsConfigMap, map[string]any{"data": map[string]any{natsproof.LayoutKey: h.accounts}}))
	metadata := set["metadata"].(map[string]any)
	_, err := accountgate.Gate(h.t.Context(), h.kubeconfig, accountgate.Request{
		Hub:      accountgate.Hub{Namespace: "envoy", StatefulSet: "envoy-nats", Service: "envoy-nats"},
		Accounts: h.accounts, FileConfigMap: h.file,
	}, accountgate.Passed{UID: metadata["uid"].(string), Generation: int64(metadata["generation"].(float64))}, clock.Real(), func(string) {})
	return err
}

func hubFileDeletedWhileInUse(t *testing.T, plugins string) {
	h := newHubStack(t, plugins)
	h.deploy(flatHub())
	old := h.api.data(sharedPath)
	configMap, authConf, _ := h.deploy(accountsHub())
	template := h.api.held(statefulSetPath)["spec"].(map[string]any)["template"]

	h.api.remove(configMap)
	h.deploy(accountsHub())
	require.Empty(t, h.api.data(configMap), "a deploy alone does not see that the object is gone")
	require.NoError(t, h.refresh())
	h.deploy(accountsHub())
	require.Equal(t, map[string]any{"auth.conf": authConf}, h.api.data(configMap))
	require.Equal(t, old, h.api.data(sharedPath), "the old place is as it was")
	require.Equal(t, template, h.api.held(statefulSetPath)["spec"].(map[string]any)["template"], "no server restarts")
}

func hubFileLeavesTheOldPlaceAfterTheComparison(t *testing.T, plugins string) {
	h := newHubStack(t, plugins)
	h.deploy(flatHub())
	_, authConf, _ := h.deploy(accountsHub())
	setting := func(args *gcp.ClusteredNatsHubArgs) *gcp.ClusteredNatsHubArgs {
		args.DropSharedAuthConf = true
		return args
	}
	h.refusedUnwritten(setting(accountsHub()), "dropSharedAuthConf", "has no key layout")
	digest, err := natslayout.DeclaredGraphDigestOf([]byte(authConf))
	require.NoError(t, err)
	h.proofs(map[string]any{"layout": strings.Repeat("0", 64)})
	h.refusedUnwritten(setting(accountsHub()), "dropSharedAuthConf", "is not its digest")
	h.proofs(map[string]any{"layout": digest})
	h.deploy(setting(accountsHub()))
	require.NotContains(t, h.api.data(sharedPath), "auth.conf")
	require.Contains(t, h.api.data(sharedPath), "nats.conf")
	h.proofs(map[string]any{})
	h.deploy(setting(accountsHub("example.later")))
	require.NotContains(t, h.api.data(sharedPath), "auth.conf")

	_, flat, writes := h.deploy(flatHub())
	require.Equal(t, flat, h.api.data(sharedPath)["auth.conf"])
	before(t, writes, sharedPath, statefulSetPath)
}

func hubFileOfANewHub(t *testing.T, plugins string) {
	h := newHubStack(t, plugins)
	h.deploy(accountsHub())
	require.NotContains(t, h.api.data(sharedPath), "auth.conf")
	h.previewed = true
	_, flat, writes := h.deploy(flatHub())
	require.Equal(t, flat, h.api.data(sharedPath)["auth.conf"])
	before(t, writes, sharedPath, statefulSetPath)

	empty := newHubStack(t, plugins)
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
	writes = empty.api.writesOf(func() { empty.refused(args, "at most 1048576") })
	require.NotContains(t, writes, "WRITE "+sharedPath)
	require.NotContains(t, writes, "WRITE "+statefulSetPath)
}
