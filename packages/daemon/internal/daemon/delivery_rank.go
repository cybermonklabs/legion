package daemon

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	legionclock "github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/legion/daemon/internal/backoff"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const rankRetryBase = time.Second

// rankWorkflowReadBound is the most time a rank pass gives its workflow reads, on the rank clock: as long as the
// Dispatch client gives one request. The reads come before the rank request, so a slow Dispatch holds the request no
// longer than this. The pass judges an issue it had no time to read as unread, and owes its read.
const rankWorkflowReadBound = 10 * time.Second

type heardProjects struct {
	projects []string
	unknown  bool
}

func (h heardProjects) has(project string) bool {
	_, found := slices.BinarySearch(h.projects, project)
	return found && !h.unknown
}

func (w *workflowRuntime) readDeliveryRank(ctx context.Context) {
	clock := w.rankReadClock()
	setProjects := w.setRankProjects
	if setProjects == nil && w.consumers != nil {
		setProjects = w.consumers.SetRankProjects
	}
	var decided, expiryID uint64
	var expires, retryFilters, retryRead time.Time
	var projects []string
	var heard heardProjects
	var failures int
	for ctx.Err() == nil {
		if id, decision := w.admission.RankDecision(); id != decided {
			decided, failures, retryRead = id, 0, time.Time{}
			projects = w.foreignRankProjects(decision.ReadSet.Projects)
			expiryID, expires = id, decision.Deadline()
			if setProjects == nil || !heard.unknown && slices.Equal(projects, heard.projects) {
				retryFilters = time.Time{}
			} else if retryFilters.IsZero() {
				retryFilters = clock.Now()
			}
		}
		if !retryFilters.IsZero() && !clock.Now().Before(retryFilters) {
			retryFilters = time.Time{}
			if heard = w.updateRankProjects(ctx, setProjects, heard, projects); heard.unknown {
				retryFilters = clock.Now().Add(rankRetryBase)
			}
		}
		if !expires.IsZero() && !clock.Now().Before(expires) {
			id := fmt.Sprintf("delivery-rank-expired:%s:%s:%d", w.dispatchProject, w.bootID, expiryID)
			w.applyRankFact(ctx, id, intake.RankExpired{At: expires})
			expires = time.Time{}
			continue
		}
		if !clock.Now().Before(retryRead) {
			retryRead = time.Time{}
			if ask, ok := w.admission.TakeRankAsk(); ok {
				// A decision with hidden inputs expires a fixed time after its request, so the pass reads
				// Dispatch's workflow answers before it asks for the rank: those reads take none of that time.
				judged, err := w.readRankWorkflows(ctx)
				read := err == nil
				if !read {
					w.log.Warn("read the workflow answers before the delivery rank; the pass reads them again", "error", err)
				}
				var answer intake.RankDecisionRead
				answer, heard = w.fetchWatchedDeliveryRank(ctx, ask, setProjects, heard)
				id := fmt.Sprintf("delivery-rank:%s:%s:%d", ask.Project, w.bootID, ask.ID)
				w.applyReadRankFact(ctx, judged, read, id, answer)
				if taken, _ := w.admission.RankDecision(); taken != ask.ID {
					failures++
					retryRead = clock.Now().Add(backoff.Wait(rankRetryBase, failures))
				}
				continue
			}
		}
		if heard.unknown && retryFilters.IsZero() {
			retryFilters = clock.Now().Add(rankRetryBase)
		}
		if !waitForRank(ctx, clock, w.rankWake, expires, retryFilters, retryRead) {
			return
		}
	}
}

func (w *workflowRuntime) foreignRankProjects(projects map[string]int64) []string {
	return slices.DeleteFunc(slices.Sorted(maps.Keys(projects)), func(project string) bool {
		return project == w.dispatchProject
	})
}

func (w *workflowRuntime) updateRankProjects(ctx context.Context, setProjects func(context.Context, []string) error, heard heardProjects, projects []string) heardProjects {
	attempt, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := setProjects(attempt, projects); err != nil {
		if ctx.Err() == nil {
			w.log.Warn("update the rank project's event subjects", "error", err)
		}
		return heardProjects{projects: heard.projects, unknown: true}
	}
	return heardProjects{projects: projects}
}

func (w *workflowRuntime) fetchWatchedDeliveryRank(ctx context.Context, ask intake.RankAsk, setProjects func(context.Context, []string) error, heard heardProjects) (intake.RankDecisionRead, heardProjects) {
	for {
		read := w.fetchDeliveryRank(ctx, ask)
		if setProjects == nil || read.Answer == nil || ctx.Err() != nil {
			return read, heard
		}
		var missing []string
		for project := range read.Answer.ReadSet.Projects {
			if project != w.dispatchProject && !heard.has(project) {
				missing = append(missing, project)
			}
		}
		if len(missing) == 0 {
			return read, heard
		}
		expanded := slices.Concat(heard.projects, missing)
		slices.Sort(expanded)
		if heard = w.updateRankProjects(ctx, setProjects, heard, slices.Compact(expanded)); heard.unknown {
			slices.Sort(missing)
			return intake.RankDecisionRead{Ask: ask, Unread: fmt.Sprintf("The Dispatch consumer cannot hear rank updates for %v yet.", missing)}, heard
		}
	}
}

