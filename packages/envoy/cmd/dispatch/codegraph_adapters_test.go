package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"cloud.google.com/go/storage"
	"github.com/sjawhar/envoy/internal/codegraphbases"
	"github.com/sjawhar/envoy/internal/codegraphbases/builder"
	"github.com/sjawhar/envoy/internal/codegraphbases/jobspec"
	"github.com/sjawhar/envoy/internal/dispatch/codegraphsched"
	"golang.org/x/net/http2"
	"google.golang.org/api/option"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/dynamic"
	batchclient "k8s.io/client-go/kubernetes/typed/batch/v1"
	"k8s.io/client-go/rest"
)

func TestCodegraphCreatesAndAdoptsAnUpdateWithStableRunIdentity(t *testing.T) {
	t.Parallel()
	const (
		jobName = "cgb-update-337fa45b1e6b4f13bff3797125a40002-2"
		run     = "337fa45b-1e6b-4f13-bff3-797125a40002"
		jobsURL = "/apis/batch/v1/namespaces/proof-builds/jobs"
		repo    = "github.com/example/private-repo"
		profile = "GITHUB_CODEGRAPH_BASES_READ"
	)
	var mu sync.Mutex
	var created batchv1.Job
	var posts, reads, deletes int
	manager := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == jobsURL && r.URL.RawQuery == "":
			posts++
			var job batchv1.Job
			if err := json.NewDecoder(r.Body).Decode(&job); err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if posts == 1 {
				job.UID, job.ResourceVersion = "proof-controller", "88"
				created = job
				job.Spec.Suspend, job.Spec.ManagedBy = new(true), new("kueue.x-k8s.io/multikueue")
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(job)
				return
			}
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"AlreadyExists","code":409}`))
		case r.Method == http.MethodGet && r.URL.Path == jobsURL+"/"+jobName:
			reads++
			job := created.DeepCopy()
			switch reads {
			case 1:
				job.UID = "proof-controller"
				job.Spec.Completions, job.Spec.Parallelism = new(int32(1)), new(int32(1))
				job.Spec.CompletionMode, job.Spec.ManualSelector = new(batchv1.NonIndexedCompletion), new(false)
				job.Spec.Suspend = new(false)
				job.Spec.Selector = &metav1.LabelSelector{MatchLabels: map[string]string{"batch.kubernetes.io/controller-uid": string(job.UID)}}
				job.Spec.Template.Labels["batch.kubernetes.io/job-name"] = job.Name
				job.Spec.Template.Labels["batch.kubernetes.io/controller-uid"] = string(job.UID)
				pod := &job.Spec.Template.Spec
				pod.DNSPolicy, pod.SchedulerName = corev1.DNSClusterFirst, corev1.DefaultSchedulerName
				pod.DeprecatedServiceAccount, pod.SecurityContext = pod.ServiceAccountName, &corev1.PodSecurityContext{}
				pod.Containers[0].ImagePullPolicy = corev1.PullIfNotPresent
				pod.Containers[0].TerminationMessagePath = corev1.TerminationMessagePathDefault
				pod.Containers[0].TerminationMessagePolicy = corev1.TerminationMessageReadFile
			case 2:
				job.Spec.Template.Spec.ServiceAccountName = "other-builder"
			case 3, 4, 6, 7:
				job.Spec.Template.Spec.Containers[0].Image = "example.com/proof-builder:stale-configuration"
			case 8, 9:
				job.Spec.ManagedBy = new("example.com/other-controller")
			}
			_ = json.NewEncoder(w).Encode(job)
		case r.Method == http.MethodDelete && r.URL.Path == jobsURL+"/"+jobName:
			deletes++
			var options metav1.DeleteOptions
			if err := json.NewDecoder(r.Body).Decode(&options); err != nil || options.Preconditions == nil ||
				options.Preconditions.UID == nil || *options.Preconditions.UID != "proof-controller" ||
				options.Preconditions.ResourceVersion == nil || *options.Preconditions.ResourceVersion != "88" {
				t.Errorf("wrong Job deletion preconditions: %+v, %v", options, err)
			}
			_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Success","code":200}`))
		default:
			t.Errorf("unexpected manager request %s %s", r.Method, r.URL)
			http.NotFound(w, r)
		}
	}))
	defer manager.Close()
	batch, err := batchclient.NewForConfig(&rest.Config{Host: manager.URL, ContentConfig: rest.ContentConfig{ContentType: "application/json"}})
	if err != nil {
		t.Fatal(err)
	}
	var productionMarker atomic.Bool
	productionMarker.Store(true)
	objects := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Query().Get("alt") != "media" {
			t.Errorf("unexpected test bucket request %s %s", r.Method, r.URL)
			http.NotFound(w, r)
			return
		}
		role := "test"
		switch r.URL.Path {
		case "/storage/v1/b/proof-test-central/o/v1/bucket-role.json":
			if productionMarker.Load() {
				role = "production"
			}
		case "/storage/v1/b/proof-test-west/o/v1/bucket-role.json":
		default:
			t.Errorf("unexpected test bucket %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"role":%q}`, role)
	}))
	defer objects.Close()
	client, err := storage.NewClient(t.Context(), option.WithEndpoint(objects.URL+"/storage/v1/"), option.WithoutAuthentication(), storage.WithJSONReads())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	backend := codegraphBackend{store: codegraphbases.Store{Client: client}, jobs: batch.Jobs("proof-builds"), config: codegraphConfig{
		namespace: "proof-builds", image: "example.com/proof-builder:fixture", serviceAccount: "proof-builder",
		queue: "proof", spotClass: "proof-spot", onDemandClass: "proof-ondemand",
		production: codegraphbases.BucketPair{"us-west1": "proof-west", "us-central1": "proof-central"},
		test:       codegraphbases.BucketPair{"us-west1": "proof-test-west", "us-central1": "proof-test-central"},
		brokerURL:  "https://proof-broker.example", brokerProfile: profile, brokerEgressLabel: "example.com/broker-egress",
		privateSources: []string{repo},
	}}
	hash := strings.Repeat("1", 64)
	request := codegraphsched.JobRequest{
		Kind: codegraphsched.KindUpdate, Name: jobName, ChainID: "proof-chain", RunID: run, Attempt: 2, RunSequence: 7, Test: true,
		Source: codegraphsched.Source{Repo: repo, DefaultBranch: "scheduler-proof", Test: true},
		Engine: codegraphsched.Engine{Hash: hash, Release: "v1.0.0-fork.1", ArchiveSHA256: hash, Test: true},
		Target: strings.Repeat("a", 40), Predecessor: "8c92662d-a303-4295-af44-628e453293fb",
		List: codegraphsched.SourceList{Revision: 9},
	}
	request.JobManifest, err = backend.RenderJob(request)
	if err != nil {
		t.Fatal(err)
	}
	leaseLost := errors.New("the checked owner no longer holds its lease")
	leaseErr := leaseLost
	ownsLease := func() error { return leaseErr }
	if _, err := backend.CreateJob(t.Context(), request, ownsLease); err == nil || !strings.Contains(err.Error(), `has role "production"`) {
		t.Fatalf("test Job against a bucket marked production: %v, want marker refusal", err)
	}
	productionMarker.Store(false)
	if _, err := backend.CreateJob(t.Context(), request, ownsLease); !errors.Is(err, leaseLost) {
		t.Fatalf("submitting after the lease ended: %v, want lease loss", err)
	}
	leaseErr = nil
	if job, err := backend.CreateJob(t.Context(), request, ownsLease); err != nil || job.UID != "proof-controller" {
		t.Fatalf("submit update: %v", err)
	}
	if job, err := backend.CreateJob(t.Context(), request, ownsLease); err != nil || job.UID != "proof-controller" {
		t.Fatalf("adopt matching Job after conflict: %v", err)
	}
	if _, err := backend.CreateJob(t.Context(), request, ownsLease); !errors.Is(err, codegraphsched.ErrJobRefused) {
		t.Fatalf("Job with another builder account: %v, want refusal", err)
	}
	_, err = backend.CreateJob(t.Context(), request, ownsLease)
	deleteCodegraphMismatch(t, &backend, request, ownsLease, err)
	if _, err := backend.AdoptJob(t.Context(), request, ownsLease); err != nil {
		t.Fatalf("adopt matching Job found on the manager: %v", err)
	}
	_, err = backend.AdoptJob(t.Context(), request, ownsLease)
	deleteCodegraphMismatch(t, &backend, request, ownsLease, err)
	_, err = backend.AdoptJob(t.Context(), request, ownsLease)
	deleteCodegraphMismatch(t, &backend, request, ownsLease, err)
	mu.Lock()
	defer mu.Unlock()
	if posts != 4 || reads != 9 || deletes != 3 {
		t.Fatalf("manager saw %d creates, %d reads and %d deletes, want 4, 9 and 3", posts, reads, deletes)
	}
	job := created
	unannotated := job.DeepCopy()
	unannotated.UID, unannotated.ResourceVersion = "", ""
	delete(unannotated.Annotations, "codegraph-bases.theorem.dev/spec-sha256")
	manifest, err := json.Marshal(unannotated)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := job.Annotations["codegraph-bases.theorem.dev/spec-sha256"], fmt.Sprintf("%x", sha256.Sum256(manifest)); got != want {
		t.Fatalf("submitted Job manifest annotation = %q, want %q", got, want)
	}
	if job.Name != jobName || job.Spec.ActiveDeadlineSeconds == nil || *job.Spec.ActiveDeadlineSeconds != 2700 {
		t.Fatalf("update Job name=%q deadline=%v", job.Name, job.Spec.ActiveDeadlineSeconds)
	}
	if job.Spec.Template.Labels["example.com/broker-egress"] != "true" || job.Spec.Template.Spec.ServiceAccountName != "proof-builder" {
		t.Fatalf("builder pod labels=%v account=%q", job.Spec.Template.Labels, job.Spec.Template.Spec.ServiceAccountName)
	}
	pod := job.Spec.Template.Spec
	if len(pod.Containers) != 1 {
		t.Fatalf("unexpected builder containers: %+v", pod.Containers)
	}
	args := pod.Containers[0].Args
	bucketArgs := []string{
		"--test-buckets", "us-central1=proof-test-central,us-west1=proof-test-west",
		"--production-buckets", "us-central1=proof-central,us-west1=proof-west",
	}
	if len(args) != 8 || !slices.Equal(args[:3], []string{"build", "update", "--request"}) ||
		!slices.Equal(args[4:], bucketArgs) {
		t.Fatalf("unexpected builder command: %v", args)
	}
	var wire builder.Request
	if err := json.Unmarshal([]byte(args[3]), &wire); err != nil {
		t.Fatal(err)
	}
	if err := wire.Validate(jobspec.Update); err != nil {
		t.Fatalf("builder rejected scheduler payload: %v", err)
	}
	if wire.Run != run || wire.Attempt != 2 || wire.RunSequence != 7 || wire.Sources.Revision != 9 || wire.BrokerProfile != profile || wire.BrokerURL != "https://proof-broker.example" {
		t.Fatalf("unexpected builder request %+v", wire)
	}
}

