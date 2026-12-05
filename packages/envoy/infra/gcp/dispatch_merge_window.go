package gcp

import (
	"strconv"
	"strings"

	corev1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/core/v1"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

// dispatchMergeWindowPort is the port the merge window's conflict worker serves its API on
// (cmd/merge-window, MERGE_WINDOW_LISTEN's default).
const dispatchMergeWindowPort = 8780

// dispatchMergeWindowGitDir is where the worker keeps its clones (MERGE_WINDOW_GIT_DIR's default).
const dispatchMergeWindowGitDir = "/var/lib/merge-window"

// dispatchMergeWindowUID is the image's own user and group (merge-window.Dockerfile's
// USER 10001:10001), which every container runs as (restrictedPodSecurity) and which owns the
// clone volume (fsGroup).
const dispatchMergeWindowUID = 10001

// dispatchMergeWindowName is the worker's Deployment, Service and NetworkPolicy, and its pods'
// app label: <hostname>-merge-window, beside the listener's <hostname>-listener.
func dispatchMergeWindowName(s dispatchSettings) string {
	return s.hostname + "-merge-window"
}

// dispatchMergeWindowURL is the address the app calls the worker at, its
// DISPATCH_MERGE_WINDOW_WORKER_URL.
func dispatchMergeWindowURL(s dispatchSettings) string {
	return "http://" + clusterLocal(dispatchMergeWindowName(s), s.namespace) + ":" + strconv.Itoa(dispatchMergeWindowPort)
}

// refuseDispatchMergeWindowRepos refuses a mergeWindowRepos the app would refuse at startup: a
// repository without the conflict worker, whose address only mergeWindowImage renders, or an
// entry that is not one `owner/name` the conflict worker accepts.
func refuseDispatchMergeWindowRepos(repos []string, image string) error {
	if len(repos) > 0 && image == "" {
		return core.InputErrorf("mergeWindowRepos", "mergeWindowRepos requires mergeWindowImage to run the merge window's conflict worker")
	}
	for i, repo := range repos {
		if err := conflicts.CheckRepo(strings.ToLower(repo)); err != nil {
			return core.InputErrorf("mergeWindowRepos", "mergeWindowRepos[%d] %q: %v", i, repo, err)
		}
	}
	return nil
}

// dispatchMergeWindowPod is the worker's pod: the image's own non-root user, no account token,
// no Dispatch secret and no writable path but its clones. The clones live on a generic ephemeral
// volume of 20 GiB, created and deleted with the pod, because Autopilot rejects a pod whose
// ephemeral storage, an emptyDir's included, is over 10 GiB (autopilotPodMaxEphemeralStorage).
//
// Its size is the one at which the worker answers one base of each repository within the
// evaluator's 5-minute askTimeout: on the questions mergewindow.Needed asked for one base
// (14,960 of cybermonklabs/legion, 8,871 of the deployment repository), asked 64 to a request and
// 4 requests at once, as the evaluator asks them, in gVisor pods whose CPU request equals the
// limit, each with a maintenance pass inside the base, a worker that held the base one merge
// before took 99 s and 103 s for legion and 135 s and 147 s for the deployment repository at 16
// CPU. A new worker took 254 s and 256 s for legion and 160 s and 179 s for the deployment
// repository, one pass each; on legion bases of 22,318 and 23,079 questions it took 403 s and
// 421 s, two passes. So a worker with no answer needs at most two passes for one base. Memory
// stays 2 GiB for each CPU.
func dispatchMergeWindowPod(image string) corev1.PodSpecArgs {
	probe := &corev1.ProbeArgs{HttpGet: &corev1.HTTPGetActionArgs{Path: pulumi.String("/livez"), Port: pulumi.Int(dispatchMergeWindowPort)}}
	podSecurity := restrictedPodSecurity(dispatchMergeWindowUID)
	podSecurity.FsGroup = pulumi.Int(dispatchMergeWindowUID)
	containerSecurity := restrictedContainerSecurity()
	containerSecurity.ReadOnlyRootFilesystem = pulumi.Bool(true)
	return corev1.PodSpecArgs{
		AutomountServiceAccountToken: pulumi.Bool(false),
		EnableServiceLinks:           pulumi.Bool(false),
		SecurityContext:              podSecurity,
		Containers: corev1.ContainerArray{corev1.ContainerArgs{
			Name: pulumi.String("merge-window"), Image: pulumi.String(image), Resources: sizedResources("16", "32Gi", "1Gi"),
			Ports:         corev1.ContainerPortArray{corev1.ContainerPortArgs{ContainerPort: pulumi.Int(dispatchMergeWindowPort)}},
			LivenessProbe: probe, ReadinessProbe: probe,
			VolumeMounts:    corev1.VolumeMountArray{corev1.VolumeMountArgs{Name: pulumi.String("git"), MountPath: pulumi.String(dispatchMergeWindowGitDir)}},
			SecurityContext: containerSecurity,
		}},
		Volumes: corev1.VolumeArray{corev1.VolumeArgs{Name: pulumi.String("git"), Ephemeral: &corev1.EphemeralVolumeSourceArgs{
			VolumeClaimTemplate: &corev1.PersistentVolumeClaimTemplateArgs{Spec: corev1.PersistentVolumeClaimSpecArgs{
				AccessModes: pulumi.StringArray{pulumi.String("ReadWriteOnce")},
				Resources:   &corev1.VolumeResourceRequirementsArgs{Requests: pulumi.StringMap{"storage": pulumi.String("20Gi")}},
			}},
		}}},
	}
}
