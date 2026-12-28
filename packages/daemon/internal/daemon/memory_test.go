package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/capabilities"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/execfile"
	"github.com/cybermonklabs/legion/packages/daemon/internal/experiment"
	"github.com/cybermonklabs/legion/packages/daemon/internal/prompts"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/sandbox"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/shellprefix"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

var memoryFiles = []string{"/etc/legion-memory/memory.yml", "/etc/legion-memory/recall.yml"}

func memoryConfig(memory config.Memory) config.Config {
	return config.Config{
		Project:  "test",
		Runtime:  config.Runtime{Name: "tmux"},
		Projects: map[string]config.Project{"test": config.Project{Memory: memory}},
	}
}

func memoryBlock(mode config.ExperimentMode) config.Memory {
	return config.Memory{Mode: mode, ConfigFiles: memoryFiles, InstructionsPath: "/etc/legion-memory/instructions.md"}
}

var memoryVariants = []runtime.Variant{
	{Experiment: "memory", Name: "memory", ConfigFiles: memoryFiles, ConfigFilesField: memoryField, MemoryBlock: true},
	{Experiment: "memory", Name: "none", MemoryBlock: true},
}

const memoryField = "projects.test.memory.config_files"

var fileless = []runtime.Variant{
	{Experiment: "memory", Name: "memory", ConfigFilesField: memoryField, MemoryBlock: true},
	{Experiment: "memory", Name: "none", MemoryBlock: true},
}

func TestAProjectThatNamesOverlaysHandsThemToTheTmuxRuntimeAtEveryMode(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		memory config.Memory
		want   []runtime.Variant
	}{
		{"on", memoryBlock(config.ExperimentOn), memoryVariants},
		{"random", memoryBlock(config.ExperimentRandom), memoryVariants},
		{"off", memoryBlock(config.ExperimentOff), memoryVariants},
		{"no mode", memoryBlock(""), memoryVariants},
		{"no block", config.Memory{}, fileless},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := tmuxOptions(memoryConfig(tc.memory), "test", nil, "", "", tmuxReads{}, quietLogger(), "/test/legion").ExperimentVariants
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("tmux ExperimentVariants = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestAProjectThatNamesOverlaysHandsThemToTheSandboxRuntimeAtEveryMode(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		memory config.Memory
		want   []runtime.Variant
	}{
		{"on", memoryBlock(config.ExperimentOn), memoryVariants},
		{"random", memoryBlock(config.ExperimentRandom), memoryVariants},
		{"off", memoryBlock(config.ExperimentOff), memoryVariants},
		{"no mode", memoryBlock(""), memoryVariants},
		{"no block", config.Memory{}, fileless},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := kubernetesConfig(t, "https://127.0.0.1:1")
			cfg.Projects = map[string]config.Project{cfg.Project: config.Project{Memory: tc.memory}}
			opts, err := sandboxOptions(cfg, *cfg.Runtime.Kubernetes, cfg.Project, sandbox.DispatchCredential{}, lookup(nil), quietLogger())
			if err != nil {
				t.Fatalf("sandboxOptions: %v", err)
			}
			want := underProject(tc.want, cfg.Project)
			if !reflect.DeepEqual(opts.ExperimentVariants, want) {
				t.Errorf("sandbox ExperimentVariants = %v, want %v", opts.ExperimentVariants, want)
			}
		})
	}
}

func underProject(variants []runtime.Variant, project string) []runtime.Variant {
	under := make([]runtime.Variant, len(variants))
	for i, variant := range variants {
		if variant.ConfigFilesField == memoryField {
			variant.ConfigFilesField = "projects." + project + ".memory.config_files"
		}
		under[i] = variant
	}
	return under
}

func memorySpecs(t *testing.T, instructions string) specs {
	t.Helper()
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatalf("compose the shipped prompts: %v", err)
	}
	return specs{
		stateDir: t.TempDir(), project: "test", prompts: composer, appOwners: noAppOwners,
		instructions: "/state/deployment-instructions.md",
		variants: func(_ context.Context, tree, _ string, _ claim.Role) (experiment.Arms, error) {
			if tree != "LEGION-1" {
				return experiment.Arms{}, nil
			}
			arms := experiment.Arms{Variants: []runtime.Variant{{Experiment: "memory", Name: "memory", ConfigFiles: memoryFiles}}}
			if instructions != "" {
				arms.Instructions = []runtime.VariantInstruction{{Experiment: "memory", Arm: "memory", Path: instructions}}
			}
			return arms, nil
		},
	}
}

