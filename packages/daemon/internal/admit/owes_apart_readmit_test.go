package admit

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const (
	apartRoot   = "LEGION-208"
	apartChild  = "LEGION-209"
	apartFiller = "LEGION-300"
)

// apartFixture is a closed root and its merging child, the child's merger owed its start by the
// workflow core beside the open run of its step: the root's todo re-admits its tree, and the
// promotion hands the start of the child's merger to the core, which owes it and has the engine
// make it (TestAResumedMergerIsToldNoApprovedHeadAcrossGenerations's fixture). It answers the
// child's one open run and the owe beside it.
func apartFixture(t *testing.T) (*pgxpool.Pool, *Admission, *workflow.Engine, record.Run, string) {
	t.Helper()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }},
		slog.New(slog.NewTextHandler(io.Discard, nil)), workflowtest.Core)
	putIssue(t, pool, record.Issue{Key: apartRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject,
		Title: "root", Tree: apartRoot, Phase: phase.Done, Generation: 1, Status: "done", Rank: "A", LastDispatchSeq: 1})
	confirmNeverMerged(t, pool, apartRoot)
	parent := apartRoot
	putIssue(t, pool, record.Issue{Key: apartChild, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject,
		Title: "merging child", Tree: apartRoot, Parent: &parent, Phase: phase.Merging, Generation: 1, Status: "in_progress", Rank: "B",
		LastDispatchSeq: 1})
	apply(t, pool, admission, "readmit-root", intake.DispatchIssue{Key: apartRoot, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
		Status: "todo", Title: "root", Rank: "A", HandedOver: handed}, engine)
	before := openRunsOf(t, pool, apartChild)
	if len(before) != 1 || before[0].Ref.Generation() != 1 || before[0].Role != claim.RoleMerger || before[0].Entry.Entry < 1 {
		t.Fatalf("the open runs of %s after its tree's re-admission = %s, want its merger's one run of generation 1 with an entry: the fixture's premise",
			apartChild, runWords(before))
	}
	run := before[0]
	ownSuffix := fmt.Sprintf("/%s/%d ", run.Role, run.Entry.Entry)
	owes := stepOwes(t, pool, apartChild)
	owed := slices.IndexFunc(owes, func(o string) bool { return strings.Contains(o, ownSuffix) })
	if owed < 0 {
		t.Fatalf("the step obligations the core holds open for %s = %q, want the owe of its merger's run (%s): the fixture's premise",
			apartChild, owes, runWords(before))
	}
	return pool, admission, engine, run, owes[owed]
}

