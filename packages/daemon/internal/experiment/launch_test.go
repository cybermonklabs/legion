package experiment

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// declaredPair is a tree experiment naming overlays and an issue experiment naming an
// instructions file, each with a control arm that names nothing.
func declaredPair() []config.Experiment {
	return []config.Experiment{
		{Name: "alpha", Unit: config.ExperimentTree, Variants: []config.Variant{
			{Name: "on", Weight: 1, ConfigFiles: []string{"/etc/legion-alpha/alpha.yml"},
				ConfigFilesField: "projects.TEST.experiments.alpha.variants.on.config_files"},
			{Name: "off", Weight: 1},
		}},
		{Name: "beta", Unit: config.ExperimentIssue, Variants: []config.Variant{
			{Name: "on", Weight: 1, InstructionsPath: "/etc/legion-beta/on.md"},
			{Name: "off", Weight: 1},
		}},
	}
}

// The keys a launch reads are the unit keys its declaration draws for: the tree's alone where
// every experiment draws for the tree, the issue's beside it where one draws for the issue, and
// none at all where no arm names a file, which is the declaration a launch can do nothing with.
func TestTheKeysReadAreTheUnitsTheDeclarationDrawsFor(t *testing.T) {
	const tree, issue = "LEGION-1", "LEGION-2"
	for _, tc := range []struct {
		name     string
		declared []config.Experiment
		want     []string
	}{
		{"an empty declared list, which no project the loader reads produces", nil, nil},
		{"a declaration no arm of which names a file",
			config.Project{}.ExperimentsDeclared("projects.TEST"), nil},
		{"a tree experiment naming a file", declaredPair()[:1], []string{tree}},
		{"an issue experiment beside it", declaredPair(), []string{tree, issue}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ForLaunch(tc.declared, "/state").Keys(tree, issue); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("Keys = %q, want %q", got, tc.want)
			}
		})
	}
	// A root's own launch reads its key once, since its issue is its tree.
	if got := ForLaunch(declaredPair(), "/state").Keys(tree, tree); !reflect.DeepEqual(got, []string{tree}) {
		t.Errorf("a root's Keys = %q, want %q alone", got, tree)
	}
}

// The arms are the rows the record holds for each unit, in the order the project's file declares
// the experiments: the tree's row for the tree experiment, the issue's own for the issue
// experiment, each arm carrying the overlays and the key the operator wrote them under, and each
// arm that names an instructions file carrying the daemon's copy of it under the state directory.
func TestTheArmsAreTheRecordedRowsInTheDeclaredOrder(t *testing.T) {
	const tree, issue = "LEGION-1", "LEGION-2"
	recorded := map[string][]record.Assignment{
		tree:  {{Experiment: "alpha", Variant: "on"}},
		issue: {{Experiment: "beta", Variant: "on"}},
	}
	arms := ForLaunch(declaredPair(), "/state").Arms(recorded, tree, issue, claim.RoleImplementer)
	wantVariants := []runtime.Variant{
		{Experiment: "alpha", Name: "on", ConfigFiles: []string{"/etc/legion-alpha/alpha.yml"},
			ConfigFilesField: "projects.TEST.experiments.alpha.variants.on.config_files"},
		{Experiment: "beta", Name: "on"},
	}
	if !reflect.DeepEqual(arms.Variants, wantVariants) {
		t.Errorf("Variants = %+v, want %+v", arms.Variants, wantVariants)
	}
	if want := []runtime.VariantInstruction{{Experiment: "beta", Arm: "on", Path: "/state/experiments/beta/on.md"}}; !reflect.DeepEqual(arms.Instructions, want) {
		t.Errorf("Instructions = %+v, want %+v", arms.Instructions, want)
	}
}

// The `memory` block's arm reads its copy back at the block's own `memory-instructions.md`, the
// path a memory-group role's prompt named before any experiment was declared, while the same arm
// declared under `experiments.memory` reads the key's per-experiment copy like any other arm.
func TestTheMemoryBlocksArmReadsTheBlocksOwnInstructionsCopy(t *testing.T) {
	const tree = "LEGION-1"
	recorded := map[string][]record.Assignment{tree: {{Experiment: "memory", Variant: "memory"}}}
	block := config.Project{Memory: config.Memory{Mode: config.ExperimentRandom,
		ConfigFiles: []string{"/etc/legion-operator/memory.yml"}, InstructionsPath: "/etc/legion-operator/memory.md"}}
	keyed := config.Project{Experiments: []config.Experiment{{Name: "memory", Unit: config.ExperimentTree, Variants: []config.Variant{
		{Name: "memory", Weight: 1, InstructionsPath: "/etc/legion-operator/memory.md"}, {Name: "none", Weight: 1}}}}}
	for _, tc := range []struct {
		name    string
		project config.Project
		want    string
	}{
		{"the block", block, "/state/memory-instructions.md"},
		{"experiments.memory", keyed, "/state/experiments/memory/memory.md"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			arms := ForLaunch(tc.project.ExperimentsDeclared("projects.TEST"), "/state").Arms(recorded, tree, tree, claim.RoleImplementer)
			if want := []runtime.VariantInstruction{{Experiment: "memory", Arm: "memory", Path: tc.want}}; !reflect.DeepEqual(arms.Instructions, want) {
				t.Errorf("Instructions = %+v, want %+v", arms.Instructions, want)
			}
		})
	}
}

