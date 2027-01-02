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

	"github.com/sjawhar/envoy/dispatchsettings"
	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/cipher/policy"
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
		if err := dispatchsettings.CheckRepo(strings.ToLower(repo)); err != nil {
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

// DispatchMergeBotMigrationArgs is where a repository's numbered database migrations are
// (mergeBotMigrations): Dir, the directory of their files relative to the repository root, and
// Number, a Go regular expression whose first match in a file's name is that migration's number.
type DispatchMergeBotMigrationArgs struct {
	Dir    string `pulumi:"dir"`
	Number string `pulumi:"number"`
}

// Annotate names the type gcp:DispatchMergeBotMigration in the schema, for the reason
// NATSUserArgs's gives, and describes its fields.
func (m *DispatchMergeBotMigrationArgs) Annotate(a infer.Annotator) {
	a.SetToken("gcp", "DispatchMergeBotMigration")
	a.Describe(&m.Dir, "The directory of the repository's migration files, a clean path relative to the repository root, such as packages/envoy/internal/dispatch/store/migrations.")
	a.Describe(&m.Number, "A Go regular expression whose first match in a migration file's name is its number, such as ^\\d{14}_. It must not match an empty name.")
}

// refuseDispatchMergeBotMigrations refuses each entry of mergeBotMigrations that Dispatch refuses
// in DISPATCH_MERGE_BOT_MIGRATIONS: a repository mergeWindowRepos does not name, one named twice
// without regard to case, and a directory or pattern that dispatchsettings' rules, which the merge
// window's worker applies too, refuse.
func refuseDispatchMergeBotMigrations(migrations map[string]DispatchMergeBotMigrationArgs, repos []string) error {
	named := map[string]bool{}
	for _, repo := range slices.Sorted(maps.Keys(migrations)) {
		lower := strings.ToLower(repo)
		switch {
		case !slices.ContainsFunc(repos, func(r string) bool { return strings.ToLower(r) == lower }):
			return core.InputErrorf("mergeBotMigrations", "mergeBotMigrations[%q]: %s is not a repository mergeWindowRepos names", repo, repo)
		case named[lower]:
			return core.InputErrorf("mergeBotMigrations", "mergeBotMigrations names %s twice", lower)
		}
		named[lower] = true
		files := migrations[repo]
		if err := dispatchsettings.CheckNumberedDir(files.Dir); err != nil {
			return core.InputErrorf("mergeBotMigrations", "mergeBotMigrations[%q].dir %q %v", repo, files.Dir, err)
		}
		if _, err := dispatchsettings.CompileNumberPattern(files.Number); err != nil {
			return core.InputErrorf("mergeBotMigrations", "mergeBotMigrations[%q].number %q %v", repo, files.Number, err)
		}
	}
	return nil
}

// dispatchMergeBotMigrations is DISPATCH_MERGE_BOT_MIGRATIONS: a JSON object of each lowercased
// repository, in the order of the names, to its {"dir": ..., "number": ...}, with no HTML escape, so a
// pattern's '<', '>' and '&' stay as written.
func dispatchMergeBotMigrations(migrations map[string]DispatchMergeBotMigrationArgs) string {
	type files struct {
		Dir    string `json:"dir"`
		Number string `json:"number"`
	}
	entries := make(map[string]files, len(migrations))
	for repo, m := range migrations {
		entries[strings.ToLower(repo)] = files{Dir: m.Dir, Number: m.Number}
	}
	var value strings.Builder
	encoder := json.NewEncoder(&value)
	encoder.SetEscapeHTML(false)
	// A map of strings to structs of strings always encodes.
	_ = encoder.Encode(entries)
	return strings.TrimSuffix(value.String(), "\n")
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
