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

func drawnAs(variant, mode string, at *time.Time) string {
	when := "no draw"
	if at != nil {
		when = at.UTC().Format(time.RFC3339Nano)
	}
	return fmt.Sprintf("variant %q drawn as %q at %s", variant, mode, when)
}

const noDraw = "no row"

var settled = drawnAs("", "", nil)

func answerFor(t *testing.T, pool *pgxpool.Pool, key, name string) string {
	t.Helper()
	for _, assignment := range assignments(t, pool, key) {
		if assignment.Experiment == name {
			return drawnAs(assignment.Variant, assignment.Mode, assignment.DrawnAt)
		}
	}
	return noDraw
}

func memoryOf(t *testing.T, pool *pgxpool.Pool, key string) string {
	t.Helper()
	return answerFor(t, pool, key, memoryExperiment)
}

func depthOf(t *testing.T, pool *pgxpool.Pool, key string) string {
	t.Helper()
	return answerFor(t, pool, key, depthExperiment)
}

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

func answers(t *testing.T, pool *pgxpool.Pool, key string) []string {
	t.Helper()
	var read []string
	for _, assignment := range assignments(t, pool, key) {
		read = append(read, assignment.Experiment+": "+drawnAs(assignment.Variant, assignment.Mode, assignment.DrawnAt))
	}
	return read
}

const (
	memoryExperiment = "memory"
	depthExperiment  = "review-depth"
)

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

func refusingSource(t *testing.T) func(uint64) (uint64, error) {
	return func(bound uint64) (uint64, error) {
		t.Errorf("admission read the random source on a pass that draws nothing (bound %d)", bound)
		return 0, nil
	}
}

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
		name                string
		mode                config.ExperimentMode
		value               uint64
		reads               bool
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
	admission.UseExperiments(config.Project{}.ExperimentsDeclared("projects.LEGION"))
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
		Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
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
	admission.UseExperiments(declaring(config.ExperimentRandom))

	linger(t, pool, root)
	confirmNeverMerged(t, pool, root)
	apply(t, pool, admission, "root-readmitted", intake.DispatchIssue{Key: root, ResolvedRepo: "acme/widgets", Seq: 2,
		Type: "issue.updated", Status: "todo", Title: root, Rank: "A", HandedOver: handed}, engine)
	if readmitted := issue(t, pool, root); readmitted.Generation != 2 {
		t.Fatalf("the re-admitted root is generation %d, want the tree's second", readmitted.Generation)
	}
	if got := memoryOf(t, pool, root); got != wantMemory {
		t.Fatalf("after a re-admission the root was drawn %s, want its first draw's %s", got, wantMemory)
	}

	inTx(t, pool, func(tx pgx.Tx) {
		if err := engine.ClearTreeGeneration(ctx, tx, root, 2, fixedNow); err != nil {
			t.Fatalf("clear the tree's generation: %v", err)
		}
	})
	if got := memoryOf(t, pool, root); got != wantMemory {
		t.Fatalf("after ClearTreeGeneration the root was drawn %s, want its first draw's %s", got, wantMemory)
	}

	inTx(t, pool, func(tx pgx.Tx) {
		if _, err := treelifecycle.ReserveCleanup(testpg.Held(t, ctx), tx, "legion", root, treelifecycle.AuthorityWorkflow); err != nil {
			t.Fatalf("reserve the tree's cleanup: %v", err)
		}
		if err := treelifecycle.ConfirmCleanup(testpg.Held(t, ctx), tx, "legion", root, 1); err != nil {
			t.Fatalf("confirm the tree's cleanup: %v", err)
		}
	})
	linger(t, pool, root)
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

