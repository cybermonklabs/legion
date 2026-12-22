package admit

import (
	"context"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// drawnAs is one experiment's answer for a unit, as one line, so two answers are compared whole and
// a failure names what each holds: the arm drawn, the mode it was drawn under and the instant. The
// arms these tests draw name no `plan`, so no answer they compare holds a group. An answer with no
// instant reads the same whatever the other two say, which is what a hand-over settles a unit at
// for an experiment the tree it left never answered.
func drawnAs(variant, mode string, at *time.Time) string {
	when := "no draw"
	if at != nil {
		when = at.UTC().Format(time.RFC3339Nano)
	}
	return fmt.Sprintf("variant %q drawn as %q at %s", variant, mode, when)
}

// noDraw is what a unit holding no row for an experiment reads as: the state of every tree opened
// before that experiment was declared, and of every unit of a project that does not declare it.
const noDraw = "no row"

// answerFor is the answer key holds for the experiment named name, read back from the assignment
// row the draw writes (record.Store.AssignmentsOf), and noDraw where key holds no row for it.
func answerFor(t *testing.T, pool *pgxpool.Pool, key, name string) string {
	t.Helper()
	for _, assignment := range assignments(t, pool, key) {
		if assignment.Experiment == name {
			return drawnAs(assignment.Variant, assignment.Mode, assignment.DrawnAt)
		}
	}
	return noDraw
}

// memoryOf is answerFor the experiment the project's `memory` block declares, which is named
// memory (config.Project.ExperimentsDeclared).
func memoryOf(t *testing.T, pool *pgxpool.Pool, key string) string {
	t.Helper()
	return answerFor(t, pool, key, memoryExperiment)
}

// depthOf is answerFor the twin experiment every test here declares beside the `memory` block's
// (reviewDepth): the same facts, for an experiment that is not memory.
func depthOf(t *testing.T, pool *pgxpool.Pool, key string) string {
	t.Helper()
	return answerFor(t, pool, key, depthExperiment)
}

// assignments is every answer key holds, in experiment order.
func assignments(t *testing.T, pool *pgxpool.Pool, key string) []record.Assignment {
	t.Helper()
	var held []record.Assignment
	inTx(t, pool, func(tx pgx.Tx) {
		var err error
		held, err = record.NewStore().AssignmentsOf(context.Background(), tx, key)
		if err != nil {
			t.Fatalf("read the experiment assignments of %s: %v", key, err)
		}
	})
	return held
}

// answers is every answer key holds as one line each, in experiment order: what a pass that draws
// nothing must leave exactly as it stands.
func answers(t *testing.T, pool *pgxpool.Pool, key string) []string {
	t.Helper()
	var read []string
	for _, assignment := range assignments(t, pool, key) {
		read = append(read, assignment.Experiment+": "+drawnAs(assignment.Variant, assignment.Mode, assignment.DrawnAt))
	}
	return read
}

const (
	// memoryExperiment is the name the `memory` block's experiment is declared under, and
	// depthExperiment the name of the twin declared beside it in every test here.
	memoryExperiment = "memory"
	depthExperiment  = "review-depth"
)

// declaring is the experiments a project with this `memory` block declares: the memory
// experiment, as config.Project.ExperimentsDeclared maps it, and a tree experiment of the
// project's own beside it at the same mode, so every fact below is read twice — once for the
// block and once for an experiment that is not it. A project that names no mode writes no block
// and declares the memory experiment alone, at mode off: that is a deployment that declares
// nothing of its own, and its trees are drawn for memory all the same.
func declaring(mode config.ExperimentMode) []config.Experiment {
	project := config.Project{Memory: config.Memory{Mode: mode}}
	if mode == "" {
		return project.ExperimentsDeclared("projects.LEGION")
	}
	return append(project.ExperimentsDeclared("projects.LEGION"), config.Experiment{
		Name: depthExperiment, Mode: mode, Unit: config.ExperimentTree, OnVariant: "deep",
		Variants: []config.Variant{{Name: "deep", Weight: 1}, {Name: "shallow", Weight: 1}},
	})
}

// refusingSource fails the test when it is read: the source of a pass that must draw nothing, and
// of a mode that decides without one.
func refusingSource(t *testing.T) func(uint64) (uint64, error) {
	return func(bound uint64) (uint64, error) {
		t.Errorf("admission read the random source on a pass that draws nothing (bound %d)", bound)
		return 0, nil
	}
}

// pinnedSource answers value below every bound: the draw of a `random` experiment is then the arm
// whose cumulative weight value falls below, which for two arms of weight 1 is the first arm at 0
// and the second at 1.
func pinnedSource(value uint64) func(uint64) (uint64, error) {
	return func(uint64) (uint64, error) { return value, nil }
}

// Admission draws a tree's experiments when it opens that tree for the first time, under the mode
// each is declared at: `off` draws no arm at all, `on` draws the arm on_variant names, and
// `random` draws what the source says, both ways. A project whose file declares nothing — no
// `memory` block and no experiment of its own — declares the memory experiment at mode off, so
// its tree is drawn at no arm for memory and holds no row for anything else. Each answer is the
// tree root's own row, written with the mode it was drawn under and the time of the draw. A
// later pass under a changed mode leaves every row exactly as it stands: the tree runs under the
// arms it was drawn, for as long as it lives.
func TestAdmissionDrawsEachTreesMemoryGroupUnderTheProjectsMode(t *testing.T) {
	t.Parallel()
	const root = "LEGION-1"
	for _, tc := range []struct {
		name string
		mode config.ExperimentMode
		// value is what the pinned source answers, read only under `random`; reads says whether
		// the pass reads the source at all, and a pass that must not reads a refusing one.
		value uint64
		reads bool
		// word is the mode each answer records, which is never the empty string: a block that
		// names no mode is recorded `off`, the word an operator would have written for it
		// (config.Memory.Word).
		word                config.ExperimentMode
		memory, reviewDepth string
	}{
		{name: "a project that writes no memory block", mode: "", word: config.ExperimentOff, memory: "", reviewDepth: noDraw},
		{name: "off", mode: config.ExperimentOff, word: config.ExperimentOff, memory: "", reviewDepth: ""},
		{name: "on", mode: config.ExperimentOn, word: config.ExperimentOn, memory: "memory", reviewDepth: "deep"},
		{name: "random, the source drawing the first arm", mode: config.ExperimentRandom, word: config.ExperimentRandom,
			value: 0, reads: true, memory: "memory", reviewDepth: "deep"},
		{name: "random, the source drawing the second arm", mode: config.ExperimentRandom, word: config.ExperimentRandom,
			value: 1, reads: true, memory: "none", reviewDepth: "shallow"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission, source := quietDrawing(t, 1)
			admission.UseExperiments(declaring(tc.mode))
			source.next = refusingSource(t)
			if tc.reads {
				source.next = pinnedSource(tc.value)
			}
			seedWaiting(t, pool, root, "A")

			tick(t, pool, admission, "admit")

			wantMemory := drawnAs(tc.memory, string(tc.word), &fixedNow)
			wantDepth := noDraw
			if tc.mode != "" {
				wantDepth = drawnAs(tc.reviewDepth, string(tc.word), &fixedNow)
			}
			if got := memoryOf(t, pool, root); got != wantMemory {
				t.Fatalf("the admitted root was drawn %s for the memory experiment, want %s", got, wantMemory)
			}
			if got := depthOf(t, pool, root); got != wantDepth {
				t.Fatalf("the admitted root was drawn %s for the %s experiment, want %s", got, depthExperiment, wantDepth)
			}
			// A second pass, under modes the operator changed and a source that must not be read,
			// writes nothing at all: not an arm, and no other column of any row either.
			before := answers(t, pool, root)
			admission.UseExperiments(declaring(config.ExperimentOn))
			source.next = refusingSource(t)
			tick(t, pool, admission, "second-pass")
			if after := answers(t, pool, root); !reflect.DeepEqual(after, before) {
				t.Fatalf("after a pass under changed modes the root holds %v, want %v unchanged", after, before)
			}
		})
	}
}