// A unit runs in no arm of an experiment it holds no row for, and in none of an arm the
// project's file no longer names: the launch names the files the file still holds.
func TestAnUnrecordedUnitAndAnArmTheFileDroppedRunInNoArm(t *testing.T) {
	const tree, issue = "LEGION-1", "LEGION-2"
	launch := ForLaunch(declaredPair(), "/state")
	for _, tc := range []struct {
		name     string
		recorded map[string][]record.Assignment
	}{
		{"no row at all", nil},
		{"a row at no arm, which a mode-off draw and a hand-over leave",
			map[string][]record.Assignment{tree: {{Experiment: "alpha"}}}},
		{"an arm the file no longer names",
			map[string][]record.Assignment{tree: {{Experiment: "alpha", Variant: "gone"}}}},
		{"the issue's own row against the tree's key",
			map[string][]record.Assignment{tree: {{Experiment: "beta", Variant: "on"}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if arms := launch.Arms(tc.recorded, tree, issue, claim.RoleImplementer); arms.Variants != nil || arms.Instructions != nil {
				t.Errorf("Arms = %+v, want none", arms)
			}
		})
	}
}

// An experiment's `roles` decides which launches load its arms, one experiment at a time: a
// reviewer's launch takes no arm of the tree experiment that names only the implementer, and
// still takes its arm of the issue experiment that names no roles, in the declared order.
func TestARoleAnExperimentLeavesOutTakesNoArmOfThatExperimentAlone(t *testing.T) {
	const tree, issue = "LEGION-1", "LEGION-2"
	recorded := map[string][]record.Assignment{
		tree:  {{Experiment: "alpha", Variant: "on"}},
		issue: {{Experiment: "beta", Variant: "on"}},
	}
	declared := declaredPair()
	declared[0].Roles = []claim.Role{claim.RoleImplementer}
	launch := ForLaunch(declared, "/state")
	alpha := runtime.Variant{Experiment: "alpha", Name: "on", ConfigFiles: []string{"/etc/legion-alpha/alpha.yml"},
		ConfigFilesField: "projects.TEST.experiments.alpha.variants.on.config_files", Roles: []claim.Role{claim.RoleImplementer}}
	beta := runtime.Variant{Experiment: "beta", Name: "on"}
	for _, tc := range []struct {
		role claim.Role
		want []runtime.Variant
	}{
		{claim.RoleImplementer, []runtime.Variant{alpha, beta}},
		{claim.RoleReviewer, []runtime.Variant{beta}},
		{claim.RoleTester, []runtime.Variant{beta}},
	} {
		if arms := launch.Arms(recorded, tree, issue, tc.role); !reflect.DeepEqual(arms.Variants, tc.want) {
			t.Errorf("the %s's Variants = %+v, want %+v", tc.role, arms.Variants, tc.want)
		}
	}
}

func TestOnlyEnrolledLiveTrialLaunchesEmitArmSpans(t *testing.T) {
	const tree, issue = "DEMO-1", "DEMO-2"
	for _, tc := range []struct {
		name, declaration, drawMode, drawUnit string
		carried, wantManifest                 bool
		noInstructionFile                     bool
		refusal                               string
	}{
		{name: "opted-in issue draw", declaration: "mode: hash, live_trial: true", drawMode: "hash", drawUnit: "issue", wantManifest: true},
		{name: "arbitrary hash draw", declaration: "mode: hash", drawMode: "hash", drawUnit: "issue"},
		{name: "opted-in arm without an instruction file", declaration: "mode: hash, live_trial: true", drawMode: "hash", drawUnit: "issue", noInstructionFile: true, wantManifest: true},
		{name: "ordinary hash arm without an instruction file", declaration: "mode: hash", drawMode: "hash", drawUnit: "issue", noInstructionFile: true},
		{name: "explicitly disabled", declaration: "mode: hash, live_trial: false", drawMode: "hash", drawUnit: "issue"},
		{name: "shipment", declaration: "mode: on, on_variant: treatment", drawMode: "on", drawUnit: "issue"},
		{name: "shipment cannot opt in", declaration: "mode: on, on_variant: treatment, live_trial: true", refusal: "live_trial"},
		{name: "older shipment row", declaration: "mode: hash, live_trial: true", drawMode: "on", drawUnit: "issue"},
		{name: "old row without draw mode", declaration: "mode: hash, live_trial: true", drawUnit: "issue"},
		{name: "tree row", declaration: "mode: hash, live_trial: true", drawMode: "hash", drawUnit: "tree"},
		{name: "carried row", declaration: "mode: hash, live_trial: true", drawMode: "hash", drawUnit: "issue", carried: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stateDir := t.TempDir()
			cfgPath := filepath.Join(stateDir, "legion.yaml")
			body := fmt.Sprintf(`project: DEMO
state_dir: %s
postgres_dsn: postgres://legion@127.0.0.1:5432/legion
dispatch_url: http://127.0.0.1:8080
dispatch_token_file: /var/run/legion/DISPATCH_TOKEN
projects:
  DEMO:
    experiments:
      baseline: {mode: on, unit: issue, starts_at: 2026-09-22T12:00:00Z, on_variant: shipped, variants: [{name: shipped, instructions: /etc/baseline.md}]}
      prompt-trial: {%s, unit: issue, starts_at: 2026-09-22T12:00:00Z, variants: [{name: treatment, instructions: /etc/trial.md}, {name: control}]}
gates:
  design: root-issues
github_apps:
  implement: {app_id: "1", private_key: implement-test-key}
  review: {app_id: "2", private_key: review-test-key}
nats_urls: [nats://127.0.0.1:4222]
`, stateDir, tc.declaration)
			if err := os.WriteFile(cfgPath, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg, err := config.Load(cfgPath, func(string) string { return "" })
			if tc.refusal != "" {
				if err == nil || !strings.Contains(err.Error(), tc.refusal) {
					t.Fatalf("Load = %v, want a refusal for %s", err, tc.refusal)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			declared := cfg.Projects["DEMO"].Experiments
			const text = "Trial instructions."
			const baseline = "Shipped instructions."
			for i, fragment := range []string{baseline, text} {
				experiment := declared[i]
				copied := config.VariantInstructionsFile(stateDir, experiment.Name, experiment.Variants[0])
				if err := os.MkdirAll(filepath.Dir(copied), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(copied, []byte(fragment+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			drawnAt := declared[1].StartsAt
			selected, wantPrompt := "treatment", "\n\nWorker.\n\n"+baseline+"\n\n"+text
			if tc.noInstructionFile {
				selected, wantPrompt = "control", "\n\nWorker.\n\n"+baseline
			}
			recorded := map[string][]record.Assignment{issue: {
				{Experiment: "baseline", Variant: "shipped", Mode: "on", Unit: "issue", DrawnAt: &drawnAt},
				{Experiment: "prompt-trial", Variant: selected, Mode: tc.drawMode, Unit: tc.drawUnit, DrawnAt: &drawnAt, Carried: tc.carried},
			}}
			arms := ForLaunch(declared, stateDir).Arms(recorded, tree, issue, claim.RoleImplementer)
			prompt, manifest, err := runtime.ComposeLaunchPrompt(&runtime.SpawnSpec{
				Claim: "legion-demo-demo-2-implementer", Generation: 2, Issue: issue, Backend: runtime.BackendOmp,
				Prompt: runtime.PromptParts{Addressing: "Worker.", VariantInstructions: arms.Instructions},
			})
			if err != nil {
				t.Fatal(err)
			}
			if prompt != wantPrompt {
				t.Fatalf("prompt = %q, want %q", prompt, wantPrompt)
			}
			if !tc.wantManifest {
				if manifest != "" {
					t.Fatalf("launch without an opted-in issue draw emitted a manifest: %s", manifest)
				}
				return
			}
			var envelope struct {
				Spans []struct {
					Experiment, Arm string
					Start, End      int
				}
			}
			if err := json.Unmarshal([]byte(manifest), &envelope); err != nil {
				t.Fatalf("reading enrolled launch's manifest: %v", err)
			}
			spans := envelope.Spans
			if len(spans) != 1 || spans[0].Experiment != "prompt-trial" || spans[0].Arm != selected {
				t.Fatalf("manifest = %s, want exactly one prompt-trial span for %q", manifest, selected)
			}
			span := spans[0]
			if tc.noInstructionFile {
				if span.Start != span.End || span.Start < 0 || span.End > len(prompt) {
					t.Fatalf("manifest = %s, want a zero-length byte span within %q", manifest, prompt)
				}
			} else if span.Start != len("\n\nWorker.\n\n"+baseline+"\n\n") || span.End != len(prompt) {
				t.Fatalf("manifest = %s, want the treatment's byte span in %q", manifest, prompt)
			}
		})
	}
}
