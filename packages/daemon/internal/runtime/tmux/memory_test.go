package tmux

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// memoryRuntime is a fake server runtime over the operator's overlay, the tester's own, and the
// project's memory overlays, all on stateDir, so two launches differ by the spec alone. A nil
// memory list is a daemon whose project names no `memory` block at all.
func memoryRuntime(t *testing.T, stateDir string, memory []string) *fakeServerRuntime {
	t.Helper()
	return newFakeServerRuntimeWith(t, staticCredential, nil, func(o *Options) {
		o.StateDir = stateDir
		o.PiConfigFiles = []string{"/etc/legion-operator/overlay.yml"}
		o.RoleConfigFiles = map[claim.Role][]string{claim.RoleTester: {"/etc/legion-operator/tester.yml"}}
		o.ExperimentVariants = memoryVariants(memory)
	})
}

// memoryVariants are the two arms the `memory` block declares
// (config.Project.ExperimentsDeclared): memory, carrying the block's overlays, and none, carrying
// nothing. A nil list stands for a project that names neither the block nor `experiments.memory`:
// every project declares the memory experiment, and such a project declares it at mode off with
// two arms that name no file, which add nothing to PI_CONFIG_FILES (runtime.VariantOverlays), so
// the runtime is handed nothing it would read.
func memoryVariants(memory []string) []runtime.Variant {
	if memory == nil {
		return nil
	}
	return []runtime.Variant{
		{Experiment: "memory", Name: "memory", ConfigFiles: memory},
		{Experiment: "memory", Name: "none"},
	}
}

// memoryOverlays are the project's `memory.config_files` in every test here.
var memoryOverlays = []string{"/etc/legion-memory/memory.yml", "/etc/legion-memory/recall.yml"}

// memoryDraw is the arm a tree the draw put in the memory group runs in, as a launch carries it
// (runtime.SpawnSpec.Variants). The daemon's copy of the block's instructions is no part of an
// arm's overlays: a launch names it among its prompt's own (runtime.PromptParts.VariantInstructions).
func memoryDraw() []runtime.Variant {
	return []runtime.Variant{{Experiment: "memory", Name: "memory", ConfigFiles: memoryOverlays}}
}

// newWindow is the new-window argv of one launch of spec by f, and the launch's -e pairs.
func newWindow(t *testing.T, f *fakeServerRuntime, spec runtime.SpawnSpec) ([]string, []string) {
	t.Helper()
	if _, err := f.Spawn(context.Background(), spec); err != nil {
		t.Fatalf("Spawn: %v", err)
	}
	for _, argv := range f.argvs {
		if verb(argv) == "new-window" {
			return argv, f.pairs(t)
		}
	}
	t.Fatal("no new-window reached the fake server")
	return nil, nil
}

