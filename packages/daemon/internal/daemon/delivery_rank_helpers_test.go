package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"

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

func storeOrder(t *testing.T, pool store.TxPool, project string, revision int64, keys []string) {
	t.Helper()
	if err := store.Transact(pg.InClass(t.Context(), pg.ClassFacts), pool, func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutRankState(ctx, tx, project, record.RankState{Decision: &record.RankDecision{
			Project: project, Setting: record.BoardRankAlone, Committed: &record.KeyOrder{Revision: revision, Keys: keys},
		}})
	}); err != nil {
		t.Fatalf("store the order of %s: %v", project, err)
	}
}

func seedFixtureRank(t *testing.T, pool *store.Pool, project string) {
	t.Helper()
	work, err := store.ReadOnly(t.Context(), pool, "order the fixture's issues", func(ctx context.Context, tx pgx.Tx) (issues.ProjectWork, error) {
		return testrank.Work(ctx, tx, record.NewStore(), project)
	})
	if err != nil {
		t.Fatalf("order the fixture's issues: %v", err)
	}
	storeOrder(t, pool, project, work.Revision, work.Keys)
}

func startFixtureRankReader(t *testing.T, w *workflowRuntime) {
	t.Helper()
	startFixtureOwedPasses(t, w)
	if w.rankWake == nil {
		w.rankWake = make(chan struct{}, 1)
	}
	startOrderReader(t, w)
}

func startOrderReader(t *testing.T, w *workflowRuntime) {
	t.Helper()
	ctx, cancel := context.WithCancel(pg.Worker(t.Context(), pg.ClassSupervise))
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.rereadRankOrder(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the rank reader to return", done)
	})
}

func asksForRanks(r *http.Request, project string) bool {
	return r.Method == http.MethodGet && r.URL.Path == "/api/internal/projects/"+project+"/work"
}

func serveFixtureRank(t *testing.T, w http.ResponseWriter, r *http.Request, project string) bool {
	if !asksForRanks(r, project) {
		return false
	}
	known := make([]string, 20)
	for i := range known {
		known[i] = fmt.Sprintf("%s-%d", project, i+1)
	}
	writeFixtureWork(t, w, r, issues.ProjectWork{Project: project, Keys: known})
	return true
}

func writeFixtureWork(t *testing.T, w http.ResponseWriter, r *http.Request, work issues.ProjectWork) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(work); err != nil && !clientGone(r, err) {
		t.Errorf("write the work of %s: %v", work.Project, err)
	}
}

// ranksWithoutOrder is what Dispatch answers where it can read no order of the project and has read the rank of each of
// order, but of none of unread.
func ranksWithoutOrder(project string, revision int64, order []string, unread ...string) issues.ProjectWork {
	why := issues.RankUnread{Code: "RANK_BOUND", Reason: "The order was not committed within its bound."}
	ranks := &issues.OpenRanks{Order: []issues.PlacedIssue{}, Unread: []issues.UnreadIssue{}}
	for i, key := range order {
		ranks.Order = append(ranks.Order, issues.PlacedIssue{Issue: key, Rank: i + 1})
	}
	for _, key := range unread {
		ranks.Unread = append(ranks.Unread, issues.UnreadIssue{Issue: key, RankUnread: issues.RankUnread{Code: "RANK_BOUND", Reason: "Its blockers make a cycle."}})
	}
	return issues.ProjectWork{Project: project, Revision: revision, Unread: &why, Ranks: ranks}
}

func (b *liveDispatch) rankedLocked(key string, issue liveDispatchIssue) testrank.Issue {
	rank, _ := issue.boardRank()
	var level *int
	if issue.priority != nil {
		level = issue.priority.resolved
	}
	priority, _ := record.DispatchPriority(level)
	return testrank.Issue{Key: key, Rank: rank, Priority: priority}
}

func workOfListing(project string, listed []dispatch.IssueSummary) issues.ProjectWork {
	ranked := make([]testrank.Issue, 0, len(listed))
	for _, issue := range listed {
		level := issue.Priority
		if issue.Resolved != nil {
			level = issue.Resolved.Priority
		}
		priority, _ := record.DispatchPriority(level)
		ranked = append(ranked, testrank.Issue{Key: issue.Key, Rank: issue.Rank, Priority: priority})
	}
	return issues.ProjectWork{Project: project, Keys: testrank.Keys(ranked)}
}

func (d *chainDispatch) ProjectWork(_ context.Context, project string) (issues.ProjectWork, error) {
	return workOfListing(project, d.listed), nil
}

func (d *listingDispatch) ProjectWork(_ context.Context, project string) (issues.ProjectWork, error) {
	return workOfListing(project, d.summaries), nil
}

func (d *pilotDispatch) ProjectWork(_ context.Context, project string) (issues.ProjectWork, error) {
	return workOfListing(project, d.summaries), nil
}

func (d *filteringDispatch) ProjectWork(_ context.Context, project string) (issues.ProjectWork, error) {
	return workOfListing(project, d.summaries), nil
}

func (d *bootClaimDispatch) ProjectWork(_ context.Context, project string) (issues.ProjectWork, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return workOfListing(project, d.listing), nil
}

func (d *tickDispatch) ProjectWork(_ context.Context, project string) (issues.ProjectWork, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return workOfListing(project, d.summaries), nil
}

func (d *repositoryDispatch) ProjectWork(_ context.Context, project string) (issues.ProjectWork, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return workOfListing(project, d.listed), nil
}

func drainFixtureRank(t *testing.T, pool *store.Pool, project string, client dispatch.Client, handlers ...intake.Handler) {
	t.Helper()
	ctx := pg.Worker(t.Context(), pg.ClassSupervise)
	settleOwedPasses(t, pool, handlers...)
	if err := testrank.Answer(ctx, pool, project, func(ctx context.Context) (issues.ProjectWork, error) {
		return client.ProjectWork(ctx, project)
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
