package admit

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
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

func TestHashCohortTransitionPreservesRecordedLaunchPrompts(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission, _ := quietDrawing(t, 8)
	cfg := workflow.Config{Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow },
		ExperimentSource: refusingSource(t)}
	engine := workflow.New(record.NewStore(), cfg, nil, workflowtest.Core)
	const historical, before, root, child, unknown, malformed = "LEGION-1", "LEGION-3", "LEGION-2", "LEGION-4", "LEGION-5", "LEGION-6"
	const newIssue, postHoldback = "LEGION-7", "LEGION-8"
	const cutoff = "2026-09-22T12:00:00Z"
	startsAt := time.Date(2026, 9, 22, 12, 0, 0, 0, time.UTC)
	deliver := func(key, parent, createdField string, seq int, status string) {
		t.Helper()
		labels := `["legion"]`
		if parent != "" {
			createdField += fmt.Sprintf(`,"parent":%q`, parent)
			labels = `[]`
		}
		wire := fmt.Sprintf(`{"id":1,"seq":%d,"issue_key":%q,"type":"issue.updated","notify":true,
			"actor":{"kind":"person","id":"operator"},"created_at":"2026-09-23T00:00:00Z",
			"payload":{"key":%q,"status":%q,"title":%q,"rank":%q,"labels":%s,"resolved_repo":"acme/widgets",
			"updated_at":"2026-09-23T00:00:00Z"%s}}`, seq, key, key, status, key, key, labels, createdField)
		fact, _, err := intake.DecodeDispatchEvent(testProject, key, []byte(wire))
		if err != nil {
			t.Fatal(err)
		}
		apply(t, pool, admission, fmt.Sprintf("%s-%d", key, seq), fact.(intake.DispatchIssue), engine)
	}
	deliver(historical, "", `,"created_at":"`+cutoff+`"`, 1, "todo")

	declared := config.Experiment{Name: "live-v1", Mode: config.ExperimentHash, Unit: config.ExperimentIssue, StartsAt: startsAt,
		Variants: []config.Variant{
			{Name: "current", Weight: 1, InstructionsPath: "/example/current.md"},
			{Name: "rewrite", Weight: 1, InstructionsPath: "/example/rewrite.md"},
		}}
	cfg.Experiments = []config.Experiment{declared, planLength}
	engine = workflow.New(record.NewStore(), cfg, nil, workflowtest.Core)
	admission.UseExperiments(cfg.Experiments)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/issues":
			fmt.Fprint(w, `[{"key":"LEGION-2","title":"boundary root","status":"todo","labels":["legion"],
				"rank":"A","resolved_repo":"acme/widgets","last_seq":1,"created_at":"`+cutoff+`"}]`)
		case "/api/v2/issues/" + before:
			fmt.Fprint(w, `{"key":"LEGION-3","title":"old root","status":"todo","labels":["legion"],
				"rank":"B","resolved_repo":"acme/widgets","last_seq":1,"created_at":"2026-09-22T11:59:59.999Z",
				"updated_at":"2026-09-23T00:00:00Z"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(upstream.Close)
	client := dispatch.New(upstream.URL, api.DaemonAPIVersion(), upstream.Client().Transport)
	ctx := context.Background()
	listed, err := client.ListIssues(ctx, testProject, nil)
	if err != nil {
		t.Fatal(err)
	}
	reconcileWithPosition(t, pool, admission, listed, 1, 1, true)
	row, err := client.IssueRow(ctx, before)
	if err != nil {
		t.Fatal(err)
	}
	observed := intake.ObservedIssue(row)
	if !observed.CreatedAt.Equal(startsAt.Add(-time.Millisecond)) {
		t.Fatalf("observed creation time = %s; want the older Dispatch row date", observed.CreatedAt)
	}
	apply(t, pool, admission, "detail-before", observed, engine)
	deliver(child, root, `,"created_at":"2026-09-22T12:00:00.001Z"`, 1, "todo")
	deliver(unknown, "", "", 1, "todo")
	deliver(unknown, "", `,"created_at":"`+cutoff+`"`, 2, "in_progress")
	deliver(malformed, "", `,"created_at":"not a timestamp"`, 1, "todo")
	deliver(historical, "", `,"created_at":"`+cutoff+`"`, 2, "in_progress")

	originalRows := map[string][]record.Assignment{
		root:  assignments(t, pool, root),
		child: assignments(t, pool, child),
	}
	primary := declared
	primary.EndsAt = startsAt.Add(time.Hour)
	holdback := config.Experiment{Name: "holdback-v1", Mode: config.ExperimentHash, Unit: config.ExperimentIssue, StartsAt: primary.EndsAt, EndsAt: startsAt.Add(2 * time.Hour),
		Variants: []config.Variant{
			{Name: "holdback", Weight: 10000, InstructionsPath: "/example/holdback.md"},
			{Name: "shipped", Weight: 1, InstructionsPath: "/example/shipped.md"},
		}}
	shipment := config.Experiment{Name: "shipment-v1", Mode: config.ExperimentOn, Unit: config.ExperimentIssue, StartsAt: holdback.EndsAt,
		OnVariant: "shipped", Variants: []config.Variant{{Name: "shipped", Weight: 1, InstructionsPath: "/example/shipped.md"}}}
	state := t.TempDir()
	texts := map[string]string{
		"current": "fixture current", "rewrite": "fixture rewrite",
		"holdback": "fixture holdback", "shipped": "fixture shipped",
	}
	for _, declaration := range []config.Experiment{primary, holdback, shipment} {
		for _, arm := range declaration.Variants {
			if err := config.WriteVariantInstructions([]byte(texts[arm.Name]), state, testProject, declaration.Name, arm); err != nil {
				t.Fatal(err)
			}
		}
	}

	cfg.Experiments = []config.Experiment{primary, holdback, shipment, planLength}
	engine = workflow.New(record.NewStore(), cfg, nil, workflowtest.Core)
	admission.UseExperiments(cfg.Experiments)
	deliver(root, "", `,"created_at":"`+cutoff+`"`, 2, "in_progress")
	deliver(child, root, `,"created_at":"2026-09-22T12:00:00.001Z"`, 2, "todo")
	deliver(newIssue, "", `,"created_at":"2026-09-22T13:00:00Z"`, 1, "todo")
	deliver(postHoldback, "", `,"created_at":"2026-09-22T14:00:00Z"`, 1, "todo")
	switchLaunch := experiment.ForLaunch([]config.Experiment{primary, holdback, shipment}, state)
	base := runtime.PromptParts{Addressing: "fixture baseline"}
	baseline, err := runtime.ComposePrompt(base)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ key, tree, experiment, arm, mode string }{
		{historical, historical, "", "", ""}, {before, before, "", "", ""}, {root, root, primary.Name, "current", "hash"},
		{child, root, primary.Name, "rewrite", "hash"}, {unknown, unknown, "", "", ""}, {malformed, malformed, "", "", ""},
		{newIssue, newIssue, holdback.Name, "holdback", "hash"}, {postHoldback, postHoldback, shipment.Name, "shipped", "on"},
	} {
		rows := assignments(t, pool, tc.key)
		if original, ok := originalRows[tc.key]; ok && !reflect.DeepEqual(rows, original) {
			t.Fatalf("%s: assignments changed from %+v to %+v", tc.key, original, rows)
		}
		if tc.key != historical && answerFor(t, pool, tc.key, planLength.Name) != drawnAs("short", "on", &fixedNow) {
			t.Fatalf("%s did not record the independent issue experiment", tc.key)
		}
		var trialRows []record.Assignment
		for _, row := range rows {
			if row.Experiment != planLength.Name {
				trialRows = append(trialRows, row)
			}
		}
		arms := switchLaunch.Arms(map[string][]record.Assignment{tc.key: rows}, tc.tree, tc.key, claim.RoleArchitect)
		parts := base
		parts.VariantInstructions = arms.Instructions
		prompt, err := runtime.ComposePrompt(parts)
		if err != nil {
			t.Fatal(err)
		}
		if tc.arm == "" {
			if len(trialRows) != 0 || len(arms.Variants) != 0 || prompt != baseline {
				t.Fatalf("%s: assignments %+v, arms %+v, prompt %q; want the normal launch with no trial assignment", tc.key, trialRows, arms.Variants, prompt)
			}
			continue
		}
		wantPrompt := baseline + "\n\n# " + tc.experiment + "/" + tc.arm + " instructions (" + testProject + ")\n\n" + texts[tc.arm]
		if len(trialRows) != 1 || trialRows[0].Experiment != tc.experiment || trialRows[0].Variant != tc.arm || trialRows[0].Mode != tc.mode ||
			len(arms.Variants) != 1 || arms.Variants[0].Experiment != tc.experiment || arms.Variants[0].Name != tc.arm ||
			prompt != wantPrompt {
			t.Fatalf("%s: assignments %+v, arms %+v, prompt %q; want only %s/%s added to the normal launch", tc.key, trialRows, arms.Variants, prompt, tc.experiment, tc.arm)
		}
	}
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
