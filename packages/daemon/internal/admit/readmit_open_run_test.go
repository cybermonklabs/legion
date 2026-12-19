package admit

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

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

// A child of a running root starts its first step at generation 1, as admission's promotion starts
// it (workflow.Engine.StartFirstPhase, in a fact's transaction, with the fact's settle): its first
// worker's start is queued, its step's run is open, and the workflow core owes the start. Nobody
// has taken the start yet when the root finishes and lingers, and the root's hand-over carries the
// child into a tree of its own at generation 2 in the step it stands at (admission's readmit with
// carry), whose promotion starts that step's worker again (admission's startMidPhaseMembers,
// workflow.Engine.StartPromotedWorker). Either way the hand-over is taken, the outbox's fact
// (intake.Handover) or the daemon's own todo event (intake.DispatchIssue), the child has its next
// move: its step's worker is started at generation 2, one start carrying its task.
//
// It is ProgressProof's OwesApart route (infra-6532/progress-g2's
// scratch/FindingRoutes/OwesApart.lean): the workflow core reads the open runs and the owed starts of
// every generation, and in the Lean copy a carried start handed to the core inside the
// re-admission's fact finds the old generation's owe, the core makes nothing of it, and the fact's
// settle then ends the old run and its owe. With the re-admission as a workflow-core event the
// re-admission carries the open run to generation 2 (record.Store.CarryOpenRuns) and the core
// carries its owe and its queued start with it (readmitted, carry_owe), so the hand-over's own fact,
// with no pass after it (applyUnsettled), leaves the step's start queued at generation 2. On
// #10082's head that fact's promotion fences the old generation's start, ends the old run and its
// owe, and makes no start; the start came only from the pass admission owes after the fact.
func TestAReadmissionCarryingAnOpenRunStartsItsStepAtTheNewGeneration(t *testing.T) {
	t.Parallel()
	const root, child = "LEGION-208", "LEGION-209"
	for _, tc := range []struct {
		name string
		hand func(t *testing.T, pool *pgxpool.Pool, admission *Admission, engine intake.Handler)
	}{
		{name: "the outbox's hand-over fact", hand: func(t *testing.T, pool *pgxpool.Pool, admission *Admission, engine intake.Handler) {
			applyUnsettled(t, pool, "outbox", "handover", intake.Handover{Issue: child, Tree: root, Generation: 1}, engine, admission)
		}},
		{name: "the daemon's todo event", hand: func(t *testing.T, pool *pgxpool.Pool, admission *Admission, engine intake.Handler) {
			applyUnsettled(t, pool, "dispatch", "handover", intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo",
				Title: child, Parent: root, Rank: "B", HandedOver: true, DaemonActor: true}, engine, admission)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			pool := migratedPool(t)
			admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
			engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(),
				Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, slog.New(slog.NewTextHandler(io.Discard, nil)), workflowtest.Core)
			parent := root
			inTx(t, pool, func(tx pgx.Tx) {
				records := record.NewStore()
				for _, put := range []error{
					seedPut(ctx, tx, records, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: testProject,
						Title: root, Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "A", LastDispatchSeq: 1}),
					seedPut(ctx, tx, records, record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: testProject,
						Title: child, Parent: &parent, Phase: phase.Admitted, Generation: 1, Status: "todo", Rank: "B", LastDispatchSeq: 1}),
				} {
					if put != nil {
						t.Fatalf("seed: %v", put)
					}
				}
			})
			// The child's first step starts at generation 1, in a fact's transaction with its settle.
			if err := store.Transact(pg.InClass(ctx, pg.ClassFacts), testpg.Counted(pool), func(ctx context.Context, tx pgx.Tx) error {
				ctx, settle := intake.OpenSettlers(ctx, engine)
				stored, err := record.NewStore().Issue(ctx, tx, child)
				if err != nil {
					return err
				}
				if err := engine.StartFirstPhase(ctx, tx, *stored, nil); err != nil {
					return err
				}
				return settle(ctx, tx)
			}); err != nil {
				t.Fatalf("start the child's first step: %v", err)
			}
			first := issue(t, pool, child)
			role := carriedFirstRole(t, pool, child)
			t.Logf("generation 1: the child stands in %s, its first step's worker %s; starts %v; open runs %v",
				first.Phase, role, carriedStartRows(t, pool, child), carriedOpenRuns(t, pool, child))
			if first.Phase == phase.Admitted || role == "" || carriedStartsAt(t, pool, child, role, 1) != 1 || len(carriedOpenRuns(t, pool, child)) == 0 {
				t.Fatalf("the child's first step at generation 1: phase %s, worker %q, starts %v, open runs %v; want it at its first step with one start "+
					"of its worker queued and its run open", first.Phase, role, carriedStartRows(t, pool, child), carriedOpenRuns(t, pool, child))
			}
			// The root finishes and lingers, and its hand-over carries the child into a tree of its own.
			until := fixedNow.Add(time.Hour)
			inTx(t, pool, func(tx pgx.Tx) {
				records := record.NewStore()
				stored, err := records.Issue(ctx, tx, root)
				if err != nil || stored == nil {
					t.Fatalf("read the root: %v", err)
				}
				finished := *stored
				finished.Phase, finished.Status, finished.LingerUntil = phase.Done, "done", &until
				if err := seedPut(ctx, tx, records, finished); err != nil {
					t.Fatalf("finish the root: %v", err)
				}
				if err := records.PutHandover(ctx, tx, record.Handover{Issue: child, Tree: root, Generation: 1}); err != nil {
					t.Fatalf("queue the hand-over: %v", err)
				}
			})
			tc.hand(t, pool, admission, engine)
			carried := issue(t, pool, child)
			t.Logf("after the hand-over: the child = tree %s, generation %d, phase %s; starts %v; open runs %v",
				carried.Tree, carried.Generation, carried.Phase, carriedStartRows(t, pool, child), carriedOpenRuns(t, pool, child))
			if carried.Tree != child || carried.Generation != 2 || carried.Phase != first.Phase {
				t.Fatalf("the carried child = tree %s, generation %d, phase %s; want a tree of its own at generation 2 in %s",
					carried.Tree, carried.Generation, carried.Phase, first.Phase)
			}
			if starts := carriedStartsAt(t, pool, child, role, 2); starts != 1 {
				t.Fatalf("starts of the child's %s carrying its task at generation 2 = %d; want one: the carried step has no next move (starts %v, open runs %v)",
					role, starts, carriedStartRows(t, pool, child), carriedOpenRuns(t, pool, child))
			}
			// No owe sits apart from its run (OwesApart): the step's owe and its open run are both of
			// generation 2.
			if gens, runs := liveStepGenerations(t, pool, child), openRunsOf(t, pool, child); len(gens) != 1 || gens[0] != 2 ||
				len(runs) != 1 || runs[0].Ref.Generation() != 2 {
				t.Fatalf("after the hand-over the child's owes are of generations %v and its open runs are %s; want one owe and its run, both of generation 2",
					gens, runWords(runs))
			}
		})
	}
}