// A child handed over as a tree of its own keeps the arms it has been running under: the carry
// copies every answer of its old tree verbatim, the time of that tree's draw included, and the
// draw its own promotion would make writes nothing. The hand-over here runs an hour later under a
// project the operator has moved to `off`, so a child that drew for itself would carry no arm at
// all, drawn as `off`, at the later hour — three differences from what it must carry.
func TestAHandedOverChildCarriesItsOldTreesMemoryGroupVerbatim(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission, source := quietDrawing(t, 2)
	admission.UseExperiments(declaring(config.ExperimentOn))
	source.next = refusingSource(t)
	engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
	const root, child = "LEGION-1", "LEGION-2"
	seedWaiting(t, pool, root, "A")

	tick(t, pool, admission, "admit")

	wantMemory := drawnAs("memory", string(config.ExperimentOn), &fixedNow)
	wantDepth := drawnAs("deep", string(config.ExperimentOn), &fixedNow)
	if got := memoryOf(t, pool, root); got != wantMemory {
		t.Fatalf("the admitted root was drawn %s, want %s", got, wantMemory)
	}
	later := fixedNow.Add(time.Hour)
	admission.UseExperiments(declaring(config.ExperimentOff))

	handOverChild(t, pool, admission, engine, root, child, "B", later)

	if got := memoryOf(t, pool, child); got != wantMemory {
		t.Fatalf("the handed-over child was drawn %s, want its old tree's %s verbatim", got, wantMemory)
	}
	if got := depthOf(t, pool, child); got != wantDepth {
		t.Fatalf("the handed-over child was drawn %s for the %s experiment, want its old tree's %s verbatim",
			got, depthExperiment, wantDepth)
	}
	if got := memoryOf(t, pool, root); got != wantMemory {
		t.Fatalf("after the hand-over the old root was drawn %s, want its own %s", got, wantMemory)
	}
}

