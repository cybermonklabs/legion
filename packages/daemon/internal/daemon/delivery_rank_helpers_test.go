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

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testrank"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// fixtureRank is the test board's default, with no rank inherited from blocked issues.
func fixtureRank(project string, returned, starting, holding, waiting []string, issue func(string) dispatch.IssueSummary) *dispatch.RankDecision {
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
	bands := make([]dispatch.RankBand, len(decision.Bands))
	for i, band := range decision.Bands {
		bands[i] = dispatch.RankBand(band)
	}
	holders := make([]dispatch.RankHolder, len(decision.Holders))
	for i, holder := range decision.Holders {
		holders[i] = dispatch.RankHolder(holder)
	}
	return &dispatch.RankDecision{
		Project: decision.Project, Setting: string(decision.Setting), Bands: bands, First: decision.First, Holders: holders,
		ReadSet:      dispatch.RankReadSet(decision.ReadSet),
		HiddenInputs: decision.HiddenInputs, ReadAt: decision.ReadAt,
	}
}

// seedFixtureRank gives a test of one specific pass the current decision for its input line, of
// whose keys waiting wait for a slot alone (blockers.SlotWaiters). It does not run the rank
// reader's separate admission pass.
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

// startFixtureRankReader runs the rank reader and owed-pass timer in selected-loop fixtures.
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
	if r.Method != http.MethodPost || r.URL.Path != "/api/v1/projects/"+project+"/delivery-rank" {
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

// drainFixtureRank settles the owed pass and runs the rank reader's fact path without daemon loops.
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

// settleOwedPasses runs the admission passes a synchronous fixture owes after its facts commit,
// applying the timer's fact through the same handlers. It may run beside the daemon's timer, which
// a fixture can start too (startFixtureOwedPasses): whichever owed pass takes the fact lock first
// pays the count, and the other runs no pass (admit's applyOwedPass).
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
		for applied := 0; ; applied++ {
			owed, paid, last := a.OwedPasses()
			if owed <= paid {
				break
			}
			if applied == 3 {
				return fmt.Errorf("owed passes did not settle: owed %d, paid %d", owed, paid)
			}
			id := fmt.Sprintf("owed-pass:test:%d", owedPassDelivery.Add(1))
			if _, err := intake.ApplyFact(ctx, pool, owedPassSource, id, intake.OwedPass{Since: last.Began}, handlers...); err != nil {
				return fmt.Errorf("apply %s: %w", id, err)
			}
		}
	}
	return nil
}

// startFixtureOwedPasses supplies the timer to a fixture that starts selected runtime loops.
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