func deleteCodegraphMismatch(t *testing.T, backend *codegraphBackend, request codegraphsched.JobRequest, ownsLease func() error, err error) {
	t.Helper()
	var mismatch *codegraphsched.JobSpecMismatch
	if !errors.As(err, &mismatch) {
		t.Fatalf("verification returned %v, want refusal with a Job spec mismatch", err)
	}
	request.JobMismatch = mismatch
	if err := backend.DeleteMismatchedJob(t.Context(), request, ownsLease); err != nil {
		t.Fatalf("delete mismatched Job: %v", err)
	}
}

func codegraphManagerFixture(t *testing.T) (*codegraphBackend, codegraphsched.JobRequest) {
	t.Helper()
	cfg, problems := bundleFixtureConfig(t, bundleFixtureSettings())
	if err := problems.first(); err != nil {
		t.Fatal(err)
	}
	request := bundleFixtureRequest()
	request.Kind, request.Name, request.Test = codegraphsched.KindFull, "cgb-full-337fa45b1e6b4f13bff3797125a40002-2", false
	request.Source.Test, request.Engine.Test = false, false
	request.Worker, request.ExpectedCluster, request.ComputeClass = "", "", ""
	return &codegraphBackend{config: cfg}, request
}

func TestCodegraphCreateDoesNotRetryAfterLeaseLoss(t *testing.T) {
	backend, request := codegraphManagerFixture(t)
	var posts atomic.Int32
	var leaseLost atomic.Bool
	manager := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/apis/batch/v1/namespaces/fixture-builds/jobs" {
			t.Errorf("unexpected manager request %s %s", r.Method, r.URL)
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if posts.Add(1) == 1 {
			leaseLost.Store(true)
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"TooManyRequests","code":429}`))
			return
		}
		var job batchv1.Job
		if err := json.NewDecoder(r.Body).Decode(&job); err != nil {
			t.Error(err)
			return
		}
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(job)
	}))
	defer manager.Close()
	config := &rest.Config{Host: manager.URL, ContentConfig: rest.ContentConfig{ContentType: "application/json"}}
	httpClient, err := codegraphManagerHTTPClient(config)
	if err != nil {
		t.Fatal(err)
	}
	client, err := batchclient.NewForConfigAndClient(config, httpClient)
	if err != nil {
		t.Fatal(err)
	}
	backend.jobs = client.Jobs(backend.config.namespace)
	if _, err := backend.CreateJob(t.Context(), request, func() error { return nil }); !errors.Is(err, codegraphsched.ErrJobRefused) || posts.Load() != 0 {
		t.Fatalf("unsealed create returned %v and sent %d POSTs, want refusal and zero POSTs", err, posts.Load())
	}
	request.JobManifest, err = backend.RenderJob(request)
	if err != nil {
		t.Fatal(err)
	}
	errLeaseLost := errors.New("test lease lost after the rejected POST")
	_, err = backend.CreateJob(t.Context(), request, func() error {
		if leaseLost.Load() {
			return errLeaseLost
		}
		return nil
	})
	if !errors.Is(err, errLeaseLost) || posts.Load() != 1 {
		t.Fatalf("create returned %v and sent %d POSTs, want lease loss and one rejected POST", err, posts.Load())
	}
}

func TestCodegraphCreateDoesNotReplayInsideHTTP2Transport(t *testing.T) {
	type connectionKey struct{}
	backend, request := codegraphManagerFixture(t)
	var posts atomic.Int32
	var leaseLost atomic.Bool
	manager := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 2 || r.Method != http.MethodPost || r.URL.Path != "/apis/batch/v1/namespaces/fixture-builds/jobs" {
			t.Errorf("unexpected manager request %s %s %s", r.Proto, r.Method, r.URL)
			http.NotFound(w, r)
			return
		}
		var job batchv1.Job
		if err := json.NewDecoder(r.Body).Decode(&job); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if posts.Add(1) == 1 {
			leaseLost.Store(true)
			conn := r.Context().Value(connectionKey{}).(net.Conn)
			if err := http2.NewFramer(conn, nil).WriteGoAway(0, http2.ErrCodeNo, nil); err != nil {
				t.Error(err)
			}
			panic(http.ErrAbortHandler)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(job)
	}))
	manager.EnableHTTP2 = true
	manager.Config.ConnContext = func(ctx context.Context, conn net.Conn) context.Context {
		return context.WithValue(ctx, connectionKey{}, conn)
	}
	manager.StartTLS()
	defer manager.Close()
	config := &rest.Config{
		Host:          manager.URL,
		ContentConfig: rest.ContentConfig{ContentType: "application/json"},
		TLSClientConfig: rest.TLSClientConfig{
			CAData: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: manager.Certificate().Raw}),
		},
	}
	httpClient, err := codegraphManagerHTTPClient(config)
	if err != nil {
		t.Fatal(err)
	}
	client, err := batchclient.NewForConfigAndClient(config, httpClient)
	if err != nil {
		t.Fatal(err)
	}
	backend.jobs = client.Jobs(backend.config.namespace)
	request.JobManifest, err = backend.RenderJob(request)
	if err != nil {
		t.Fatal(err)
	}
	_, err = backend.CreateJob(t.Context(), request, func() error {
		if leaseLost.Load() {
			return errors.New("test lease lost after HTTP/2 GOAWAY")
		}
		return nil
	})
	if err == nil || posts.Load() != 1 {
		t.Fatalf("create returned %v and sent %d HTTP/2 POSTs, want failure and one POST", err, posts.Load())
	}
}

func TestCodegraphAdoptsInFlightJobAfterBuilderPinChanges(t *testing.T) {
	backend, request := codegraphManagerFixture(t)
	existing, err := backend.render(request, false)
	if err != nil {
		t.Fatal(err)
	}
	request.JobManifest, err = backend.RenderJob(request)
	if err != nil {
		t.Fatal(err)
	}
	existing.UID, existing.ResourceVersion = "before-rollout", "123"
	var deletes atomic.Int32
	manager := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /apis/batch/v1/namespaces/fixture-builds/jobs/" + request.Name:
			_ = json.NewEncoder(w).Encode(existing)
		case "DELETE /apis/batch/v1/namespaces/fixture-builds/jobs/" + request.Name:
			deletes.Add(1)
			_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Success","code":200}`))
		default:
			t.Errorf("unexpected manager request %s %s", r.Method, r.URL)
			http.NotFound(w, r)
		}
	}))
	defer manager.Close()
	client, err := batchclient.NewForConfig(&rest.Config{Host: manager.URL, ContentConfig: rest.ContentConfig{ContentType: "application/json"}})
	if err != nil {
		t.Fatal(err)
	}
	backend.jobs = client.Jobs(backend.config.namespace)
	backend.config.image = "example.invalid/builder:after-rollout"
	if job, err := backend.AdoptJob(t.Context(), request, func() error { return nil }); err != nil || job.UID != "before-rollout" || deletes.Load() != 0 {
		t.Fatalf("new builder pin invalidated an existing matching Job: %v, deletes=%d", err, deletes.Load())
	}
}

