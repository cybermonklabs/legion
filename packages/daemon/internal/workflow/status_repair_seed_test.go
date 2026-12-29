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

	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
)

func ancestorAccepting(t *testing.T, pool *pgxpool.Pool, shown string) {
	t.Helper()
	ancestor := issueRecord(t, pool, basisAncestor)
	ancestor.Status, ancestor.DispatchStatus, ancestor.LastDispatchSeq = "needs_review", shown, 12
	seedAt(t, pool, *ancestor, phase.Accepting)
}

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

func dropPendingSeeds(t *testing.T, pool *pgxpool.Pool, issue string) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `delete from outbox where kind = $1 and issue = $2`, string(record.OutboxKindPendingBasisSeed), issue); err != nil {
		t.Fatalf("drop the pending-basis seeds of %s: %v", issue, err)
	}
}

func repairedOnce(t *testing.T, pool *pgxpool.Pool, engine *Engine, shown string) {
	t.Helper()
	applyRefusingNothing(t, pool, engine, intake.ControllerTick{})
	if got, want := ancestorStatusWrites(t, pool), []statusRow{{basisAncestor, "needs_review", shown}}; !slices.Equal(got, want) {
		t.Fatalf("status writes of %s after the tick = %+v, want %+v", basisAncestor, got, want)
	}
}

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
