package heldinputs

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	contract "github.com/sjawhar/envoy/heldinputs"
)

type apiFixture struct {
	t            *testing.T
	report       *corev1.ConfigMap
	claim        *corev1.ConfigMap
	native       *corev1.ConfigMap
	job          *batchv1.Job
	pods         *corev1.PodList
	reads        []string
	updateStatus int
	readStatus   int
	nativeStatus int
	deployStatus int
	server       *httptest.Server
}

func loaderFixture(t *testing.T) (*apiFixture, Loader) {
	t.Helper()
	controller := true
	f := &apiFixture{t: t}
	f.claim = &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "envoy-topology-report", Namespace: "hub", UID: "claim-uid", ResourceVersion: "20"}, Data: map[string]string{"session-max-age": "3h"}}
	f.report = &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "envoy-deploy-report", Namespace: "hub", UID: "report-uid", ResourceVersion: "21"}, Data: map[string]string{
		"schema-version": "1", "stack": "staging", "source-commit": strings.Repeat("a", 40), "topology-release": "59.4.0", "deploy-id": "123:2", "step": "none",
		"daemon-consumer": `[]`, "daemon-consumer-live": `[]`, "hub-services": `["client","routes","login"]`, "session-max-age": "6h", "auth-floor": strings.Repeat("b", 40),
	}}
	f.job = &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: "envoy-maintenance-test", Namespace: "envoy-operator", UID: "job-uid"},
		Spec: batchv1.JobSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{
			Containers: []corev1.Container{{
				Name:    "maintenance",
				Image:   "registry.example/maintenance@sha256:" + strings.Repeat("a", 64),
				Command: []string{"envoy-infra"},
				Args:    []string{"streams", "session-age"},
			}},
		}}},
	}
	f.pods = &corev1.PodList{Items: []corev1.Pod{{
		ObjectMeta: metav1.ObjectMeta{
			Name: "worker", Namespace: "envoy-operator", UID: "pod-uid",
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "batch/v1", Kind: "Job", Name: f.job.Name,
				UID: f.job.UID, Controller: &controller,
			}},
		},
	}}}
	f.server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.server.Close)
	config := &rest.Config{Host: f.server.URL}
	config.AcceptContentTypes = "application/json"
	config.ContentType = "application/json"
	client, err := kubernetes.NewForConfig(config)
	if err != nil {
		t.Fatal(err)
	}
	template := map[string]string{
		"ENVOY_MAINTENANCE_RELEASE": "59.4.0", "ENVOY_BROKER_URL": "https://broker.example", "ENVOY_HOLD_VERIFY_KEYS": "public-keys", "ENVOY_HOLD_SIGNING_KEY_SECRET": "projects/example/secrets/hold",
		"ENVOY_HUB_NATS_URLS": `["nats://hub:4222"]`, "ENVOY_HUB_NAMESPACE": "hub", "ENVOY_CENSUS_NAMESPACE": "envoy-census", "ENVOY_HUB_STATEFULSET": "nats", "ENVOY_HUB_CONFIGMAP": "nats-config", "ENVOY_TOPOLOGY_REPORT": "hub/envoy-topology-report",
	}
	return f, Loader{Client: client, Stack: "staging", Template: template, Job: contract.JobIdentity{Namespace: "envoy-operator", Name: f.job.Name, UID: string(f.job.UID), PodUID: "pod-uid"}, Build: contract.BuildIdentity{Release: "59.4.0", Commit: strings.Repeat("c", 40)}}
}

