//go:build gcpautomation

package gcp_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"path"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	kubernetes "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes"
	corev1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/core/v1"
	metav1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/meta/v1"
	"github.com/pulumi/pulumi/sdk/v3/go/auto/optup"
	"github.com/pulumi/pulumi/sdk/v3/go/common/apitype"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/cybermonklabs/legion/packages/envoy/infra/gcp"
)

const (
	migrateJobsPath = "/apis/batch/v1/namespaces/dispatch/jobs"
	migrateJobLimit = 30 * time.Second
)

type migrateJobAPI struct {
	mu     sync.Mutex
	jobs   map[string]map[string]any
	writes []string
}

func (a *migrateJobAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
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
	switch at {
	case "/version":
		answer(200, map[string]string{"major": "1", "minor": "35", "gitVersion": "v1.35.0"})
		return
	case "/api":
		answer(200, map[string]any{"kind": "APIVersions", "apiVersion": "v1", "versions": []string{"v1"}})
		return
	case "/apis":
		served := map[string]string{"groupVersion": "batch/v1", "version": "v1"}
		answer(200, map[string]any{"kind": "APIGroupList", "apiVersion": "v1", "groups": []any{map[string]any{"name": "batch", "versions": []any{served}, "preferredVersion": served}}})
		return
	case "/api/v1":
		answer(200, map[string]any{"kind": "APIResourceList", "apiVersion": "v1", "groupVersion": "v1", "resources": []any{}})
		return
	case "/apis/batch/v1":
		jobs := map[string]any{"name": "jobs", "namespaced": true, "kind": "Job", "verbs": []string{"get", "list", "create", "update", "patch", "delete", "watch"}}
		answer(200, map[string]any{"kind": "APIResourceList", "apiVersion": "v1", "groupVersion": "batch/v1", "resources": []any{jobs}})
		return
	case "/openapi/v2":
		w.Header().Set("Content-Type", "application/octet-stream")
		return
	}
	if at == migrateJobsPath && r.Method == http.MethodGet {
		items := []any{}
		for _, name := range slices.Sorted(maps.Keys(a.jobs)) {
			items = append(items, a.jobs[name])
		}
		answer(200, map[string]any{"kind": "JobList", "apiVersion": "batch/v1", "metadata": map[string]any{"resourceVersion": "1"}, "items": items})
		return
	}
	if (at != migrateJobsPath || r.Method != http.MethodPost) && path.Dir(at) != migrateJobsPath {
		refuse(404, "NotFound", r.Method+" "+at+" is not there")
		return
	}
	name := path.Base(at)
	held, exists := a.jobs[name]
	dryRun := r.URL.Query().Get("dryRun") != ""
	switch r.Method {
	case http.MethodGet:
		if !exists {
			refuse(404, "NotFound", fmt.Sprintf("jobs.batch %q not found", name))
			return
		}
		answer(200, held)
		return
	case http.MethodDelete:
		if !dryRun {
			a.writes = append(a.writes, "DELETE "+name)
			delete(a.jobs, name)
		}
		answer(200, map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Success", "code": 200})
		return
	}
	body, err := io.ReadAll(r.Body)
	var job map[string]any
	if err == nil {
		err = yaml.Unmarshal(body, &job)
	}
	metadata, _ := job["metadata"].(map[string]any)
	if err != nil || metadata == nil {
		refuse(400, "BadRequest", fmt.Sprintf("no Job: %v", err))
		return
	}
	if at == migrateJobsPath {
		name, _ = metadata["name"].(string)
		if _, exists := a.jobs[name]; exists {
			refuse(409, "AlreadyExists", fmt.Sprintf("jobs.batch %q already exists", name))
			return
		}
	}
	if exists {
		if !dryRun {
			a.writes = append(a.writes, r.Method+" "+name)
		}
		refuse(422, "Invalid", fmt.Sprintf("Job.batch %q is invalid: spec.template: Invalid value: the pod template: field is immutable", name))
		return
	}
	now := time.Now().UTC().Format(time.RFC3339)
	metadata["uid"], metadata["resourceVersion"], metadata["generation"] = "uid-"+name, "1", 1
	job["status"] = map[string]any{
		"startTime": now, "completionTime": now, "succeeded": 1,
		"conditions": []any{map[string]any{"type": "Complete", "status": "True", "lastTransitionTime": now}},
	}
	if !dryRun {
		a.writes = append(a.writes, "CREATE "+name)
		a.jobs[name] = job
	}
	answer(201, job)
}

func (a *migrateJobAPI) writesOf(deploy func()) []string {
	a.mu.Lock()
	before := len(a.writes)
	a.mu.Unlock()
	deploy()
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.writes[before:])
}

func (a *migrateJobAPI) names() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Sorted(maps.Keys(a.jobs))
}