// A pane whose tree was drawn into the memory group names the project's memory overlays last in
// PI_CONFIG_FILES: the operator's own first, then the role's, then the memory block's, in the
// order the operator wrote them. Its system prompt ends with the memory instructions, after the
// deployment's own.
func TestAMemoryGroupPaneNamesTheMemoryOverlaysLast(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	instructions := filepath.Join(t.TempDir(), "memory-instructions.md")
	if err := os.WriteFile(instructions, []byte("# Memory instructions (omp)\n\nRead the tree's memory.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := memoryRuntime(t, stateDir, memoryOverlays)
	spec := f.spec(t, claim.RoleTester)
	spec.Variants = memoryDraw()
	spec.Prompt.VariantInstructions = []runtime.VariantInstruction{{Experiment: "memory", Arm: "memory", Path: instructions}}

	argv, pairs := newWindow(t, f, spec)
	want := "PI_CONFIG_FILES=/etc/legion-operator/overlay.yml:/etc/legion-operator/tester.yml:" +
		"/etc/legion-memory/memory.yml:/etc/legion-memory/recall.yml"
	if !slices.Contains(pairs, want) {
		t.Errorf("the memory pane's pairs = %q, want %q", pairs, want)
	}
	want = "You are the stand-in.\n\n# Memory instructions (omp)\n\nRead the tree's memory."
	if prompt := panePrompt(t, claim.RoleTester, argv); prompt != want {
		t.Errorf("the memory pane's system prompt =\n%s\nwant\n%s", prompt, want)
	}
	path := filepath.Join(runtime.SecretsDir(stateDir), runtime.ClaimFile(spec.Claim, runtime.SystemPromptFile+runtime.SystemPromptArmsSuffix))
	if !slices.Contains(pairs, runtime.SystemPromptArmsVariable+"="+path) {
		t.Fatal("the pane was not told the location of its arm span manifest")
	}
	manifest, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(manifest), `"experiment":"memory","arm":"memory"`) {
		t.Fatalf("the pane's arm span manifest = %q, want memory:memory", manifest)
	}
}

// A launch for an issue whose tree carries no memory group builds the pane command a deployment
// with no memory block at all builds, byte for byte, and writes it the same system prompt: the
// block reaches only the panes of the trees the draw gave it, so moving a project onto memory
// changes no other pane. Memory before the block and after it are the same pane.
func TestNoMemoryBeforeOrAfterTheBlockBuildsTheSamePane(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	// One spec for both launches, so the two differ by the runtime's memory overlays alone.
	spec := memoryRuntime(t, stateDir, nil).spec(t, claim.RoleTester)

	// Both launches write the one prompt file of the claim, so each is read before the next.
	without, withoutPairs := newWindow(t, memoryRuntime(t, stateDir, nil), spec)
	withoutPrompt := panePrompt(t, claim.RoleTester, without)
	with, withPairs := newWindow(t, memoryRuntime(t, stateDir, memoryOverlays), spec)
	if !slices.Equal(with, without) {
		t.Errorf("a no-memory tree's pane under the block =\n%q\nwant the one a daemon with no block builds:\n%q", with, without)
	}
	if withPrompt := panePrompt(t, claim.RoleTester, with); withPrompt != withoutPrompt {
		t.Errorf("a no-memory tree's system prompt under the block =\n%s\nwant the one a daemon with no block writes:\n%s", withPrompt, withoutPrompt)
	}
	want := "PI_CONFIG_FILES=/etc/legion-operator/overlay.yml:/etc/legion-operator/tester.yml"
	for _, pairs := range [][]string{withoutPairs, withPairs} {
		if !slices.Contains(pairs, want) {
			t.Errorf("a no-memory tree's pairs = %q, want %q", pairs, want)
		}
	}
}

// The controller's pane never names the memory overlays, whatever the project's block says: a
// memory group is a tree's, and the controller runs in none. Its spec carries no memory, and the
// shared validator refuses one that does.
func TestTheControllersPaneNamesNoMemoryOverlay(t *testing.T) {
	t.Parallel()
	f := memoryRuntime(t, t.TempDir(), memoryOverlays)
	_, pairs := newWindow(t, f, controllerSpec(t, "omp"))
	want := "PI_CONFIG_FILES=/etc/legion-operator/overlay.yml"
	if !slices.Contains(pairs, want) {
		t.Errorf("the controller's pairs = %q, want %q", pairs, want)
	}

	refused := controllerSpec(t, "omp")
	refused.Variants = memoryDraw()
	wantErr := "spawn legion-omp-controller: the controller runs in no tree, so it is in no experiment"
	if _, err := memoryRuntime(t, t.TempDir(), memoryOverlays).Spawn(context.Background(), refused); err == nil || err.Error() != wantErr {
		t.Fatalf("Spawn a controller in an experiment = %v, want %q", err, wantErr)
	}
}

// New refuses a memory overlay PI_CONFIG_FILES cannot name, as it refuses the operator's and a
// role's.
func TestNewRefusesAMemoryOverlayPIConfigFilesCannotName(t *testing.T) {
	t.Parallel()
	for _, file := range []string{"memory.yml", "/etc/a:b.yml"} {
		opts := paneEnvOptions(t, nil, nil)
		opts.ExperimentVariants = memoryVariants([]string{file})
		want := `tmux runtime: Oh My Pi overlay "` + file + `" is not an absolute path PI_CONFIG_FILES can name`
		if _, err := New(opts); err == nil || err.Error() != want {
			t.Errorf("New with the memory overlay %q = %v, want %q", file, err, want)
		}
	}
}

// A launch whose memory instructions file is not there is refused before anything touches tmux, as
// a missing role prompt or deployment instructions file is.
func TestAMissingMemoryInstructionsRefusesTheLaunch(t *testing.T) {
	t.Parallel()
	f := memoryRuntime(t, t.TempDir(), memoryOverlays)
	spec := f.spec(t, claim.RoleTester)
	absent := filepath.Join(t.TempDir(), "absent.md")
	spec.Variants = memoryDraw()
	spec.Prompt.VariantInstructions = []runtime.VariantInstruction{{Experiment: "memory", Arm: "memory", Path: absent}}
	if _, err := f.Spawn(context.Background(), spec); err == nil {
		t.Fatal("a launch over a missing memory instructions file was not refused")
	}
	if len(f.argvs) != 0 {
		t.Errorf("a refused launch ran tmux: %q", f.argvs)
	}
}

// PaneVariables tells a caller exactly what a memory-group pane gets, the memory overlays among
// its PI_CONFIG_FILES, so the rigs under packages/pi-legion/scripts run Oh My Pi under the pane's
// own environment.
func TestPaneVariablesCarryTheMemoryOverlays(t *testing.T) {
	t.Parallel()
	in := PaneInputs{
		StateDir: t.TempDir(), PiConfigFiles: []string{"/etc/legion-operator/overlay.yml"},
		RoleConfigFiles: []string{"/etc/legion-operator/tester.yml"}, Variants: memoryDraw(),
	}
	variables, err := PaneVariables(testSpec(), in, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := "PI_CONFIG_FILES=/etc/legion-operator/overlay.yml:/etc/legion-operator/tester.yml:" +
		"/etc/legion-memory/memory.yml:/etc/legion-memory/recall.yml"
	if !slices.Contains(variables, want) {
		t.Errorf("PaneVariables = %q, want %q", variables, want)
	}
}