// A member of a re-admitted tree is owed its return at its root's re-admission and started by the
// promotion, when the tree runs (LEGION, 2026-12-19 21:48Z): the re-admission's own fact, while
// another tree holds the one slot so the root waits in the line, marks the root as owing its
// members their return (record.Issue.MembersOwed) and starts none of them; once the slot frees, the
// promotion starts the member's step, whose open run and owed start are then of the member's own
// generation, which the re-admission does not change. It is today's behaviour: it passes on
// #10082's head and with the re-admission as a workflow-core event alike.
func TestTodaysBehaviourAReadmittedTreesMemberIsOwedItsReturnAndStartedByThePromotion(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }},
		slog.New(slog.NewTextHandler(io.Discard, nil)), workflowtest.Core)
	putIssue(t, pool, record.Issue{Key: apartRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject,
		Title: "root", Tree: apartRoot, Phase: phase.Done, Generation: 1, Status: "done", Rank: "A", LastDispatchSeq: 1})
	confirmNeverMerged(t, pool, apartRoot)
	parent := apartRoot
	putIssue(t, pool, record.Issue{Key: apartChild, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject,
		Title: "merging child", Tree: apartRoot, Parent: &parent, Phase: phase.Merging, Generation: 1, Status: "in_progress", Rank: "B",
		LastDispatchSeq: 1})
	seedSlotted(t, pool, apartFiller, "0")
	applyUnsettled(t, pool, "dispatch", "readmit-root", intake.DispatchIssue{Key: apartRoot, ResolvedRepo: "acme/widgets", Seq: 2,
		Type: "issue.updated", Status: "todo", Title: "root", Rank: "A", HandedOver: handed}, engine, admission)
	if got := issue(t, pool, apartRoot); !got.MembersOwed || got.Generation != 2 {
		t.Fatalf("the re-admitted %s = generation %d, members owed %t; want generation 2 owing its members their return", apartRoot, got.Generation, got.MembersOwed)
	}
	if starts := workerStarts(t, pool, apartChild); len(starts) != 0 {
		t.Fatalf("the worker starts of %s after its root's re-admission = %v, want none before the promotion", apartChild, starts)
	}
	freeFiller(t, pool)
	if _, err := applyRankedFact(t, context.Background(), pool, "controller", "promote", intake.ControllerTick{}, engine, admission); err != nil {
		t.Fatalf("apply the pass that promotes %s: %v", apartRoot, err)
	}
	if starts := workerStarts(t, pool, apartChild); !slices.Equal(starts, []string{"merger/merging@1"}) {
		t.Fatalf("the worker starts of %s after the promotion = %v, want its merger started at its own generation 1", apartChild, starts)
	}
	runs := openRunsOf(t, pool, apartChild)
	if len(runs) != 1 || runs[0].Ref.Generation() != 1 || runs[0].Role != claim.RoleMerger {
		t.Fatalf("the open runs of %s after the promotion = %s, want its merger's one run of generation 1", apartChild, runWords(runs))
	}
	if gens := liveStepGenerations(t, pool, apartChild); !slices.Equal(gens, []uint64{1}) {
		t.Fatalf("the generations of %s's live step obligations = %v, want its merger's owe of generation 1 beside its run", apartChild, gens)
	}
}

// freeFiller finishes the tree that holds the one slot and releases its slot.
func freeFiller(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		ctx, records := context.Background(), record.NewStore()
		finished, err := records.Issue(ctx, tx, apartFiller)
		if err != nil || finished == nil {
			t.Fatalf("read %s: %+v, %v", apartFiller, finished, err)
		}
		finished.Phase, finished.Status, finished.DispatchStatus = phase.Done, "done", "done"
		if err := seedPut(ctx, tx, records, *finished); err != nil {
			t.Fatalf("finish %s: %v", apartFiller, err)
		}
		if err := records.ReleaseSlot(ctx, tx, apartFiller); err != nil {
			t.Fatalf("release the slot of %s: %v", apartFiller, err)
		}
	})
}

