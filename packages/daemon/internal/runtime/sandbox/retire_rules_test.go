package sandbox

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gopkg.in/evanphx/json-patch.v4"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/dynamic"
	kubefake "k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const retirementTestConfigMap = "example-config"

func retirementFixture(t *testing.T) (clean sandbox, legacy corev1.PodSpec) {
	t.Helper()
	r, err := configure(testOptions())
	if err != nil {
		t.Fatal(err)
	}
	clean = r.sandboxManifest(launchOf(t, r, rootSpec(t)))
	clean.UID = "uid-sandbox-running"
	clean.ResourceVersion = "1"
	clean.Generation = 2
	clean.CreationTimestamp = metav1.NewTime(rigNow)
	clean.Spec.OperatingMode = modeRunning
	if len(clean.Spec.VolumeClaimTemplates) != 0 {
		t.Fatal("the running issue fixture must have an ephemeral workspace")
	}
	clean.Spec.PodTemplate.Spec.Volumes = append(clean.Spec.PodTemplate.Spec.Volumes, corev1.Volume{
		Name: "project-settings",
		VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{
			LocalObjectReference: corev1.LocalObjectReference{Name: retirementTestConfigMap},
			Items:                []corev1.KeyToPath{{Key: "other.md", Path: "other.md"}},
		}},
	})
	legacy = *clean.Spec.PodTemplate.Spec.DeepCopy()
	legacy.Volumes = slices.Insert(legacy.Volumes, 0, corev1.Volume{
		Name: "project-rules",
		VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{
			LocalObjectReference: corev1.LocalObjectReference{Name: retirementTestConfigMap},
			Items:                []corev1.KeyToPath{{Key: "rules.md", Path: "rules.md"}},
		}},
	})
	mount := corev1.VolumeMount{
		Name: "project-rules", MountPath: "/home/legion/.omp/profiles/legion/agent/RULES.md",
		SubPath: "rules.md", ReadOnly: true,
	}
	legacy.Containers[0].VolumeMounts = slices.Insert(legacy.Containers[0].VolumeMounts, 0, mount)
	mount.MountPath = HomeMountsDir + "/.omp/profiles/legion/agent/RULES.md"
	legacy.Containers[0].VolumeMounts = append(legacy.Containers[0].VolumeMounts, mount)
	return clean, legacy
}

func retirementObject(t *testing.T, s sandbox, spec corev1.PodSpec) *unstructured.Unstructured {
	t.Helper()
	s.Spec.PodTemplate.Spec = spec
	u, err := encodeSandbox(s)
	if err != nil {
		t.Fatal(err)
	}
	if err := unstructured.SetNestedField(u.Object, "Retain", "spec", "shutdownPolicy"); err != nil {
		t.Fatal(err)
	}
	return u
}