func memorySpawn(t *testing.T, s specs, tree, issue string, role claim.Role) runtime.SpawnSpec {
	t.Helper()
	token, err := claim.NewToken("test", issue, role)
	if err != nil {
		t.Fatal(err)
	}
	spec, err := s.SpawnSpec(context.Background(), supervise.Claim{Token: token, Project: "test", Issue: issue, Tree: tree, Role: role})
	if err != nil {
		t.Fatalf("SpawnSpec %s: %v", token, err)
	}
	return spec
}

func inMemory(spec runtime.SpawnSpec, instructions string) bool {
	want := []runtime.Variant{{Experiment: "memory", Name: "memory", ConfigFiles: memoryFiles}}
	var paths []runtime.VariantInstruction
	if instructions != "" {
		paths = []runtime.VariantInstruction{{Experiment: "memory", Arm: "memory", Path: instructions}}
	}
	return reflect.DeepEqual(spec.Variants, want) && reflect.DeepEqual(spec.Prompt.VariantInstructions, paths)
}

func TestMemoryReachesOnlyTheRolesOfAMemoryTree(t *testing.T) {
	t.Parallel()
	const instructions = "/state/memory-instructions.md"
	s := memorySpecs(t, instructions)
	for _, role := range []claim.Role{claim.RoleArchitect, claim.RolePlanner, claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer, claim.RoleMerger} {
		spec := memorySpawn(t, s, "LEGION-1", "LEGION-2", role)
		if !inMemory(spec, instructions) {
			t.Errorf("the %s of a memory tree: variants = %+v, instructions = %+v; want the memory arm and %q",
				role, spec.Variants, spec.Prompt.VariantInstructions, instructions)
		}
		if spec.Prompt.DeploymentInstructionsPath != s.instructions {
			t.Errorf("the %s of a memory tree: deployment instructions = %q, want %q", role, spec.Prompt.DeploymentInstructionsPath, s.instructions)
		}
	}
	noMemory := memorySpawn(t, s, "LEGION-7", "LEGION-8", claim.RoleTester)
	if len(noMemory.Variants) != 0 || len(noMemory.Prompt.VariantInstructions) != 0 {
		t.Errorf("a tree with no group: variants = %+v, instructions = %+v; want neither", noMemory.Variants, noMemory.Prompt.VariantInstructions)
	}

	controller, err := s.SpawnSpec(context.Background(), supervise.Claim{Token: claim.ControllerToken("test"), Project: "test", Role: claim.RoleController})
	if err != nil {
		t.Fatalf("the controller's SpawnSpec: %v", err)
	}
	if len(controller.Variants) != 0 || len(controller.Prompt.VariantInstructions) != 0 {
		t.Errorf("the controller: variants = %+v, instructions = %+v; want neither", controller.Variants, controller.Prompt.VariantInstructions)
	}
}

func TestAMemoryTreeKeepsItsFilesAfterTheProjectMovesToModeOff(t *testing.T) {
	t.Parallel()
	const instructions = "/state/memory-instructions.md"
	off := memorySpecs(t, instructions)
	drawn := memorySpawn(t, off, "LEGION-1", "LEGION-1", claim.RoleTester)
	if !inMemory(drawn, instructions) {
		t.Errorf("a recorded memory tree at mode off: variants = %+v, instructions = %+v; want the memory arm and %q",
			drawn.Variants, drawn.Prompt.VariantInstructions, instructions)
	}
	undrawn := memorySpawn(t, off, "LEGION-2", "LEGION-2", claim.RoleTester)
	if len(undrawn.Variants) != 0 || len(undrawn.Prompt.VariantInstructions) != 0 {
		t.Errorf("a tree with no draw at mode off: variants = %+v, instructions = %+v; want neither",
			undrawn.Variants, undrawn.Prompt.VariantInstructions)
	}
}

