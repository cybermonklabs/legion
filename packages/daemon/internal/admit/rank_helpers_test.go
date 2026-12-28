package admit

import (
	"context"
	"encoding/json"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/corerun"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func applyRankedFact(t testing.TB, ctx context.Context, pool store.TxPool, source, id string, fact intake.Fact, handlers ...intake.Handler) (intake.Result, error) {
	t.Helper()
	pool = testpg.ForProject(pool)
	handlers = withTheMirror(handlers)
	applied, through := asTheDaemon(t, ctx, pool, id, fact, handlers)
	result, err := intake.ApplyFact(ctx, pool, source, id, applied, through...)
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
	handlers = withTheMirror(handlers)
	applied, through := asTheDaemon(t, context.Background(), pool, id, fact, handlers)
	if _, err := intake.ApplyFact(context.Background(), pool, source, id, applied, through...); err != nil {
		t.Fatalf("apply %s/%s: %v", source, id, err)
	}
}

func withTheMirror(handlers []intake.Handler) []intake.Handler {
	project := testProject
	for _, h := range handlers {
		switch h := h.(type) {
		case *blockers.Mirror:
			return handlers
		case *Admission:
			project = h.project
		}
	}
	return append([]intake.Handler{blockers.NewMirror(record.NewStore(), project)}, handlers...)
}

func asTheDaemon(t testing.TB, ctx context.Context, pool store.TxPool, id string, fact intake.Fact, handlers []intake.Handler) (intake.Fact, []intake.Handler) {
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
			runner := workflowcore.Runner(pool.(corerun.Pool), workflowcore.New(record.NewStore(), engine)).WithClock(engine)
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
	settleOwedPasses(t, pool, a)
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

func seedOrder(t testing.TB, pool store.TxPool, project string, revision int64, keys ...string) {
	t.Helper()
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into dispatch_issues (key, project, dispatch_seq, status, eligible)
			select key, $1, 0, '', true from unnest($2::text[]) as key on conflict (key) do nothing`, project, keys); err != nil {
			return err
		}
		return record.NewStore().PutRankOrder(ctx, tx, project, revision, keys)
	}); err != nil {
		t.Fatalf("seed Dispatch's committed order %v of %s at revision %d: %v", keys, project, revision, err)
	}
}
