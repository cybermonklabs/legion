//go:build gcpautomation

package gcp_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"path"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	p "github.com/pulumi/pulumi-go-provider"
	kubernetes "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes"
	batchv1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/batch/v1"
	corev1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/core/v1"
	metav1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/meta/v1"
	"github.com/pulumi/pulumi/sdk/v3/go/common/util/rpcutil"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	pulumirpc "github.com/pulumi/pulumi/sdk/v3/proto/go"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	k8sbatchv1 "k8s.io/api/batch/v1"
	k8smetav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8s "k8s.io/client-go/kubernetes"

	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/infra/accountgate"
	"github.com/cybermonklabs/legion/packages/envoy/infra/gcp"
	"github.com/cybermonklabs/legion/packages/envoy/infra/hubfile"
	"github.com/cybermonklabs/legion/packages/envoy/infra/internal/accountgatetest"
	"github.com/cybermonklabs/legion/packages/envoy/infra/internal/kubeclient"
	"github.com/cybermonklabs/legion/packages/envoy/infra/internal/natschart"
	"github.com/cybermonklabs/legion/packages/envoy/infra/provider"
	"github.com/cybermonklabs/legion/packages/envoy/natsproof"
)

const (
	newHubConfigMaps  = "/api/v1/namespaces/" + accountgatetest.Namespace + "/configmaps/"
	newHubPods        = "/api/v1/namespaces/" + accountgatetest.Namespace + "/pods/"
	newHubProofs      = newHubConfigMaps + natsproof.ProofsConfigMap
	newHubStatefulSet = "/apis/apps/v1/namespaces/" + accountgatetest.Namespace + "/statefulsets/" + accountgatetest.StatefulSet
	newHubCompareJob  = "/apis/batch/v1/namespaces/" + accountgatetest.JobNamespace + "/jobs/" + accountgate.JobName
	newHubStoresJob   = "/apis/batch/v1/namespaces/" + accountgatetest.Namespace + "/jobs/example-stores"
)

type jobsAPI struct {
	*hubAPI
	hub  *accountgatetest.Hub
	open accountgate.Opener
	logs sync.Map
}

func (a *jobsAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	at := r.URL.Path
	switch {
	case r.Method == http.MethodGet && path.Base(at) == "pods":
		a.pods(w, at, r.URL.Query().Get("labelSelector"))
	case r.Method == http.MethodGet && path.Base(at) == "log":
		output, _ := a.logs.Load(path.Dir(at))
		_, _ = fmt.Fprint(w, output)
	default:
		a.hubAPI.ServeHTTP(w, r)
		if path.Base(at) != "jobs" {
			at = path.Dir(at)
		}
		if r.Method != http.MethodGet && path.Base(at) == "jobs" {
			a.runJobs(r, at)
		}
	}
}

func (a *jobsAPI) under(dir string) []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.DeleteFunc(slices.Sorted(maps.Keys(a.objects)), func(at string) bool { return path.Dir(at) != dir })
}

func (a *jobsAPI) pods(w http.ResponseWriter, dir, selector string) {
	items := []any{}
	for _, at := range a.under(dir) {
		pod := a.held(at)
		labels, _ := pod["metadata"].(map[string]any)["labels"].(map[string]any)
		if name, value, _ := strings.Cut(selector, "="); labels[name] == value {
			items = append(items, pod)
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"kind": "PodList", "apiVersion": "v1", "items": items})
}

func (a *jobsAPI) runJobs(r *http.Request, dir string) {
	for _, at := range a.under(dir) {
		job := a.held(at)
		var typed k8sbatchv1.Job
		encoded, err := json.Marshal(job)
		if err == nil {
			err = json.Unmarshal(encoded, &typed)
		}
		if err != nil {
			panic(err)
		}
		if len(typed.Status.Conditions) > 0 {
			continue
		}
		ended := k8sbatchv1.JobComplete
		if typed.Name == accountgate.JobName {
			var output strings.Builder
			if accountgate.Command(r.Context(), a.hub.AfterTheList(r.Context(), typed.Spec.Template.Spec), &output, &output, a.open) != 0 {
				ended = k8sbatchv1.JobFailed
			}
			pod := path.Join("/api/v1/namespaces", typed.Namespace, "pods", typed.Name+"-example")
			a.logs.Store(pod, output.String())
			a.put(pod, map[string]any{"apiVersion": "v1", "kind": "Pod", "spec": job["spec"].(map[string]any)["template"].(map[string]any)["spec"], "metadata": map[string]any{
				"name": path.Base(pod), "namespace": typed.Namespace, "labels": map[string]any{k8sbatchv1.ControllerUidLabel: string(typed.UID)},
				"ownerReferences": []any{map[string]any{"apiVersion": "batch/v1", "kind": "Job", "name": typed.Name, "uid": string(typed.UID), "controller": true}},
			}})
		}
		job["status"] = map[string]any{"conditions": []any{map[string]any{"type": string(ended), "status": "True"}}}
		a.put(at, job)
	}
}

