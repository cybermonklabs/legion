package gcp

import (
	"encoding/json"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	corev1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/core/v1"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

const dispatchMergeWindowPort = 8780

const dispatchMergeWindowGitDir = "/var/lib/merge-window"

const dispatchMergeWindowUID = 10001

func dispatchMergeWindowName(s dispatchSettings) string {
	return s.hostname + "-merge-window"
}

func dispatchMergeWindowURL(s dispatchSettings) string {
	return "http://" + clusterLocal(dispatchMergeWindowName(s), s.namespace) + ":" + strconv.Itoa(dispatchMergeWindowPort)
}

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

func dispatchMergeWindowQueueCaps(caps map[string]int) string {
	entries := make([]string, 0, len(caps))
	for _, repo := range slices.Sorted(maps.Keys(caps)) {
		entries = append(entries, repo+"="+strconv.Itoa(caps[repo]))
	}
	return strings.Join(entries, ",")
}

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

func dispatchMergeWindowRunningHolderLimits(limits map[string]string) string {
	entries := make([]string, 0, len(limits))
	for _, repo := range slices.Sorted(maps.Keys(limits)) {
		entries = append(entries, repo+"="+strings.TrimSpace(limits[repo]))
	}
	return strings.Join(entries, ",")
}
func refuseDispatchMergeBotModes(modes map[string]string, repos []string) error {
	named := map[string]bool{}
	for _, repo := range slices.Sorted(maps.Keys(modes)) {
		lower := strings.ToLower(repo)
		switch {
		case !slices.ContainsFunc(repos, func(r string) bool { return strings.ToLower(r) == lower }):
			return core.InputErrorf("mergeBotModes", "mergeBotModes[%q]: %s is not a repository mergeWindowRepos names", repo, repo)
		case dispatchMergeBotMode(modes[repo]) == "":
			return core.InputErrorf("mergeBotModes", "mergeBotModes[%q] must be off, print, stage, land or drain:<id>, a drain with its own drain id of 1 to 64 letters, digits, '.', '_' or '-'", repo)
		case named[lower]:
			return core.InputErrorf("mergeBotModes", "mergeBotModes names %s twice", lower)
		}
		named[lower] = true
	}
	return nil
}

func dispatchMergeBotMode(value string) string {
	switch value {
	case "off", "print", "stage", "land":
		return value
	}
	id, drain := strings.CutPrefix(value, "drain:")
	if !drain || id == "" || len(id) > 64 {
		return ""
	}
	for _, c := range id {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '-') {
			return ""
		}
	}
	return "drain"
}

func dispatchMergeBotModes(modes map[string]string) string {
	entries := make([]string, 0, len(modes))
	for _, repo := range slices.Sorted(maps.Keys(modes)) {
		entries = append(entries, repo+"="+modes[repo])
	}
	return strings.Join(entries, ",")
}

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
		mode, n := dispatchMergeBotMode(modes[repo]), named[strings.ToLower(repo)]
		if mode != "off" && n == 0 {
			return core.InputErrorf("mergeBotGroupSizes", "%s is in %s mode but has no group size N", repo, mode)
		}
		if (mode == "stage" || mode == "drain" || mode == "land") && n > 43 {
			return core.InputErrorf("mergeBotGroupSizes", "mergeBotGroupSizes[%q] must be at most 43 in %s mode", repo, mode)
		}
	}
	return nil
}

func dispatchMergeBotGroupSizes(sizes map[string]int) string {
	return dispatchMergeWindowQueueCaps(sizes)
}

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

// checkLists is a list of check names by repository (mergeBotStagingChecks).
type checkLists = map[string][]string

// refuseDispatchMergeBotStagingChecks refuses a list of checks for a repository mergeWindowRepos does
// not name, a repository named twice, and an empty list or a blank name: Dispatch's own
// check refuses the rest (DISPATCH_MERGE_BOT_STAGING_CHECKS).
func refuseDispatchMergeBotStagingChecks(lists map[string][]string, repos []string) error {
	const input = "mergeBotStagingChecks"
	names := slices.Sorted(maps.Keys(lists))
	if err := refuseDispatchRepositoryList(input, names, repos); err != nil {
		return err
	}
	for _, repo := range names {
		if len(lists[repo]) == 0 || slices.ContainsFunc(lists[repo], func(name string) bool { return strings.TrimSpace(name) == "" }) {
			return core.InputErrorf(input, "%s[%q] names no check, or a blank one", input, repo)
		}
	}
	return nil
}

// refuseDispatchMergeBotCheckWait refuses a wait that is no duration above zero and under 15
// minutes, as Dispatch does (DISPATCH_MERGE_BOT_CHECK_WAIT).
func refuseDispatchMergeBotCheckWait(wait string) error {
	if wait == "" {
		return nil
	}
	d, err := time.ParseDuration(wait)
	if err != nil || d <= 0 || d >= 15*time.Minute {
		return core.InputErrorf("mergeBotCheckWait", "mergeBotCheckWait %q: want a duration above zero and under 15m", wait)
	}
	return nil
}

// dispatchMergeBotStagingChecks renders the lists as Dispatch reads them: a JSON object from each
// repository, lowercased, to its list of check names.
func dispatchMergeBotStagingChecks(lists map[string][]string) string {
	lowered := make(map[string][]string, len(lists))
	for repo, names := range lists {
		lowered[strings.ToLower(repo)] = names
	}
	b, _ := json.Marshal(lowered)
	return string(b)
}

func dispatchRepositoryList(names []string) string {
	return strings.Join(slices.Sorted(slices.Values(names)), ",")
}

func refuseDispatchMergeBotProfiles(profiles map[string]string, repos []string) error {
	named := map[string]bool{}
	for _, repo := range slices.Sorted(maps.Keys(profiles)) {
		lower := strings.ToLower(repo)
		switch {
		case !slices.ContainsFunc(repos, func(r string) bool { return strings.ToLower(r) == lower }):
			return core.InputErrorf("mergeBotProfiles", "mergeBotProfiles[%q]: %s is not a repository mergeWindowRepos names", repo, repo)
		case !dispatchMergeBotProfilePrefix(profiles[repo]):
			return core.InputErrorf("mergeBotProfiles", "mergeBotProfiles[%q] must be capital letters and digits in words joined by single underscores, from a letter", repo)
		case named[lower]:
			return core.InputErrorf("mergeBotProfiles", "mergeBotProfiles names %s twice", lower)
		}
		named[lower] = true
	}
	return nil
}

func dispatchMergeBotProfilePrefix(prefix string) bool {
	_, err := policy.NameToSlug(prefix + "_STAGE")
	return err == nil
}

func dispatchMergeBotProfiles(profiles map[string]string) string {
	return dispatchMergeBotModes(profiles)
}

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
