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

var (
	alphaOverlays = []string{"/etc/legion-alpha/alpha.yml", "/etc/legion-alpha/alpha-extra.yml"}
	betaOverlays  = []string{"/etc/legion-beta/beta.yml"}
)

func twoExperimentVariants() []runtime.Variant {
	return []runtime.Variant{
		{Experiment: "alpha", Name: "on", ConfigFiles: alphaOverlays},
		{Experiment: "alpha", Name: "off"},
		{Experiment: "beta", Name: "on", ConfigFiles: betaOverlays},
		{Experiment: "beta", Name: "off"},
	}
}

func twoExperimentRuntime(t *testing.T, stateDir string, reversed bool) *fakeServerRuntime {
	t.Helper()
	return newFakeServerRuntimeWith(t, staticCredential, nil, func(o *Options) {
		o.StateDir = stateDir
		o.PiConfigFiles = []string{baselineOperatorOverlay}
		o.RoleConfigFiles = baselineRoleFiles
		o.ExperimentVariants = twoExperimentVariants()
		if reversed {
			o.ExperimentVariants = append(o.ExperimentVariants[2:], o.ExperimentVariants[:2]...)
		}
	})
}

func drawnIntoBoth(t *testing.T, f *fakeServerRuntime, dir string, role claim.Role, reversed bool) runtime.SpawnSpec {
	t.Helper()
	write := func(name, text string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	variants := []runtime.Variant{
		{Experiment: "alpha", Name: "on", ConfigFiles: alphaOverlays},
		{Experiment: "beta", Name: "on", ConfigFiles: betaOverlays},
	}
	instructions := []runtime.VariantInstruction{
		{Experiment: "alpha", Arm: "on", Path: write("alpha-on.md", armInstructions["alpha-on.md"]+"\n")},
		{Experiment: "beta", Arm: "on", Path: write("beta-on.md", armInstructions["beta-on.md"]+"\n")},
	}
	if reversed {
		slices.Reverse(variants)
		slices.Reverse(instructions)
	}
	spec := f.spec(t, role)
	spec.Prompt.DeploymentInstructionsPath = write("deployment.md", "Deployment instructions.\n")
	spec.Variants, spec.Prompt.VariantInstructions = variants, instructions
	return spec
}

var armInstructions = map[string]string{"alpha-on.md": "Alpha instructions.", "beta-on.md": "Beta instructions."}

func panePrompt(t *testing.T, role claim.Role, argv []string) string {
	t.Helper()
	_, word, ok := strings.Cut(argv[len(argv)-1], "--append-system-prompt ")
	if !ok || word == "" {
		t.Fatalf("the %s's pane command names no --append-system-prompt word:\n%s", role, argv[len(argv)-1])
	}
	path := word
	if quoted, ok := strings.CutPrefix(word, "'"); ok {
		path = strings.ReplaceAll(strings.TrimSuffix(quoted, "'"), `'\''`, "'")
	}
	if !filepath.IsAbs(path) {
		t.Fatalf("the %s's --append-system-prompt word %s names no absolute path", role, word)
	}
	text, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("the %s's prompt file: %v", role, err)
	}
	return string(text)
}

func TestATreeInTwoExperimentsNamesEveryArmInTheFilesOrder(t *testing.T) {
	t.Parallel()
	launches := 0
	for _, tc := range []struct {
		name     string
		reversed bool
		overlays []string
		prompt   []string
	}{
		{"the file's order", false, slices.Concat(alphaOverlays, betaOverlays), []string{"alpha-on.md", "beta-on.md"}},
		{"the other order", true, slices.Concat(betaOverlays, alphaOverlays), []string{"beta-on.md", "alpha-on.md"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for _, role := range claim.Roles {
				f := twoExperimentRuntime(t, t.TempDir(), tc.reversed)
				spec := drawnIntoBoth(t, f, dir, role, tc.reversed)
				argv, pairs := newWindow(t, f, spec)
				launches++
				want := "PI_CONFIG_FILES=" + strings.Join(slices.Concat([]string{baselineOperatorOverlay}, baselineRoleFiles[role], tc.overlays, []string{workerOverlayPath(f.stateDir, spec.Claim)}), ":")
				if !slices.Contains(pairs, want) {
					t.Errorf("the %s's pairs = %q, want %q", role, pairs, want)
				}
				prompt := panePrompt(t, role, argv)
				tail := "Deployment instructions."
				for _, name := range tc.prompt {
					tail += "\n\n" + armInstructions[name]
				}
				if !strings.HasSuffix(prompt, tail) {
					t.Errorf("the %s's system prompt =\n%s\nwant it to end\n%s", role, prompt, tail)
				}
			}
		})
	}
	if want := 2 * len(claim.Roles); launches != want {
		t.Fatalf("the table read %d launches, want %d: six roles under each order", launches, want)
	}
}