func serveEnvoyInfra() (port int, end func() error, err error) {
	envoyInfra, err := provider.New()
	if err != nil {
		return 0, nil, err
	}
	server, err := p.RawServer("envoy-infra", "0.0.1", envoyInfra)(nil)
	if err != nil {
		return 0, nil, err
	}
	cancel := make(chan bool)
	served, err := rpcutil.ServeWithOptions(rpcutil.ServeOptions{Cancel: cancel, Init: func(s *grpc.Server) error {
		pulumirpc.RegisterResourceProviderServer(s, server)
		return nil
	}})
	if err != nil {
		return 0, nil, err
	}
	return served.Port, func() error {
		close(cancel)
		return <-served.Done
	}, nil
}

type hubInputs gcp.ClusteredNatsHubArgs

func (hubInputs) ElementType() reflect.Type { return reflect.TypeFor[hubInputs]() }

type newHub struct {
	*hubStack
	hub                       *accountgatetest.Hub
	withConfigMap, withStores bool
}

func (h *newHub) program(ctx *pulumi.Context) error {
	cluster, err := kubernetes.NewProvider(ctx, "example", &kubernetes.ProviderArgs{Kubeconfig: pulumi.String(h.kubeconfig)})
	if err != nil {
		return err
	}
	if err := ctx.RegisterResourceTransform(withoutAwait); err != nil {
		return err
	}
	plugin := pulumi.Version("0.0.1")
	var hub gcp.ClusteredNatsHub
	if err := ctx.RegisterRemoteComponentResource("envoy-infra:gcp:ClusteredNatsHub", accountgatetest.StatefulSet, hubInputs(*h.args), &hub, plugin); err != nil {
		return err
	}
	needed := []pulumi.Resource{&hub}
	if h.withConfigMap {
		proofs, err := corev1.NewConfigMap(ctx, natsproof.ProofsConfigMap, &corev1.ConfigMapArgs{Metadata: &metav1.ObjectMetaArgs{
			Name: pulumi.String(natsproof.ProofsConfigMap), Namespace: pulumi.String(accountgatetest.Namespace),
		}}, pulumi.Provider(cluster))
		if err != nil {
			return err
		}
		needed = append(needed, proofs)
	}
	stores := struct{ name, hash pulumi.String }{pulumi.String(path.Base(newHubStoresJob)), "example-hash"}
	inputs := pulumi.Map{
		"kubeconfig": pulumi.String(h.kubeconfig), "namespace": pulumi.String(accountgatetest.Namespace),
		"statefulSetName": hub.StatefulSetName, "serviceName": pulumi.String(accountgatetest.Service),
		"accounts": hub.Accounts, "fileConfigMapName": hub.FileConfigMapName, "chartValuesHash": hub.ChartValuesHash,
		"compareJob": pulumi.Map{
			"namespace": pulumi.String(accountgatetest.JobNamespace), "serviceAccountName": pulumi.String(accountgatetest.JobAccount),
			"image": pulumi.String(accountgatetest.Image),
		},
	}
	if h.withStores {
		inputs["storesJob"] = pulumi.Map{"namespace": pulumi.String(accountgatetest.Namespace), "name": stores.name, "image": pulumi.String(accountgatetest.StoresImage), "hash": stores.hash}
	}
	var compared pulumi.CustomResourceState
	if err := ctx.RegisterResource("envoy-infra:index:AccountGate", "accounts", inputs, &compared, plugin, pulumi.DependsOn(needed)); err != nil || !h.withStores {
		return err
	}
	_, err = batchv1.NewJob(ctx, string(stores.name), &batchv1.JobArgs{
		Metadata: &metav1.ObjectMetaArgs{Name: stores.name, Namespace: pulumi.String(accountgatetest.Namespace)},
		Spec: &batchv1.JobSpecArgs{Template: &corev1.PodTemplateSpecArgs{
			Metadata: &metav1.ObjectMetaArgs{Annotations: pulumi.StringMap{accountgate.StoresHashAnnotation: stores.hash}},
			Spec: &corev1.PodSpecArgs{RestartPolicy: pulumi.String("Never"), Containers: corev1.ContainerArray{&corev1.ContainerArgs{
				Name: pulumi.String("stores"), Image: pulumi.String(accountgatetest.StoresImage),
			}}},
		}},
	}, pulumi.Provider(cluster), pulumi.DependsOn([]pulumi.Resource{&compared}))
	return err
}

func (h *hubStack) byPlugin(run func() error) error {
	port, end, err := serveEnvoyInfra()
	if err != nil {
		return err
	}
	h.stack.Workspace().SetEnvVar("PULUMI_DEBUG_PROVIDERS", fmt.Sprintf("envoy-infra:%d", port))
	return errors.Join(run(), end())
}

func (h *hubStack) upByPlugin() error { return h.byPlugin(func() error { return h.up() }) }

func (h *newHub) deploy() error {
	h.t.Helper()
	ended := make(chan error, 1)
	go func() { ended <- h.upByPlugin() }()
	testwait.Eventually(h.t, "the update to write the StatefulSet", func() bool {
		select {
		case err := <-ended:
			require.FailNow(h.t, "the update ended before it wrote the StatefulSet", "%v", err)
		default:
		}
		return len(h.api.held(newHubStatefulSet)) > 0
	})
	h.servers()
	return <-ended
}