func TestCodegraphAdoptionUsesOnlyAdmissionFromTheOwnedWorkload(t *testing.T) {
	for _, tc := range []struct {
		name          string
		prebuilt      bool
		admitted      bool
		pending       bool
		refused       bool
		workloadOwner string
		unannotated   bool
		replaced      bool
		drift         bool
		noWorkloadRef bool
		resumed       bool
	}{
		{name: "admitted", admitted: true, workloadOwner: "fixture-job-uid"},
		{name: "admitted without template workload annotation", admitted: true, noWorkloadRef: true, workloadOwner: "fixture-job-uid"},
		{name: "quota reserved before admission", admitted: true, pending: true, workloadOwner: "fixture-job-uid"},
		{name: "suspended before template injection", pending: true},
		{name: "resumed without admission evidence", pending: true, resumed: true},
		{name: "material spec drift during quota reservation", admitted: true, pending: true, refused: true, drift: true, workloadOwner: "fixture-job-uid"},
		{name: "unrelated workload", admitted: true, refused: true, workloadOwner: "someone-elses-job"},
		{name: "unrequested prebuilt workload", prebuilt: true, refused: true},
		{name: "replacement before delete", prebuilt: true, refused: true, replaced: true},
		{name: "missing manifest annotation", refused: true, unannotated: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			backend, request := codegraphManagerFixture(t)
			job, err := backend.render(request, false)
			if err != nil {
				t.Fatal(err)
			}
			request.JobManifest, err = backend.RenderJob(request)
			if err != nil {
				t.Fatal(err)
			}
			expectedHash := job.Annotations["codegraph-bases.theorem.dev/spec-sha256"]
			job.UID, job.ResourceVersion = "fixture-job-uid", "100"
			if tc.unannotated {
				delete(job.Annotations, "codegraph-bases.theorem.dev/spec-sha256")
			}
			if tc.prebuilt {
				job.Labels["kueue.x-k8s.io/prebuilt-workload-name"] = "missing-workload"
			}
			if tc.drift {
				job.Spec.ActiveDeadlineSeconds = new(*job.Spec.ActiveDeadlineSeconds + 60)
			}
			admission := "True"
			if tc.pending {
				admission = "False"
			}
			if tc.pending || tc.admitted {
				job.Spec.Suspend = new(tc.pending && !tc.resumed)
				job.Spec.ManagedBy = new("kueue.x-k8s.io/multikueue")
			}
			if tc.admitted {
				if !tc.noWorkloadRef {
					job.Spec.Template.Annotations = map[string]string{"kueue.x-k8s.io/workload": "fixture-admitted-workload"}
				}
				job.Spec.Template.Labels["kueue.x-k8s.io/podset"] = "main"
				job.Spec.Template.Labels["kueue.x-k8s.io/local-queue-name"] = "fixture-queue"
				job.Spec.Template.Labels["kueue.x-k8s.io/cluster-queue-name"] = "fixture-cluster-queue"
				if !tc.pending {
					job.Status.Conditions = []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: corev1.ConditionTrue}}
				}
			}
			workload := fmt.Sprintf(`{"apiVersion":"kueue.x-k8s.io/v1beta2","kind":"Workload","metadata":{"name":"fixture-admitted-workload","namespace":"fixture-builds","ownerReferences":[{"apiVersion":"batch/v1","kind":"Job","name":%q,"uid":%q,"controller":true}]},"spec":{"queueName":"fixture-queue","podSets":[{"name":"main","count":1}]},"status":{"admission":{"clusterQueue":"fixture-cluster-queue","podSetAssignments":[{"name":"main","count":1}]},"conditions":[{"type":"Admitted","status":%q}]}}`, request.Name, tc.workloadOwner, admission)
			var deletes, reads atomic.Int32
			var logs strings.Builder
			previousLogger := slog.Default()
			slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
			t.Cleanup(func() { slog.SetDefault(previousLogger) })
			manager := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.Method + " " + r.URL.Path {
				case "GET /apis/batch/v1/namespaces/fixture-builds/jobs/" + request.Name:
					live := job
					if reads.Add(1) == 2 && tc.replaced {
						live = job.DeepCopy()
						live.UID = "replacement-uid"
					}
					_ = json.NewEncoder(w).Encode(live)
				case "GET /apis/kueue.x-k8s.io/v1beta2/namespaces/fixture-builds/workloads/fixture-admitted-workload":
					_, _ = w.Write([]byte(workload))
				case "GET /apis/kueue.x-k8s.io/v1beta2/namespaces/fixture-builds/workloads":
					if !tc.noWorkloadRef || r.URL.Query().Get("labelSelector") != "kueue.x-k8s.io/job-uid=fixture-job-uid" {
						t.Errorf("unexpected Workload LIST with selector %q", r.URL.Query().Get("labelSelector"))
					}
					_, _ = fmt.Fprintf(w, `{"apiVersion":"kueue.x-k8s.io/v1beta2","kind":"WorkloadList","items":[%s]}`, workload)
				case "DELETE /apis/batch/v1/namespaces/fixture-builds/jobs/" + request.Name:
					deletes.Add(1)
					var event map[string]any
					if err := json.Unmarshal([]byte(logs.String()), &event); err != nil ||
						event["msg"] != "job-spec-mismatch" || event["job"] != job.Name || event["namespace"] != job.Namespace ||
						event["found_annotation"] != job.Annotations["codegraph-bases.theorem.dev/spec-sha256"] ||
						event["expected"] != expectedHash || event["observed"] == expectedHash ||
						event["run"] != request.RunID || event["attempt"] != float64(request.Attempt) || event["lease_generation"] != float64(0) {
						t.Errorf("missing mismatch record before DELETE: %s", logs.String())
					}
					var options metav1.DeleteOptions
					if err := json.NewDecoder(r.Body).Decode(&options); err != nil || options.Preconditions == nil ||
						options.Preconditions.UID == nil || *options.Preconditions.UID != job.UID ||
						options.Preconditions.ResourceVersion == nil || *options.Preconditions.ResourceVersion != "100" {
						t.Errorf("delete options did not identify the mismatched Job: %+v, %v", options, err)
					}
					_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Success","code":200}`))
				default:
					t.Errorf("unexpected manager request %s %s", r.Method, r.URL)
					http.NotFound(w, r)
				}
			}))
			defer manager.Close()
			config := &rest.Config{Host: manager.URL, ContentConfig: rest.ContentConfig{ContentType: "application/json"}}
			client, err := batchclient.NewForConfig(config)
			if err != nil {
				t.Fatal(err)
			}
			workloads, err := dynamic.NewForConfig(config)
			if err != nil {
				t.Fatal(err)
			}
			backend.jobs = client.Jobs(backend.config.namespace)
			backend.workloads = workloads.Resource(codegraphWorkloadResource).Namespace(backend.config.namespace)
			got, err := backend.AdoptJob(t.Context(), request, func() error { return nil })
			if tc.pending && !tc.refused {
				if err == nil || errors.Is(err, codegraphsched.ErrJobRefused) || deletes.Load() != 0 {
					t.Fatalf("adoption during quota reservation returned %v and sent %d deletes, want a retryable result without deletion", err, deletes.Load())
				}
				return
			}
			if tc.refused {
				if deletes.Load() != 0 {
					t.Fatalf("verification sent %d deletes before recording the mismatch", deletes.Load())
				}
				deleteCodegraphMismatch(t, backend, request, func() error { return nil }, err)
				if tc.replaced {
					if deletes.Load() != 0 || reads.Load() != 2 {
						t.Fatalf("mismatch recovery performed %d reads and %d deletes, want two reads and no replacement deletion", reads.Load(), deletes.Load())
					}
				} else if deletes.Load() != 1 {
					t.Fatalf("verification returned %v and recovery sent %d deletes, want one delete", err, deletes.Load())
				}
				var mismatch *codegraphsched.JobSpecMismatch
				if !errors.As(err, &mismatch) || !strings.Contains(err.Error(), "job-spec-mismatch") ||
					len(mismatch.ExpectedHash) != 64 || len(mismatch.ObservedHash) != 64 || mismatch.ExpectedHash == mismatch.ObservedHash {
					t.Fatalf("refusal did not report both different spec hashes: %v", err)
				}
			} else if err != nil || deletes.Load() != 0 || !got.Finished {
				t.Fatalf("adoption of the matching admitted Job returned %+v, %v and sent %d deletes", got, err, deletes.Load())
			}
		})
	}
}

