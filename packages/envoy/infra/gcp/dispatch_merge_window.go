package gcp

import (
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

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

// refuseDispatchMergeWindowQueueCaps refuses a mergeWindowQueueCaps the app would refuse at
// startup: a repository that is not one of repos, compared without case as the app compares them,
// a cap below 1, or one repository named twice in two cases.
func refuseDispatchMergeWindowQueueCaps(caps map[string]int, repos []string) error {
	named := map[string]bool{}
	for _, repo := range slices.Sorted(maps.Keys(caps)) {
		lower := strings.ToLower(repo)
		switch {
		case !slices.ContainsFunc(repos, func(r string) bool { return strings.ToLower(r) == lower }):
			return core.InputErrorf("mergeWindowQueueCaps", "mergeWindowQueueCaps[%q]: %s is not a repository mergeWindowRepos names", repo, repo)
		case caps[repo] < 1:
			return core.InputErrorf("mergeWindowQueueCaps", "mergeWindowQueueCaps[%q] %d must be at least 1", repo, caps[repo])
		case named[lower]:
			return core.InputErrorf("mergeWindowQueueCaps", "mergeWindowQueueCaps names %s twice", lower)
		}
		named[lower] = true
	}
	return nil
}

// dispatchMergeWindowQueueCaps is caps as the app's DISPATCH_MERGE_WINDOW_QUEUE_CAPS: each
// repository's `owner/name=<cap>`, in the order of the names, joined by commas.
func dispatchMergeWindowQueueCaps(caps map[string]int) string {
	entries := make([]string, 0, len(caps))
	for _, repo := range slices.Sorted(maps.Keys(caps)) {
		entries = append(entries, repo+"="+strconv.Itoa(caps[repo]))
	}
	return strings.Join(entries, ",")
}

// refuseDispatchMergeWindowRunningHolderLimits refuses a mergeWindowRunningHolderLimits the app
// would refuse at startup: a repository that is not one of repos, compared without case as the app
// compares them, a limit that is not a Go duration of at least 1m, or one repository named twice
// in two cases. A refused limit is named by its repository alone, never its value: the component
// refuses a seed in either before this check (an NKey seed holds no duration), and a value is no
// key the error should carry.
func refuseDispatchMergeWindowRunningHolderLimits(limits map[string]string, repos []string) error {
	named := map[string]bool{}
	for _, repo := range slices.Sorted(maps.Keys(limits)) {
		lower := strings.ToLower(repo)
		limit, err := time.ParseDuration(strings.TrimSpace(limits[repo]))
		switch {
		case !slices.ContainsFunc(repos, func(r string) bool { return strings.ToLower(r) == lower }):
			return core.InputErrorf("mergeWindowRunningHolderLimits", "mergeWindowRunningHolderLimits[%q]: %s is not a repository mergeWindowRepos names", repo, repo)
		case err != nil || limit < time.Minute:
			return core.InputErrorf("mergeWindowRunningHolderLimits", "mergeWindowRunningHolderLimits[%q] must be a Go duration of at least 1m", repo)
		case named[lower]:
			return core.InputErrorf("mergeWindowRunningHolderLimits", "mergeWindowRunningHolderLimits names %s twice", lower)
		}
		named[lower] = true
	}
	return nil
}

// dispatchMergeWindowRunningHolderLimits is limits as the app's
// DISPATCH_MERGE_WINDOW_RUNNING_HOLDER_LIMITS: each repository's `owner/name=<limit>`, in the order
// of the names, joined by commas.
func dispatchMergeWindowRunningHolderLimits(limits map[string]string) string {
	entries := make([]string, 0, len(limits))
	for _, repo := range slices.Sorted(maps.Keys(limits)) {
		entries = append(entries, repo+"="+strings.TrimSpace(limits[repo]))
	}
	return strings.Join(entries, ",")
}

// refuseDispatchMergeBotModes refuses a mergeBotModes the app would refuse at startup: a
// repository that is not one of repos, compared without case as the app compares them, a mode
// other than off, print, stage, drain or land, or one repository named twice in two cases.
func refuseDispatchMergeBotModes(modes map[string]string, repos []string) error {
	named := map[string]bool{}
	for _, repo := range slices.Sorted(maps.Keys(modes)) {
		lower := strings.ToLower(repo)
		switch {
		case !slices.ContainsFunc(repos, func(r string) bool { return strings.ToLower(r) == lower }):
			return core.InputErrorf("mergeBotModes", "mergeBotModes[%q]: %s is not a repository mergeWindowRepos names", repo, repo)
		case modes[repo] != "off" && modes[repo] != "print" && modes[repo] != "stage" && modes[repo] != "drain" && modes[repo] != "land":
			return core.InputErrorf("mergeBotModes", "mergeBotModes[%q] must be off, print, stage, drain or land", repo)
		case named[lower]:
			return core.InputErrorf("mergeBotModes", "mergeBotModes names %s twice", lower)
		}
		named[lower] = true
	}
	return nil
}

// dispatchMergeBotModes is modes as the app's DISPATCH_MERGE_BOT_MODES: each repository's
// `owner/name=<mode>`, in the order of the names, joined by commas.
func dispatchMergeBotModes(modes map[string]string) string {
	entries := make([]string, 0, len(modes))
	for _, repo := range slices.Sorted(maps.Keys(modes)) {
		entries = append(entries, repo+"="+modes[repo])
	}
	return strings.Join(entries, ",")
}

// refuseDispatchMergeBotGroupSizes holds sizes to the app's repository and
// positive PostgreSQL integer range, with a size for every enabled repository.
// Stage, drain and land sizes are also at most 43: a stack's unit takes a group to N plus
// half of N, which then fits the staging worker's maximum of 64 members.
func refuseDispatchMergeBotGroupSizes(sizes map[string]int, modes map[string]string, repos []string) error {
	named := map[string]int{}
	for _, repo := range slices.Sorted(maps.Keys(sizes)) {
		lower := strings.ToLower(repo)
		switch {
		case !slices.ContainsFunc(repos, func(r string) bool { return strings.ToLower(r) == lower }):
			return core.InputErrorf("mergeBotGroupSizes", "mergeBotGroupSizes[%q]: %s is not a repository mergeWindowRepos names", repo, repo)
		case sizes[repo] < 1:
			return core.InputErrorf("mergeBotGroupSizes", "mergeBotGroupSizes[%q] %d must be at least 1", repo, sizes[repo])
		case sizes[repo] > math.MaxInt32:
			return core.InputErrorf("mergeBotGroupSizes", "mergeBotGroupSizes[%q] must be at most %d", repo, math.MaxInt32)
		case named[lower] != 0:
			return core.InputErrorf("mergeBotGroupSizes", "mergeBotGroupSizes names %s twice", lower)
		}
		named[lower] = sizes[repo]
	}
	for _, repo := range slices.Sorted(maps.Keys(modes)) {
		mode, n := modes[repo], named[strings.ToLower(repo)]
		if mode != "off" && n == 0 {
			return core.InputErrorf("mergeBotGroupSizes", "%s is in %s mode but has no group size N", repo, mode)
		}
		if (mode == "stage" || mode == "drain" || mode == "land") && n > 43 {
			return core.InputErrorf("mergeBotGroupSizes", "mergeBotGroupSizes[%q] must be at most 43 in %s mode", repo, mode)
		}
	}
	return nil
}

// dispatchMergeBotGroupSizes renders fixed sizes in the same form as queue caps.
func dispatchMergeBotGroupSizes(sizes map[string]int) string {
	return dispatchMergeWindowQueueCaps(sizes)
}

// refuseDispatchRepositoryList refuses a list input of repositories of the merge window, names,
// as the app refuses its setting at startup: a repository that is not one of repos, compared
// without case as the app compares them, so any repository with no merge window, or one
// repository named twice in two cases. input names the input in the refusal.
func refuseDispatchRepositoryList(input string, names, repos []string) error {
	named := map[string]bool{}
	for i, repo := range names {
		lower := strings.ToLower(repo)
		switch {
		case !slices.ContainsFunc(repos, func(r string) bool { return strings.ToLower(r) == lower }):
			return core.InputErrorf(input, "%s[%d] %q: %s is not a repository mergeWindowRepos names", input, i, repo, repo)
		case named[lower]:
			return core.InputErrorf(input, "%s names %s twice", input, lower)
		}
		named[lower] = true
	}
	return nil
}

// dispatchRepositoryList is names as the app's setting of a list of repositories
// (DISPATCH_MERGE_BOT_STACKS, DISPATCH_MERGE_WINDOW_CI_GATE): the names in name order, joined by
// commas, so the rendered value does not change with the order of the input.
func dispatchRepositoryList(names []string) string {
	return strings.Join(slices.Sorted(slices.Values(names)), ",")
}

// dispatchMergeWindowPod is the worker's pod: the image's own non-root user, no account token,
// no Dispatch secret and no writable path but its clones. The clones live on a generic ephemeral
// volume of 20 GiB, created and deleted with the pod, because Autopilot rejects a pod whose
// ephemeral storage, an emptyDir's included, is over 10 GiB (autopilotPodMaxEphemeralStorage).
//
// Its size is the one at which the worker answers one base of each repository within the
// evaluator's 5-minute askTimeout. The questions are those mergewindow.Needed asked for one base,
// asked 64 to a request and 4 requests at once, as the evaluator asks them, in gVisor pods whose
// CPU request equals the limit, each run with a maintenance pass inside the base. In eleven runs
// at 16 CPU, a worker that held the base one merge before took 99.2 s to 112.2 s for legion's
// 14,960 questions (four runs), 134.8 s to 172.5 s for the deployment repository's 8,871 (four
// runs) and 179.4 s to 202.6 s for legion bases of 22,318 and 23,079 (three runs). A new worker
// took 250.8 s to 273.4 s, 160.4 s to 203.3 s and 402.5 s to 474.8 s on the same sets: one pass
// for the first two, two passes for the legion bases of 22,318 and 23,079 questions. Memory stays
// 2 GiB for each CPU.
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
