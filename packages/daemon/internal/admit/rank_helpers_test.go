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
	completion, ok := fact.(intake.HandoffComplete)
	if !ok {
		return fact, withCustody(fact, handlers)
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

func withCustody(fact intake.Fact, handlers []intake.Handler) []intake.Handler {
	if !slices.ContainsFunc(handlers, func(h intake.Handler) bool { _, ok := h.(*workflow.Engine); return ok }) {
		return handlers
	}
	switch fact.(type) {
	case intake.DispatchIssue:
		return append([]intake.Handler{custodyResume{record.NewStore()}}, handlers...)
	case intake.StopReached:
		return append(slices.Clone(handlers), custodyStopNotice{record.NewStore()})
	}
	return handlers
}

type custodyResume struct{ records record.Store }

func (custody custodyResume) Apply(ctx context.Context, tx pgx.Tx, fact intake.Fact) (intake.Result, error) {
	move, ok := fact.(intake.DispatchIssue)
	if !ok {
		return intake.Result{}, nil
	}
	current, err := custody.records.Issue(ctx, tx, move.Key)
	if err != nil || current == nil || current.StoppedBy == "" || !workflow.TodoMoveClearsStop(*current, move) {
		return intake.Result{}, err
	}
	if current.StopSeq == 0 && current.StoppedBy == current.Key && current.LastDispatchSeq > 0 && current.LastDispatchSeq < move.Seq {
		if _, err := custody.records.HoldStopSeq(ctx, tx, current.Key, current.Key, current.LastDispatchSeq); err != nil {
			return intake.Result{}, err
		}
		current.StopSeq = current.LastDispatchSeq
	}
	if !current.TodoClearsHold(move.Seq) {
		return intake.Result{}, nil
	}
	_, err = custody.records.ResumeStopped(ctx, tx, move.Key)
	return intake.Result{}, err
}

type custodyStopNotice struct{ records record.Store }

func (custody custodyStopNotice) Apply(ctx context.Context, tx pgx.Tx, fact intake.Fact) (intake.Result, error) {
	stop, ok := fact.(intake.StopReached)
	if !ok || stop.Seq <= 0 {
		return intake.Result{}, nil
	}
	held, err := custody.records.Issue(ctx, tx, stop.Issue)
	if err != nil || held == nil {
		return intake.Result{}, err
	}
	by := stop.By
	if held.StoppedBy != stop.By {
		if held.StoppedBy == "" || held.StopSeq == 0 {
			return intake.Result{}, nil
		}
		by = held.StoppedBy
	}
	_, err = custody.records.HoldStopSeq(ctx, tx, stop.Issue, by, stop.Seq)
	return intake.Result{}, err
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
	for {
		ask, ok := a.TakeRankAsk()
		if !ok {
			return
		}
		answer := buildTestRank(t, pool, a, ask, record.PriorityFirst)
		applyTestRank(t, pool, a, intake.RankDecisionRead{Ask: ask, Answer: &answer})
		if taken, _ := a.RankDecision(); taken != ask.ID {
			t.Fatalf("fixture's decision for %+v was discarded: %+v", ask, readTestRank(t, pool, a).Unread)
		}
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

var rankFixtureDelivery atomic.Uint64

func applyTestRank(t testing.TB, pool store.TxPool, a *Admission, fact intake.RankDecisionRead) {
	t.Helper()
	pool = testpg.ForProject(pool)
	id := fmt.Sprintf("%s:%d", a.project, rankFixtureDelivery.Add(1))
	if _, err := intake.ApplyFact(context.Background(), pool, "test-rank", id, fact, a); err != nil {
		t.Fatalf("apply the rank decision: %v", err)
	}
}

func seedFixtureRank(t testing.TB, pool store.TxPool, a *Admission) {
	t.Helper()
	ctx := context.Background()
	var ask intake.RankAsk
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		judged, err := (&operation{Admission: a}).finalJudgement(ctx, tx)
		if err != nil {
			return err
		}
		ask = rankAskOf(a.project, judged)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	answer := buildTestRank(t, pool, a, ask, record.PriorityFirst)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return a.store.PutRankState(ctx, tx, a.project, record.RankState{Decision: &answer})
	}); err != nil {
		t.Fatal(err)
	}
}

func buildTestRank(t testing.TB, pool store.TxPool, a *Admission, ask intake.RankAsk, setting record.RankSetting) record.RankDecision {
	t.Helper()
	answer, err := store.ReadOnly(context.Background(), pool, "build fixture's rank decision", func(ctx context.Context, tx pgx.Tx) (record.RankDecision, error) {
		readAt := a.now()
		byKey := make(map[string]testrank.Issue, len(ask.Returned)+len(ask.Starting)+len(ask.Holding))
		for _, keys := range [][]string{ask.Returned, ask.Starting, ask.Holding} {
			for _, key := range keys {
				if _, known := byKey[key]; known {
					continue
				}
				i, err := a.store.Issue(ctx, tx, key)
				if err != nil {
					return record.RankDecision{}, err
				}
				if i == nil {
					return record.RankDecision{}, fmt.Errorf("no issue %s for the ask", key)
				}
				byKey[key] = testrank.Issue{Rank: i.Rank, Priority: i.AdmissionPriority(), Seq: i.LastDispatchSeq}
			}
		}
		return *testrank.Decision(ask, setting, readAt, func(key string) testrank.Issue { return byKey[key] }), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return answer
}