func TestCodegraphReadsProbeResultFromTheFetchProbeScope(t *testing.T) {
	t.Parallel()
	const (
		job     = "cgb-fetch-probe-test-1"
		cluster = "example-worker"
		ksa     = "proof-builds/proof-builder"
		gsa     = "proof-builder@example.iam.gserviceaccount.com"
		repo    = "github.com/example/private-repo"
		object  = "/o/runs/v1/github.com/example/private-repo/fetch-probe/cgb-fetch-probe-test-1.json"
	)
	for _, row := range []struct {
		name              string
		attempt           int
		cluster, ksa, gsa string
	}{
		{"matching identity", 1, cluster, ksa, gsa},
		{"unexpected worker", 1, "another-worker", ksa, gsa},
		{"wrong attempt", 2, cluster, ksa, gsa},
		{"absent worker", 1, "", ksa, gsa},
		{"wrong Kubernetes account", 1, cluster, "proof-builds/other", gsa},
		{"wrong Google account", 1, cluster, ksa, "other@example.iam.gserviceaccount.com"},
	} {
		t.Run(row.name, func(t *testing.T) {
			objects := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Query().Get("alt") != "media" || !strings.HasSuffix(r.URL.Path, object) {
					t.Errorf("unexpected result read %s %s", r.Method, r.URL)
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/storage/v1/b/proof-test-west" + object:
					w.WriteHeader(http.StatusNotFound)
					_, _ = w.Write([]byte(`{"error":{"code":404,"message":"missing result"}}`))
				case "/storage/v1/b/proof-test-central" + object:
					w.Header().Set("X-Goog-Generation", "1")
					fmt.Fprintf(w, `{"job":%q,"attempt":%d,"cluster":%q,"kubernetesServiceAccount":%q,"googleAccount":%q,"buckets":{"us-central1":{"result":"ok"}}}`, job, row.attempt, row.cluster, row.ksa, row.gsa)
				default:
					t.Errorf("unexpected result bucket in %s", r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer objects.Close()
			client, err := storage.NewClient(t.Context(), option.WithEndpoint(objects.URL+"/storage/v1/"), option.WithoutAuthentication(), storage.WithJSONReads())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = client.Close() })
			backend := codegraphBackend{store: codegraphbases.Store{Client: client}, config: codegraphConfig{
				namespace: "proof-builds", serviceAccount: "proof-builder", googleAccount: gsa,
				test: codegraphbases.BucketPair{"us-west1": "proof-test-west", "us-central1": "proof-test-central"},
			}}
			result, err := backend.RunResult(t.Context(), codegraphsched.JobRequest{
				Kind: codegraphsched.KindFetchProbe, Name: job, Attempt: 1, Test: true, ExpectedCluster: cluster,
				Source: codegraphsched.Source{Repo: repo}, Engine: codegraphsched.Engine{Hash: strings.Repeat("0", 64)},
			})
			if row.name == "unexpected worker" {
				if err != nil || result == nil || result.Outcome != "source" || !strings.Contains(result.Reason, "another-worker") {
					t.Fatalf("probe result on another worker = %+v, %v, want source failure with worker evidence", result, err)
				}
				return
			}
			if row.name != "matching identity" {
				if err == nil || !strings.Contains(err.Error(), "expected attempt and builder identity") || result != nil {
					t.Fatalf("wrong identity result = %+v, %v", result, err)
				}
				return
			}
			if err != nil || result == nil || result.Cluster != cluster || result.KubernetesServiceAccount != ksa || result.GoogleAccount != gsa {
				t.Fatalf("probe result = %+v, %v", result, err)
			}
		})
	}
}