// The deployment that writes no `memory` block and declares no experiment of its own — the
// deployment this fleet runs — records every new tree at the memory experiment all the same:
// one row, naming the experiment `memory` for the unit `tree`, at no variant, under the word
// `off`, at the instant of the draw. That is the row the daemon has written for such a tree
// since the memory draw existed, and the row the three memory fields of every issue of the tree
// are read off (internal/projection's memoryOf answers `none` under `off` for it). A tree opened
// after this release must hold what a tree opened before it holds, so this reads the whole row
// and not the arm alone.
func TestATreeOfAProjectThatDeclaresNothingIsRecordedAtTheMemoryExperiment(t *testing.T) {
	t.Parallel()
	const root = "LEGION-1"
	pool := migratedPool(t)
	admission, source := quietDrawing(t, 1)
	// Exactly what the loader gives such a project: a project with no `memory` block and no
	// `experiments` key at all.
	admission.UseExperiments(config.Project{}.ExperimentsDeclared("projects.LEGION"))
	// Mode off decides without a draw, so the source is one that fails the test when it is read.
	source.next = refusingSource(t)
	seedWaiting(t, pool, root, "A")

	tick(t, pool, admission, "admit")

	held := assignments(t, pool, root)
	if len(held) != 1 {
		t.Fatalf("the admitted root holds %v, want the one memory row", answers(t, pool, root))
	}
	row := held[0]
	if row.Experiment != memoryExperiment || row.Unit != string(config.ExperimentTree) {
		t.Fatalf("the row names the experiment %q for the unit %q, want %q for %q",
			row.Experiment, row.Unit, memoryExperiment, config.ExperimentTree)
	}
	if got, want := drawnAs(row.Variant, row.Mode, row.DrawnAt), drawnAs("", string(config.ExperimentOff), &fixedNow); got != want {
		t.Fatalf("the admitted root was drawn %s for the memory experiment, want %s", got, want)
	}
}