// TestTheMigrateJobIsReplacedOnAnyChange deploys the migrate Job of gcp:Dispatch with the pinned Pulumi
// plugin against an API that refuses every change of a Job, as Kubernetes refuses a change of the pod
// template of a finished Job. A new deadline makes a new Job beside the old one, and Pulumi then deletes
// the old one, so the apply writes no change to a Job. Without a change, Pulumi leaves the Job alone. An
// update that Kubernetes refused before leaves its error in the state, and the next preview replaces the
// Job for it too.
func TestTheMigrateJobIsReplacedOnAnyChange(t *testing.T) {
	plugins := pulumiPlugins(t)
	api := &migrateJobAPI{jobs: map[string]map[string]any{}}
	server := httptest.NewServer(api)
	t.Cleanup(server.Close)
	kubeconfig := fmt.Sprintf(`{"apiVersion": "v1", "kind": "Config", "current-context": "fixture", "contexts": [{"name": "fixture", "context": {"cluster": "fixture", "user": "fixture"}}],
		"clusters": [{"name": "fixture", "cluster": {"server": %q}}], "users": [{"name": "fixture", "user": {"token": "example-token"}}]}`, server.URL)
	deadline := 900
	stack := newPulumiStack(t, plugins, "migrate-job", func(ctx *pulumi.Context) error {
		provider, err := kubernetes.NewProvider(ctx, "fixture", &kubernetes.ProviderArgs{
			Kubeconfig: pulumi.String(kubeconfig), EnableServerSideApply: pulumi.Bool(true),
		})
		if err != nil {
			return err
		}
		_, err = gcp.NewDispatchMigrateJob(ctx, "migrate-dispatch", "dispatch", deadline, corev1.PodTemplateSpecArgs{
			Metadata: &metav1.ObjectMetaArgs{Labels: pulumi.StringMap{"dispatch-migrate": pulumi.String("dispatch")}},
			Spec: corev1.PodSpecArgs{
				RestartPolicy: pulumi.String("OnFailure"),
				Containers: corev1.ContainerArray{corev1.ContainerArgs{
					Name: pulumi.String("envoy-dispatch"), Image: pulumi.String("example.invalid/envoy@sha256:" + strings.Repeat("1", 64)),
					Command: pulumi.ToStringArray([]string{"/usr/local/bin/envoy-dispatch", "migrate"}),
				}},
			},
		}, pulumi.Provider(provider), pulumi.Transforms([]pulumi.ResourceTransform{withoutAwait}))
		return err
	})
	within := func(run func(context.Context) error) error {
		ctx, cancel := context.WithTimeout(t.Context(), migrateJobLimit)
		defer cancel()
		return run(ctx)
	}
	preview := func() map[apitype.OpType]int {
		t.Helper()
		var changes map[apitype.OpType]int
		require.NoError(t, within(func(ctx context.Context) error {
			result, err := stack.Preview(ctx)
			changes = result.ChangeSummary
			return err
		}))
		return changes
	}
	up := func(opts ...optup.Option) []string {
		t.Helper()
		return api.writesOf(func() {
			require.NoError(t, within(func(ctx context.Context) error {
				_, err := stack.Up(ctx, append([]optup.Option{optup.Parallel(1)}, opts...)...)
				return err
			}))
		})
	}
	unchanged := map[apitype.OpType]int{apitype.OpSame: 3}
	replaced := map[apitype.OpType]int{apitype.OpSame: 2, apitype.OpReplace: 1}

	writes := up()
	first := api.names()
	require.Len(t, first, 1)
	require.Equal(t, []string{"CREATE " + first[0]}, writes)
	require.Equal(t, unchanged, preview())

	deadline = 1500
	require.Equal(t, replaced, preview(), "a new deadline replaces the Job")
	writes = up()
	second := api.names()
	require.Len(t, second, 1)
	require.NotEqual(t, first, second)
	require.Equal(t, []string{"CREATE " + second[0], "DELETE " + first[0]}, writes, "the new Job comes before the old one goes, and no Job is changed")

	require.Empty(t, up(optup.ExpectNoChanges()), "without a change Pulumi leaves the Job alone")
	require.Equal(t, second, api.names())

	require.NoError(t, within(func(ctx context.Context) error {
		exported, err := stack.Export(ctx)
		if err != nil {
			return err
		}
		var deployment apitype.DeploymentV3
		if err := json.Unmarshal(exported.Deployment, &deployment); err != nil {
			return err
		}
		jobs := 0
		for i, r := range deployment.Resources {
			if r.Type == "kubernetes:batch/v1:Job" {
				deployment.Resources[i].InitErrors = []string{"refused"}
				jobs++
			}
		}
		require.Equal(t, 1, jobs)
		exported.Deployment, err = json.Marshal(deployment)
		if err != nil {
			return err
		}
		return stack.Import(ctx, exported)
	}))
	require.Equal(t, replaced, preview(), "a refused update in the state replaces the Job")
}
