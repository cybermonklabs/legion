package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// fixtureRank is the test board's default, with no rank inherited from blocked issues.
func fixtureRank(project string, returned, starting []string, issue func(string) dispatch.IssueSummary) *record.RankDecision {
	d := &record.RankDecision{Project: project, Setting: record.PriorityFirst, ReadAt: time.Now(), ReadSet: record.RankReadSet{Issues: map[string]int64{}, Projects: map[string]int64{project: 1}}}
	var bands [5]record.RankBand
	for i, label := range [...]string{"P0", "P1", "P2", "P3", "none"} {
		bands[i] = record.RankBand{Band: label, Returned: []string{}, Starting: []string{}}
	}
	for part, keys := range [][]string{returned, starting} {
		issues := make([]dispatch.IssueSummary, 0, len(keys))
		for _, key := range keys {
			i := dispatch.IssueSummary{}
			if issue != nil {
				i = issue(key)
			}
			i.Key = key
			d.ReadSet.Issues[key] = i.LastSeq
			issues = append(issues, i)
		}
		if part == 1 {
			slices.SortFunc(issues, func(a, b dispatch.IssueSummary) int {
				return cmp.Or(cmp.Compare(a.Rank, b.Rank), cmp.Compare(a.Key, b.Key))
			})
		}
		for _, i := range issues {
			priority := i.Priority
			if i.Resolved != nil {
				priority = i.Resolved.Priority
			}
			band := 4
			if priority != nil && *priority >= 0 && *priority < 4 {
				band = *priority
			}
			if part == 0 {
				bands[band].Returned = append(bands[band].Returned, i.Key)
			} else {
				bands[band].Starting = append(bands[band].Starting, i.Key)
			}
		}
	}
	d.Bands = []record.RankBand{}
	for _, band := range bands {
		if len(band.Returned)+len(band.Starting) != 0 {
			d.Bands = append(d.Bands, band)
		}
	}
	return d
}

func serveFixtureRank(t *testing.T, w http.ResponseWriter, r *http.Request, project string, issue func(string) dispatch.IssueSummary) bool {
	if r.Method != http.MethodPost || r.URL.Path != "/api/v1/projects/"+project+"/delivery-rank" {
		return false
	}
	var ask struct{ Returned, Starting []string }
	if err := json.NewDecoder(r.Body).Decode(&ask); err != nil {
		t.Errorf("read the rank request: %v", err)
		w.WriteHeader(http.StatusBadRequest)
		return true
	}
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(fixtureRank(project, ask.Returned, ask.Starting, issue)); err != nil && !clientGone(r, err) {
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
	out := dispatch.IssueSummary{Rank: "U", LastSeq: 1}
	if issue.priority != nil {
		out.Priority = issue.priority.own
		out.Resolved = &dispatch.ResolvedPriority{Priority: issue.priority.resolved, From: issue.priority.from}
	}
	return out
}

func rankFromListing(project string, returned, starting []string, listed []dispatch.IssueSummary) dispatch.DeliveryRankAnswer {
	byKey := make(map[string]dispatch.IssueSummary, len(listed))
	for _, issue := range listed {
		byKey[issue.Key] = issue
	}
	return dispatch.DeliveryRankAnswer{Decision: fixtureRank(project, returned, starting, func(key string) dispatch.IssueSummary {
		return byKey[key]
	})}
}

func (d *chainDispatch) DeliveryRank(_ context.Context, project string, returned, starting []string) (dispatch.DeliveryRankAnswer, error) {
	return rankFromListing(project, returned, starting, d.listed), nil
}

func (d *listingDispatch) DeliveryRank(_ context.Context, project string, returned, starting []string) (dispatch.DeliveryRankAnswer, error) {
	return rankFromListing(project, returned, starting, d.summaries), nil
}

func (d *pilotDispatch) DeliveryRank(_ context.Context, project string, returned, starting []string) (dispatch.DeliveryRankAnswer, error) {
	return rankFromListing(project, returned, starting, d.summaries), nil
}

func (d *filteringDispatch) DeliveryRank(_ context.Context, project string, returned, starting []string) (dispatch.DeliveryRankAnswer, error) {
	return rankFromListing(project, returned, starting, d.summaries), nil
}

func (d *bootClaimDispatch) DeliveryRank(_ context.Context, project string, returned, starting []string) (dispatch.DeliveryRankAnswer, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return rankFromListing(project, returned, starting, d.listing), nil
}

func (d *tickDispatch) DeliveryRank(_ context.Context, project string, returned, starting []string) (dispatch.DeliveryRankAnswer, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return rankFromListing(project, returned, starting, d.summaries), nil
}

func (d *repositoryDispatch) DeliveryRank(_ context.Context, project string, returned, starting []string) (dispatch.DeliveryRankAnswer, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return rankFromListing(project, returned, starting, d.listed), nil
}

// drainFixtureRank runs the reader's fact path for tests that do not run the daemon loop.
func drainFixtureRank(t *testing.T, pool *store.Pool, a *admit.Admission, client dispatch.Client, handlers ...intake.Handler) {
	t.Helper()
	ctx := store.ForConcurrentWorker(t.Context())
	for {
		ask, ok := a.TakeRankAsk()
		if !ok {
			return
		}
		answer, err := client.DeliveryRank(ctx, ask.Project, ask.Returned, ask.Starting)
		if err != nil || answer.Decision == nil {
			t.Fatalf("read the fixture's delivery rank: %+v, %v", answer, err)
		}
		id := fmt.Sprintf("rank-fixture:%s:%p:%d", ask.Project, a, ask.ID)
		fact := intake.RankDecisionRead{Ask: ask, Answer: answer.Decision, At: time.Now()}
		if _, err := intake.ApplyFact(ctx, pool, "fixture", id, fact, append(handlers, a)...); err != nil {
			t.Fatalf("apply the fixture's delivery rank: %v", err)
		}
		if got, _ := a.RankDecision(); got != ask.ID {
			t.Fatalf("the fixture's delivery rank for %+v was discarded", ask)
		}
	}
}
