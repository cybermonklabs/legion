package admit

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// applyRankedFact gives a committed fact the same separate reads as the daemon's reader.
func applyRankedFact(t testing.TB, ctx context.Context, pool store.TxPool, source, id string, fact intake.Fact, handlers ...intake.Handler) (intake.Result, error) {
	t.Helper()
	result, err := intake.ApplyFact(ctx, pool, source, id, fact, handlers...)
	if err == nil && !store.CommitScoped(ctx) {
		for _, h := range handlers {
			if a, ok := h.(*Admission); ok {
				drainRank(t, pool, a)
			}
		}
	}
	return result, err
}

func drainRank(t testing.TB, pool store.TxPool, a *Admission) {
	t.Helper()
	for {
		ask, ok := a.TakeRankAsk()
		if !ok {
			return
		}
		answer := buildTestRank(t, pool, a, ask, record.PriorityFirst)
		applyTestRank(t, pool, a, intake.RankDecisionRead{Ask: ask, Answer: &answer, At: a.now()})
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

func applyTestRank(t testing.TB, pool store.TxPool, a *Admission, fact intake.RankDecisionRead) {
	t.Helper()
	id := fmt.Sprintf("%s:%p:%d", a.project, a, fact.Ask.ID)
	if _, err := intake.ApplyFact(context.Background(), pool, "test-rank", id, fact, a); err != nil {
		t.Fatalf("apply the rank decision: %v", err)
	}
}

// seedFixtureRank gives a test of one particular pass a decision from before that pass.
// It avoids running the separate read's pass and measuring that pass's unrelated repairs.
func seedFixtureRank(t testing.TB, pool store.TxPool, a *Admission) {
	t.Helper()
	ctx := context.Background()
	ask := intake.RankAsk{Project: a.project}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		judged, err := a.finalJudgement(ctx, tx)
		if err != nil {
			return err
		}
		for _, entry := range judged.line {
			if entry.Part == record.PartReturned {
				ask.Returned = append(ask.Returned, entry.Issue.Key)
			} else {
				ask.Starting = append(ask.Starting, entry.Issue.Key)
			}
		}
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
		answer := record.RankDecision{Project: ask.Project, Setting: setting, ReadAt: a.now(), ReadSet: record.RankReadSet{
			Issues: map[string]int64{}, Projects: map[string]int64{ask.Project: 1},
		}}
		var bands [5]record.RankBand
		for i, name := range [...]string{"P0", "P1", "P2", "P3", "none"} {
			bands[i].Band = name
		}
		if setting == record.BoardRankAlone {
			bands[0].Band = "all"
		}
		for part, keys := range [][]string{ask.Returned, ask.Starting} {
			issues := make([]record.Issue, 0, len(keys))
			for _, key := range keys {
				i, err := a.store.Issue(ctx, tx, key)
				if err != nil {
					return answer, err
				}
				if i == nil {
					return answer, fmt.Errorf("no issue %s for the ask", key)
				}
				answer.ReadSet.Issues[key] = i.LastDispatchSeq
				issues = append(issues, *i)
			}
			if part == 1 {
				slices.SortFunc(issues, func(a, b record.Issue) int {
					return cmp.Or(cmp.Compare(a.Rank, b.Rank), cmp.Compare(a.Key, b.Key))
				})
			}
			for _, i := range issues {
				band := 0
				if setting == record.PriorityFirst {
					band = 4
					if priority := i.AdmissionPriority(); priority >= record.P0 && priority <= record.P3 {
						band = int(priority - record.P0)
					}
				}
				if part == 0 {
					bands[band].Returned = append(bands[band].Returned, i.Key)
				} else {
					bands[band].Starting = append(bands[band].Starting, i.Key)
				}
			}
		}
		for _, band := range bands {
			if len(band.Returned)+len(band.Starting) != 0 {
				answer.Bands = append(answer.Bands, band)
			}
		}
		return answer, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return answer
}