func TestMemoryWithoutInstructionsAppendsNothingAndAFailedReadRefuses(t *testing.T) {
	t.Parallel()
	on := memorySpecs(t, "")
	spec := memorySpawn(t, on, "LEGION-1", "LEGION-2", claim.RoleTester)
	if !inMemory(spec, "") {
		t.Errorf("an arm with no instructions: variants = %+v, instructions = %+v; want the memory arm and none",
			spec.Variants, spec.Prompt.VariantInstructions)
	}

	refused := memorySpecs(t, "/state/memory-instructions.md")
	refused.variants = func(context.Context, string, string, claim.Role) (experiment.Arms, error) {
		return experiment.Arms{}, errors.New("the store is down")
	}
	token, err := claim.NewToken("test", "LEGION-2", claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	_, err = refused.SpawnSpec(context.Background(), supervise.Claim{Token: token, Project: "test", Issue: "LEGION-2", Tree: "LEGION-1", Role: claim.RoleTester})
	want := "the experiment variants of legion-test-legion-2-tester: the store is down"
	if err == nil || err.Error() != want {
		t.Fatalf("SpawnSpec over an unreadable record = %v, want %q", err, want)
	}
}

func TestMemoryOverlaysNoPaneCouldReadRefuseTheBoot(t *testing.T) {
	t.Parallel()
	want := "projects.test.memory.config_files names /etc/legion-memory/absent.yml, which a memory-group role's Oh My Pi could not read: "
	for _, mode := range []config.ExperimentMode{config.ExperimentOn, config.ExperimentRandom, config.ExperimentOff, ""} {
		cfg := memoryConfig(config.Memory{Mode: mode, ConfigFiles: []string{"/etc/legion-memory/absent.yml"}})
		err := checkRoleConfigFiles(cfg)
		if err == nil || len(err.Error()) < len(want) || err.Error()[:len(want)] != want {
			t.Fatalf("checkRoleConfigFiles at mode %q = %v, want it to start %q", mode, err, want)
		}
	}

	none := memoryConfig(config.Memory{Mode: config.ExperimentOff})
	if err := checkRoleConfigFiles(none); err != nil {
		t.Errorf("checkRoleConfigFiles over a block that names no overlay = %v, want nil", err)
	}
}

func TestTheTmuxBootGateReadsAMemoryRolesWholeValue(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	omp := filepath.Join(dir, "omp")
	script := "#!/bin/sh\ncase \"$PI_CONFIG_FILES\" in *controller.yml*memory.yml*)\n" +
		"  echo \"error: Failed to parse config overlay $PI_CONFIG_FILES: SyntaxError\" >&2; exit 1;; esac\n" +
		"echo '{\"value\": false}'\n"
	if err := execfile.Write(omp, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	controller, memory := filepath.Join(dir, "controller.yml"), filepath.Join(dir, "memory.yml")
	for _, file := range []string{controller, memory} {
		if err := os.WriteFile(file, []byte("{}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	image := capabilities.Image{Launch: shellprefix.Word(omp), Env: []string{"PATH=" + os.Getenv("PATH")}, WorkDir: dir}
	cfg := config.Config{
		Project:         "test",
		Runtime:         config.Runtime{Name: "tmux"},
		RoleConfigFiles: map[claim.Role][]string{claim.RoleController: {controller}},
		Projects: map[string]config.Project{"test": config.Project{
			Memory: config.Memory{Mode: config.ExperimentOn, ConfigFiles: []string{memory}},
		}},
	}
	if err := checkPaneRoleOverlays(context.Background(), cfg, image, quietLogger()); err != nil {
		t.Fatalf("checkPaneRoleOverlays = %v, want nil: the controller is in no memory group, so it is never given both", err)
	}

	cfg.RoleConfigFiles = map[claim.Role][]string{claim.RoleTester: {controller}}
	err := checkPaneRoleOverlays(context.Background(), cfg, image, quietLogger())
	want := "boot gate: role_config_files.tester with projects.test.memory.config_files: the tester's Oh My Pi would not start: "
	if err == nil || !strings.HasPrefix(err.Error(), want) {
		t.Fatalf("checkPaneRoleOverlays = %v, want it to start %q", err, want)
	}

	cfg.Projects["test"] = config.Project{Memory: config.Memory{Mode: config.ExperimentOff, ConfigFiles: []string{memory}}}
	if err := checkPaneRoleOverlays(context.Background(), cfg, image, quietLogger()); err == nil || !strings.HasPrefix(err.Error(), want) {
		t.Fatalf("checkPaneRoleOverlays at mode off = %v, want it to start %q", err, want)
	}

	cfg.Projects["test"] = config.Project{}
	if err := checkPaneRoleOverlays(context.Background(), cfg, image, quietLogger()); err != nil {
		t.Fatalf("checkPaneRoleOverlays over a block that names no overlay = %v, want nil", err)
	}
}
