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
		ComputeClass: "fixture-spot", WorkerCluster: "fixture-worker",
		Request: json.RawMessage(`{"attempt":1,"repo":"github.com/example/fixture","repositoryId":91,"engine":{"hash":"` + hash + `"}}`),
	}
	if _, err := selectCodegraphJobDiskProfile(profiles, opts, 92, hash, false); !errors.Is(err, codegraphsched.ErrJobRefused) {
		t.Fatalf("replacement repository: expected profile refusal, got %v", err)
	}
	wrongClass := opts
	wrongClass.ComputeClass = "fixture-standard"
	if _, err := selectCodegraphJobDiskProfile(profiles, wrongClass, 91, hash, false); !errors.Is(err, codegraphsched.ErrJobRefused) {
		t.Fatalf("non-spot fetch probe: expected profile refusal, got %v", err)
	}
	opts.DiskProfile, err = selectCodegraphJobDiskProfile(profiles, opts, 91, hash, false)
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
	if request.Value() != 17 || limit.Value() != 19 {
		t.Fatalf("pinned-class request and limit = %s and %s, want 17 and 19 bytes", request.String(), limit.String())
	}
	if err := verifyCodegraphJobDiskProfile(job, opts.DiskProfile); err != nil {
		t.Fatalf("qualified manifest was refused: %v", err)
	}
	for _, tc := range []struct {
		name string
		tail []string
	}{
		{"repeated equals flag", []string{"--required-disk-bytes=0"}},
		{"repeated single dash flag", []string{"-required-disk-bytes", "0"}},
		{"repeated request flag", []string{"--request={}"}},
		{"flag hidden after option delimiter", []string{"--", "--required-disk-bytes=13"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			modified := job.DeepCopy()
			container := &modified.Spec.Template.Spec.Containers[0]
			if tc.name == "flag hidden after option delimiter" {
				container.Args = container.Args[:len(container.Args)-1]
			}
			container.Args = append(container.Args, tc.tail...)
			if err := verifyCodegraphJobDiskProfile(modified, opts.DiskProfile); !errors.Is(err, codegraphsched.ErrJobRefused) {
				t.Fatalf("invalid sealed builder arguments accepted: %v", err)
			}
		})
	}
	resources.Requests[corev1.ResourceEphemeralStorage] = resource.MustParse("16500m")
	if err := verifyCodegraphJobDiskProfile(job, opts.DiskProfile); !errors.Is(err, codegraphsched.ErrJobRefused) {
		t.Fatalf("undersized sealed request: expected profile refusal, got %v", err)
	}
	resources.Requests[corev1.ResourceEphemeralStorage] = request
	resources.Limits[corev1.ResourceEphemeralStorage] = resource.MustParse("18")
	if err := verifyCodegraphJobDiskProfile(job, opts.DiskProfile); !errors.Is(err, codegraphsched.ErrJobRefused) {
		t.Fatalf("undersized sealed limit: expected profile refusal, got %v", err)
	}
	resources.Limits[corev1.ResourceEphemeralStorage] = limit
	job.Spec.Template.Spec.NodeSelector["cloud.google.com/compute-class"] = "fixture-standard"
	if err := verifyCodegraphJobDiskProfile(job, opts.DiskProfile); !errors.Is(err, codegraphsched.ErrJobRefused) {
		t.Fatalf("wrong sealed compute class: expected profile refusal, got %v", err)
	}
}

func fixtureDiskProfilesJSON(repositoryID int64, engineHash, spot, onDemand string, modes ...codegraphsched.JobKind) string {
	var profiles []codegraphsched.DiskProfile
	for _, mode := range modes {
		profile := codegraphsched.DiskProfile{
			Version: 1, RepositoryID: repositoryID, EngineHash: engineHash, Mode: mode, ComputeClass: spot,
			RequiredBytes: 4 << 30, RequestBytes: 5 << 30, LimitBytes: 7 << 30, AvailableBytes: 8 << 30,
		}
		if mode == codegraphsched.KindFull {
			profile.ComputeClass = onDemand
		}
		if mode == codegraphsched.KindList {
			profile.RepositoryID, profile.EngineHash = 0, ""
		}
		profiles = append(profiles, profile)
	}
	encoded, err := json.Marshal(profiles)
	if err != nil {
		panic(err)
	}
	return string(encoded)
}
