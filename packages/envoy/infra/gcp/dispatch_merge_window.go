package gcp

import (
	"regexp"
	"strconv"
	"strings"

	corev1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/core/v1"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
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

// The owner and name grammar the app holds each DISPATCH_MERGE_WINDOW_REPOS entry to at startup
// (cmd/dispatch's mergeWindowRepos, through refs.SplitGitHubRepo and its GitHubOwnerPattern and
// GitHubNamePattern). The component keeps its own copy, because importing refs would build
// Dispatch's store into the provider.
var (
	dispatchRepoOwnerRule = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,38}$`)
	dispatchRepoNameRule  = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
)

// dispatchMergeWindowRepo answers whether repo is one `owner/name` the app takes, as
// refs.SplitGitHubRepo reads it: the owner by its grammar, and the name by its grammar, at most
// 100 characters and neither `.` nor `..`, both as written and once a trailing `.git` is trimmed.
// A comma or whitespace fits neither grammar, so each entry renders as one repository.
func dispatchMergeWindowRepo(repo string) bool {
	owner, name, found := strings.Cut(repo, "/")
	if !found || !dispatchRepoOwnerRule.MatchString(owner) {
		return false
	}
	return dispatchRepoName(name) && dispatchRepoName(strings.TrimSuffix(strings.ToLower(name), ".git"))
}

func dispatchRepoName(name string) bool {
	return name != "." && name != ".." && len(name) <= 100 && dispatchRepoNameRule.MatchString(name)
}

// refuseDispatchMergeWindowRepos refuses a mergeWindowRepos the app would refuse at startup: a
// repository without the conflict worker, whose address only mergeWindowImage renders, or an
// entry that is not one `owner/name`.
func refuseDispatchMergeWindowRepos(repos []string, image string) error {
	if len(repos) > 0 && image == "" {
		return core.InputErrorf("mergeWindowRepos", "mergeWindowRepos requires mergeWindowImage to run the merge window's conflict worker")
	}
	for i, repo := range repos {
		if !dispatchMergeWindowRepo(repo) {
			return core.InputErrorf("mergeWindowRepos", "mergeWindowRepos[%d] %q must be a GitHub owner/name without commas or whitespace", i, repo)
		}
	}
	return nil
}

// dispatchMergeWindowPod is the worker's pod: the image's own non-root user, no account token,
// no Dispatch secret and no writable path but its clones. The clones live on a generic ephemeral
// volume of 20 GiB, created and deleted with the pod, because Autopilot rejects a pod whose
// ephemeral storage, an emptyDir's included, is over 10 GiB (autopilotPodMaxEphemeralStorage).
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
			Name: pulumi.String("merge-window"), Image: pulumi.String(image), Resources: sizedResources("2", "4Gi", "1Gi"),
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