// A root with no answer before this release — the shape of every tree open when an experiment is
// declared: no assignment row of its own and its tree_lifecycles row already there — is never
// drawn for. Its lifecycle row exists, so no later open creates one, and the project's modes say
// nothing about a tree that is already running. It goes on being admitted, it releases a child
// into its tree, and that child holds no answer either, since a tree's answers are its root's.
// Nothing here is refused and nothing errors: such a tree simply runs without memory, as it has
// all along.
func TestARootWithNoMemoryBeforeThisReleaseIsNeverDrawnAndItsChildCarriesNone(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ctx := context.Background()
	admission, source := quietDrawing(t, 2)
	admission.UseExperiments(declaring(config.ExperimentOn))
	source.next = refusingSource(t)
	engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(),
		Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
	const root, child = "LEGION-1", "LEGION-2"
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
	linger(t, pool, root)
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

// A child handed over from a tree nothing ever drew for is never drawn either: a root that leaves
// another tree takes that tree's answers at the hand-over, and the answer of a tree opened before
// an experiment was declared is no arm at all. The carry has nothing to copy and settles the child
// at no arm for the other experiments, so promotion cannot draw over the absence of an arm.
// An issue that never enrolled in the hash experiment must not gain a row at hand-over.
func TestAChildHandedOverFromAnUndrawnTreeIsNeverDrawn(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	ctx := context.Background()
	admission, source := quietDrawing(t, 2)
	hash := config.Experiment{Name: "live-v1", Mode: config.ExperimentHash, Unit: config.ExperimentIssue,
		StartsAt: fixedNow, Variants: []config.Variant{{Name: "current", Weight: 1}, {Name: "rewrite", Weight: 1}}}
	admission.UseExperiments(append(declaring(config.ExperimentOn), hash))
	source.next = refusingSource(t)
	engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
	const root, child = "LEGION-1", "LEGION-2"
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
	later := fixedNow.Add(time.Hour)

	handOverChild(t, pool, admission, engine, root, child, "B", later)

	if got := memoryOf(t, pool, child); got != settled {
		t.Fatalf("the handed-over child was drawn %s, want %s: its old tree had no answer to give it", got, settled)
	}
	if got := depthOf(t, pool, child); got != settled {
		t.Fatalf("the handed-over child was drawn %s for the %s experiment, want %s", got, depthExperiment, settled)
	}

	tick(t, pool, admission, "promote-the-handed-over-child")

	var epoch int64
	if err := pool.QueryRow(ctx, `select epoch from tree_lifecycles where project = 'legion' and tree = $1`, child).Scan(&epoch); err != nil {
		t.Fatalf("read the lifecycle of the child's own tree: %v", err)
	}
	if got := memoryOf(t, pool, child); got != settled {
		t.Fatalf("after its own tree opened at epoch %d the child was drawn %s, want %s", epoch, got, settled)
	}
	if got := answerFor(t, pool, child, hash.Name); got != noDraw {
		t.Fatalf("the handed-over child acquired a hash experiment row %s; want no row", got)
	}
	if got := memoryOf(t, pool, root); got != noDraw {
		t.Fatalf("after the hand-over the old root was drawn %s, want %s", got, noDraw)
	}
}

// A root that left a tree nothing ever opened is drawn at its own first open, like any other new
// tree: the answers it takes with it are its old tree's, and a tree with no tree_lifecycles row
// was never opened, so its work never ran under an arm at all. Here the old root waits for a slot
// this admission never gives it, a child is recorded under it, and the person takes the root out
// of todo, which brings the child back as a root of its own (record.Issue.HandedOverFrom, whose
// tree the carry finds no lifecycle row for, so it settles nothing). The project is at `random`
// with the source pinned to the first arm, so the pass that re-admits that child opens its own
// tree — the one moment a lifecycle row is created — and draws it `memory` and `deep`, recorded as
// `random` at the hour of that pass.
func TestAChildHandedOverFromATreeNeverOpenedIsDrawnAtItsOwnFirstOpen(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission, source := quietDrawing(t, 2)
	admission.UseExperiments(declaring(config.ExperimentRandom))
	source.next = pinnedSource(0)
	engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
	const root, child = "LEGION-1", "LEGION-2"
	seedWaiting(t, pool, root, "A")
	if rows := lifecycleRows(t, pool, root); rows != 0 {
		t.Fatalf("the old tree has %d lifecycle rows, want none: nothing ever opened it", rows)
	}
	later := fixedNow.Add(time.Hour)

	handOverChild(t, pool, admission, engine, root, child, "B", later)

	if rows := lifecycleRows(t, pool, child); rows != 1 {
		t.Fatalf("the child's own tree has %d lifecycle rows, want the one its promotion created", rows)
	}
	source.next = refusingSource(t)

	tick(t, pool, admission, "another-pass-over-the-childs-own-tree")

	wantMemory := drawnAs("memory", string(config.ExperimentRandom), &later)
	wantDepth := drawnAs("deep", string(config.ExperimentRandom), &later)
	if got := memoryOf(t, pool, child); got != wantMemory {
		t.Fatalf("after its own tree opened the child was drawn %s, want %s", got, wantMemory)
	}
	if got := depthOf(t, pool, child); got != wantDepth {
		t.Fatalf("after its own tree opened the child was drawn %s for the %s experiment, want %s",
			got, depthExperiment, wantDepth)
	}
	if got := memoryOf(t, pool, root); got != noDraw {
		t.Fatalf("the root it left was drawn %s, want %s: its own tree was never opened", got, noDraw)
	}
}

// The hand-over decides a handed-over child's answers, so the order the two roots are promoted in
// changes nothing. The tree this child leaves is one nothing ever opened at the moment of the
// hand-over, which settles the child at no answer, so its own first open draws it like any other
// new tree. The old root is handed back to Legion too, and one pass with slots for both takes
// them in rank order, in one transaction: this test runs that pass both ways round — the slots
// they take say which went first — and reads the same answers off the child in each. A draw that
// read the old tree's lifecycle rows at the child's own first open would refuse the child its
// draw in the run where the old root goes first, and draw it in the other.
func TestAHandedOverChildsMemoryDoesNotTurnOnWhichRootIsPromotedFirst(t *testing.T) {
	t.Parallel()
	const root, child = "LEGION-1", "LEGION-2"
	later := fixedNow.Add(time.Hour)
	for _, tc := range []struct {
		name, childRank string
		order           []string
	}{
		{name: "the old root promoted first", childRank: "C", order: []string{root, child}},
		{name: "the child promoted first", childRank: "A", order: []string{child, root}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			handing, handingSource := quietDrawing(t, 0)
			handing.UseExperiments(declaring(config.ExperimentRandom))
			handingSource.next = refusingSource(t)
			engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories,
				Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
			seedWaiting(t, pool, root, "B")
			if rows := lifecycleRows(t, pool, root); rows != 0 {
				t.Fatalf("the old tree has %d lifecycle rows, want none: nothing ever opened it", rows)
			}

			handOverChild(t, pool, handing, engine, root, child, tc.childRank, later)
			if got := answers(t, pool, child); len(got) != 0 {
				t.Fatalf("the handed-over child holds %v, want none: the tree it left was never opened", got)
			}
			confirmNeverMerged(t, pool, root)
			apply(t, pool, handing, "root-handed-back", intake.DispatchIssue{Key: root, ResolvedRepo: "acme/widgets", Seq: 4,
				Type: "issue.updated", Status: "todo", Title: root, Rank: "B", HandedOver: handed}, engine)

			promoting, promotingSource := quietDrawing(t, 2)
			promoting.UseExperiments(declaring(config.ExperimentRandom))
			promotingSource.next = pinnedSource(0)
			promoting.now = func() time.Time { return later }

			tick(t, pool, promoting, "promote-both-roots")

			if got := slotOrder(t, pool); !reflect.DeepEqual(got, tc.order) {
				t.Fatalf("the pass promoted %v, want %v: this run is meant to be the other order", got, tc.order)
			}
			wantMemory := drawnAs("memory", string(config.ExperimentRandom), &later)
			wantDepth := drawnAs("deep", string(config.ExperimentRandom), &later)
			if got := memoryOf(t, pool, child); got != wantMemory {
				t.Fatalf("after its own first open the child was drawn %s, want %s", got, wantMemory)
			}
			if got := depthOf(t, pool, child); got != wantDepth {
				t.Fatalf("after its own first open the child was drawn %s for the %s experiment, want %s",
					got, depthExperiment, wantDepth)
			}
			if got := memoryOf(t, pool, root); got != wantMemory {
				t.Fatalf("the old root was drawn %s, want %s: its own first open drew it", got, wantMemory)
			}
		})
	}
}