func waitForRank(ctx context.Context, clock legionclock.Clock, wake <-chan struct{}, deadlines ...time.Time) bool {
	var next time.Time
	for _, at := range deadlines {
		if !at.IsZero() && (next.IsZero() || at.Before(next)) {
			next = at
		}
	}
	var fire <-chan time.Time
	if !next.IsZero() {
		timer := clock.NewTimerAt(next)
		defer timer.Stop()
		fire = timer.C()
	}
	select {
	case <-ctx.Done():
		return false
	case <-wake:
	case <-fire:
	}
	return true
}

func (w *workflowRuntime) fetchDeliveryRank(ctx context.Context, ask intake.RankAsk) intake.RankDecisionRead {
	requestedAt := w.rankReadClock().Now()
	answer, err := w.dispatch.DeliveryRank(ctx, ask.Project, ask.Returned, ask.Starting, ask.Holding, ask.Waiting)
	fact := intake.RankDecisionRead{Ask: ask}
	switch {
	case errors.Is(err, dispatch.ErrNoDeliveryRankRoute):
		fact.Unread = record.RankReasonNoRoute
		w.log.Warn("delivery rank fallback: Dispatch serves no delivery-rank route, so the waiting line takes the order before the reader release",
			"project", ask.Project)
		return fact
	case err != nil:
		fact.Unread = fmt.Sprintf("Dispatch did not answer the read: %v", err)
	case answer.Unread != nil:
		fact.Unread = fmt.Sprintf("Dispatch could not read the decision: %s: %s", answer.Unread.Code, answer.Unread.Reason)
	default:
		fact.Answer = rankDecisionFromDispatch(answer.Decision, requestedAt)
	}
	if fact.Unread != "" {
		w.log.Warn("read delivery rank", "project", ask.Project, "reason", fact.Unread)
	}
	return fact
}

func (w *workflowRuntime) rankReadClock() legionclock.Clock {
	if w.rankClock == nil {
		return legionclock.Real()
	}
	return w.rankClock
}

func rankDecisionFromDispatch(d *issues.DeliveryRankDecision, requestedAt time.Time) *record.RankDecision {
	if d == nil {
		return nil
	}
	var bands []record.RankBand
	if d.Bands != nil {
		bands = make([]record.RankBand, len(d.Bands))
		for i, band := range d.Bands {
			bands[i] = record.RankBand(band)
		}
	}
	var holders []record.RankHolder
	if d.Holders != nil {
		holders = make([]record.RankHolder, len(d.Holders))
		for i, holder := range d.Holders {
			holders[i] = record.RankHolder(holder)
		}
	}
	var revisions *record.RankReadSet
	if d.Revisions != nil {
		converted := record.RankReadSet(*d.Revisions)
		revisions = &converted
	}
	return &record.RankDecision{
		Project: d.Project, Setting: record.RankSetting(d.Setting), Bands: bands, First: orZero(d.First), Holders: holders,
		ReadSet: record.RankReadSet(d.ReadSet), Revisions: revisions,
		HiddenInputs: d.HiddenInputs, ReadAt: d.ReadAt,
		RequestedAt: requestedAt,
	}
}

func orZero[T any](member *T) T {
	if member == nil {
		return *new(T)
	}
	return *member
}

func (w *workflowRuntime) applyRankFact(ctx context.Context, id string, fact intake.Fact) {
	w.applyReadRankFact(ctx, ctx, false, id, fact)
}

// applyReadRankFact applies a rank fact. Where read holds, judged carries the workflow answers read for the fact,
// and the first attempt judges with them; every other attempt reads Dispatch again.
func (w *workflowRuntime) applyReadRankFact(ctx, judged context.Context, read bool, id string, fact intake.Fact) {
	for failures := 1; ctx.Err() == nil; failures++ {
		var err error
		if !read {
			judged, err = w.readRankWorkflows(ctx)
		}
		if err == nil {
			_, err = w.applyAdmissionFact(judged, "delivery-rank", id, fact)
		}
		if err == nil {
			return
		}
		read = false
		w.log.Warn("apply delivery rank", "event_id", id, "error", err)
		if backoff.Sleep(ctx, backoff.Wait(rankRetryBase, failures)) != nil {
			return
		}
	}
}

// readRankWorkflows reads Dispatch's workflow answers for a rank pass within rankWorkflowReadBound.
func (w *workflowRuntime) readRankWorkflows(ctx context.Context) (context.Context, error) {
	reads, cancel := w.rankReadClock().WithTimeout(ctx, rankWorkflowReadBound)
	defer cancel()
	return w.readOwedTaskAdmissionBy(ctx, reads)
}
