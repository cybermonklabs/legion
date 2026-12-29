package heldinputs

import (
	"encoding/json"
	"strings"
	"testing"
)

func observationData() map[string]any {
	return map[string]any{
		"schemaVersion": 1, "rolloutsEndedAt": "2026-12-29T01:00:00Z", "maxTerminationGraceSeconds": 30,
		"floors": map[string]any{strings.Repeat("b", 40): "yes"},
		"deployments": []any{map[string]any{
			"cluster": "hub", "namespace": "hub", "name": "envoy-broker",
			"reads":         []any{map[string]any{"at": "2026-12-29T00:00:00Z", "status": "ok", "error": "", "generation": 2}, map[string]any{"at": "2026-12-29T00:01:00Z", "status": "ok", "error": "", "generation": 2}},
			"placementRead": map[string]any{"at": "2026-12-29T00:01:00Z", "status": "ok", "error": ""},
			"replicaSets":   []any{map[string]any{"name": "broker-live", "templateHash": "hash", "first": map[string]any{"generation": 3, "replicas": 1, "terminatingReplicas": nil}, "second": map[string]any{"generation": 3, "replicas": 1, "terminatingReplicas": nil}, "commit": strings.Repeat("c", 40), "placements": map[string]any{}, "deniedFamilies": []any{}}, map[string]any{"name": "broker-old", "templateHash": "old", "first": map[string]any{"generation": 1, "replicas": 0, "terminatingReplicas": 0}, "second": map[string]any{"generation": 1, "replicas": 0, "terminatingReplicas": 0}, "commit": nil, "placements": nil, "deniedFamilies": nil}},
		}},
	}
}

func TestAuthEvidenceRejectsChangedGenerationAndKeepsZeroHistoryNonExecutable(t *testing.T) {
	data := observationData()
	encoded, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	observed, err := ParseAuthObservations(encoded)
	if err != nil {
		t.Fatal(err)
	}
	if err := observed.RequireFloor(strings.Repeat("b", 40)); err != nil {
		t.Fatal(err)
	}
	if len(observed.Revisions()) != 1 || observed.Revisions()[0] != strings.Repeat("c", 40) {
		t.Fatal(observed.Revisions())
	}
	for _, kind := range []string{"generation", "set", "grace", "failed", "floor"} {
		t.Run(kind, func(t *testing.T) {
			data := observationData()
			deployment := data["deployments"].([]any)[0].(map[string]any)
			switch kind {
			case "generation":
				deployment["reads"].([]any)[1].(map[string]any)["generation"] = 4
			case "set":
				deployment["replicaSets"].([]any)[0].(map[string]any)["second"] = nil
			case "grace":
				data["maxTerminationGraceSeconds"] = 60
			case "failed":
				read := deployment["reads"].([]any)[1].(map[string]any)
				read["status"] = "failed"
				read["error"] = "classified-call-failure"
				read["generation"] = nil
				for _, set := range deployment["replicaSets"].([]any) {
					set.(map[string]any)["second"] = nil
				}
				old := deployment["replicaSets"].([]any)[1].(map[string]any)
				old["commit"] = nil
			case "floor":
				data["floors"].(map[string]any)[strings.Repeat("b", 40)] = "unknown"
			}
			encoded, _ := json.Marshal(data)
			observed, err := ParseAuthObservations(encoded)
			if err == nil && observed.RequireFloor(strings.Repeat("b", 40)) == nil {
				t.Fatal("incomplete evidence passed")
			}
		})
	}
	for _, bad := range []string{`{"schemaVersion":1,"schemaVersion":1}`, `{"schemaVersion":1,"unrecognized":true}`, `null`} {
		if _, err := ParseAuthObservations([]byte(bad)); err == nil {
			t.Fatal("malformed declared JSON accepted")
		}
	}
	data = observationData()
	deployment := data["deployments"].([]any)[0].(map[string]any)
	deployment["replicaSets"].([]any)[0].(map[string]any)["first"].(map[string]any)["replicas"] = nil
	encoded, _ = json.Marshal(data)
	if _, err := ParseAuthObservations(encoded); err == nil {
		t.Fatal("null replica count was treated as zero")
	}
}
