package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
)

func TestCodegraphLagEligibilityUsesAdmittedWorkloads(t *testing.T) {
	t.Parallel()
	manager := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/apis/kueue.x-k8s.io/v1beta2/namespaces/example-builds/workloads" || r.URL.Query().Get("labelSelector") == "" {
			t.Errorf("unexpected manager request %s %s", r.Method, r.URL)
			http.NotFound(w, r)
			return
		}
		answer := map[string]any{
			"apiVersion": "kueue.x-k8s.io/v1beta2", "kind": "WorkloadList",
			"items": []map[string]any{
				{"apiVersion": "kueue.x-k8s.io/v1beta2", "kind": "Workload", "metadata": map[string]any{"labels": map[string]string{"kueue.x-k8s.io/job-uid": "admitted-uid"}},
					"status": map[string]any{"conditions": []map[string]any{{"type": "Admitted", "status": "True"}}}},
				{"apiVersion": "kueue.x-k8s.io/v1beta2", "kind": "Workload", "metadata": map[string]any{"labels": map[string]string{"kueue.x-k8s.io/job-uid": "queued-uid"}},
					"status": map[string]any{"conditions": []map[string]any{{"type": "QuotaReserved", "status": "True"}, {"type": "Admitted", "status": "False"}}}},
			},
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(answer)
	}))
	defer manager.Close()
	client, err := dynamic.NewForConfig(&rest.Config{Host: manager.URL})
	if err != nil {
		t.Fatal(err)
	}
	backend := codegraphBackend{
		workloads:       client.Resource(codegraphWorkloadResource).Namespace("example-builds"),
		queueCandidates: map[string]string{"admitted-uid": "admitted-chain", "queued-uid": "queued-chain", "missing-uid": "missing-chain"},
		jobsRead:        true,
	}
	if err := backend.readQueueEligibility(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !backend.queueKnown || backend.queueLate["admitted-chain"] || !backend.queueLate["queued-chain"] || !backend.queueLate["missing-chain"] {
		t.Fatalf("known=%t, late chains=%v", backend.queueKnown, backend.queueLate)
	}
}
