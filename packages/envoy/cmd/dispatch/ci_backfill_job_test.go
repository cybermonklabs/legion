package main

import (
	_ "embed"
	"testing"

	"gopkg.in/yaml.v3"
)

//go:embed ci-backfill-job.yaml
var ciBackfillJob []byte

// The backfill's Job never runs it a second time: backoffLimit is 0, set and not left to
// Kubernetes' default of 6, and the pod's restartPolicy is Never.
func TestTheBackfillJobNeverRestarts(t *testing.T) {
	var job struct {
		Kind string `yaml:"kind"`
		Spec struct {
			BackoffLimit *int `yaml:"backoffLimit"`
			Template     struct {
				Spec struct {
					RestartPolicy string `yaml:"restartPolicy"`
					Containers    []struct {
						Command []string `yaml:"command"`
					} `yaml:"containers"`
				} `yaml:"spec"`
			} `yaml:"template"`
		} `yaml:"spec"`
	}
	if err := yaml.Unmarshal(ciBackfillJob, &job); err != nil {
		t.Fatalf("decode ci-backfill-job.yaml: %v", err)
	}
	if job.Kind != "Job" {
		t.Errorf("kind %q, want Job", job.Kind)
	}
	if job.Spec.BackoffLimit == nil || *job.Spec.BackoffLimit != 0 {
		t.Errorf("backoffLimit %v, want 0 set: unset, Kubernetes starts a failed Job again up to 6 times", job.Spec.BackoffLimit)
	}
	if got := job.Spec.Template.Spec.RestartPolicy; got != "Never" {
		t.Errorf("restartPolicy %q, want Never", got)
	}
	if containers := job.Spec.Template.Spec.Containers; len(containers) != 1 || len(containers[0].Command) != 2 ||
		containers[0].Command[0] != "envoy-dispatch" || containers[0].Command[1] != "ci-backfill" {
		t.Errorf("the containers %+v, want one that runs envoy-dispatch ci-backfill", containers)
	}
}