func retirementRead(t *testing.T, g *rig, name string) *unstructured.Unstructured {
	t.Helper()
	u, err := g.r.sandboxClient().Get(g.ctx, name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func TestReconcileOrphansPreviewsProjectRulesRetirementByDefault(t *testing.T) {
	t.Parallel()
	checkProjectRulesRetirementHTTP(t, false, nil, "verified")
}

func TestReconcileOrphansAppliesProjectRulesRetirementWhenExplicit(t *testing.T) {
	t.Parallel()
	checkProjectRulesRetirementHTTP(t, true, nil, "")
}

func TestReconcileOrphansRefusesUnexpectedProjectRulesPreview(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(*unstructured.Unstructured)
	}{
		{"label", func(u *unstructured.Unstructured) {
			u.SetLabels(map[string]string{"example": "preview-sensitive-value"})
		}},
		{"spec", func(u *unstructured.Unstructured) {
			u.Object["spec"] = map[string]any{"example": "preview-sensitive-value"}
		}},
		{"status", func(u *unstructured.Unstructured) {
			u.Object["status"] = map[string]any{"example": "preview-sensitive-value"}
		}},
		{"uid", func(u *unstructured.Unstructured) { u.SetUID("different-uid") }},
		{"resource version", func(u *unstructured.Unstructured) { u.SetResourceVersion("8") }},
		{"generation", func(u *unstructured.Unstructured) { u.SetGeneration(4) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkProjectRulesRetirementHTTP(t, false, tc.change, "refused")
		})
	}
}

func checkProjectRulesRetirementHTTP(t *testing.T, apply bool, change func(*unstructured.Unstructured), receiptStatus string) {
	t.Helper()
	clean, legacy := retirementFixture(t)
	seen := retirementObject(t, clean, legacy)
	live := seen.DeepCopy()
	live.SetResourceVersion("7") // The fence must use the fresh API read, not the informer version.
	original, err := live.MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	wantPatch := fmt.Sprintf(`[`+
		`{"op":"test","path":"/metadata/uid","value":"uid-sandbox-running"},`+
		`{"op":"test","path":"/metadata/resourceVersion","value":"7"},`+
		`{"op":"remove","path":"/spec/podTemplate/spec/containers/0/volumeMounts/%d","value":null},`+
		`{"op":"remove","path":"/spec/podTemplate/spec/containers/0/volumeMounts/0","value":null},`+
		`{"op":"remove","path":"/spec/podTemplate/spec/volumes/0","value":null}]`,
		len(clean.Spec.PodTemplate.Spec.Containers[0].VolumeMounts)+1)

	var mu sync.Mutex
	stored := bytes.Clone(original)
	var patches int
	var body, contentType string
	var dryRun []string
	path := "/apis/agents.x-k8s.io/v1beta1/namespaces/" + live.GetNamespace() + "/sandboxes/" + live.GetName()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if req.URL.Path != path {
			http.NotFound(w, req)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch req.Method {
		case http.MethodGet:
			_, _ = w.Write(stored)
		case http.MethodPatch:
			patches++
			dryRun = req.URL.Query()["dryRun"]
			contentType = req.Header.Get("Content-Type")
			data, err := io.ReadAll(req.Body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			body = string(data)
			patch, err := jsonpatch.DecodePatch(data)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			projected, err := patch.Apply(stored)
			if err != nil {
				t.Errorf("the received patch did not apply to the stored Sandbox: %v", err)
				http.Error(w, err.Error(), http.StatusConflict)
				return
			}
			var answer unstructured.Unstructured
			if err := answer.UnmarshalJSON(projected); err != nil {
				t.Errorf("the received patch did not produce a Sandbox: %v", err)
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			answer.SetGeneration(live.GetGeneration() + 1)
			preview := slices.Equal(dryRun, []string{metav1.DryRunAll})
			if preview {
				// A Kubernetes PATCH can update the server's field ownership records.
				answer.Object["metadata"].(map[string]any)["managedFields"] = []any{
					map[string]any{"manager": "example-daemon", "operation": "Update"},
				}
			} else {
				answer.SetResourceVersion("8")
			}
			if change != nil {
				change(&answer)
			}
			projected, err = answer.MarshalJSON()
			if err != nil {
				t.Errorf("encode PATCH response: %v", err)
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			if !preview {
				stored = projected
			}
			_, _ = w.Write(projected)
		default:
			http.Error(w, "unexpected "+req.Method, http.StatusMethodNotAllowed)
		}
	}))
	t.Cleanup(server.Close)
	client, err := dynamic.NewForConfig(requestConfig(&rest.Config{Host: server.URL}))
	if err != nil {
		t.Fatal(err)
	}
	opts := testOptions()
	opts.Now = func() time.Time { return rigNow }
	opts.RetireProjectRulesConfigMap = retirementTestConfigMap
	opts.RetireProjectRulesApply = apply
	var logs testlog.Buffer
	opts.Log = slog.New(slog.NewJSONHandler(&logs, nil))
	r, err := configure(opts)
	if err != nil {
		t.Fatal(err)
	}
	kube := kubefake.NewClientset()
	ctx := testwait.Context(t)
	if err := r.startInformers(ctx, runtimeClients{
		informers: kubeClients{dyn: newDynamic(t, seen), kube: kube},
		requests:  kubeClients{dyn: client, kube: kube},
	}); err != nil {
		t.Fatal(err)
	}
	if err := r.ReconcileOrphans(ctx, nil, 0); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	defer mu.Unlock()
	if patches != 1 {
		t.Fatalf("retirement sent %d Sandbox patches, want one", patches)
	}
	if contentType != "application/json-patch+json" || body != wantPatch {
		t.Errorf("retirement sent %q patch %s, want %s", contentType, body, wantPatch)
	}
	if apply {
		if len(dryRun) != 0 {
			t.Errorf("explicit apply sent dryRun = %q, want none", dryRun)
		}
		want := retirementObject(t, clean, clean.Spec.PodTemplate.Spec)
		want.SetGeneration(3)
		want.SetResourceVersion("8")
		wantBytes, err := want.MarshalJSON()
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(stored, wantBytes) {
			t.Error("explicit apply did not store exactly the retired template")
		}
		return
	}
	if !slices.Equal(dryRun, []string{metav1.DryRunAll}) {
		t.Errorf("retirement dryRun = %q, want [%q]", dryRun, metav1.DryRunAll)
	}
	if !bytes.Equal(stored, original) {
		t.Error("preview changed the stored Sandbox template bytes")
	}
	var receipts []logLine
	for _, line := range allLines(t, &logs) {
		if line.msg() == "sandbox runtime: project rules retirement preview" {
			receipts = append(receipts, line)
		}
	}
	if len(receipts) != 1 || receipts[0].str("sandbox") != live.GetName() ||
		receipts[0].str("uid") != string(live.GetUID()) || receipts[0].str("status") != receiptStatus {
		t.Errorf("preview receipts = %v, want one %q receipt naming Sandbox %s and its UID", receipts, receiptStatus, live.GetName())
	}
	if strings.Contains(logs.String(), "preview-sensitive-value") {
		t.Error("preview leaked the API response into the daemon log")
	}
}

type rulesWarningLog struct{ log *slog.Logger }

func (w rulesWarningLog) HandleWarningHeaderWithContext(_ context.Context, _ int, _ string, text string) {
	w.log.Warn(text)
}

func TestReconcileOrphansRedactsProjectRulesRetirementHTTPDiagnostics(t *testing.T) {
	t.Parallel()
	const getWarning = "example-sensitive-get-warning"
	const patchWarning = "example-sensitive-patch-warning"
	const statusMessage = "example-sensitive-api-error"
	for _, tc := range []struct {
		name  string
		apply bool
	}{
		{name: "preview"},
		{name: "apply", apply: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			clean, legacy := retirementFixture(t)
			held := retirementObject(t, clean, legacy)
			var logs testlog.Buffer
			log := slog.New(slog.NewJSONHandler(&logs, nil))
			var patches atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch req.Method {
				case http.MethodGet:
					w.Header().Set("Warning", `299 - "`+getWarning+`"`)
					raw, err := held.MarshalJSON()
					if err != nil {
						t.Error(err)
						http.Error(w, "could not encode Sandbox", http.StatusInternalServerError)
						return
					}
					_, _ = w.Write(raw)
				case http.MethodPatch:
					patches.Add(1)
					w.Header().Set("Warning", `299 - "`+patchWarning+`"`)
					w.WriteHeader(http.StatusForbidden)
					_, _ = fmt.Fprintf(w, `{"apiVersion":"v1","kind":"Status","status":"Failure","reason":"Forbidden","code":403,"message":%q}`, statusMessage)
				default:
					http.Error(w, "unexpected "+req.Method, http.StatusMethodNotAllowed)
				}
			}))
			t.Cleanup(server.Close)

			opts := testOptions()
			opts.Now = func() time.Time { return rigNow }
			opts.RetireProjectRulesConfigMap = retirementTestConfigMap
			opts.RetireProjectRulesApply = tc.apply
			opts.Log = log
			r, err := configure(opts)
			if err != nil {
				t.Fatal(err)
			}
			requests, err := clientsOf(requestConfig(&rest.Config{Host: server.URL, WarningHandlerWithContext: rulesWarningLog{log}}))
			if err != nil {
				t.Fatal(err)
			}
			ctx := testwait.Context(t)
			if err := r.startInformers(ctx, runtimeClients{
				informers: kubeClients{dyn: newDynamic(t, held), kube: kubefake.NewClientset()},
				requests:  requests,
			}); err != nil {
				t.Fatal(err)
			}
			if err := r.ReconcileOrphans(ctx, nil, 0); err != nil {
				t.Fatal(err)
			}
			if patches.Load() != 1 {
				t.Fatalf("retirement PATCH requests = %d, want one rejected by the server", patches.Load())
			}
			before := logs.String()
			for _, sentinel := range []string{getWarning, patchWarning, statusMessage} {
				if strings.Contains(before, sentinel) {
					t.Errorf("retirement logged API payload %q", sentinel)
				}
			}
			refusals := 0
			for _, line := range allLines(t, &logs) {
				if line.str("status") == "refused" && line.str("sandbox") == held.GetName() &&
					line.str("uid") == string(held.GetUID()) {
					refusals++
				}
			}
			if refusals != 1 {
				t.Errorf("retirement reported %d refusals with the Sandbox name and UID, want one", refusals)
			}
			if _, err := r.sandboxClient().Get(ctx, held.GetName(), metav1.GetOptions{}); err != nil {
				t.Fatal(err)
			}
			if after := strings.TrimPrefix(logs.String(), before); !strings.Contains(after, getWarning) {
				t.Error("ordinary GET did not deliver the same Warning header to the client-go warning handler")
			}
		})
	}
}