func (h *newHub) servers() {
	h.t.Helper()
	cluster, err := kubeclient.Open(h.kubeconfig)
	require.NoError(h.t, err)
	file, err := hubfile.Now(h.t.Context(), cluster, accountgatetest.Namespace, accountgatetest.StatefulSet)
	require.NoError(h.t, err)
	h.hub.Begin(file.AuthConf)
	started, err := kubeclient.Open(h.hub.Kubeconfig)
	require.NoError(h.t, err)
	served, err := started.CoreV1().Endpoints(accountgatetest.Namespace).Get(h.t.Context(), accountgatetest.Service, k8smetav1.GetOptions{})
	require.NoError(h.t, err)
	h.api.put("/api/v1/namespaces/"+accountgatetest.Namespace+"/endpoints/"+accountgatetest.Service, map[string]any{"apiVersion": "v1", "kind": "Endpoints", "metadata": served.ObjectMeta, "subsets": served.Subsets})
	for _, name := range accountgatetest.Members {
		h.api.putPod(newHubPods+name, h.api.held(newHubStatefulSet))
	}
}

// One update with a file with accounts makes a hub of which nothing existed, and the empty ConfigMap of the
// proof. AccountGate waits for the servers and compares them, though no login service and no other client is
// connected, and only then the Job starts that makes the stores. The next update writes nothing. Where the
// first update has no such Job, it compares too, and the one that brings the Job compares once more before the
// Job starts. Where the stack does not make the ConfigMap, the update fails and names it, and that Job does
// not start.
//
// The stack takes the hub's component from the plugin, as each real stack does. Pulumi then starts what depends
// on the hub only once each object of it is there. With the component inside the program, it does not wait.
// Each update has a provider of its own: Pulumi cancels the provider when an update ends, and a provider that
// was cancelled ends each later call at once.
//
// At the end the stack takes the accounts away again, and the plugin's hook refuses that in the preview and in
// the update.
func TestAccountGateCompareLetsTheFirstDeployOfANewHubThroughByPulumi(t *testing.T) {
	t.Cleanup(func() { require.NoError(t, natschart.Close()) })
	plugins := pulumiPlugins(t)
	for name, row := range map[string]struct{ withConfigMap, withStores bool }{
		"with the ConfigMap of the proof":               {true, true},
		"without it":                                    {false, true},
		"with the Job of the stores in the next update": {true, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := &newHub{hubStack: &hubStack{t: t, api: newHubAPI(), limit: hubAPILimit, args: accountsHub()}, hub: accountgatetest.New(t), withConfigMap: row.withConfigMap, withStores: row.withStores}
			jobs := &jobsAPI{hubAPI: h.api, hub: h.hub, open: func() (k8s.Interface, error) { return kubeclient.Open(h.kubeconfig) }}
			server := httptest.NewServer(jobs)
			t.Cleanup(server.Close)
			h.kubeconfig = hubAPIKubeconfig(server.URL)
			h.args.Kubeconfig, h.args.Namespace = pulumi.String(h.kubeconfig), accountgatetest.Namespace
			h.args.Name, h.args.ServiceName = accountgatetest.StatefulSet, accountgatetest.Service
			h.stack = newPulumiStack(t, plugins, "new-hub", h.program)

			var err error
			writes := h.api.writesOf(func() { err = h.deploy() })
			require.Equal(t, make([]uint64, len(accountgatetest.Members)), h.hub.Connections())
			if !row.withConfigMap {
				require.ErrorContains(t, err, natsproof.ProofsConfigMap)
				require.NotContains(t, writes, "WRITE "+newHubStoresJob)
				return
			}
			require.NoError(t, err)
			before(t, writes, newHubStatefulSet, newHubCompareJob)
			if !row.withStores {
				require.NotContains(t, writes, "WRITE "+newHubStoresJob)
				require.Contains(t, h.api.data(newHubProofs), natsproof.LayoutKey)
				h.withStores = true
				writes = h.api.writesOf(func() { require.NoError(t, h.upByPlugin()) })
			}
			before(t, writes, newHubCompareJob, newHubStoresJob)
			before(t, writes[slices.Index(writes, "WRITE "+newHubCompareJob):], newHubProofs, newHubStoresJob)
			settings, err := gcp.ResolveClusteredNatsHub(h.args)
			require.NoError(t, err)
			accounts, err := accountgate.AccountsOf([]byte(settings.AuthConf))
			require.NoError(t, err)
			require.Equal(t, accounts, h.api.data(newHubProofs)[natsproof.LayoutKey])

			require.Empty(t, h.api.writesOf(func() { require.NoError(t, h.upByPlugin()) }))

			h.args.AccountLayout = ""
			for _, run := range []func() error{func() error { return h.byPlugin(h.preview) }, h.upByPlugin} {
				require.Empty(t, h.api.writesOf(func() { require.ErrorContains(t, run(), "this hub runs with accounts") }))
			}
		})
	}
}
