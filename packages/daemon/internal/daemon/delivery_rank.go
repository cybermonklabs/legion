package daemon

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	legionclock "github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/legion/daemon/internal/backoff"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const rankRetryBase = time.Second

func (w *workflowRuntime) readDeliveryRank(ctx context.Context) {
	clock := w.rankReadClock()
	setProjects := w.setRankProjects
	if setProjects == nil && w.consumers != nil {
		setProjects = w.consumers.SetRankProjects
	}
	var decided, expiryID uint64
	var expires, retryFilters, retryRead time.Time
	var projects, subscribed []string
	var failures int
	for ctx.Err() == nil {
		if id, decision := w.admission.RankDecision(); id != decided {
			decided, failures, retryRead = id, 0, time.Time{}
			projects = w.foreignRankProjects(decision.ReadSet.Projects)
			expiryID, expires = id, decision.Deadline()
			if setProjects == nil || slices.Equal(projects, subscribed) {
				retryFilters = time.Time{}
			} else if retryFilters.IsZero() {
				retryFilters = clock.Now()
			}
		}
		if !retryFilters.IsZero() && !clock.Now().Before(retryFilters) {
			retryFilters = time.Time{}
			if w.updateRankProjects(ctx, setProjects, projects) != nil {
				retryFilters = clock.Now().Add(rankRetryBase)
			} else {
				subscribed = projects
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
				read, heard := w.fetchWatchedDeliveryRank(ctx, ask, setProjects, subscribed)
				subscribed = heard
				id := fmt.Sprintf("delivery-rank:%s:%s:%d", ask.Project, w.bootID, ask.ID)
				w.applyRankFact(ctx, id, read)
				if taken, _ := w.admission.RankDecision(); taken != ask.ID {
					failures++
					retryRead = clock.Now().Add(backoff.Wait(rankRetryBase, failures))
				}
				continue
			}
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

func (w *workflowRuntime) updateRankProjects(ctx context.Context, setProjects func(context.Context, []string) error, projects []string) error {
	attempt, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	err := setProjects(attempt, projects)
	if err != nil && ctx.Err() == nil {
		w.log.Warn("update the rank project's event subjects", "error", err)
	}
	return err
}

func (w *workflowRuntime) fetchWatchedDeliveryRank(ctx context.Context, ask intake.RankAsk, setProjects func(context.Context, []string) error, subscribed []string) (intake.RankDecisionRead, []string) {
	for {
		read := w.fetchDeliveryRank(ctx, ask)
		if setProjects == nil || read.Answer == nil || ctx.Err() != nil {
			return read, subscribed
		}
		var missing []string
		for project := range read.Answer.ReadSet.Projects {
			if _, heard := slices.BinarySearch(subscribed, project); project != w.dispatchProject && !heard {
				missing = append(missing, project)
			}
		}
		if len(missing) == 0 {
			return read, subscribed
		}
		expanded := slices.Concat(subscribed, missing)
		slices.Sort(expanded)
		if err := w.updateRankProjects(ctx, setProjects, expanded); err != nil {
			slices.Sort(missing)
			return intake.RankDecisionRead{Ask: ask, Unread: fmt.Sprintf("The Dispatch consumer cannot hear rank updates for %v yet.", missing)}, subscribed
		}
		subscribed = expanded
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

func rankDecisionFromDispatch(d *dispatch.RankDecision, requestedAt time.Time) *record.RankDecision {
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
		Project: d.Project, Setting: record.RankSetting(d.Setting), Bands: bands, First: d.First, Holders: holders,
		ReadSet: record.RankReadSet(d.ReadSet), Revisions: revisions,
		HiddenInputs: d.HiddenInputs, ReadAt: d.ReadAt,
		RequestedAt: requestedAt,
	}
}

func (w *workflowRuntime) applyRankFact(ctx context.Context, id string, fact intake.Fact) {
	for failures := 1; ctx.Err() == nil; failures++ {
		if _, err := w.applyRankPass(ctx, id, fact); err != nil {
			w.log.Warn("apply delivery rank", "event_id", id, "error", err)
			if backoff.Sleep(ctx, backoff.Wait(rankRetryBase, failures)) != nil {
				return
			}
		} else {
			return
		}
	}
}

func (w *workflowRuntime) applyRankPass(ctx context.Context, id string, fact intake.Fact) (intake.Result, error) {
	ctx, err := w.readOwedTaskAdmission(ctx)
	if err != nil {
		return intake.Result{}, err
	}
	return w.applyAdmissionFact(ctx, "delivery-rank", id, fact)
}
