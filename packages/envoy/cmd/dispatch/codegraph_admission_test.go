package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/codegraphbases"
	"github.com/sjawhar/envoy/internal/codegraphbases/builder"
	"github.com/sjawhar/envoy/internal/codegraphbases/jobspec"
	"github.com/sjawhar/envoy/internal/dispatch/codegraphsched"
	batchv1 "k8s.io/api/batch/v1"
	batchclient "k8s.io/client-go/kubernetes/typed/batch/v1"
	"k8s.io/client-go/rest"
)

func TestCodegraphAdmissionDryRunsEachBuilderCommand(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	var commands []string
	manager := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/apis/batch/v1/namespaces/example-builds/jobs" || r.URL.Query().Get("dryRun") != "All" {
			t.Errorf("wanted a job create with dryRun=All, got %s %s", r.Method, r.URL)
			http.Error(w, "expected dry-run create", http.StatusBadRequest)
			return
		}
		var job batchv1.Job
		if err := json.NewDecoder(r.Body).Decode(&job); err != nil {
			t.Error(err)
			http.Error(w, "invalid job", http.StatusBadRequest)
			return
		}
		pod := job.Spec.Template.Spec
		if pod.ServiceAccountName != "fixture-builder" || len(pod.Containers) != 1 || len(pod.Containers[0].Args) < 2 {
			t.Errorf("unexpected pod spec %+v", pod)
			http.Error(w, "invalid builder", http.StatusBadRequest)
			return
		}
		if pod.Containers[0].Args[1] == "fetch-probe" {
			if pin := job.Spec.Template.Annotations["theorem.dev/cluster"]; pin != "fixture-cluster" {
				t.Errorf("dry-run fetch probe pins cluster %q, want fixture-cluster", pin)
			}
			if class := pod.NodeSelector["cloud.google.com/compute-class"]; class != "example-spot" {
				t.Errorf("dry-run fetch probe uses compute class %q, want example-spot", class)
			}
			if pod.RuntimeClassName != nil {
				t.Errorf("dry-run fetch probe changed the native runtime to %q", *pod.RuntimeClassName)
			}
		}
		args := pod.Containers[0].Args
		var wire builder.Request
		if len(args) < 4 || json.Unmarshal([]byte(args[3]), &wire) != nil {
			t.Errorf("dry run did not carry a builder request: %v", args)
		} else if err := wire.Validate(jobspec.Kind(args[1])); err != nil {
			t.Errorf("builder refused the dry-run request for %s: %v", args[1], err)
		}
		if args[1] == string(jobspec.InitializeIndex) &&
			(wire.RunSequence != 0 || wire.RepositoryID <= 0 || wire.Commit != "" ||
				wire.Bundle != nil || wire.BrokerURL != "" || wire.BrokerProfile != "" ||
				pod.NodeSelector["cloud.google.com/compute-class"] != "example-spot") {
			t.Errorf("initializer must run unsequenced on the builder account without source transport: %+v", wire)
		}
		if args[1] == string(jobspec.List) {
			if wire.Sources.Revision <= 0 || len(wire.Sources.Sources) != 1 ||
				wire.Sources.Sources[0].Repo != "github.com/example/admission-probe" ||
				wire.Sources.Sources[0].RepositoryID <= 0 || wire.Sources.Sources[0].DefaultBranch != "main" {
				t.Errorf("list dry run did not carry a populated revisioned feed: %+v", wire.Sources)
			}
			var fields map[string]json.RawMessage
			if len(args) < 4 || json.Unmarshal([]byte(args[3]), &fields) != nil {
				t.Error("list dry run could not be inspected")
			}
			for _, name := range []string{"repo", "repositoryId", "engine"} {
				if _, present := fields[name]; present {
					t.Errorf("tenant list dry run carried %s", name)
				}
			}
		}
		mu.Lock()
		commands = append(commands, pod.Containers[0].Args[1])
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if pod.Containers[0].Args[1] == "withdraw" {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Forbidden","message":"fixture denies withdrawal","code":403}`))
			return
		}
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(job)
	}))
	defer manager.Close()

	batch, err := batchclient.NewForConfig(&rest.Config{
		Host:          manager.URL,
		ContentConfig: rest.ContentConfig{ContentType: "application/json"},
	})
	if err != nil {
		t.Fatal(err)
	}
	profiles, err := codegraphsched.ParseDiskProfiles(fixtureDiskProfilesJSON(807, strings.Repeat("8", 64), "example-spot", "example-ondemand",
		codegraphsched.KindUpdate, codegraphsched.KindFull, codegraphsched.KindInitializeIndex, codegraphsched.KindList,
		codegraphsched.KindWithdraw, codegraphsched.KindBucketGC, codegraphsched.KindRetire, codegraphsched.KindFetchProbe))
	if err != nil {
		t.Fatal(err)
	}
	backend := codegraphBackend{
		jobs: batch.Jobs("example-builds"),
		config: codegraphConfig{
			namespace: "example-builds", image: "example.test/builder:fixture", serviceAccount: "fixture-builder",
			queue: "example", spotClass: "example-spot", onDemandClass: "example-ondemand",
			diskProfiles: profiles, brokerURL: "https://broker.example.invalid", brokerProfile: "GITHUB_CODEGRAPH_BASES_READ",
			production: codegraphbases.BucketPair{"us-west1": "fixture-prod-west", "us-central1": "fixture-prod-central"},
			test:       codegraphbases.BucketPair{"us-west1": "fixture-test-west", "us-central1": "fixture-test-central"},
			probeWorkers: map[string]codegraphProbeWorker{
				"fixture-worker": {Worker: "fixture-worker", Cluster: "fixture-cluster", ComputeClass: "example-spot"},
			},
		},
	}
	if err := backend.checkAdmission(t.Context()); err == nil || !strings.Contains(err.Error(), "fixture denies withdrawal") {
		t.Fatalf("the startup check lost the manager's withdrawal refusal: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	slices.Sort(commands)
	want := []string{"bucket-gc", "fetch-probe", "full", "initialize-index", "list", "retire", "update", "withdraw"}
	if !slices.Equal(commands, want) {
		t.Fatalf("dry run reached builder commands %v, want %v", commands, want)
	}
}

func TestCodegraphInitializerUsesSealedBuilderJob(t *testing.T) {
	f := newReceiptStorage(t)
	b := &f.backend
	b.config.image, b.config.queue = "example.test/builder:fixture", "example"
	b.config.spotClass, b.config.onDemandClass = "example-spot", "example-full"
	b.config.production = codegraphbases.BucketPair{"us-west1": "fixture-prod-west", "us-central1": "fixture-prod-central"}
	b.config.privateSources = []string{receiptRepo}
	b.config.brokerURL, b.config.brokerProfile = "https://broker.example.invalid", "GITHUB_CODEGRAPH_BASES_READ"
	request := receiptRequest()
	request.Kind, request.Target, request.RunSequence = codegraphsched.KindInitializeIndex, "", 0
	request.ChainID, request.Name = "fixture-chain", "cgb-initialize-index-fixture"
	request.Source.Test, request.Source.DefaultBranch = true, "main"
	request.Engine.Release, request.Engine.Settings = "v1.2.3", map[string]string{}
	request.List = codegraphsched.SourceList{Revision: 1, Sources: []codegraphsched.Source{request.Source}}

	configureProfiles := func(modes ...codegraphsched.JobKind) {
		t.Helper()
		profiles, err := codegraphsched.ParseDiskProfiles(fixtureDiskProfilesJSON(
			receiptRepoID, receiptEngine, b.config.spotClass, b.config.onDemandClass, modes...))
		if err != nil {
			t.Fatal(err)
		}
		b.config.diskProfiles = profiles
	}
	configureProfiles(codegraphsched.KindList)
	if _, err := b.RenderJob(request); !errors.Is(err, codegraphsched.ErrJobRefused) {
		t.Fatalf("initializer used the list disk profile: %v", err)
	}
	configureProfiles(codegraphsched.KindInitializeIndex)
	var posts atomic.Int32
	manager := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/apis/batch/v1/namespaces/proof-builds/jobs" || r.URL.RawQuery != "" {
			t.Errorf("unexpected manager request %s %s", r.Method, r.URL)
			http.NotFound(w, r)
			return
		}
		posts.Add(1)
		var job batchv1.Job
		if err := json.NewDecoder(r.Body).Decode(&job); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		pod := job.Spec.Template.Spec
		if pod.ServiceAccountName != "proof-builder" || pod.AutomountServiceAccountToken == nil || *pod.AutomountServiceAccountToken ||
			job.Annotations[codegraphJobSpecAnnotation] == "" || len(pod.Containers) != 1 {
			t.Errorf("unexpected initializer Job identity: service account %q, Job %q", pod.ServiceAccountName, job.Name)
		}
		job.UID = "initializer-uid"
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(job)
	}))
	t.Cleanup(manager.Close)
	batch, err := batchclient.NewForConfig(&rest.Config{Host: manager.URL, ContentConfig: rest.ContentConfig{ContentType: "application/json"}})
	if err != nil {
		t.Fatal(err)
	}
	b.jobs = batch.Jobs(b.config.namespace)
	request.JobManifest, err = b.RenderJob(request)
	if err != nil {
		t.Fatal(err)
	}
	f.centralProductionMarker.Store(true)
	if _, err := b.CreateJob(t.Context(), request, func() error { return nil }); err == nil ||
		!strings.Contains(err.Error(), `has role "production"`) || posts.Load() != 0 || f.observationReads.Load() != 0 {
		t.Fatalf("initializer marker refused too late: error=%v POSTs=%d other object reads=%d", err, posts.Load(), f.observationReads.Load())
	}
	f.centralProductionMarker.Store(false)
	job, err := b.CreateJob(t.Context(), request, func() error { return nil })
	if err != nil || posts.Load() != 1 || job.UID != "initializer-uid" {
		t.Fatalf("sealed initializer returned %+v, %v after %d POSTs", job, err, posts.Load())
	}
}

func TestCodegraphSchedulerConfigurationRequiresProbeTransport(t *testing.T) {
	valid := bundleFixtureSettings()
	_, problems := bundleFixtureConfig(t, valid)
	if err := problems.first(); err != nil {
		t.Fatalf("complete scheduler configuration was refused: %v", err)
	}
	delete(valid, "PRIVATE_SOURCES")
	delete(valid, "SOURCE_BUNDLE_BUCKET")
	delete(valid, "SOURCE_BUNDLE_FALLBACK")
	delete(valid, "BROKER_URL")
	delete(valid, "BROKER_PROFILE")
	_, problems = bundleFixtureConfig(t, valid)
	if err := problems.first(); err == nil || !strings.Contains(err.Error(), "DISPATCH_CODEGRAPH_BROKER_URL") {
		t.Fatalf("scheduler without probe transport: %v; want broker URL refusal at boot", err)
	}
}