// A carried orphan's run goes on in the tree it roots (readmit's doc), so the open run of its step
// goes with it to the new generation (record.Store.CarryOpenRuns), and the start the workflow core
// owes for that run stays owed, carried to that generation with its queued start (the core's
// readmitted and carry_owe): the progress guarantee's loader contract OwesApart (an owed start and
// an open run of the same task, role and positive entry are of the same place and of the issue's
// generation) rests on it (LEGION, 2026-12-18 08:34Z).
//
// The child's review approval binds its admission slot (record.SlotBinding), so in merging it needs
// a slot (record.SlotRule.KeepsSlotAt). The root then closes and lingers with the child's hand-over
// pending, and the child's merge run stays open through the linger, since a merge can land there
// (workflow's mergeCanLand). The hand-over re-admits the child as a carried orphan at generation 2,
// its binding carried with it, while another tree holds the one slot, so it waits in the line and no
// promotion runs in that fact: what the fact leaves of the run, the owe and its start is readmit's
// alone. Once the slot frees, the orphan's promotion finds its merger's start queued for its phase
// at its generation (workflow's StartFor) and starts nothing more.
//
// On #10082's head readmit carries the plan and the run's record (CarryPlan, CarryRunRetro) but
// leaves the open run, the owe and its start at generation 1, so the fact's settle finds the run one
// of another generation (the core's runOver), ends it stopped and withdraws its owe as run end
// (endOverRuns), and the queued start, of a generation the issue left, is fenced.
func TestACarriedOrphanCarriesItsOpenStepRunAndItsOwedStart(t *testing.T) {
	t.Parallel()
	pool, admission, engine, run, owe := apartFixture(t)

	// The child's review approval binds its slot; the root closes and lingers at the generation its
	// todo opened, with the child's hand-over pending, and another tree takes the one slot the root
	// held.
	inTx(t, pool, func(tx pgx.Tx) {
		ctx, records := context.Background(), record.NewStore()
		if err := records.BindSlot(ctx, tx, apartChild, record.SlotBinding{Tree: apartRoot, Generation: run.Ref.Generation(), Task: run.Ref.Place().Task,
			PullRequest: 42, ReviewEntry: 1, Head: "approved-head", ApprovedAt: fixedNow}); err != nil {
			t.Fatalf("bind the slot of %s to its approval: %v", apartChild, err)
		}
		closed, err := records.Issue(ctx, tx, apartRoot)
		if err != nil || closed == nil {
			t.Fatalf("read %s: %+v, %v", apartRoot, closed, err)
		}
		until := fixedNow.Add(time.Hour)
		closed.Phase, closed.Status, closed.DispatchStatus, closed.LingerUntil = phase.Done, "done", "done", &until
		if err := seedPut(ctx, tx, records, *closed); err != nil {
			t.Fatalf("close %s: %v", apartRoot, err)
		}
		if err := records.ReleaseSlot(ctx, tx, apartRoot); err != nil {
			t.Fatalf("release the slot of %s: %v", apartRoot, err)
		}
		if err := records.PutHandover(ctx, tx, record.Handover{Issue: apartChild, Tree: apartRoot, Generation: closed.Generation}); err != nil {
			t.Fatalf("record the hand-over of %s: %v", apartChild, err)
		}
	})
	seedSlotted(t, pool, apartFiller, "0")

	apply(t, pool, admission, "handover", intake.DispatchIssue{Key: apartChild, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
		Status: "todo", Title: "merging child", Parent: apartRoot, Rank: "B", HandedOver: true, DaemonActor: true}, engine)

	if got := issue(t, pool, apartChild); got.Tree != apartChild || got.Generation != 2 || got.Phase != phase.Merging {
		t.Fatalf("handed-over %s = tree %s, generation %d, %s; want a root of its own at generation 2 still merging: the fixture's premise",
			apartChild, got.Tree, got.Generation, got.Phase)
	}
	for _, slot := range slots(t, pool) {
		if slot.Issue == apartChild {
			t.Fatalf("%s holds admission slot %d, want the cap full so no promotion runs in the fact: the fixture's premise",
				apartChild, slot.Index)
		}
	}

	after := openRunsOf(t, pool, apartChild)
	carried := len(after) == 1 && after[0].Ref.Generation() == 2 && after[0].Ref.Place() == run.Ref.Place() &&
		after[0].Ref.Starts() == run.Ref.Starts() && after[0].Role == run.Role && after[0].Entry.Entry == run.Entry.Entry &&
		after[0].Kept.ID == run.Kept.ID
	owedAfter := stepOwes(t, pool, apartChild)
	gens := liveStepGenerations(t, pool, apartChild)
	starts := workerStarts(t, pool, apartChild)
	if !carried || !slices.Equal(owedAfter, []string{owe}) || !slices.Equal(gens, []uint64{2}) || !slices.Equal(starts, []string{"merger/merging@2"}) {
		t.Fatalf("after the hand-over of %s the open runs = %s, the owed steps = %q of generations %v, the worker starts = %v; want its "+
			"merger's run carried to generation 2 (%s, at generation 2, keeping its start's record), its owe kept (%q) and carried to "+
			"generation 2, and its one start carried to generation 2", apartChild, runWords(after), owedAfter, gens, starts, runWords([]record.Run{run}), owe)
	}

	// Once the slot frees, the orphan's promotion finds its merger's start queued for its phase at its
	// generation, and starts nothing more: the carried owe is the merger's next move.
	freeFiller(t, pool)
	if _, err := applyRankedFact(t, context.Background(), pool, "controller", "promote", intake.ControllerTick{}, engine, admission); err != nil {
		t.Fatalf("apply the pass that promotes %s: %v", apartChild, err)
	}
	if starts := workerStarts(t, pool, apartChild); !slices.Equal(starts, []string{"merger/merging@2"}) {
		t.Fatalf("the worker starts of %s after its promotion = %v, want the one carried start of generation 2", apartChild, starts)
	}
	if owes, gens, runs := stepOwes(t, pool, apartChild), liveStepGenerations(t, pool, apartChild), openRunsOf(t, pool, apartChild); !slices.Equal(owes, []string{owe}) ||
		!slices.Equal(gens, []uint64{2}) || len(runs) != 1 || runs[0].Ref.Generation() != 2 {
		t.Fatalf("after the promotion of %s the owed steps = %q of generations %v and the open runs = %s; want the carried owe and run of generation 2",
			apartChild, owes, gens, runWords(runs))
	}
}

