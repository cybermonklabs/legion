package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"strconv"

	"github.com/sjawhar/envoy/internal/codegraphbases/jobspec"
	"github.com/sjawhar/envoy/internal/dispatch/codegraphsched"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
)

func selectCodegraphJobDiskProfile(profiles codegraphsched.DiskProfiles, opts jobspec.Options, repositoryID int64, engineHash string, dryRun bool) (jobspec.DiskProfile, error) {
	class, err := jobspec.ComputeClassFor(opts)
	if err != nil {
		return jobspec.DiskProfile{}, fmt.Errorf("%w: %w", codegraphsched.ErrJobRefused, err)
	}
	mode := codegraphsched.JobKind(opts.Kind)
	var profile codegraphsched.DiskProfile
	if dryRun {
		profile, err = profiles.AdmissionProfile(mode, class)
	} else {
		profile, err = profiles.Lookup(repositoryID, engineHash, mode, class)
	}
	if err != nil {
		return jobspec.DiskProfile{}, err
	}
	return builderDiskProfile(profile), nil
}

func builderDiskProfile(profile codegraphsched.DiskProfile) jobspec.DiskProfile {
	return jobspec.DiskProfile{
		Version: profile.Version, RepositoryID: profile.RepositoryID, EngineHash: profile.EngineHash,
		Mode: jobspec.Kind(profile.Mode), ComputeClass: profile.ComputeClass,
		RequiredBytes: profile.RequiredBytes, RequestBytes: profile.RequestBytes,
		LimitBytes: profile.LimitBytes, AvailableBytes: profile.AvailableBytes,
	}
}

func verifyCodegraphJobDiskProfile(job *batchv1.Job, profile jobspec.DiskProfile) error {
	pod := &job.Spec.Template.Spec
	if pod.NodeSelector["cloud.google.com/compute-class"] != profile.ComputeClass || len(pod.Containers) != 1 {
		return fmt.Errorf("%w: sealed Job %s placement differs from its measured disk profile", codegraphsched.ErrJobRefused, job.Name)
	}
	container := pod.Containers[0]
	args := container.Args
	if len(args) < 5 || args[0] != "build" || jobspec.Kind(args[1]) != profile.Mode || args[2] != "--request" ||
		!sealedCodegraphDiskFloor(args[4:], profile.RequiredBytes) {
		return fmt.Errorf("%w: sealed Job %s builder options differ from its measured disk profile", codegraphsched.ErrJobRefused, job.Name)
	}
	var input struct {
		RepositoryID int64 `json:"repositoryId"`
		Engine       struct {
			Hash string `json:"hash"`
		} `json:"engine"`
	}
	if err := json.Unmarshal([]byte(args[3]), &input); err != nil ||
		input.RepositoryID != profile.RepositoryID || input.Engine.Hash != profile.EngineHash {
		return fmt.Errorf("%w: sealed Job %s builder identity differs from its measured disk profile", codegraphsched.ErrJobRefused, job.Name)
	}
	if profile.Mode == jobspec.List {
		if err := jobspec.ValidateListRequestIdentity(json.RawMessage(args[3])); err != nil {
			return fmt.Errorf("%w: sealed Job %s: %w", codegraphsched.ErrJobRefused, job.Name, err)
		}
	}
	resources := container.Resources
	request := resources.Requests[corev1.ResourceEphemeralStorage]
	limit := resources.Limits[corev1.ResourceEphemeralStorage]
	if request.Cmp(*resource.NewQuantity(profile.RequestBytes, resource.DecimalSI)) != 0 ||
		limit.Cmp(*resource.NewQuantity(profile.LimitBytes, resource.DecimalSI)) != 0 {
		return fmt.Errorf("%w: sealed Job %s ephemeral storage differs from its measured disk profile", codegraphsched.ErrJobRefused, job.Name)
	}
	return nil
}

func sealedCodegraphDiskFloor(args []string, required int64) bool {
	flags := flag.NewFlagSet("sealed CodeGraph builder", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.String("test-buckets", "", "")
	flags.String("production-buckets", "", "")
	flags.Bool("measurements", false, "")
	seen := false
	flags.Func("required-disk-bytes", "", func(value string) error {
		if seen || value != strconv.FormatInt(required, 10) {
			return fmt.Errorf("required disk flag must appear once with value %d", required)
		}
		seen = true
		return nil
	})
	return flags.Parse(args) == nil && flags.NArg() == 0 && seen
}