func handOverChild(t *testing.T, pool *pgxpool.Pool, admission *Admission, engine intake.Handler,
	root, child, rank string, at time.Time) {
	t.Helper()
	parent := root
	putIssue(t, pool, record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: root, Project: testProject, Title: "child", Parent: &parent, Phase: phase.Done, Generation: 1,
		Status: "done", Rank: rank, LastDispatchSeq: 2})
	confirmNeverMerged(t, pool, child)
	if got := answers(t, pool, child); len(got) != 0 {
		t.Fatalf("a child of the tree holds %v, want none: a tree's answers are its root's", got)
	}
	linger(t, pool, root)
	admission.now = func() time.Time { return at }
	apply(t, pool, admission, "child-handed-over", intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets", Seq: 3,
		Type: "issue.updated", Status: "todo", Title: "child", Parent: root, Rank: rank, HandedOver: handed}, engine)
	handedOver := issue(t, pool, child)
	if handedOver.Tree != child {
		t.Fatalf("the handed-over child = %+v, want a tree of its own left by %s", handedOver, root)
	}
}

func slotOrder(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select issue from slots order by index`)
	if err != nil {
		t.Fatalf("list the admission slots: %v", err)
	}
	defer rows.Close()
	var issues []string
	for rows.Next() {
		var issue string
		if err := rows.Scan(&issue); err != nil {
			t.Fatalf("read an admission slot: %v", err)
		}
		issues = append(issues, issue)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("list the admission slots: %v", err)
	}
	return issues
}

func lifecycleRows(t *testing.T, pool *pgxpool.Pool, tree string) int {
	t.Helper()
	var rows int
	if err := pool.QueryRow(context.Background(), `select count(*) from tree_lifecycles where project = 'legion' and tree = $1`, tree).Scan(&rows); err != nil {
		t.Fatalf("count the lifecycle rows of %s: %v", tree, err)
	}
	return rows
}

func linger(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	ctx := context.Background()
	inTx(t, pool, func(tx pgx.Tx) {
		records := record.NewStore()
		stored, err := records.Issue(ctx, tx, key)
		if err != nil || stored == nil {
			t.Fatalf("read %s: %v", key, err)
		}
		until := fixedNow.Add(time.Hour)
		stored.Phase, stored.Status, stored.LingerUntil = phase.Done, "done", &until
		if err := seedPut(ctx, tx, records, *stored); err != nil {
			t.Fatalf("sign %s off: %v", key, err)
		}
		if err := records.ReleaseSlot(ctx, tx, key); err != nil {
			t.Fatalf("release the slot of %s: %v", key, err)
		}
	})
}