func TestReconcileOrphansProjectRulesRetirementOptInAndIdempotence(t *testing.T) {
	t.Parallel()
	clean, legacy := retirementFixture(t)
	want := retirementObject(t, clean, clean.Spec.PodTemplate.Spec)
	held := retirementObject(t, clean, legacy)
	pod := podObject(clean.Name, "uid-pod-running", string(clean.UID), clean.Labels, runningStatusOf(legacy))
	pod.Spec = *legacy.DeepCopy()
	neighbor := want.DeepCopy()
	neighbor.SetName("legion-example-neighbor")
	neighbor.SetUID("uid-sandbox-clean-neighbor")
	for _, tc := range []struct {
		name, target string
		apply        bool
	}{
		{name: "disabled"},
		{name: "apply without target", apply: true},
		{name: "enabled", target: retirementTestConfigMap, apply: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newRig(t, []k8sruntime.Object{held, pod, neighbor}, withoutController(), withOptions(func(o *Options) {
				o.RetireProjectRulesConfigMap = tc.target
				o.RetireProjectRulesApply = tc.apply
			}))
			g.clearActions()
			if err := g.r.ReconcileOrphans(g.ctx, nil, 0); err != nil {
				t.Fatal(err)
			}
			requests := g.requests()
			got := retirementRead(t, g, clean.Name)
			writes := g.writes()
			if tc.target == "" {
				if !reflect.DeepEqual(got.Object, held.Object) || len(requests) != 0 {
					t.Fatalf("disabled maintenance changed the template or sent requests: %v", requests)
				}
				return
			}
			if slices.ContainsFunc(requests, func(a action) bool {
				return a.verb == "get" && a.resource == "sandboxes" && a.name == neighbor.GetName()
			}) {
				t.Error("maintenance read the clean neighbor from the API")
			}
			if len(writes) != 1 || writes[0].verb != "patch" || writes[0].name != clean.Name || writes[0].resource != "sandboxes" || writes[0].subresource != "" {
				t.Fatalf("first pass writes = %v, want only a Sandbox patch", writes)
			}
			got.SetGeneration(want.GetGeneration())
			got.SetResourceVersion(want.GetResourceVersion())
			if !reflect.DeepEqual(got.Object, want.Object) {
				t.Error("the running issue template changed beyond the retired volume and mounts, or they remain")
			}
			if got := retirementRead(t, g, neighbor.GetName()); !reflect.DeepEqual(got.Object, neighbor.Object) {
				t.Error("the clean neighbor changed")
			}
			if got := g.pod(clean.Name); !reflect.DeepEqual(got, pod) {
				t.Error("the existing issue Pod changed")
			}
			g.clearActions()
			if err := g.r.ReconcileOrphans(g.ctx, nil, 0); err != nil {
				t.Fatal(err)
			}
			if writes := g.writes(); len(writes) != 0 {
				t.Errorf("second pass writes = %v, want none", writes)
			}
		})
	}
}