func (f *apiFixture) serve(w http.ResponseWriter, r *http.Request) {
	f.reads = append(f.reads, r.Method+" "+r.URL.Path)
	w.Header().Set("Content-Type", "application/json")
	var object any
	switch r.URL.Path {
	case "/api/v1/namespaces/hub/configmaps/envoy-topology-report":
		if r.Method == http.MethodGet && f.readStatus != 0 {
			w.WriteHeader(f.readStatus)
			_ = json.NewEncoder(w).Encode(metav1.Status{Status: "Failure", Reason: metav1.StatusReasonForbidden, Code: int32(f.readStatus)})
			return
		}
		if r.Method == http.MethodPut {
			if f.updateStatus != 0 {
				w.WriteHeader(f.updateStatus)
				_ = json.NewEncoder(w).Encode(metav1.Status{Status: "Failure", Reason: metav1.StatusReasonConflict, Code: int32(f.updateStatus)})
				return
			}
			var changed corev1.ConfigMap
			if err := json.NewDecoder(r.Body).Decode(&changed); err != nil {
				f.t.Error(err)
			}
			if changed.ResourceVersion != f.claim.ResourceVersion || changed.UID != f.claim.UID {
				w.WriteHeader(409)
				_ = json.NewEncoder(w).Encode(metav1.Status{Status: "Failure", Reason: metav1.StatusReasonConflict, Code: 409})
				return
			}
			changed.ResourceVersion = "22"
			f.claim = &changed
		}
		object = f.claim
	case "/api/v1/namespaces/hub/configmaps/envoy-administrator-run":
		w.WriteHeader(404)
		_ = json.NewEncoder(w).Encode(metav1.Status{Status: "Failure", Reason: metav1.StatusReasonNotFound, Code: 404})
		return
	case "/api/v1/namespaces/hub/configmaps/envoy-deploy-report":
		if f.deployStatus != 0 {
			w.WriteHeader(f.deployStatus)
			_ = json.NewEncoder(w).Encode(metav1.Status{Status: "Failure", Reason: metav1.StatusReasonForbidden, Code: int32(f.deployStatus)})
			return
		}
		if f.report == nil {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(metav1.Status{Status: "Failure", Reason: metav1.StatusReasonNotFound, Code: http.StatusNotFound})
			return
		}
		object = f.report
	case "/api/v1/namespaces/dispatch/configmaps/envoy-native-sends":
		if f.nativeStatus != 0 {
			w.WriteHeader(f.nativeStatus)
			_ = json.NewEncoder(w).Encode(metav1.Status{Status: "Failure", Reason: metav1.StatusReasonForbidden, Code: int32(f.nativeStatus)})
			return
		}
		if f.native == nil {
			w.WriteHeader(404)
			_ = json.NewEncoder(w).Encode(metav1.Status{Status: "Failure", Reason: metav1.StatusReasonNotFound, Code: 404})
			return
		}
		object = f.native
	case "/apis/batch/v1/namespaces/envoy-operator/jobs/envoy-maintenance-test":
		object = f.job
	case "/api/v1/namespaces/envoy-operator/pods":
		if r.URL.Query().Get("labelSelector") != "batch.kubernetes.io/controller-uid=job-uid" {
			f.t.Error("wrong controller selector", r.URL.RawQuery)
		}
		object = f.pods
	default:
		f.t.Error("unexpected API call", r.Method, r.URL.Path)
		w.WriteHeader(500)
		return
	}
	if err := json.NewEncoder(w).Encode(object); err != nil {
		f.t.Error(err)
	}
}

func TestLoaderBindsSingleReportToOriginalClaimVersionAndVerifiedJob(t *testing.T) {
	f, loader := loaderFixture(t)
	var ignored []string
	loader.LogIgnored = func(name string) { ignored = append(ignored, name) }
	f.report.Data["ignored-private"] = "DO-NOT-LOG"
	prepared, err := loader.LoadNew(context.Background(), contract.StreamsSessionAge, []string{"streams", "session-age"})
	if err != nil {
		t.Fatal(err)
	}
	if len(f.reads) < 3 || f.reads[0] != "GET /api/v1/namespaces/hub/configmaps/envoy-topology-report" {
		t.Fatal(f.reads)
	}
	if len(ignored) != 1 || ignored[0] != "ignored-private" {
		t.Fatal(ignored)
	}
	if prepared.Inputs().SessionMaxAge != "6h" {
		t.Fatal(prepared.Inputs())
	}
	claimed, err := prepared.Claim(context.Background(), "hold-id", testClaim(loader.Client))
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := claimed.Snapshot("hold-id", 7)
	if err != nil {
		t.Fatal(err)
	}
	if raw, present := snapshot.CommandValue("session-max-age"); !present || raw != "3h" {
		t.Fatal(raw, present)
	}
	if raw, present := snapshot.ReportValue("session-max-age"); !present || raw != "6h" {
		t.Fatal(raw, present)
	}
	f.report.Data["session-max-age"] = "9h"
	if raw, _ := snapshot.ReportValue("session-max-age"); raw != "6h" {
		t.Fatal(raw)
	}
	count := 0
	for _, read := range f.reads {
		if strings.Contains(read, "envoy-deploy-report") {
			count++
		}
	}
	if count != 1 {
		t.Fatal("report reread", f.reads)
	}
}

