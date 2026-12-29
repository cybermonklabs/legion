package main

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/codegraphbases/jobspec"
	"github.com/sjawhar/envoy/internal/dispatch/codegraphsched"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
)

func TestCodegraphDiskProfileUsesPinnedFetchProbeClass(t *testing.T) {
	t.Parallel()
	hash := strings.Repeat("8", 64)
	const row = `{"version":1,"repositoryId":91,"engineHash":"HASH","mode":"fetch-probe","computeClass":"CLASS","requiredBytes":13,"requestBytes":17,"limitBytes":19,"availableBytes":23}`
	spot := strings.Replace(row, "CLASS", "fixture-spot", 1)
	standard := strings.Replace(row, "CLASS", "fixture-standard", 1)
	standard = strings.Replace(standard, `"requestBytes":17`, `"requestBytes":18`, 1)
	profiles, err := codegraphsched.ParseDiskProfiles(strings.ReplaceAll("["+spot+","+standard+"]", "HASH", hash))
	if err != nil {
		t.Fatal(err)
	}
	opts := jobspec.Options{
		Kind: jobspec.FetchProbe, Name: "fixture-probe", Namespace: "fixture-builds", Image: "fixture-image", ServiceAccount: "fixture-builder",
		Chain: "fixture-chain", Attempt: 1, SpotClass: "fixture-spot", OnDemandClass: "fixture-standard",
		ComputeClass: "fixture-standard", WorkerCluster: "fixture-worker",
		Request: json.RawMessage(`{"attempt":1,"repo":"github.com/example/fixture","repositoryId":91,"engine":{"hash":"` + hash + `"}}`),
	}
	if _, err := selectCodegraphJobDiskProfile(profiles, opts, 92, hash); !errors.Is(err, codegraphsched.ErrJobRefused) {
		t.Fatalf("replacement repository: expected profile refusal, got %v", err)
	}
	opts.DiskProfile, err = selectCodegraphJobDiskProfile(profiles, opts, 91, hash)
	if err != nil {
		t.Fatal(err)
	}
	job, err := jobspec.Render(opts)
	if err != nil {
		t.Fatal(err)
	}
	resources := job.Spec.Template.Spec.Containers[0].Resources
	request := resources.Requests[corev1.ResourceEphemeralStorage]
	limit := resources.Limits[corev1.ResourceEphemeralStorage]
	if request.Value() != 18 || limit.Value() != 19 {
		t.Fatalf("pinned-class request and limit = %s and %s, want 18 and 19 bytes", request.String(), limit.String())
	}
	if err := verifyCodegraphJobDiskProfile(job, opts.DiskProfile); err != nil {
		t.Fatalf("qualified manifest was refused: %v", err)
	}
	resources.Requests[corev1.ResourceEphemeralStorage] = resource.MustParse("17500m")
	if err := verifyCodegraphJobDiskProfile(job, opts.DiskProfile); !errors.Is(err, codegraphsched.ErrJobRefused) {
		t.Fatalf("undersized sealed request: expected profile refusal, got %v", err)
	}
	resources.Requests[corev1.ResourceEphemeralStorage] = request
	resources.Limits[corev1.ResourceEphemeralStorage] = resource.MustParse("18")
	if err := verifyCodegraphJobDiskProfile(job, opts.DiskProfile); !errors.Is(err, codegraphsched.ErrJobRefused) {
		t.Fatalf("undersized sealed limit: expected profile refusal, got %v", err)
	}
	resources.Limits[corev1.ResourceEphemeralStorage] = limit
	job.Spec.Template.Spec.NodeSelector["cloud.google.com/compute-class"] = "fixture-spot"
	if err := verifyCodegraphJobDiskProfile(job, opts.DiskProfile); !errors.Is(err, codegraphsched.ErrJobRefused) {
		t.Fatalf("wrong sealed compute class: expected profile refusal, got %v", err)
	}
}