// liveStepGenerations is the generation of each live step obligation of key
// (core_live_obligations), in episode order: the generation the loader reads the owe as of.
func liveStepGenerations(t *testing.T, pool *pgxpool.Pool, key string) []uint64 {
	t.Helper()
	var gens []uint64
	inTx(t, pool, func(tx pgx.Tx) {
		rows, err := tx.Query(context.Background(), `select generation from core_live_obligations
			where core = 'workflow' and kind = 'step' and issue = $1 order by episode`, key)
		if err != nil {
			t.Fatalf("read the live step obligations of %s: %v", key, err)
		}
		got, err := pgx.CollectRows(rows, pgx.RowTo[int64])
		if err != nil {
			t.Fatalf("read the live step obligations of %s: %v", key, err)
		}
		for _, g := range got {
			gens = append(gens, uint64(g))
		}
	})
	return gens
}

// openRunsOf is each open run of key (record.Store.OpenRuns), of every generation.
func openRunsOf(t *testing.T, pool *pgxpool.Pool, key string) []record.Run {
	t.Helper()
	var runs []record.Run
	inTx(t, pool, func(tx pgx.Tx) {
		var err error
		if runs, err = record.NewStore().OpenRuns(context.Background(), tx, []string{key}); err != nil {
			t.Fatalf("read the open runs of %s: %v", key, err)
		}
	})
	return runs
}

// runWords names each of runs by its generation, place, count of starts, role and entry.
func runWords(runs []record.Run) string {
	words := make([]string, 0, len(runs))
	for _, r := range runs {
		p := r.Ref.Place()
		words = append(words, fmt.Sprintf("generation %d %s/%s/%d start %d %s entry %d", r.Ref.Generation(), p.Task, p.Kind, p.Place,
			r.Ref.Starts(), r.Role, r.Entry.Entry))
	}
	return "[" + strings.Join(words, "; ") + "]"
}

// stepOwes is each step obligation (kind "step", core/workflow's ObligationStep) the workflow core's
// table holds open for key, the owed start of a run, as "<subject> episode <n>".
func stepOwes(t *testing.T, pool *pgxpool.Pool, key string) []string {
	t.Helper()
	var owes []string
	inTx(t, pool, func(tx pgx.Tx) {
		rows, err := tx.Query(context.Background(), `select (e->'ID'->>'Subject') || ' episode ' || (e->'ID'->>'Episode')
			from core_obligation_tables, jsonb_array_elements(case when jsonb_typeof(state->'Table'->'Entries') = 'array'
				then state->'Table'->'Entries' else '[]'::jsonb end) e
			where core = 'workflow' and project = $1 and e->'ID'->>'Kind' = $2 and starts_with(e->'ID'->>'Subject', $3)
			order by (e->'ID'->>'Episode')::bigint`, testProject, "step", key+"/")
		if err != nil {
			t.Fatalf("read the step obligations of %s: %v", key, err)
		}
		if owes, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
			t.Fatalf("read the step obligations of %s: %v", key, err)
		}
	})
	return owes
}

