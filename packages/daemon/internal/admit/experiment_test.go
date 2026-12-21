package admit

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/experiment"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// planLength is an issue-unit experiment: one the daemon draws for each issue it records, against
// that issue's own key, rather than once for the issue's whole tree. Its mode is `on`, so every
// issue it reaches is given the arm on_variant names and no source is read.
var planLength = config.Experiment{
	Name: "plan-length", Mode: config.ExperimentOn, Unit: config.ExperimentIssue, OnVariant: "short",
	Variants: []config.Variant{{Name: "short", Weight: 1}, {Name: "long", Weight: 1}},
}

// A root is an issue like any other, so the issue-unit experiments the project declares are drawn
// for it where the daemon first records it (putNewRoot), against its own key — not at the opening
// of its tree, which is where the tree-unit experiments are drawn. Both answers stand on the root
// here, each naming the unit its draw covered, because a root is both an issue and the key its
// tree is read by. A root the daemon already holds a record of is never drawn again: the
// observations that follow write what Dispatch says and no answer at all.
func TestARootIsDrawnForTheIssueExperimentsWhenItIsFirstRecorded(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission, source := quietDrawing(t, 1)
	admission.UseExperiments(append(declaring(config.ExperimentOn), planLength))
	source.next = refusingSource(t)
	engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
	const root = "LEGION-1"

	// A root the daemon holds no record of, handed to Legion in todo: admission records it, and
	// that record is where its issue-unit experiments are drawn.
	apply(t, pool, admission, "root-recorded", intake.DispatchIssue{Key: root, ResolvedRepo: "acme/widgets", Seq: 1,
		Type: "issue.updated", Status: "todo", Title: root, Rank: "A", HandedOver: handed}, engine)

	wantIssue := drawnAs("short", string(config.ExperimentOn), &fixedNow)
	if got := answerFor(t, pool, root, planLength.Name); got != wantIssue {
		t.Fatalf("the recorded root was drawn %s for the %s experiment, want %s", got, planLength.Name, wantIssue)
	}
	// Its tree's own experiments were drawn by the same pass, which promoted it: the one answer
	// is keyed by the root as the tree's key, the other by the root as an issue.
	wantTree := drawnAs("memory", string(config.ExperimentOn), &fixedNow)
	if got := memoryOf(t, pool, root); got != wantTree {
		t.Fatalf("the promoted root was drawn %s for the memory experiment, want %s", got, wantTree)
	}

	// A later observation of the recorded root — a rename — records the observation and draws
	// nothing, not even for an experiment declared since.
	before := answers(t, pool, root)
	admission.UseExperiments(append(declaring(config.ExperimentOn), planLength, config.Experiment{
		Name: "review-order", Mode: config.ExperimentOn, Unit: config.ExperimentIssue, OnVariant: "oldest",
		Variants: []config.Variant{{Name: "oldest", Weight: 1}, {Name: "newest", Weight: 1}}}))

	apply(t, pool, admission, "root-renamed", intake.DispatchIssue{Key: root, ResolvedRepo: "acme/widgets", Seq: 2,
		Type: "issue.updated", Status: "in_progress", Title: "a renamed root", Rank: "A", HandedOver: handed}, engine)

	if renamed := issue(t, pool, root); renamed.Title != "a renamed root" {
		t.Fatalf("the observed root is titled %q, want the observation recorded", renamed.Title)
	}
	if after := answers(t, pool, root); !reflect.DeepEqual(after, before) {
		t.Fatalf("after an observation the root holds %v, want %v: an experiment declared after an issue was recorded never reaches it", after, before)
	}
}

func TestHashArmsReachThePromptsOfNewIssuesOnly(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission, source := quietDrawing(t, 3)
	source.next = refusingSource(t)
	cfg := workflow.Config{Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}
	engine := workflow.New(record.NewStore(), cfg, nil, workflowtest.Core)
	deliver := func(key, parent string, seq int64) {
		apply(t, pool, admission, key, intake.DispatchIssue{Key: key, ResolvedRepo: "acme/widgets",
			Seq: seq, Type: "issue.updated", Status: "todo", Title: key, Rank: key,
			Parent: parent, HandedOver: parent == ""}, engine)
	}
	const old, root, child = "LEGION-1", "LEGION-2", "LEGION-4"
	deliver(old, "", 1)

	declared := config.Experiment{Name: "live-v1", Mode: config.ExperimentHash, Unit: config.ExperimentIssue,
		Variants: []config.Variant{
			{Name: "current", Weight: 1, InstructionsPath: "/example/current.md"},
			{Name: "rewrite", Weight: 1, InstructionsPath: "/example/rewrite.md"},
		}}
	cfg.Experiments = []config.Experiment{declared}
	cfg.ExperimentSource = refusingSource(t)
	engine = workflow.New(record.NewStore(), cfg, nil, workflowtest.Core)
	admission.UseExperiments(cfg.Experiments)
	deliver(root, "", 1)
	deliver(child, root, 1)

	state := t.TempDir()
	texts := map[string]string{"current": "Follow the original fixture.", "rewrite": "Follow the revised fixture."}
	for _, arm := range declared.Variants {
		if err := config.WriteVariantInstructions([]byte(texts[arm.Name]), state, testProject, declared.Name, arm); err != nil {
			t.Fatal(err)
		}
	}
	recorded := map[string][]record.Assignment{old: assignments(t, pool, old), root: assignments(t, pool, root), child: assignments(t, pool, child)}
	switchLaunch := experiment.ForLaunch(cfg.Experiments, state)
	for _, tc := range []struct{ key, tree, arm string }{
		{old, old, ""}, {root, root, "current"}, {child, root, "rewrite"},
	} {
		arms := switchLaunch.Arms(recorded, tc.tree, tc.key, claim.RoleArchitect)
		prompt, err := runtime.ComposePrompt(runtime.PromptParts{VariantInstructionsPaths: arms.Instructions})
		if err != nil {
			t.Fatal(err)
		}
		if tc.arm == "" {
			if len(arms.Variants) != 0 || prompt != "" {
				t.Fatalf("%s was observed before activation but now gets arms %+v and prompt %q", tc.key, arms.Variants, prompt)
			}
		} else if len(arms.Variants) != 1 || arms.Variants[0].Name != tc.arm ||
			!strings.HasSuffix(prompt, texts[tc.arm]) || strings.Contains(prompt, texts[otherLiveArm(tc.arm)]) {
			t.Fatalf("%s: arms %+v, prompt %q; want only %s and its prompt", tc.key, arms.Variants, prompt, tc.arm)
		}
	}
}