func TestReconcileOrphansRefusesMalformedProjectRulesAndSweepsOtherSandboxes(t *testing.T) {
	t.Parallel()
	clean, legacy := retirementFixture(t)
	for _, tc := range []struct {
		name string
		edit func(*corev1.PodSpec)
	}{
		{"mixed keys", func(s *corev1.PodSpec) {
			cm := s.Volumes[0].ConfigMap
			cm.Items = append(cm.Items, corev1.KeyToPath{Key: "other.md", Path: "other.md"})
		}},
		{"mixed sources", func(s *corev1.PodSpec) {
			s.Volumes[0].EmptyDir = &corev1.EmptyDirVolumeSource{}
		}},
		{"omitted items", func(s *corev1.PodSpec) {
			s.Volumes[0].ConfigMap.Items = nil
		}},
		{"no rules mounts", func(s *corev1.PodSpec) {
			s.Containers[0].VolumeMounts = slices.DeleteFunc(s.Containers[0].VolumeMounts,
				func(m corev1.VolumeMount) bool { return m.Name == "project-rules" })
		}},
		{"another ConfigMap", func(s *corev1.PodSpec) {
			s.Volumes[0].ConfigMap.Name = "unconfigured-config"
		}},
		{"another volume name", func(s *corev1.PodSpec) {
			v := s.Volumes[0].DeepCopy()
			v.Name = "unexpected-rules"
			s.Volumes = append(s.Volumes, *v)
		}},
		{"projected source", func(s *corev1.PodSpec) {
			s.Volumes = append(s.Volumes, corev1.Volume{
				Name: "unexpected-projection",
				VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{
					Sources: []corev1.VolumeProjection{{ConfigMap: &corev1.ConfigMapProjection{
						LocalObjectReference: corev1.LocalObjectReference{Name: retirementTestConfigMap},
						Items:                []corev1.KeyToPath{{Key: "rules.md", Path: "rules.md"}},
					}}},
				}},
			})
		}},
		{"unexpected init mount", func(s *corev1.PodSpec) {
			s.InitContainers[0].VolumeMounts = append(s.InitContainers[0].VolumeMounts,
				corev1.VolumeMount{Name: "project-rules", MountPath: "/unexpected", ReadOnly: true, SubPath: "rules.md"})
		}},
		{"subPath expression", func(s *corev1.PodSpec) {
			s.Containers[0].VolumeMounts[0].SubPathExpr = "$(UNEXPECTED)"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := legacy.DeepCopy()
			tc.edit(spec)
			held := retirementObject(t, clean, *spec)
			orphan := sandboxObject(t, "legion-example-orphan", "uid-sandbox-orphan", modeSuspended,
				map[string]string{labelProject: testProject, labelIssue: childIssue, labelTree: childIssue})
			g := newRig(t, []k8sruntime.Object{held, orphan}, withoutController(), withOptions(func(o *Options) {
				o.RetireProjectRulesConfigMap = retirementTestConfigMap
				o.RetireProjectRulesApply = true
			}))
			g.store.close(childIssue)
			g.clearActions()
			if err := g.r.ReconcileOrphans(g.ctx, nil, 0); err != nil {
				t.Fatal(err)
			}
			if !slices.ContainsFunc(g.requests(), func(a action) bool {
				return a.verb == "get" && a.resource == "sandboxes" && a.name == clean.Name
			}) {
				t.Fatal("the malformed template was not read from the API")
			}
			if got := retirementRead(t, g, clean.Name); !reflect.DeepEqual(got.Object, held.Object) {
				t.Error("the unexpected projection was modified")
			}
			if writes := g.writes(); len(writes) != 1 || writes[0].verb != "delete" || writes[0].name != orphan.GetName() {
				t.Errorf("writes = %v, want only the unrelated orphan's deletion", writes)
			}
			if got := g.sandbox(orphan.GetName()); got != nil {
				t.Error("the unrelated orphan was not swept")
			}
		})
	}
}