func TestATreeInAControlVariantLaunchesTheBytesOfATreeInNoExperiment(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	control := twoExperimentRuntime(t, stateDir, false).spec(t, claim.RoleTester)
	control.Variants = []runtime.Variant{{Experiment: "alpha", Name: "off"}, {Experiment: "beta", Name: "off"}}
	none := control
	none.Variants = nil

	withControl, controlPairs := newWindow(t, twoExperimentRuntime(t, stateDir, false), control)
	controlPrompt := panePrompt(t, claim.RoleTester, withControl)
	without, nonePairs := newWindow(t, twoExperimentRuntime(t, stateDir, false), none)
	const arms = "," + runtime.SpendArmsAttribute + "=alpha%3Aoff%2Cbeta%3Aoff"
	named := 0
	unnamed := slices.Clone(withControl)
	for i, word := range unnamed {
		if value, ok := strings.CutPrefix(word, runtime.SpendAttributesVariable+"="); ok && strings.HasSuffix(value, arms) {
			unnamed[i] = strings.TrimSuffix(word, arms)
			named++
		}
	}
	if named != 1 {
		t.Errorf("a control tree's pane names %s %d times in %s, want once:\n%q", arms, named, runtime.SpendAttributesVariable, withControl)
	}
	if !slices.Equal(unnamed, without) {
		t.Errorf("a control tree's pane, its arms aside =\n%q\nwant the one a tree in no experiment gets:\n%q", unnamed, without)
	}
	if nonePrompt := panePrompt(t, claim.RoleTester, without); controlPrompt != nonePrompt {
		t.Errorf("a control tree's system prompt =\n%s\nwant the one a tree in no experiment gets:\n%s", controlPrompt, nonePrompt)
	}
	want := "PI_CONFIG_FILES=" + strings.Join(slices.Concat([]string{baselineOperatorOverlay}, baselineRoleFiles[claim.RoleTester], []string{workerOverlayPath(stateDir, control.Claim)}), ":")
	for _, pairs := range [][]string{controlPairs, nonePairs} {
		if !slices.Contains(pairs, want) {
			t.Errorf("the pane's pairs = %q, want %q", pairs, want)
		}
	}
}

func TestTheControllerCarriesNoVariant(t *testing.T) {
	t.Parallel()
	read := 0
	for _, tc := range []struct {
		name     string
		variants []runtime.Variant
	}{
		{"a deployment declaring two experiments", twoExperimentVariants()},
		{"a deployment whose arms name no file", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeServerRuntimeWith(t, staticCredential, nil, func(o *Options) {
				o.PiConfigFiles = []string{baselineOperatorOverlay}
				o.RoleConfigFiles = baselineRoleFiles
				o.ExperimentVariants = tc.variants
			})
			_, pairs := newWindow(t, f, controllerSpec(t, "omp"))
			read++
			want := "PI_CONFIG_FILES=" + strings.Join(slices.Concat([]string{baselineOperatorOverlay}, baselineRoleFiles[claim.RoleController]), ":")
			if !slices.Contains(pairs, want) {
				t.Errorf("the controller's pairs = %q, want %q: it is in no experiment", pairs, want)
			}
		})
	}
	if read != 2 {
		t.Fatalf("the test read %d controller launches, want 2", read)
	}
}

func TestAControllerCarryingAVariantIsRefused(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		set  func(*runtime.SpawnSpec)
		want string
	}{
		{"an arm", func(s *runtime.SpawnSpec) { s.Variants = twoExperimentVariants()[:1] },
			"spawn legion-omp-controller: the controller runs in no tree, so it is in no experiment"},
		{"a variant's instructions", func(s *runtime.SpawnSpec) {
			s.Prompt.VariantInstructions = []runtime.VariantInstruction{{Experiment: "alpha", Arm: "on", Path: "/state/experiments/alpha/on.md"}}
		}, "spawn legion-omp-controller: the controller is told no variant instructions (got /state/experiments/alpha/on.md)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := twoExperimentRuntime(t, t.TempDir(), false)
			spec := controllerSpec(t, "omp")
			tc.set(&spec)
			if _, err := f.Spawn(context.Background(), spec); err == nil || err.Error() != tc.want {
				t.Fatalf("Spawn = %v, want %q", err, tc.want)
			}
		})
	}
}