// A carried orphan whose previous start was delivered still needs a start or
// core wait in the hand-over's own fact, even while it waits for a slot.
// Merely carrying the open run cannot deliver work to the new generation.
func TestACarriedOrphanWithoutAnOwedStartGetsOneInTheHandoverFact(t *testing.T) {
	t.Parallel()
	pool, admission, engine, run, _ := apartFixture(t)
	ctx := context.Background()
	var rowID, episode int64
	if err := pool.QueryRow(ctx, `select id, (payload->>'owedEffect')::bigint from outbox
		where issue=$1 and kind='supervise' and payload->>'op'='start' and payload->>'role'='merger'
			and coalesce((payload->>'owedEffect')::bigint, 0) > 0 order by id desc limit 1`, apartChild).Scan(&rowID, &episode); err != nil {
		t.Fatalf("read the owed merger start: %v", err)
	}
	// The previous start reached its claim, so its episode closes, but its run
	// remains open while the worker is working.
	if err := store.Transact(pg.InClass(ctx, pg.ClassFacts), testpg.Counted(pool), func(ctx context.Context, tx pgx.Tx) error {
		if err := record.NewStore().FinishOutbox(ctx, tx, rowID, ""); err != nil {
			return err
		}
		return engine.OwedStartFinished(ctx, tx, record.OwedStart{Issue: apartChild, OwedEffect: episode})
	}); err != nil {
		t.Fatalf("deliver the old start: %v", err)
	}
	if owes := stepOwes(t, pool, apartChild); len(owes) != 0 {
		t.Fatalf("after delivery the old run still owes %q, want none", owes)
	}
	inTx(t, pool, func(tx pgx.Tx) {
		records := record.NewStore()
		if err := records.BindSlot(ctx, tx, apartChild, record.SlotBinding{Tree: apartRoot, Generation: run.Ref.Generation(), Task: run.Ref.Place().Task,
			PullRequest: 42, ReviewEntry: 1, Head: "approved-head", ApprovedAt: fixedNow}); err != nil {
			t.Fatal(err)
		}
		root, err := records.Issue(ctx, tx, apartRoot)
		if err != nil || root == nil {
			t.Fatalf("read the root: %+v, %v", root, err)
		}
		until := fixedNow.Add(time.Hour)
		root.Phase, root.Status, root.DispatchStatus, root.LingerUntil = phase.Done, "done", "done", &until
		if err := seedPut(ctx, tx, records, *root); err != nil {
			t.Fatal(err)
		}
		if err := records.ReleaseSlot(ctx, tx, apartRoot); err != nil {
			t.Fatal(err)
		}
		if err := records.PutHandover(ctx, tx, record.Handover{Issue: apartChild, Tree: apartRoot, Generation: root.Generation}); err != nil {
			t.Fatal(err)
		}
	})
	seedSlotted(t, pool, apartFiller, "0")
	applyUnsettled(t, pool, "dispatch", "handover-no-owe", intake.DispatchIssue{Key: apartChild, ResolvedRepo: "acme/widgets",
		Seq: 2, Type: "issue.updated", Status: "todo", Title: "merging child", Parent: apartRoot, Rank: "B",
		HandedOver: true, DaemonActor: true}, engine, admission)
	for _, slot := range slots(t, pool) {
		if slot.Issue == apartChild {
			t.Fatal("the carried orphan took a slot despite the filler")
		}
	}
	if gens, starts := liveStepGenerations(t, pool, apartChild), workerStarts(t, pool, apartChild); !slices.Equal(gens, []uint64{2}) ||
		!slices.Equal(starts, []string{"merger/merging@2"}) {
		t.Fatalf("after the hand-over's own fact: owe generations %v, starts %v; want a generation-2 owe and start", gens, starts)
	}
}