func TestLoaderRefusesWrongUIDStackOperationAndStaleClaimWithoutRetry(t *testing.T) {
	for _, kind := range []string{"job-uid", "pod-owner", "stack", "operation", "generation", "build", "image", "required"} {
		t.Run(kind, func(t *testing.T) {
			f, loader := loaderFixture(t)
			switch kind {
			case "job-uid":
				f.job.UID = types.UID("other")
			case "pod-owner":
				f.pods.Items[0].OwnerReferences[0].UID = "other"
			case "stack":
				f.report.Data["stack"] = "prod"
			case "operation":
				f.job.Spec.Template.Spec.Containers[0].Args = []string{"streams", "lower"}
			}
			switch kind {
			case "build":
				loader.Build.Commit = ""
			case "image":
				f.job.Spec.Template.Spec.Containers[0].Image = "registry.example/maintenance:mutable"
			case "required":
				delete(f.report.Data, "step")
			}
			prepared, err := loader.LoadNew(context.Background(), contract.StreamsSessionAge, []string{"streams", "session-age"})
			if kind != "generation" {
				if err == nil {
					t.Fatal("invalid identity accepted")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			f.claim.ResourceVersion = "newer"
			if _, err := prepared.Claim(context.Background(), "hold-id", testClaim(loader.Client)); err == nil {
				t.Fatal("stale claim accepted")
			}
			if _, err := prepared.Claim(context.Background(), "hold-id", testClaim(loader.Client)); err == nil {
				t.Fatal("conflicted snapshot reused")
			}
			puts := 0
			for _, read := range f.reads {
				if strings.HasPrefix(read, "PUT ") {
					puts++
				}
			}
			if puts != 1 {
				t.Fatal("claim refreshed or retried", f.reads)
			}
		})
	}
}

func TestReadProvisioningUsesEffectiveRecordAndRefusesMissingRecordedAge(t *testing.T) {
	f, loader := loaderFixture(t)
	snapshot, err := ReadProvisioning(context.Background(), loader.Client, "hub", "envoy-topology-report", contract.OptionalString{Value: "9h", Present: true})
	if err != nil {
		t.Fatal(err)
	}
	if raw, present := snapshot.Value("session-max-age"); !present || raw != "3h" {
		t.Fatal(raw, present)
	}
	delete(f.claim.Data, "session-max-age")
	if _, err := ReadProvisioning(context.Background(), loader.Client, "hub", "envoy-topology-report", contract.OptionalString{}); err == nil {
		t.Fatal("missing effective age used desired6h")
	}
	if len(f.reads) != 2 {
		t.Fatal(f.reads)
	}
	if _, err := ReadProvisioning(context.Background(), nil, "hub", "envoy-topology-report", contract.OptionalString{}); err == nil || errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	f.readStatus = http.StatusForbidden
	if _, err := ReadProvisioning(context.Background(), loader.Client, "hub", "envoy-topology-report", contract.OptionalString{Value: "9h", Present: true}); err == nil {
		t.Fatal("failed read authorized captured fallback")
	}
}

func testClaim(client kubernetes.Interface) ClaimWriter {
	return func(ctx context.Context, report *corev1.ConfigMap, hold string, job contract.JobIdentity) error {
		if report.Data == nil {
			report.Data = map[string]string{}
		}
		report.Data["hold"] = hold
		report.Data["runner"] = "job/" + job.Name + "/" + job.UID + "/" + job.PodUID
		_, err := client.CoreV1().ConfigMaps(report.Namespace).Update(ctx, report, metav1.UpdateOptions{})
		return err
	}
}
