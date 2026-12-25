package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

var fixtureOrderRevision atomic.Int64

func seedFixtureOrder(t *testing.T, pool store.TxPool, project string, keys ...string) {
	t.Helper()
	if keys == nil {
		keys = []string{}
	}
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutRankOrder(ctx, tx, project, fixtureOrderRevision.Add(1), keys)
	}); err != nil {
		t.Fatalf("seed the committed order of %s: %v", project, err)
	}
}

func serveFixtureRankOrder(t *testing.T, w http.ResponseWriter, r *http.Request, project string, keys []string) bool {
	if r.Method != http.MethodGet || r.URL.Path != "/api/v2/projects/"+project+"/rank-order" {
		return false
	}
	if keys == nil {
		keys = []string{}
	}
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(dispatch.RankOrder{Project: project, Revision: 1, Keys: keys}); err != nil && !clientGone(r, err) {
		t.Errorf("write the committed order: %v", err)
	}
	return true
}

func orderFromListing(project string, listed []dispatch.IssueSummary) dispatch.RankOrder {
	open := slices.DeleteFunc(slices.Clone(listed), func(issue dispatch.IssueSummary) bool {
		return record.OutOfWorkflow(issue.Status)
	})
	slices.SortStableFunc(open, func(a, b dispatch.IssueSummary) int {
		if a.Rank != b.Rank {
			if a.Rank < b.Rank {
				return -1
			}
			return 1
		}
		if a.Key < b.Key {
			return -1
		}
		return 1
	})
	keys := make([]string, 0, len(open))
	for _, issue := range open {
		keys = append(keys, issue.Key)
	}
	return dispatch.RankOrder{Project: project, Revision: 1, Keys: keys}
}

func (d *chainDispatch) RankOrder(_ context.Context, project string) (dispatch.RankOrder, error) {
	return orderFromListing(project, d.listed), nil
}

func (d *listingDispatch) RankOrder(_ context.Context, project string) (dispatch.RankOrder, error) {
	return orderFromListing(project, d.summaries), nil
}

func (d *pilotDispatch) RankOrder(_ context.Context, project string) (dispatch.RankOrder, error) {
	return orderFromListing(project, d.summaries), nil
}

func (d *filteringDispatch) RankOrder(_ context.Context, project string) (dispatch.RankOrder, error) {
	return orderFromListing(project, d.summaries), nil
}

func (d *bootClaimDispatch) RankOrder(_ context.Context, project string) (dispatch.RankOrder, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return orderFromListing(project, d.listing), nil
}

func (d *tickDispatch) RankOrder(_ context.Context, project string) (dispatch.RankOrder, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return orderFromListing(project, d.summaries), nil
}

func (d *repositoryDispatch) RankOrder(_ context.Context, project string) (dispatch.RankOrder, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return orderFromListing(project, d.listed), nil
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