// A tree is drawn once, and everything that happens to it afterwards keeps every answer byte for
// byte: a re-admission of its root (a new generation), the clearing of that generation's rows
// (workflow.Engine.ClearTreeGeneration), and the next epoch its lifecycle opens after a cleanup
// confirmed. Each of those passes runs under modes the operator has since changed and a source
// that fails the test when it is read, so a second draw would be loud.
func TestADrawnTreeKeepsItsMemoryGroupThroughEveryLaterPass(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ctx := context.Background()
	admission, source := quietDrawing(t, 1)
	admission.UseExperiments(declaring(config.ExperimentOn))
	source.next = refusingSource(t)
	engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(),
		Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
	const root = "LEGION-1"
	seedWaiting(t, pool, root, "A")

	tick(t, pool, admission, "admit")

	wantMemory := drawnAs("memory", string(config.ExperimentOn), &fixedNow)
	wantDepth := drawnAs("deep", string(config.ExperimentOn), &fixedNow)
	if got := memoryOf(t, pool, root); got != wantMemory {
		t.Fatalf("the admitted root was drawn %s for the memory experiment, want %s", got, wantMemory)
	}
	if got := depthOf(t, pool, root); got != wantDepth {
		t.Fatalf("the admitted root was drawn %s for the %s experiment, want %s", got, depthExperiment, wantDepth)
	}
	// From here the project is a random one whose source nothing may read: every pass below opens
	// a tree that was drawn already, so none of them draws.
	admission.UseExperiments(declaring(config.ExperimentRandom))

	// The root signs off, its tree closes, and a person hands it back to Legion: a new generation
	// of the same tree, recorded from the copy read before the draw.
	signOffRoot(t, pool, root)
	// The root closed with no merge in its record: a person confirmed that its work never merged
	// (D17), so the todo re-admits it as today.
	confirmNeverMerged(t, pool, root)
	apply(t, pool, admission, "root-readmitted", intake.DispatchIssue{Key: root, ResolvedRepo: "acme/widgets", Seq: 2,
		Type: "issue.updated", Status: "todo", Title: root, Rank: "A", HandedOver: handed}, engine)
	if readmitted := issue(t, pool, root); readmitted.Generation != 2 {
		t.Fatalf("the re-admitted root is generation %d, want the tree's second", readmitted.Generation)
	}
	if got := memoryOf(t, pool, root); got != wantMemory {
		t.Fatalf("after a re-admission the root was drawn %s, want its first draw's %s", got, wantMemory)
	}

	// Clearing the generation's rows is not the tree's experiments' business either.
	inTx(t, pool, func(tx pgx.Tx) {
		if err := engine.ClearTreeGeneration(ctx, tx, root, 2, fixedNow); err != nil {
			t.Fatalf("clear the tree's generation: %v", err)
		}
	})
	if got := memoryOf(t, pool, root); got != wantMemory {
		t.Fatalf("after ClearTreeGeneration the root was drawn %s, want its first draw's %s", got, wantMemory)
	}

	// The tree's cleanup is reserved and confirmed and the root goes back into the waiting line:
	// its promotion opens the tree's second epoch, which creates no row and so draws nothing. The
	// seed writes the record again from a copy that carries no answer at all — which is what a
	// re-admission does too, since an answer is a row of its own and record.Store.PutStanding writes
	// none — so what the tree reads afterwards is what the draw wrote and nothing else.
	inTx(t, pool, func(tx pgx.Tx) {
		if _, err := treelifecycle.ReserveCleanup(testpg.Held(t, ctx), tx, "legion", root, treelifecycle.AuthorityWorkflow); err != nil {
			t.Fatalf("reserve the tree's cleanup: %v", err)
		}
		if err := treelifecycle.ConfirmCleanup(testpg.Held(t, ctx), tx, "legion", root, 1); err != nil {
			t.Fatalf("confirm the tree's cleanup: %v", err)
		}
	})
	signOffRoot(t, pool, root)
	seedWaiting(t, pool, root, "A")

	tick(t, pool, admission, "next-epoch")

	var epoch int64
	if err := pool.QueryRow(ctx, `select epoch from tree_lifecycles where project = 'legion' and tree = $1`, root).Scan(&epoch); err != nil {
		t.Fatalf("read the tree's lifecycle: %v", err)
	}
	if epoch != 2 {
		t.Fatalf("the tree's lifecycle is at epoch %d, want the second epoch its promotion opened", epoch)
	}
	if got := memoryOf(t, pool, root); got != wantMemory {
		t.Fatalf("after the tree's next epoch the root was drawn %s, want its first draw's %s", got, wantMemory)
	}
	if got := depthOf(t, pool, root); got != wantDepth {
		t.Fatalf("after the tree's next epoch the root was drawn %s for the %s experiment, want its first draw's %s",
			got, depthExperiment, wantDepth)
	}
}

