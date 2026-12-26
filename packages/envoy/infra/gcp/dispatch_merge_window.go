package gcp

import (
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"

	corev1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/core/v1"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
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

func dispatchRepositoryList(names []string) string {
	return strings.Join(slices.Sorted(slices.Values(names)), ",")
}

func (a *DispatchMergeBotStagingArgs) envSettings() []struct{ name, value string } {
	if a == nil {
		return nil
	}
	return []struct{ name, value string }{
		{"DISPATCH_MERGE_BOT_STAGING_REF_PREFIX", a.RefPrefix},
		{"DISPATCH_MERGE_BOT_STAGING_WORKFLOW", a.Workflow},
		{"DISPATCH_MERGE_BOT_STAGING_VERDICT_JOB", a.VerdictJob},
		{"DISPATCH_MERGE_BOT_STAGING_SINGLE_JOB", a.SingleJob},
		{"DISPATCH_MERGE_BOT_STAGING_EXEMPT_JOB", a.ExemptJob},
		{"DISPATCH_MERGE_BOT_STAGING_RUN_GRACE", a.RunGrace},
		{"DISPATCH_MERGE_BOT_STAGING_STALL_AFTER", a.StallAfter},
		{"DISPATCH_MERGE_BOT_OWN_CI_REPOS", dispatchRepositoryList(a.OwnCIRepos)},
	}
}

func refuseDispatchStagingSettings(args *DispatchArgs) error {
	if a := args.MergeBotStaging; a != nil {
		if a.RefPrefix != "" {
			if err := conflicts.CheckGitHubStagingRefPrefix(a.RefPrefix); err != nil {
				return core.InputErrorf("mergeBotStaging.refPrefix", "mergeBotStaging.refPrefix: %v", err)
			}
		}
		if err := refuseDispatchRepositoryList("mergeBotStaging.ownCIRepos", a.OwnCIRepos, args.MergeWindowRepos); err != nil {
			return err
		}
	}
	for i, prefix := range args.MergeWindowStagingRefPrefixes {
		if err := conflicts.CheckGitHubStagingRefPrefix(prefix); err != nil {
			return core.InputErrorf("mergeWindowStagingRefPrefixes", "mergeWindowStagingRefPrefixes[%d]: %v", i, err)
		}
	}
	return nil
}

func dispatchWorkerStagingRefPrefixes(args *DispatchArgs) []string {
	prefixes := slices.Clone(args.MergeWindowStagingRefPrefixes)
	if a := args.MergeBotStaging; a != nil && a.RefPrefix != "" {
		prefixes = append(prefixes, a.RefPrefix)
	}
	slices.Sort(prefixes)
	return slices.Compact(prefixes)
}

func dispatchMergeWindowPod(image string, stagingPrefixes []string) corev1.PodSpecArgs {
	probe := &corev1.ProbeArgs{HttpGet: &corev1.HTTPGetActionArgs{Path: pulumi.String("/livez"), Port: pulumi.Int(dispatchMergeWindowPort)}}
	podSecurity := restrictedPodSecurity(dispatchMergeWindowUID)
	podSecurity.FsGroup = pulumi.Int(dispatchMergeWindowUID)
	containerSecurity := restrictedContainerSecurity()
	containerSecurity.ReadOnlyRootFilesystem = pulumi.Bool(true)
	var env corev1.EnvVarArrayInput
	if len(stagingPrefixes) > 0 {
		env = corev1.EnvVarArray{valueEnv("MERGE_WINDOW_STAGING_REF_PREFIXES", strings.Join(stagingPrefixes, ","))}
	}
	return corev1.PodSpecArgs{
		AutomountServiceAccountToken: pulumi.Bool(false),
		EnableServiceLinks:           pulumi.Bool(false),
		SecurityContext:              podSecurity,
		Containers: corev1.ContainerArray{corev1.ContainerArgs{
			Name: pulumi.String("merge-window"), Image: pulumi.String(image), Resources: sizedResources("16", "32Gi", "1Gi"),
			Env:           env,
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
