package gcp

import (
	"encoding/json"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pulumi/pulumi-go-provider/infer"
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

func dispatchRepositoryList(names []string) string {
	return strings.Join(slices.Sorted(slices.Values(names)), ",")
}

// DispatchMergeBotStagingArgs selects a deployment's staging and historical group runs.
type DispatchMergeBotStagingArgs struct {
	Workflow          string   `pulumi:"workflow,optional"`
	VerdictJob        string   `pulumi:"verdictJob,optional"`
	SingleJob         string   `pulumi:"singleJob,optional"`
	SkippedJobs       []string `pulumi:"skippedJobs,optional"`
	ExemptJob         string   `pulumi:"exemptJob,optional"`
	FailedTargetsStep string   `pulumi:"failedTargetsStep,optional"`
	BuildStep         string   `pulumi:"buildStep,optional"`
	MemoryCheckStep   string   `pulumi:"memoryCheckStep,optional"`
	SetupSteps        []string `pulumi:"setupSteps,optional"`
	SingleSetupSteps  []string `pulumi:"singleSetupSteps,optional"`
}

// Annotate names the input object in the component schema.
func (a *DispatchMergeBotStagingArgs) Annotate(an infer.Annotator) {
	an.SetToken("gcp", "DispatchMergeBotStaging")
}

// DispatchMergeBotOwnCIArgs selects a deployment's own pull request runs.
type DispatchMergeBotOwnCIArgs struct {
	Workflow  string `pulumi:"workflow"`
	Job       string `pulumi:"job"`
	BuildStep string `pulumi:"buildStep"`
}

// Annotate names the input object in the component schema.
func (a *DispatchMergeBotOwnCIArgs) Annotate(an infer.Annotator) {
	an.SetToken("gcp", "DispatchMergeBotOwnCI")
}

type mergeBotActionSetting struct{ input, name, value string }

func dispatchMergeBotActions(args *DispatchArgs) []mergeBotActionSetting {
	var settings []mergeBotActionSetting
	if a := args.MergeBotStaging; a != nil {
		settings = append(settings,
			mergeBotActionSetting{"mergeBotStaging.workflow", "ENVOY_MERGE_BOT_STAGING_WORKFLOW", a.Workflow},
			mergeBotActionSetting{"mergeBotStaging.verdictJob", "ENVOY_MERGE_BOT_STAGING_VERDICT_JOB", a.VerdictJob},
			mergeBotActionSetting{"mergeBotStaging.singleJob", "ENVOY_MERGE_BOT_STAGING_SINGLE_JOB", a.SingleJob},
			mergeBotActionSetting{"mergeBotStaging.skippedJobs", "ENVOY_MERGE_BOT_STAGING_SKIPPED_JOBS", actionJobsJSON(a.SkippedJobs)},
			mergeBotActionSetting{"mergeBotStaging.exemptJob", "ENVOY_MERGE_BOT_STAGING_EXEMPT_JOB", a.ExemptJob},
			mergeBotActionSetting{"mergeBotStaging.failedTargetsStep", "ENVOY_MERGE_BOT_STAGING_FAILED_TARGETS_STEP", a.FailedTargetsStep},
			mergeBotActionSetting{"mergeBotStaging.buildStep", "ENVOY_MERGE_BOT_STAGING_BUILD_STEP", a.BuildStep},
			mergeBotActionSetting{"mergeBotStaging.memoryCheckStep", "ENVOY_MERGE_BOT_STAGING_MEMORY_CHECK_STEP", a.MemoryCheckStep},
			mergeBotActionSetting{"mergeBotStaging.setupSteps", "ENVOY_MERGE_BOT_STAGING_SETUP_STEPS", actionStepsJSON(a.SetupSteps)},
			mergeBotActionSetting{"mergeBotStaging.singleSetupSteps", "ENVOY_MERGE_BOT_STAGING_SINGLE_SETUP_STEPS", actionStepsJSON(a.SingleSetupSteps)},
		)
	}
	if a := args.MergeBotOwnCI; a != nil {
		settings = append(settings,
			mergeBotActionSetting{"mergeBotOwnCI.workflow", "ENVOY_MERGE_BOT_OWN_CI_WORKFLOW", a.Workflow},
			mergeBotActionSetting{"mergeBotOwnCI.job", "ENVOY_MERGE_BOT_OWN_CI_JOB", a.Job},
			mergeBotActionSetting{"mergeBotOwnCI.buildStep", "ENVOY_MERGE_BOT_OWN_CI_BUILD_STEP", a.BuildStep},
		)
	}
	return settings
}

// actionJobsJSON keeps an empty list apart from an absent one: Dispatch refuses to start without the setting.
func actionJobsJSON(jobs []string) string {
	if jobs == nil {
		return ""
	}
	data, _ := json.Marshal(jobs)
	return string(data)
}

func actionStepsJSON(steps []string) string {
	if len(steps) == 0 {
		return ""
	}
	data, _ := json.Marshal(steps)
	return string(data)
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
