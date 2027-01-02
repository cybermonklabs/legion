package admit

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/corerun"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testrank"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func applyRankedFact(t testing.TB, ctx context.Context, pool store.TxPool, source, id string, fact intake.Fact, handlers ...intake.Handler) (intake.Result, error) {
	t.Helper()
	pool = testpg.ForProject(pool)
	applied, through := asTheDaemon(t, ctx, pool, id, fact, handlers)
	result, err := intake.ApplyFact(ctx, pool, source, id, applied, append(slices.Clone(through), &lateAdmission{t: t})...)
	if err == nil && !pg.CommitScoped(ctx) {
		for _, h := range handlers {
			if a, ok := h.(*Admission); ok {
				settleAdmission(t, pool, a)
			}
		}
	}
	return result, err
}

func applyUnsettled(t testing.TB, pool store.TxPool, source, id string, fact intake.Fact, handlers ...intake.Handler) {
	t.Helper()
	pool = testpg.ForProject(pool)
	applied, through := asTheDaemon(t, context.Background(), pool, id, fact, handlers)
	if _, err := intake.ApplyFact(context.Background(), pool, source, id, applied, append(slices.Clone(through), &lateAdmission{t: t})...); err != nil {
		t.Fatalf("apply %s/%s: %v", source, id, err)
	}
}

func asTheDaemon(t testing.TB, ctx context.Context, pool store.TxPool, id string, fact intake.Fact, handlers []intake.Handler) (intake.Fact, []intake.Handler) {
	t.Helper()
	return asTheDaemonOn(t, ctx, pool, record.NewStore(), id, fact, handlers)
}

func asTheDaemonOn(t testing.TB, ctx context.Context, pool store.TxPool, records record.Store, id string, fact intake.Fact, handlers []intake.Handler) (intake.Fact, []intake.Handler) {
	t.Helper()
	completion, ok := fact.(intake.HandoffComplete)
	if !ok {
		return fact, handlers
	}
	for _, h := range handlers {
		if engine, ok := h.(*workflow.Engine); ok {
			built, err := routeFact(ctx, pool, completion)
			if err != nil {
				t.Fatalf("build completion %s as the route does: %v", id, err)
			}
			runner := workflowcore.Runner(pool.(corerun.Pool), workflowcore.New(records, engine)).WithClock(engine)
			return built, append([]intake.Handler{workflowcore.Completion(runner, id)}, handlers...)
		}
	}
	return fact, handlers
}

func routeFact(ctx context.Context, pool store.TxPool, fact intake.HandoffComplete) (intake.HandoffComplete, error) {
	if fact.Task == "" {
		if err := store.TransactWith(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			records := record.NewStore()
			issue, err := records.Issue(ctx, tx, fact.Issue)
			if err != nil || issue == nil {
				return err
			}
			stored, err := records.Plan(ctx, tx, issue.Key, issue.Generation)
			if err != nil || stored == nil {
				return err
			}
			run, ran, err := records.RunOfClaim(ctx, tx, issue.Key, issue.Generation, fact.Claim)
			if err != nil {
				return err
			}
			id := run.Ref.Task().String()
			if !ran {
				id, _ = stored.MergingTask()
			}
			if task, ok := stored.TaskOf(id); ok {
				fact.Task = task.Task
			}
			return nil
		}); err != nil {
			return fact, fmt.Errorf("read the task of completion of %s: %w", fact.Issue, err)
		}
	}
	if fact.Serving == 0 {
		fact.Serving = fact.Generation
	}
	if project, ok := fact.Claim.Project(); ok {
		own, err := claim.NewToken(project, fact.Issue, fact.Role)
		fact.OwnClaim = err == nil && own == fact.Claim
	}
	if fact.HandoffRecord != "" && fact.Report == "" {
		report, _ := json.Marshal(map[string]string{"record": fact.HandoffRecord})
		fact.Report = string(report)
	}
	return fact, nil
}

func settleAdmission(t testing.TB, pool store.TxPool, a *Admission) {
	t.Helper()
	pool = testpg.ForProject(pool)
	for {
		settleOwedPasses(t, pool, a)
		drainRank(t, pool, a)
		if owed, paid, _ := a.OwedPasses(); owed <= paid {
			return
		}
	}
}

var owedPassDelivery atomic.Uint64

func settleOwedPasses(t testing.TB, pool store.TxPool, a *Admission) int {
	t.Helper()
	for applied := 0; ; applied++ {
		owed, paid, last := a.OwedPasses()
		if owed <= paid {
			return applied
		}
		if applied == 3 {
			t.Fatalf("%d owed passes left the owed count %d above the count paid, %d", applied, owed, paid)
		}
		applyOwedPass(t, pool, a, last.Began)
	}
}

func applyOwedPass(t testing.TB, pool store.TxPool, a *Admission, since time.Time) {
	t.Helper()
	pool = testpg.ForProject(pool)
	id := fmt.Sprintf("owed-pass:%s:test:%d", a.project, owedPassDelivery.Add(1))
	if _, err := intake.ApplyFact(context.Background(), pool, "owed-pass", id, intake.OwedPass{Since: since}, a); err != nil {
		t.Fatalf("apply the owed pass %s: %v", id, err)
	}
}

func drainRank(t testing.TB, pool store.TxPool, a *Admission) {
	t.Helper()
	if err := testrank.Order(pg.Worker(t.Context(), pg.ClassSupervise), testpg.ForProject(pool), a.project, a); err != nil {
		t.Fatal(err)
	}
}

func readTestRank(t testing.TB, pool store.TxPool, a *Admission) record.RankState {
	t.Helper()
	state, err := store.ReadOnly(context.Background(), pool, "read rank state", func(ctx context.Context, tx pgx.Tx) (record.RankState, error) {
		return a.store.RankState(ctx, tx, a.project)
	})
	if err != nil {
		t.Fatal(err)
	}
	return state
}

func seedFixtureRank(t testing.TB, pool store.TxPool, a *Admission) {
	t.Helper()
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		work, err := testrank.Work(ctx, tx, a.store, a.project)
		if err != nil {
			return err
		}
		return a.store.PutRankState(ctx, tx, a.project, record.RankState{Decision: (&operation{Admission: a}).committed(work.Revision, work.Keys)})
	}); err != nil {
		t.Fatal(err)
	}
}

var orderReadDelivery atomic.Uint64

func applyOrderRead(t testing.TB, pool store.TxPool, a *Admission, read intake.OrderRead) {
	t.Helper()
	id := fmt.Sprintf("%s:%d", a.project, orderReadDelivery.Add(1))
	if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "order-read", id, read, a); err != nil {
		t.Fatalf("apply the read of the order: %v", err)
	}
	settleOwedPasses(t, pool, a)
}
