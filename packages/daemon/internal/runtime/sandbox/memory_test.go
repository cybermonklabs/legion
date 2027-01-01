package sandbox

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/cybermonklabs/legion/packages/daemon/internal/bootprobe"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
)

const memoryDir = "/etc/legion-memory"

var memoryOverlays = []string{memoryDir + "/memory.yml", memoryDir + "/recall.yml"}

func memoryMount(dir string) (corev1.Volume, corev1.VolumeMount) {
	volume := corev1.Volume{Name: "operator-memory", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{
		LocalObjectReference: corev1.LocalObjectReference{Name: "legion-memory"},
	}}}
	return volume, corev1.VolumeMount{Name: volume.Name, MountPath: dir, ReadOnly: true}
}

func memoryRuntime(t *testing.T, files []string) *Runtime {
	t.Helper()
	return runtimeWithOptions(t, func(o *Options) {
		volume, mount := memoryMount(memoryDir)
		o.Pod.Volumes = append(o.Pod.Volumes, volume)
		o.Pod.VolumeMounts = append(o.Pod.VolumeMounts, mount)
		o.RoleConfigFiles = roleFiles
		o.ExperimentVariants = memoryVariants(files)
	})
}

func memoryVariants(files []string) []runtime.Variant {
	if files == nil {
		return nil
	}
	return []runtime.Variant{
		{Experiment: "memory", Name: "memory", ConfigFiles: files, ConfigFilesField: "projects.LEGION.memory.config_files", MemoryBlock: true},
		{Experiment: "memory", Name: "none", MemoryBlock: true},
	}
}

func memorySpec(t *testing.T) runtime.SpawnSpec {
	t.Helper()
	spec := workerSpec(t)
	spec.Variants = memoryVariants(memoryOverlays)[:1]
	return spec
}

func TestAMemoryGroupRoleIsToldTheMemoryOverlaysAfterTheOperatorsAndItsOwn(t *testing.T) {
	t.Parallel()
	r := memoryRuntime(t, memoryOverlays)
	own := operatorPod().Env["PI_CONFIG_FILES"] + ":" + strings.Join(roleFiles[claim.RoleTester], ":")
	if got, want := configuredWorkerOverlays(t, envOf(workerOf(t, r, memorySpec(t)))["PI_CONFIG_FILES"], 1), own+":"+strings.Join(memoryOverlays, ":"); got != want {
		t.Errorf("the memory-group tester's PI_CONFIG_FILES = %q, want %q", got, want)
	}
	if got := configuredWorkerOverlays(t, envOf(workerOf(t, r, workerSpec(t)))["PI_CONFIG_FILES"], 1); got != own {
		t.Errorf("a no-memory tester's PI_CONFIG_FILES = %q, want %q", got, own)
	}
}

