package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testrank"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func fixtureRank(project string, returned, starting, holding, waiting []string, issue func(string) dispatch.IssueSummary) *issues.DeliveryRankDecision {
	ask := intake.RankAsk{Project: project, Returned: returned, Starting: starting, Holding: holding, Waiting: waiting}
	var lookup func(string) testrank.Issue
	if issue != nil {
		lookup = func(key string) testrank.Issue {
			i := issue(key)
			level := i.Priority
			if i.Resolved != nil {
				level = i.Resolved.Priority
			}
			priority, _ := record.DispatchPriority(level)
			return testrank.Issue{Rank: i.Rank, Priority: priority, Seq: i.LastSeq}
		}
	}
	decision := testrank.PriorityDecision(ask, lookup)
	bands := make([]issues.RankBand, len(decision.Bands))
	for i, band := range decision.Bands {
		bands[i] = issues.RankBand(band)
	}
	holders := make([]issues.RankHolder, len(decision.Holders))
	for i, holder := range decision.Holders {
		holders[i] = issues.RankHolder(holder)
	}
	return &issues.DeliveryRankDecision{
		Project: decision.Project, Setting: string(decision.Setting), Bands: bands, First: &decision.First, Holders: holders,
		ReadSet:      issues.RankReadSet(decision.ReadSet),
		HiddenInputs: decision.HiddenInputs, ReadAt: decision.ReadAt,
	}
}

func seedFixtureRank(t *testing.T, pool *store.Pool, project string, returned, starting, waiting []string) {
	t.Helper()
	ctx := t.Context()
	holding, err := store.ReadOnly(ctx, pool, "read fixture slot holders", func(ctx context.Context, tx pgx.Tx) ([]string, error) {
		issues, err := record.NewStore().SlottedIssues(ctx, tx, project)
		if err != nil {
			return nil, err
		}
		keys := make([]string, 0, len(issues))
		for _, issue := range issues {
			keys = append(keys, issue.Key)
		}
		return keys, nil
	})
	if err != nil {
		t.Fatalf("read fixture slot holders: %v", err)
	}
	ask := intake.RankAsk{Project: project, Returned: returned, Starting: starting, Holding: holding, Waiting: slices.Sorted(slices.Values(waiting))}
	decision, err := testrank.Read(ctx, pool, ask)
	if err != nil {
		t.Fatalf("read the initial fixture rank: %v", err)
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutRankState(ctx, tx, project, record.RankState{Decision: decision})
	}); err != nil {
		t.Fatalf("seed the initial fixture rank: %v", err)
	}
}

func startFixtureRankReader(t *testing.T, w *workflowRuntime) {
	t.Helper()
	startFixtureOwedPasses(t, w)
	w.useRankWake()
	ctx, cancel := context.WithCancel(pg.Worker(t.Context(), pg.ClassSupervise))
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.readDeliveryRank(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the rank reader to return", done)
	})
}

func serveFixtureRank(t *testing.T, w http.ResponseWriter, r *http.Request, project string, issue func(string) dispatch.IssueSummary) bool {
	if r.Method != http.MethodPost || r.URL.Path != "/api/v2/projects/"+project+"/delivery-rank" {
		return false
	}
	var ask struct{ Returned, Starting, Holding, Waiting []string }
	if err := json.NewDecoder(r.Body).Decode(&ask); err != nil {
		t.Errorf("read the rank request: %v", err)
		w.WriteHeader(http.StatusBadRequest)
		return true
	}
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(fixtureRank(project, ask.Returned, ask.Starting, ask.Holding, ask.Waiting, issue)); err != nil && !clientGone(r, err) {
		t.Errorf("write the rank decision: %v", err)
	}
	return true
}

func (b *liveDispatch) rankIssue(key string) dispatch.IssueSummary {
	b.mu.Lock()
	defer b.mu.Unlock()
	issue, found := b.issues[key]
	if !found {
		return dispatch.IssueSummary{}
	}
	rank, _ := issue.boardRank()
	out := dispatch.IssueSummary{Rank: rank, LastSeq: b.lastSeq(key)}
	if issue.priority != nil {
		out.Priority = issue.priority.own
		out.Resolved = &dispatch.ResolvedPriority{Priority: issue.priority.resolved, From: issue.priority.from}
	}
	return out
}

func rankFromListing(project string, returned, starting, holding, waiting []string, listed []dispatch.IssueSummary) dispatch.DeliveryRankAnswer {
	byKey := make(map[string]dispatch.IssueSummary, len(listed))
	for _, issue := range listed {
		byKey[issue.Key] = issue
	}
	return dispatch.DeliveryRankAnswer{Decision: fixtureRank(project, returned, starting, holding, waiting, func(key string) dispatch.IssueSummary {
		return byKey[key]
	})}
}

