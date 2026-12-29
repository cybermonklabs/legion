package main

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/codegraphbases/jobspec"
	"github.com/sjawhar/envoy/internal/dispatch/codegraphsched"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
)

func selectCodegraphJobDiskProfile(profiles codegraphsched.DiskProfiles, opts jobspec.Options, repositoryID int64, engineHash string) (jobspec.DiskProfile, error) {
	class, err := jobspec.ComputeClassFor(opts)
	if err != nil {
		return jobspec.DiskProfile{}, fmt.Errorf("%w: %w", codegraphsched.ErrJobRefused, err)
	}
	profile, err := profiles.Lookup(repositoryID, engineHash, codegraphsched.JobKind(opts.Kind), class)
	if err != nil {
		return jobspec.DiskProfile{}, err
	}
	return jobspec.DiskProfile{
		Version: profile.Version, RepositoryID: profile.RepositoryID, EngineHash: profile.EngineHash,
		Mode: jobspec.Kind(profile.Mode), ComputeClass: profile.ComputeClass,
		RequiredBytes: profile.RequiredBytes, RequestBytes: profile.RequestBytes,
		LimitBytes: profile.LimitBytes, AvailableBytes: profile.AvailableBytes,
	}, nil
}

func verifyCodegraphJobDiskProfile(job *batchv1.Job, profile jobspec.DiskProfile) error {
	pod := &job.Spec.Template.Spec
	if pod.NodeSelector["cloud.google.com/compute-class"] != profile.ComputeClass || len(pod.Containers) != 1 {
		return fmt.Errorf("%w: sealed Job %s placement differs from its measured disk profile", codegraphsched.ErrJobRefused, job.Name)
	}
	resources := pod.Containers[0].Resources
	request := resources.Requests[corev1.ResourceEphemeralStorage]
	limit := resources.Limits[corev1.ResourceEphemeralStorage]
	if request.Cmp(*resource.NewQuantity(profile.RequestBytes, resource.DecimalSI)) != 0 ||
		limit.Cmp(*resource.NewQuantity(profile.LimitBytes, resource.DecimalSI)) != 0 {
		return fmt.Errorf("%w: sealed Job %s ephemeral storage differs from its measured disk profile", codegraphsched.ErrJobRefused, job.Name)
	}
	return nil
}
