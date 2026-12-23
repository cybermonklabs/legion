package workflow

import (
	"bytes"
	"context"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// ancestorAccepting writes LEGION-100's record at accepting, whose status is needs_review, with
// shown as the status the record last took from Dispatch at seq 12: with shown retro, a person's
// retro the status repair would write needs_review over.
func ancestorAccepting(t *testing.T, pool *pgxpool.Pool, shown string) {
	t.Helper()
	ancestor := issueRecord(t, pool, basisAncestor)
	ancestor.Status, ancestor.DispatchStatus, ancestor.LastDispatchSeq = "needs_review", shown, 12
	seedAt(t, pool, *ancestor, phase.Accepting)
}

// ancestorStatusWrites is each status write of LEGION-100 still queued.
func ancestorStatusWrites(t *testing.T, pool *pgxpool.Pool) []statusRow {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select issue, payload->>'status', payload->>'observedStatus' from outbox
		where kind = $1 and issue = $2 order by id`, string(record.OutboxKindDispatchStatus), basisAncestor)
	if err != nil {
		t.Fatalf("read the status writes of %s: %v", basisAncestor, err)
	}
	defer rows.Close()
	got := []statusRow{}
	for rows.Next() {
		var row statusRow
		if err := rows.Scan(&row.issue, &row.status, &row.observed); err != nil {
			t.Fatalf("scan a status write of %s: %v", basisAncestor, err)
		}
		got = append(got, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the status writes of %s: %v", basisAncestor, err)
	}
	return got
}

// dropPendingSeeds deletes the pending-basis seeds queued for issue.
func dropPendingSeeds(t *testing.T, pool *pgxpool.Pool, issue string) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `delete from outbox where kind = $1 and issue = $2`, string(record.OutboxKindPendingBasisSeed), issue); err != nil {
		t.Fatalf("drop the pending-basis seeds of %s: %v", issue, err)
	}
}

// repairedOnce fails t unless one controller tick through engine queues needs_review over
// LEGION-100's recorded status shown, and nothing else for LEGION-100.
func repairedOnce(t *testing.T, pool *pgxpool.Pool, engine *Engine, shown string) {
	t.Helper()
	applyRefusingNothing(t, pool, engine, intake.ControllerTick{})
	if got, want := ancestorStatusWrites(t, pool), []statusRow{{basisAncestor, "needs_review", shown}}; !slices.Equal(got, want) {
		t.Fatalf("status writes of %s after the tick = %+v, want %+v", basisAncestor, got, want)
	}
}

// finishBetweenReads is the store correctStatuses reads through in the read-order case, where the
// outbox's finish of a set-back and the seed it queues (the daemon's finishUnwritten) commits on a
// connection of its own right after the first of the repair's two reads of the outbox returns,
// rule 7's pending status writes or rule 8's queued seeds, whichever the repair reads first. The
// case hands it to the repair alone, so no other read of the tick reaches it.
type finishBetweenReads struct {
	record.Store
	finish func()
	once   sync.Once
}

func (s *finishBetweenReads) PendingStatusWrites(ctx context.Context, tx pgx.Tx, project string) ([]record.OutboxRow, error) {
	rows, err := s.Store.PendingStatusWrites(ctx, tx, project)
	s.once.Do(s.finish)
	return rows, err
}

func (s *finishBetweenReads) QueuedSeedSteps(ctx context.Context, tx pgx.Tx, project string) (map[record.SeedStep]struct{}, error) {
	queued, err := s.Store.QueuedSeedSteps(ctx, tx, project)
	s.once.Do(s.finish)
	return queued, err
}

// If this test fails because it is brittle, delete it.
// The status repair leaves an issue whose record holds a person's retro alone while a step of
// another root still waits on its request with that step's pending-basis seed queued (rule 8 of
// correctStatuses): LEGION-100 stands at accepting, whose status is needs_review, its record at
// retro, and LEGION-208's spec step waits on its request with the registration's seed queued. The
// tick queues no status write and names LEGION-100 in the run line's seeding list. The seed's
// verdict, applied with its row still in the outbox, ends the wait on the retro; the next tick
// then repairs LEGION-100 and names nobody as seeding.
//
// Each control is repaired at the first tick: the recorded status is no accepted one; the step the
// seed reads has opened; the one waiting step is a root's of another project, whose seed this
// project's queued seeds never hold; and the fence removed, the waiting step's seed no longer
// queued. The read-order case runs the repair as the tick runs it (statusRepairTick), in a fact's
// transaction under the fact lock, on the issues and running roots the tick reads, and commits the
// outbox's finish of a set-back and its seed between correctStatuses' two reads of the outbox: read
// in the repair's order, the pending status writes still hold the set-back and the repair waits;
// read the other way round, neither read holds either row and the repair writes needs_review over
// the retro.
func TestTheStatusRepairWaitsForTheSeedOfAStepWaitingOnAnAncestorShownInRetro(t *testing.T) {
	t.Parallel()
	logging := func(t *testing.T) (*Engine, *bytes.Buffer) {
		t.Helper()
		logged := &bytes.Buffer{}
		return testEngine(config.DesignGateRootIssues, slog.New(slog.NewTextHandler(logged, nil))), logged
	}
	ran := func(t *testing.T, logged *bytes.Buffer, seeding string) {
		t.Helper()
		if want := `msg="workflow: the status repair ran" trigger=tick queued=0 passedOver=[] pending=[] accepting=[] seeding=` + seeding; !strings.Contains(logged.String(), want) {
			t.Fatalf("the tick logged %q, want a line with %q", logged.String(), want)
		}
	}

	t.Run("the waiting step's seed queued", func(t *testing.T) {
		t.Parallel()
		pool, _, apply := registeredPending(t)
		ancestorAccepting(t, pool, "retro")
		engine, logged := logging(t)

		applyRefusingNothing(t, pool, engine, intake.ControllerTick{})
		if got := ancestorStatusWrites(t, pool); len(got) != 0 {
			t.Fatalf("status writes of %s after the tick = %+v, want none while the seed of %s's waiting step is queued", basisAncestor, got, gatedRoot)
		}
		ran(t, logged, "["+basisAncestor+"]")

		apply("seed-retro", seedRead(requestOpen(), intake.AncestorRead{Status: "retro", HandedOver: true}))
		ended(t, pool, retroAct)
		logged.Reset()
		applyRefusingNothing(t, pool, engine, intake.ControllerTick{})
		if got, want := ancestorStatusWrites(t, pool), []statusRow{{basisAncestor, "needs_review", "retro"}}; !slices.Equal(got, want) {
			t.Fatalf("status writes of %s after the tick that follows the end = %+v, want %+v", basisAncestor, got, want)
		}
		if want := `queued=1 passedOver=[] pending=[] accepting=[] seeding=[]`; !strings.Contains(logged.String(), want) {
			t.Fatalf("the tick after the end logged %q, want a line with %q", logged.String(), want)
		}
	})

	t.Run("the recorded status not accepted", func(t *testing.T) {
		t.Parallel()
		pool, _, _ := registeredPending(t)
		ancestorAccepting(t, pool, "in_progress")
		engine, _ := logging(t)
		repairedOnce(t, pool, engine, "in_progress")
	})

	t.Run("the seed's step already opened", func(t *testing.T) {
		t.Parallel()
		pool, _, apply := registeredPending(t)
		apply("seed-approved", currentRead(ancestorReview(intake.DispatchArtifactApproved, 4, 60, "")))
		if gate := gatesOf(t, pool, gatedRoot)[record.DesignStepSpec]; gate.PendingOnBasis() || !record.GateOpen(gate) {
			t.Fatalf("the spec step after the person's approval = %#v, want it open", gate)
		}
		if seeds := pendingSeeds(t, pool, gatedRoot); len(seeds) == 0 {
			t.Fatalf("no pending-basis seed of %s is queued, want the registration's still there", gatedRoot)
		}
		ancestorAccepting(t, pool, "retro")
		engine, _ := logging(t)
		repairedOnce(t, pool, engine, "retro")
	})

	t.Run("only another project's seed", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		seedLiveAncestor(t, pool)
		ancestorAccepting(t, pool, "retro")
		const other = "OTHER-1"
		root := repairIssue(other, other, phase.Admitted, "in_progress", "in_progress")
		root.Project = "OTHER"
		seedIssue(t, pool, root)
		basis := *pendingBasis()
		basis.RegisteredAt = basisEngineNow
		gate := record.PendOnBasis(record.DesignGate{Issue: other, ArtifactID: "artifact-other", LatestVersion: 4}, basis, "ask-100")
		seedGate(t, pool, gate)
		seedOutboxRow(t, pool, other, record.PendingBasisSeedOf(gate, 1))
		engine, _ := logging(t)
		repairedOnce(t, pool, engine, "retro")
	})

	t.Run("the fence removed", func(t *testing.T) {
		t.Parallel()
		pool, _, _ := registeredPending(t)
		dropPendingSeeds(t, pool, gatedRoot)
		ancestorAccepting(t, pool, "retro")
		engine, _ := logging(t)
		repairedOnce(t, pool, engine, "retro")
	})

	t.Run("the finish commits between the two reads", func(t *testing.T) {
		t.Parallel()
		pool, _, _ := registeredPending(t)
		ancestorAccepting(t, pool, "retro")
		// The set-back the outbox finishes without writing, queued over the retro, and the seed
		// its finish queues in the same commit: before the repair, only the set-back is queued.
		seedOutboxRow(t, pool, basisAncestor, record.ReassertStatusWrite("needs_review", "retro", 12))
		setBack := issueOutboxOf(t, pool, basisAncestor, string(record.OutboxKindDispatchStatus))[0].id
		dropPendingSeeds(t, pool, gatedRoot)
		seed, err := record.NewOutboxRow(gatedRoot, theSeed, basisEngineNow)
		if err != nil {
			t.Fatalf("build the seed of %s: %v", gatedRoot, err)
		}
		engine, logged := logging(t)
		records := engine.store
		engine.store = &finishBetweenReads{Store: records, finish: func() {
			seedRecord(t, pool, func(tx pgx.Tx) error {
				if err := records.DropOutboxRows(t.Context(), tx, []int64{setBack}); err != nil {
					return err
				}
				return records.Enqueue(t.Context(), tx, seed)
			})
		}}

		if err := store.Transact(pg.InClass(t.Context(), pg.ClassFacts), testpg.ForProject(pool), func(ctx context.Context, tx pgx.Tx) error {
			if err := testpg.TakeExclusive(ctx, tx); err != nil {
				return err
			}
			issues, err := records.LiveIssues(ctx, tx, engine.cfg.Project)
			if err != nil {
				return err
			}
			running, err := record.ReadRunningRoots(ctx, tx, records, engine.cfg.Project, issues, engine.cfg.Steps)
			if err != nil {
				return err
			}
			return engine.correctStatuses(ctx, tx, issues, running, "tick")
		}); err != nil {
			t.Fatalf("run the status repair: %v", err)
		}

		if got := ancestorStatusWrites(t, pool); len(got) != 0 {
			t.Fatalf("status writes of %s after the repair = %+v, want none: the finish committed between the repair's two reads, and one of them holds the set-back or the seed\nlog %s",
				basisAncestor, got, logged.String())
		}
		if seeds := pendingSeeds(t, pool, gatedRoot); len(seeds) != 1 {
			t.Fatalf("pending-basis seeds of %s after the repair = %#v, want the one the finish queued: the finish did not run", gatedRoot, seeds)
		}
	})
}
