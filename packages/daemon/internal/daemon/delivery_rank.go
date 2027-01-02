package daemon

import (
	"context"
	"errors"
	"fmt"
	"time"

	legionclock "github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/legion/daemon/internal/backoff"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const rankRetryBase = time.Second

func (w *workflowRuntime) readDeliveryRank(ctx context.Context) {
	clock := w.rankReadClock()
	var decided, expiryID uint64
	var expires, retryRead time.Time
	var failures int
	for ctx.Err() == nil {
		if id, decision := w.admission.RankDecision(); id != decided {
			decided, failures, retryRead = id, 0, time.Time{}
			expiryID, expires = id, decision.Deadline()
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
				id := fmt.Sprintf("delivery-rank:%s:%s:%d", ask.Project, w.bootID, ask.ID)
				w.applyRankFact(ctx, id, w.fetchDeliveryRank(ctx, ask))
				if taken, _ := w.admission.RankDecision(); taken != ask.ID {
					failures++
					retryRead = clock.Now().Add(backoff.Wait(rankRetryBase, failures))
				}
				continue
			}
		}
		if !waitForRank(ctx, clock, w.rankWake, expires, retryRead) {
			return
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
	for failures := 1; ctx.Err() == nil; failures++ {
		if _, err := w.applyAdmissionFact(ctx, "delivery-rank", id, fact); err != nil {
			w.log.Warn("apply delivery rank", "event_id", id, "error", err)
			if backoff.Sleep(ctx, backoff.Wait(rankRetryBase, failures)) != nil {
				return
			}
		} else {
			return
		}
	}
}