type retirementTimeoutLimiter struct {
	*fakeLimiter
	wait func(context.Context) error
}

func (l retirementTimeoutLimiter) Wait(ctx context.Context) error { return l.wait(ctx) }

func TestReconcileOrphansProjectRulesRetirementTimeoutDoesNotFailSweep(t *testing.T) {
	t.Parallel()
	clean, legacy := retirementFixture(t)
	held := retirementObject(t, clean, legacy)
	orphan := sandboxObject(t, "legion-example-orphan", "uid-sandbox-orphan", modeSuspended,
		map[string]string{labelProject: testProject, labelIssue: childIssue, labelTree: childIssue})
	type sweepKey struct{}
	ctx := context.WithValue(context.Background(), sweepKey{}, true)
	var g *rig
	var timedOut bool
	limiter := retirementTimeoutLimiter{fakeLimiter: newFakeLimiter(1, 1), wait: func(ctx context.Context) error {
		deadline, bounded := ctx.Deadline()
		if ctx.Value(sweepKey{}) != true || !bounded {
			return nil
		}
		timedOut = true
		if time.Until(deadline) > 5*time.Second {
			t.Error("maintenance has no short deadline of its own")
		}
		if got := g.sandbox(orphan.GetName()); got != nil {
			t.Error("maintenance started before ordinary reconciliation deleted the orphan")
		}
		return context.DeadlineExceeded
	}}
	g = newRig(t, []k8sruntime.Object{held, orphan}, withoutController(), withClientLimiter(limiter), withOptions(func(o *Options) {
		o.RetireProjectRulesConfigMap = retirementTestConfigMap
		o.RetireProjectRulesApply = true
	}))
	g.store.close(childIssue)
	g.clearActions()
	if err := g.r.ReconcileOrphans(ctx, nil, 0); err != nil {
		t.Fatalf("optional timeout failed boot's ordinary reconciliation: %v", err)
	}
	if !timedOut {
		t.Error("maintenance did not reach the client with its own deadline")
	}
	if got := retirementRead(t, g, clean.Name); !reflect.DeepEqual(got.Object, held.Object) {
		t.Error("retirement changed the template after a timeout")
	}
	if writes := g.writes(); len(writes) != 1 || writes[0].verb != "delete" || writes[0].name != orphan.GetName() {
		t.Errorf("writes = %v, want only the unrelated orphan's deletion", writes)
	}
}