func (d *chainDispatch) DeliveryRank(_ context.Context, project string, returned, starting, holding, waiting []string) (dispatch.DeliveryRankAnswer, error) {
	return rankFromListing(project, returned, starting, holding, waiting, d.listed), nil
}

func (d *listingDispatch) DeliveryRank(_ context.Context, project string, returned, starting, holding, waiting []string) (dispatch.DeliveryRankAnswer, error) {
	return rankFromListing(project, returned, starting, holding, waiting, d.summaries), nil
}

func (d *pilotDispatch) DeliveryRank(_ context.Context, project string, returned, starting, holding, waiting []string) (dispatch.DeliveryRankAnswer, error) {
	return rankFromListing(project, returned, starting, holding, waiting, d.summaries), nil
}

func (d *filteringDispatch) DeliveryRank(_ context.Context, project string, returned, starting, holding, waiting []string) (dispatch.DeliveryRankAnswer, error) {
	return rankFromListing(project, returned, starting, holding, waiting, d.summaries), nil
}

func (d *bootClaimDispatch) DeliveryRank(_ context.Context, project string, returned, starting, holding, waiting []string) (dispatch.DeliveryRankAnswer, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return rankFromListing(project, returned, starting, holding, waiting, d.listing), nil
}

func (d *tickDispatch) DeliveryRank(_ context.Context, project string, returned, starting, holding, waiting []string) (dispatch.DeliveryRankAnswer, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return rankFromListing(project, returned, starting, holding, waiting, d.summaries), nil
}

func (d *repositoryDispatch) DeliveryRank(_ context.Context, project string, returned, starting, holding, waiting []string) (dispatch.DeliveryRankAnswer, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return rankFromListing(project, returned, starting, holding, waiting, d.listed), nil
}

func drainFixtureRank(t *testing.T, pool *store.Pool, a *admit.Admission, client dispatch.Client, handlers ...intake.Handler) {
	t.Helper()
	ctx := pg.Worker(t.Context(), pg.ClassSupervise)
	settleOwedPasses(t, pool, handlers...)
	if err := testrank.Answer(ctx, pool, a, func(ctx context.Context, ask intake.RankAsk) (*record.RankDecision, error) {
		requestedAt := time.Now()
		answer, err := client.DeliveryRank(ctx, ask.Project, ask.Returned, ask.Starting, ask.Holding, ask.Waiting)
		if err != nil {
			return nil, err
		}
		if answer.Decision == nil {
			return nil, fmt.Errorf("no decision in %+v", answer)
		}
		return rankDecisionFromDispatch(answer.Decision, requestedAt), nil
	}, handlers...); err != nil {
		t.Fatal(err)
	}
}

var owedPassDelivery atomic.Uint64

func settleOwedPasses(t testing.TB, pool store.TxPool, handlers ...intake.Handler) {
	t.Helper()
	if err := payOwedPasses(pg.Worker(t.Context(), pg.ClassSupervise), pool, handlers...); err != nil {
		t.Fatal(err)
	}
}

func payOwedPasses(ctx context.Context, pool store.TxPool, handlers ...intake.Handler) error {
	for _, handler := range handlers {
		a, ok := handler.(*admit.Admission)
		if !ok {
			continue
		}
		err := runFixtureOwedPasses(ctx, a, func(ctx context.Context, id string, fact intake.OwedPass) (intake.Result, error) {
			return intake.ApplyFact(ctx, pool, owedPassSource, id, fact, handlers...)
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func runFixtureOwedPasses(ctx context.Context, a *admit.Admission, apply func(context.Context, string, intake.OwedPass) (intake.Result, error)) error {
	for applied := 0; ; applied++ {
		owed, paid, last := a.OwedPasses()
		if owed <= paid {
			return nil
		}
		if applied == 3 {
			return fmt.Errorf("owed passes did not settle: owed %d, paid %d", owed, paid)
		}
		id := fmt.Sprintf("owed-pass:test:%d", owedPassDelivery.Add(1))
		if _, err := apply(ctx, id, intake.OwedPass{Since: last.Began}); err != nil {
			return fmt.Errorf("apply %s: %w", id, err)
		}
	}
}

func startFixtureOwedPasses(t *testing.T, w *workflowRuntime) {
	t.Helper()
	if w.owedPasses != nil {
		return
	}
	w.owedPasses = newOwedPassTimer()
	w.owedRest = testOwedPassRest
	w.admission.UseOwedPassTimer(w.owedPasses)
	owed, _, last := w.admission.OwedPasses()
	w.owedPasses.Owe(owed)
	if !last.Began.IsZero() {
		w.owedPasses.Passed(last)
	}
	ctx, cancel := context.WithCancel(pg.Worker(t.Context(), pg.ClassSupervise))
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.wakeForOwedPasses(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the owed-pass timer to return", done)
	})
}