// carriedFirstRole is the role of the start carrying a task that key's first step queued: its first
// worker's.
func carriedFirstRole(t *testing.T, pool *pgxpool.Pool, key string) string {
	t.Helper()
	var role string
	if err := pool.QueryRow(context.Background(), `select payload->>'role' from outbox where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'start' and coalesce(payload->>'task', '') <> '' order by id limit 1`, key).Scan(&role); err != nil {
		t.Logf("read the role of %s's first start: %v", key, err)
		return ""
	}
	return role
}

// carriedStartsAt is how many starts of role on key at generation, carrying a task, the outbox
// holds.
func carriedStartsAt(t *testing.T, pool *pgxpool.Pool, key, role string, generation int) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), `select count(*) from outbox where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'start' and payload->>'role' = $2 and (payload->>'generation')::int = $3
		and coalesce(payload->>'task', '') <> ''`, key, role, generation).Scan(&n); err != nil {
		t.Fatalf("count the starts of %s's %s at generation %d: %v", key, role, generation, err)
	}
	return n
}

// carriedStartRows is each supervise start of key in the outbox, as role@generation, and whether it
// carries a task.
func carriedStartRows(t *testing.T, pool *pgxpool.Pool, key string) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select coalesce(payload->>'role', '') || '@' || coalesce(payload->>'generation', '') ||
		case when coalesce(payload->>'task', '') <> '' then ' with a task' else '' end
		from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' order by id`, key)
	if err != nil {
		t.Fatalf("read the starts of %s: %v", key, err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the starts of %s: %v", key, err)
	}
	return got
}

// carriedOpenRuns is each open run of key the record holds (record.Store.OpenRuns), as
// generation/task/role.
func carriedOpenRuns(t *testing.T, pool *pgxpool.Pool, key string) []string {
	t.Helper()
	var got []string
	inTx(t, pool, func(tx pgx.Tx) {
		runs, err := record.NewStore().OpenRuns(context.Background(), tx, []string{key})
		if err != nil {
			t.Fatalf("read the open runs of %s: %v", key, err)
		}
		for _, run := range runs {
			got = append(got, fmt.Sprintf("%d/%s/%s", run.Ref.Generation(), run.Ref.Task(), run.Role))
		}
	})
	return got
}
