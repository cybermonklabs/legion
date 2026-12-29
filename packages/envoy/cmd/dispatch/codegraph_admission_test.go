package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/codegraphbases"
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
			if class := pod.NodeSelector["cloud.google.com/compute-class"]; class != "example-ondemand" {
				t.Errorf("dry-run fetch probe uses compute class %q, want example-ondemand", class)
			}
			if pod.RuntimeClassName != nil {
				t.Errorf("dry-run fetch probe changed the native runtime to %q", *pod.RuntimeClassName)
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
	backend := codegraphBackend{
		jobs: batch.Jobs("example-builds"),
		config: codegraphConfig{
			namespace: "example-builds", image: "example.test/builder:fixture", serviceAccount: "fixture-builder",
			queue: "example", spotClass: "example-spot", onDemandClass: "example-ondemand",
			production: codegraphbases.BucketPair{"us-west1": "fixture-prod-west", "us-central1": "fixture-prod-central"},
			test:       codegraphbases.BucketPair{"us-west1": "fixture-test-west", "us-central1": "fixture-test-central"},
			probeWorkers: map[string]codegraphProbeWorker{
				"fixture-worker": {Worker: "fixture-worker", Cluster: "fixture-cluster", ComputeClass: "example-ondemand"},
			},
		},
	}
	if err := backend.checkAdmission(t.Context()); err == nil || !strings.Contains(err.Error(), "fixture denies withdrawal") {
		t.Fatalf("the startup check lost the manager's withdrawal refusal: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	slices.Sort(commands)
	want := []string{"bucket-gc", "fetch-probe", "full", "list", "retire", "update", "withdraw"}
	if !slices.Equal(commands, want) {
		t.Fatalf("dry run reached builder commands %v, want %v", commands, want)
	}
}