func TestTheMemoryInstructionsAreTheLastFragmentOfTheSystemPrompt(t *testing.T) {
	t.Parallel()
	r := memoryRuntime(t, memoryOverlays)
	spec := memorySpec(t)
	memory := filepath.Join(t.TempDir(), "memory.md")
	if err := os.WriteFile(memory, []byte("Read the tree's memory.\n\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	spec.Prompt.VariantInstructions = []runtime.VariantInstruction{{Experiment: "memory", Arm: "memory", Path: memory}}
	want := "You are the tester.\n\n" + spec.Prompt.Addressing + "\n\nDeployment instructions.\n\nRead the tree's memory."
	start := launcherCommand(launchOf(t, r, spec), r)
	_, got := systemPromptOf(t, spec.Role, start)
	if got != want {
		t.Errorf("the memory-group role's system prompt =\n%q\nwant\n%q", got, want)
	}
	name := runtime.SystemPromptFile + runtime.SystemPromptArmsSuffix
	if slices.ContainsFunc(start.Env, func(pair string) bool {
		return strings.HasPrefix(pair, runtime.SystemPromptArmsVariable+"=")
	}) {
		t.Error("the legacy memory role was given an arm manifest")
	}
	if _, ok := start.Files[name]; ok {
		t.Error("the legacy memory launch carried an arm manifest")
	}
	spec.Prompt.VariantInstructions = nil
	start = launcherCommand(launchOf(t, r, spec), r)
	if _, got := systemPromptOf(t, spec.Role, start); got != strings.TrimSuffix(want, "\n\nRead the tree's memory.") {
		t.Errorf("a launch told no memory instructions = %q, want the prompt to end at the deployment's own", got)
	}
	if _, ok := start.Files[name]; ok {
		t.Fatal("the launch with no arm text carried a manifest")
	}
}

func TestTheSandboxLaunchBindsTheLiveTrialManifestToItsClaimGeneration(t *testing.T) {
	t.Parallel()
	r := memoryRuntime(t, nil)
	spec := workerSpec(t)
	spec.Generation = 7
	const trialText = "Trial instructions."
	trialFile := filepath.Join(t.TempDir(), "trial.md")
	if err := os.WriteFile(trialFile, []byte(trialText+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	spec.Prompt.VariantInstructions = []runtime.VariantInstruction{
		{Experiment: "trial", Arm: "rewrite", Path: trialFile, LiveTrial: true},
	}
	start := launcherCommand(launchOf(t, r, spec), r)
	path, prompt := systemPromptOf(t, spec.Role, start)
	want := "You are the tester.\n\n" + spec.Prompt.Addressing + "\n\nDeployment instructions."
	if prompt != want {
		t.Errorf("the launch's system prompt = %q, want %q", prompt, want)
	}
	if !slices.Contains(start.Env, runtime.SystemPromptArmsVariable+"="+path+runtime.SystemPromptArmsSuffix) {
		t.Fatal("the launch did not point to the manifest beside its system prompt")
	}
	manifest := start.Files[runtime.SystemPromptFile+runtime.SystemPromptArmsSuffix]
	var envelope struct {
		Claim      claim.Token
		Generation uint64
		Issue      string
		Arms       []struct {
			Experiment, Arm, Text string
		}
	}
	if err := json.Unmarshal([]byte(manifest), &envelope); err != nil {
		t.Fatalf("reading the launch's manifest: %v", err)
	}
	if envelope.Claim != spec.Claim || envelope.Generation != 7 || envelope.Issue != spec.Issue {
		t.Fatalf("manifest = %s, want claim %s, generation 7, issue %s", manifest, spec.Claim, spec.Issue)
	}
	if len(envelope.Arms) != 1 || envelope.Arms[0].Experiment != "trial" || envelope.Arms[0].Arm != "rewrite" ||
		envelope.Arms[0].Text != trialText {
		t.Fatalf("manifest = %s, want only the trial rewrite with text %q", manifest, trialText)
	}
}

func TestAKeptPodBuiltBeforeTheMemoryMountIsToldNoMemoryOverlay(t *testing.T) {
	t.Parallel()
	before := runtimeWithOptions(t, func(o *Options) { o.RoleConfigFiles = roleFiles })
	after := memoryRuntime(t, memoryOverlays)
	own := slices.Concat([]string{operatorPod().Env["PI_CONFIG_FILES"]}, roleFiles[claim.RoleTester])
	var memoryLeftOut []string
	for _, file := range memoryOverlays {
		memoryLeftOut = append(memoryLeftOut, memoryOverlayField+" "+file+": "+addedSinceReason)
	}
	for _, tc := range []struct {
		name       string
		built      *Runtime
		told       []string
		leftOut    []string
		notCarried []string
	}{
		{"a pod built before the memory mount", before, own, memoryLeftOut, []string{"memory/memory"}},
		{"a pod built with it", after, slices.Concat(own, memoryOverlays), nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := memorySpec(t)
			s := &sandbox{Spec: sandboxSpec{PodTemplate: tc.built.podTemplate(launchOf(t, tc.built, spec))}}
			l := launchOf(t, after, spec)
			kept, readable := after.keptBy(s, "", l)
			if !readable {
				t.Fatal("keptBy could not read the pod's template")
			}
			if !slices.Equal(kept.told, tc.told) {
				t.Errorf("the kept pod's role is told %q, want %q", kept.told, tc.told)
			}
			if !slices.Equal(kept.leftOut, tc.leftOut) {
				t.Errorf("the kept launch leaves out %q, want %q", kept.leftOut, tc.leftOut)
			}
			if !slices.Equal(kept.notCarried, tc.notCarried) {
				t.Errorf("the kept launch does not carry %q, want %q", kept.notCarried, tc.notCarried)
			}
			l.kept = &kept
			if got, want := envOf(corev1.Container{Env: after.roleOperatorEnv(l)})["PI_CONFIG_FILES"], strings.Join(tc.told, ":"); got != want {
				t.Errorf("the kept launch's PI_CONFIG_FILES = %q, want %q", got, want)
			}
		})
	}
}

func TestAKeptPodHoldingTheMemoryOverlaysTellsALaunchInNoMemoryGroupNone(t *testing.T) {
	t.Parallel()
	r := memoryRuntime(t, memoryOverlays)
	own := slices.Concat([]string{operatorPod().Env["PI_CONFIG_FILES"]}, roleFiles[claim.RoleTester])
	inGroupLaunch := launchOf(t, r, memorySpec(t))
	s := &sandbox{Spec: sandboxSpec{PodTemplate: r.podTemplate(inGroupLaunch)}}
	inGroup, readable := r.keptBy(s, "", inGroupLaunch)
	if !readable {
		t.Fatal("keptBy could not read the pod's template")
	}
	if want := slices.Concat(own, memoryOverlays); !slices.Equal(inGroup.told, want) {
		t.Fatalf("a memory-group launch over the kept pod is told %q, want %q: the launch below is told none of a pod that holds them", inGroup.told, want)
	}
	l := launchOf(t, r, workerSpec(t))
	kept, readable := r.keptBy(s, "", l)
	if !readable {
		t.Fatal("keptBy could not read the pod's template")
	}
	if !slices.Equal(kept.told, own) || len(kept.leftOut) > 0 || len(kept.notCarried) > 0 {
		t.Errorf("the no-memory launch over a memory pod is told %q, leaves out %q and does not carry %q, want %q told and nothing left out",
			kept.told, kept.leftOut, kept.notCarried, own)
	}
	l.kept = &kept
	if got, want := envOf(corev1.Container{Env: r.roleOperatorEnv(l)})["PI_CONFIG_FILES"], strings.Join(own, ":"); got != want {
		t.Errorf("the no-memory launch over a memory pod reads PI_CONFIG_FILES = %q, want %q", got, want)
	}
}

func TestAMovedMemoryOverlaysMountDriftsEveryIssuePodOfTheDeployment(t *testing.T) {
	t.Parallel()
	at := func(dir string) func(*Options) {
		return func(o *Options) {
			volume, mount := memoryMount(dir)
			o.Pod.Volumes = append(o.Pod.Volumes, volume)
			o.Pod.VolumeMounts = append(o.Pod.VolumeMounts, mount)
			o.ExperimentVariants = memoryVariants([]string{dir + "/memory.yml"})
		}
	}
	before, after := runtimeWithOptions(t, at("/etc/a")), runtimeWithOptions(t, at("/etc/b"))
	worker := workerSpec(t)
	pod := podOf(t, before, worker)
	got, moved := after.movedRoleOverlays(pod, worker.Role)
	if want := "memory.config_files /etc/b/memory.yml"; !moved || got.where != want {
		t.Errorf("%s: moved %v %+v, want a move of %s", worker.Role, moved, got, want)
	}
	if got, moved := before.movedRoleOverlays(pod, worker.Role); moved {
		t.Errorf("%s: the same configuration moved %+v", worker.Role, got)
	}

	controller := controllerSpec(t)
	if got, moved := after.movedRoleOverlays(podOf(t, before, controller), controller.Role); moved {
		t.Errorf("the controller's pod moved %+v, want no move: it is in no tree and names no memory overlay", got)
	}
}

func TestAMovedOverlayOfExperimentsMemoryIsNamedByItsOwnKey(t *testing.T) {
	t.Parallel()
	const field = "projects.LEGION.experiments.memory.variants.memory.config_files"
	at := func(dir string) func(*Options) {
		return func(o *Options) {
			volume, mount := memoryMount(dir)
			o.Pod.Volumes = append(o.Pod.Volumes, volume)
			o.Pod.VolumeMounts = append(o.Pod.VolumeMounts, mount)
			o.ExperimentVariants = []runtime.Variant{
				{Experiment: "memory", Name: "memory", ConfigFiles: []string{dir + "/memory.yml"}, ConfigFilesField: field},
				{Experiment: "memory", Name: "none"},
			}
		}
	}
	before, after := runtimeWithOptions(t, at("/etc/a")), runtimeWithOptions(t, at("/etc/b"))
	worker := workerSpec(t)
	got, moved := after.movedRoleOverlays(podOf(t, before, worker), worker.Role)
	if want := field + " /etc/b/memory.yml"; !moved || got.where != want {
		t.Errorf("%s: moved %v %+v, want a move of %s", worker.Role, moved, got, want)
	}
}

func TestTheImageProbeReadsEveryWorkflowRolesMemoryOverlays(t *testing.T) {
	t.Parallel()
	command := func(r *Runtime) []string {
		return containerNamed(t, r.probeManifest("legion-probe", ImageProbe{Contract: 5, RoleReferences: testRoleReferences}, time.Time{}).Spec.PodTemplate.Spec, probeContainer).Command
	}
	base := command(runtimeWithRoleFiles(t, nil))
	if slices.Contains(base, bootprobe.RoleConfigFilesFlag) {
		t.Fatalf("the probe of a deployment that names no overlay at all is told %q", base)
	}
	roleOnly := slices.Clone(base)
	for _, role := range memoryRuntime(t, nil).launcherRoles() {
		if files := roleFiles[role]; len(files) > 0 {
			roleOnly = append(roleOnly, bootprobe.RoleConfigFilesFlag, bootprobe.RoleConfigFilesValue(string(role), files))
		}
	}
	if got := command(memoryRuntime(t, nil)); !slices.Equal(got, roleOnly) {
		t.Errorf("a project at mode off is probed with %q, want the roles' own overlays alone: %q", got, roleOnly)
	}
	want := slices.Clone(base)
	for _, role := range claim.Roles {
		files := slices.Concat(roleFiles[role], memoryOverlays)
		want = append(want, bootprobe.RoleConfigFilesFlag, bootprobe.RoleConfigFilesValue(string(role), files))
	}
	want = append(want, bootprobe.RoleConfigFilesFlag, bootprobe.RoleConfigFilesValue(string(claim.RoleController), roleFiles[claim.RoleController]))
	if got := command(memoryRuntime(t, memoryOverlays)); !slices.Equal(got, want) {
		t.Errorf("the probe's command = %q, want %q", got, want)
	}
}

func TestNoMemoryBeforeOrAfterTheBlockBuildsTheSamePod(t *testing.T) {
	t.Parallel()
	with, without := memoryRuntime(t, memoryOverlays), memoryRuntime(t, nil)
	spec := workerSpec(t)
	if got, want := podOf(t, with, spec), podOf(t, without, spec); !reflect.DeepEqual(got, want) {
		t.Errorf("a no-memory tree's pod under the block =\n%+v\nwant the one a daemon with no block builds:\n%+v", got, want)
	}
	if got, want := workerOf(t, with, spec), workerOf(t, without, spec); !reflect.DeepEqual(got, want) {
		t.Errorf("a no-memory tree's process under the block =\n%+v\nwant the one a daemon with no block starts:\n%+v", got, want)
	}
}

func TestConfigureRefusesAMemoryOverlayPIConfigFilesCannotName(t *testing.T) {
	t.Parallel()
	for _, file := range []string{"memory.yml", "/etc/a:b.yml"} {
		opts := testOptions()
		opts.ExperimentVariants = memoryVariants([]string{file})
		want := `sandbox runtime: the overlay "` + file + `" of experiment memory variant memory is not an absolute path PI_CONFIG_FILES can name`
		if _, err := configure(opts); err == nil || err.Error() != want {
			t.Errorf("configure with the memory overlay %q = %v, want %q", file, err, want)
		}
	}
}