func TestReconcileOrphansResumesProjectRulesPreviewAfterTimeout(t *testing.T) {
	t.Parallel()
	clean, legacy := retirementFixture(t)
	first := retirementObject(t, clean, legacy)
	first.SetName("legion-example-first")
	second := first.DeepCopy()
	second.SetName("legion-example-second")
	second.SetUID("uid-sandbox-second")
	type holdKey struct{}
	limiter := retirementTimeoutLimiter{fakeLimiter: newFakeLimiter(1, 1), wait: func(ctx context.Context) error {
		if ctx.Value(holdKey{}) == true {
			<-ctx.Done()
			return ctx.Err()
		}
		return nil
	}}
	var logs testlog.Buffer
	g := newRig(t, []k8sruntime.Object{second, first}, withoutController(), withClientLimiter(limiter), withJSONLog(&logs), withOptions(func(o *Options) {
		o.RetireProjectRulesConfigMap = retirementTestConfigMap
	}))
	var reads []string
	g.dyn.PrependReactor("get", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
		reads = append(reads, a.(k8stesting.GetAction).GetName())
		return true, nil, fmt.Errorf("preview-sensitive-value")
	})
	if err := g.r.ReconcileOrphans(context.WithValue(g.ctx, holdKey{}, true), nil, 0); err != nil {
		t.Fatal(err)
	}
	var attempted []string
	for _, line := range allLines(t, &logs) {
		if line.msg() == "sandbox runtime: project rules retirement preview" {
			attempted = append(attempted, line.str("sandbox"))
		}
	}
	if len(reads) != 0 || !slices.Equal(attempted, []string{first.GetName()}) {
		t.Fatalf("first pass attempted %v and read %v; want a single attempt stopped before sending the GET", attempted, reads)
	}
	if err := g.r.ReconcileOrphans(g.ctx, nil, 0); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(reads, []string{second.GetName(), first.GetName()}) {
		t.Errorf("next pass read %v, want the deferred Sandbox before the one that timed out", reads)
	}
	if strings.Contains(logs.String(), "preview-sensitive-value") {
		t.Error("preview logged raw request error text")
	}
}