func otherLiveArm(arm string) string {
	if arm == "current" {
		return "rewrite"
	}
	return "current"
}

// Admission draws each tree and issue it records with its engine's random source, the one source
// the daemon hands in, which the engine draws each child the workflow records with too. Here the
// engine's source draws the second arm of each `random` experiment, and the root the pass admits
// holds those arms. The fault caught is a second source of admission's own: the engine's is then
// read by no draw of a root.
func TestAdmissionDrawsWithItsEnginesSource(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission, source := quietDrawing(t, 1)
	admission.UseExperiments(declaring(config.ExperimentRandom))
	reads := 0
	source.next = func(uint64) (uint64, error) {
		reads++
		return 1, nil
	}
	const root = "LEGION-1"
	seedWaiting(t, pool, root, "A")

	tick(t, pool, admission, "admit")

	if reads != 2 {
		t.Fatalf("the engine's source was read %d times by the pass that opened the root's tree, want 2, one for each `random` experiment", reads)
	}
	if got, want := memoryOf(t, pool, root), drawnAs("none", string(config.ExperimentRandom), &fixedNow); got != want {
		t.Fatalf("the admitted root was drawn %s for the memory experiment, want %s", got, want)
	}
	if got, want := depthOf(t, pool, root), drawnAs("shallow", string(config.ExperimentRandom), &fixedNow); got != want {
		t.Fatalf("the admitted root was drawn %s for the %s experiment, want %s", got, depthExperiment, want)
	}
}

// planningExperiment sets how each issue it draws is done: its arm `a` takes the plan the issue's
// owner gives, and its arm `b` runs the project's default steps. At mode on it gives every issue
// `b`.
func planningExperiment(mode config.ExperimentMode) config.Experiment {
	return config.Experiment{Name: "planning", Mode: mode, Unit: config.ExperimentIssue, OnVariant: "b",
		Variants: []config.Variant{
			{Name: "a", Weight: 1, Plan: config.PlanGroupOwner},
			{Name: "b", Weight: 1, Plan: config.PlanGroupDefault},
		}}
}

// The draw of an experiment that sets how an issue is done records, beside the arm, the plan of
// that arm, so the issue keeps that word for its life: a root recorded at mode on is drawn `b`
// and holds the plan `default`. At mode off the root is drawn into no arm and holds no plan. The
// fault caught is a draw that drops the plan of its arm.
func TestADrawRecordsThePlanOfItsArm(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		mode          config.ExperimentMode
		variant, plan string
	}{
		{mode: config.ExperimentOn, variant: "b", plan: "default"},
		{mode: config.ExperimentOff, variant: "", plan: ""},
	} {
		t.Run(string(tc.mode), func(t *testing.T) {
			pool := migratedPool(t)
			admission, source := quietDrawing(t, 1)
			admission.UseExperiments(append(declaring(""), planningExperiment(tc.mode)))
			source.next = refusingSource(t)
			engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories,
				Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
			const root = "LEGION-1"
			apply(t, pool, admission, "root-recorded", intake.DispatchIssue{Key: root, ResolvedRepo: "acme/widgets", Seq: 1,
				Type: "issue.updated", Status: "todo", Title: root, Rank: "A", HandedOver: handed}, engine)

			var drawn *record.Assignment
			for _, row := range assignments(t, pool, root) {
				if row.Experiment == "planning" {
					drawn = &row
				}
			}
			if drawn == nil {
				t.Fatalf("the recorded root holds %v, want a row of planning", answers(t, pool, root))
			}
			if drawn.Unit != "issue" || drawn.Variant != tc.variant || drawn.Mode != string(tc.mode) || drawn.Plan != tc.plan {
				t.Fatalf("the root's planning row = %+v, want unit issue, variant %q, mode %s and plan %q", *drawn, tc.variant, tc.mode, tc.plan)
			}
		})
	}
}