func TestCodegraphReadsReplacementResultAcrossRegions(t *testing.T) {
	t.Parallel()
	const (
		job     = "cgb-update-regional-result-1"
		repo    = "github.com/example/private-repo"
		cluster = "example-worker"
		ksa     = "proof-builds/proof-builder"
		gsa     = "proof-builder@example.iam.gserviceaccount.com"
		first   = "337fa45b-1e6b-4f13-bff3-797125a40002"
		second  = "c759e7c8-e6e7-4862-9e1c-9eb41dcb1aaf"
	)
	hash := strings.Repeat("1", 64)
	stopped := codegraphbases.RunResult{
		Job: job, Attempt: 1, Cluster: cluster, KubernetesServiceAccount: ksa, GoogleAccount: gsa,
		Outcome: "preempted", Pods: []string{first},
	}
	completed := codegraphbases.RunResult{
		Job: job, Attempt: 1, Cluster: cluster, KubernetesServiceAccount: ksa, GoogleAccount: gsa,
		Pods: []string{second}, Buckets: map[string]codegraphbases.BucketResult{
			"us-west1": {Result: "skipped"}, "us-central1": {Result: "ok"},
		},
	}
	for _, tc := range []struct {
		name                     string
		west, central            *codegraphbases.RunResult
		centralError             int
		wantPreempted, wantError bool
	}{
		{name: "replacement receipt in central", west: &stopped, central: &completed},
		{name: "replacement receipt in west", west: &completed, central: &stopped},
		{name: "no later receipt", west: &stopped, centralError: http.StatusNotFound, wantPreempted: true},
		{name: "later receipt unknown", west: &stopped, centralError: http.StatusForbidden, wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			objects := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				object := "/o/runs/v1/" + repo + "/" + hash + "/" + job + ".json"
				var receipt *codegraphbases.RunResult
				switch r.URL.Path {
				case "/storage/v1/b/proof-test-west" + object:
					receipt = tc.west
				case "/storage/v1/b/proof-test-central" + object:
					receipt = tc.central
				default:
					t.Errorf("unexpected result read %s", r.URL)
					http.NotFound(w, r)
					return
				}
				if r.Method != http.MethodGet || r.URL.Query().Get("alt") != "media" {
					t.Errorf("unexpected result read %s %s", r.Method, r.URL)
				}
				if receipt == nil {
					w.WriteHeader(tc.centralError)
					fmt.Fprintf(w, `{"error":{"code":%d,"message":"central receipt unavailable"}}`, tc.centralError)
					return
				}
				w.Header().Set("X-Goog-Generation", "1")
				if err := json.NewEncoder(w).Encode(receipt); err != nil {
					t.Errorf("send result: %v", err)
				}
			}))
			defer objects.Close()
			client, err := storage.NewClient(t.Context(), option.WithEndpoint(objects.URL+"/storage/v1/"), option.WithoutAuthentication(), storage.WithJSONReads())
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			backend := codegraphBackend{store: codegraphbases.Store{Client: client}, config: codegraphConfig{
				namespace: "proof-builds", serviceAccount: "proof-builder", googleAccount: gsa,
				test: codegraphbases.BucketPair{"us-west1": "proof-test-west", "us-central1": "proof-test-central"},
			}}
			result, err := backend.RunResult(t.Context(), codegraphsched.JobRequest{
				Kind: codegraphsched.KindUpdate, Name: job, Attempt: 1, Test: true,
				Source: codegraphsched.Source{Repo: repo}, Engine: codegraphsched.Engine{Hash: hash},
			})
			switch {
			case tc.wantError:
				if err == nil || result != nil {
					t.Fatalf("unknown replacement receipt gave %+v, %v, want an error and no outcome", result, err)
				}
			case tc.wantPreempted:
				if err != nil || result == nil || result.Outcome != "preempted" || !slices.Equal(result.Pods, []string{first}) {
					t.Fatalf("single preempted receipt gave %+v, %v", result, err)
				}
			default:
				if err != nil || result == nil || result.Outcome != "" || result.Buckets["us-west1"].Result != "skipped" ||
					result.Buckets["us-central1"].Result != "ok" || !slices.Equal(result.Pods, []string{first, second}) {
					t.Fatalf("replacement receipt gave %+v, %v, want the completed result and both pods", result, err)
				}
			}
		})
	}
}