func TestReconcileOrphansProjectRulesRetirementFences(t *testing.T) {
	t.Parallel()
	clean, legacy := retirementFixture(t)
	for _, tc := range []struct {
		name       string
		verb       string
		change     func(*unstructured.Unstructured)
		wantWrites int
		migrates   bool
	}{
		{"replacement before GET", "get", func(u *unstructured.Unstructured) { u.SetUID("replacement") }, 0, false},
		{"replacement after GET", "patch", func(u *unstructured.Unstructured) { u.SetUID("replacement") }, 1, false},
		{"new version after GET", "patch", func(u *unstructured.Unstructured) { u.SetResourceVersion("2") }, 1, false},
		{"new version before GET", "get", func(u *unstructured.Unstructured) { u.SetResourceVersion("2") }, 1, true},
		{"project changed before GET", "get", func(u *unstructured.Unstructured) {
			labels := u.GetLabels()
			labels[labelProject] = "another-project"
			u.SetLabels(labels)
		}, 0, false},
		{"kind changed before GET", "get", func(u *unstructured.Unstructured) {
			u.SetLabels(map[string]string{labelProject: testProject, labelRole: "controller"})
		}, 0, false},
		{"deleting before GET", "get", func(u *unstructured.Unstructured) {
			now := metav1.NewTime(rigNow)
			u.SetDeletionTimestamp(&now)
		}, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			held := retirementObject(t, clean, legacy)
			current := held.DeepCopy()
			tc.change(current)
			g := newRig(t, []k8sruntime.Object{held}, withoutController(), withOptions(func(o *Options) {
				o.RetireProjectRulesConfigMap = retirementTestConfigMap
				o.RetireProjectRulesApply = true
			}))
			g.clearActions()
			injected := false
			var patchAttempts int
			g.dyn.PrependReactor("*", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
				if a.GetVerb() == "patch" {
					patchAttempts++
				}
				if a.GetVerb() == tc.verb && !injected {
					injected = true
					if err := g.dyn.Tracker().Update(sandboxGVR, current.DeepCopy(), testNamespace); err != nil {
						return true, nil, err
					}
				}
				return false, nil, nil
			})
			if err := g.r.ReconcileOrphans(g.ctx, nil, 0); err != nil {
				t.Fatal(err)
			}
			if !injected || patchAttempts != tc.wantWrites || len(g.writes()) != tc.wantWrites {
				t.Fatalf("race injected = %t, patch attempts = %d, writes = %v; want injected and %d patch attempts only",
					injected, patchAttempts, g.writes(), tc.wantWrites)
			}
			got := retirementRead(t, g, clean.Name)
			want := current
			if tc.migrates {
				want = retirementObject(t, clean, clean.Spec.PodTemplate.Spec)
				got.SetGeneration(want.GetGeneration())
				got.SetResourceVersion(want.GetResourceVersion())
			}
			if !reflect.DeepEqual(got.Object, want.Object) {
				t.Errorf("Sandbox changed beyond the expected result of the race: got %v, want %v", got.Object, want.Object)
			}
		})
	}
}