// A newly configured experiment draws only when a lifecycle opens. An already
// running tree never drew an assignment, so a child that joins it on a Dispatch
// todo inherits no assignment either.
func TestARootWithNoMemoryBeforeThisReleaseIsNeverDrawnAndItsChildCarriesNone(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ctx := context.Background()
	admission, source := quietDrawing(t, 2)
	// A project that would draw every new tree `memory` and `deep`: a draw of this tree would be
	// loud.
	admission.UseExperiments(declaring(config.ExperimentOn))
	source.next = refusingSource(t)
	engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(),
		Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
	const root, child = "LEGION-1", "LEGION-2"
	// The tree as the release found it: a lifecycle row opened before the experiments existed, and
	// a root recorded with no answer of its own.
	inTx(t, pool, func(tx pgx.Tx) {
		if _, err := treelifecycle.Open(testpg.Held(t, ctx), tx, "legion", root, treelifecycle.AuthorityWorkflow); err != nil {
			t.Fatalf("open the tree's lifecycle as the release found it: %v", err)
		}
	})
	seedWaiting(t, pool, root, "A")

	tick(t, pool, admission, "admit")

	if got := memoryOf(t, pool, root); got != noDraw {
		t.Fatalf("a root whose tree was open before the experiments existed was drawn %s, want %s", got, noDraw)
	}
	if got := depthOf(t, pool, root); got != noDraw {
		t.Fatalf("a root whose tree was open before the experiments existed was drawn %s for the %s experiment, want %s",
			got, depthExperiment, noDraw)
	}
	// A person makes a queued root a child of this tree: the release admission applies on its next
	// pass (adoptQueuedRoots). The child joins the tree and holds no answer of its own.
	parent := root
	putIssue(t, pool, record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: child, Project: testProject, Title: "child", Parent: &parent, Phase: phase.Admitted, Generation: 1,
		Status: "todo", Rank: "B", HandedOver: handed, LastDispatchSeq: 1})

	tick(t, pool, admission, "release-the-child")

	released := issue(t, pool, child)
	if released.Tree != root {
		t.Fatalf("the released child is in tree %s, want %s: it never joined the tree", released.Tree, root)
	}
	if got := answers(t, pool, child); len(got) != 0 {
		t.Fatalf("the released child holds %v, want no answer of its own", got)
	}
	// And no later pass draws for the root either: a re-admission opens the same row again.
	signOffRoot(t, pool, root)
	// The root closed with no merge in its record: a person confirmed that its work never merged
	// (D17), so the todo re-admits it as today.
	confirmNeverMerged(t, pool, root)
	apply(t, pool, admission, "root-readmitted", intake.DispatchIssue{Key: root, ResolvedRepo: "acme/widgets", Seq: 2,
		Type: "issue.updated", Status: "todo", Title: root, Rank: "A", HandedOver: handed}, engine)
	if readmitted := issue(t, pool, root); readmitted.Generation != 2 {
		t.Fatalf("the re-admitted root is generation %d, want the tree's second", readmitted.Generation)
	}
	if got := memoryOf(t, pool, root); got != noDraw {
		t.Fatalf("after a re-admission the undrawn root was drawn %s, want %s", got, noDraw)
	}
}

// Count lifetimes by both the project token and the root's key.
func lifecycleRows(t *testing.T, pool *pgxpool.Pool, tree string) int {
	t.Helper()
	var rows int
	if err := pool.QueryRow(context.Background(), `select count(*) from tree_lifecycles where project = 'legion' and tree = $1`, tree).Scan(&rows); err != nil {
		t.Fatalf("count the lifecycle rows of %s: %v", tree, err)
	}
	return rows
}

// signOffRoot signs key off and leaves its tree closed with its slot given back.
func signOffRoot(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	ctx := context.Background()
	inTx(t, pool, func(tx pgx.Tx) {
		records := record.NewStore()
		stored, err := records.Issue(ctx, tx, key)
		if err != nil || stored == nil {
			t.Fatalf("read %s: %v", key, err)
		}
		stored.Phase, stored.Status = phase.Done, "done"
		if err := seedPut(ctx, tx, records, *stored); err != nil {
			t.Fatalf("sign %s off: %v", key, err)
		}
		if err := records.ReleaseSlot(ctx, tx, key); err != nil {
			t.Fatalf("release the slot of %s: %v", key, err)
		}
	})
}
