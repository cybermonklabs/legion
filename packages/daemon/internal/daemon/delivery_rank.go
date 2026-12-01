package daemon

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/backoff"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const rankRetryBase = time.Second

// readDeliveryRank starts with the ask that boot left, if any. Each Dispatch call finishes
// before the fact transaction starts. Only a taken decision changes the watch and expiry.
func (w *workflowRuntime) readDeliveryRank(ctx context.Context) {
	var decided, expiryID uint64
	var expires, retryFilters, retryRead time.Time
	var projects, subscribed []string
	var failures int
	for ctx.Err() == nil {
		if id, decision := w.admission.RankDecision(); id != decided {
			decided, failures, retryRead = id, 0, time.Time{}
			projects = slices.DeleteFunc(slices.Sorted(maps.Keys(decision.ReadSet.Projects)), func(project string) bool {
				return project == w.dispatchProject // the durable always hears its own project
			})
			expires = time.Time{}
			if slices.Equal(projects, subscribed) {
				retryFilters = time.Time{}
			} else if retryFilters.IsZero() {
				retryFilters = time.Now()
			}
			if decision.HiddenInputs {
				expiryID, expires = id, decision.ReadAt.Add(record.HiddenRankTTL)
			}
		}
		if !retryFilters.IsZero() && !time.Now().Before(retryFilters) {
			retryFilters = time.Time{}
			if w.consumers != nil {
				attempt, cancel := context.WithTimeout(ctx, 5*time.Second)
				err := w.consumers.SetRankProjects(attempt, projects)
				cancel()
				if err != nil && ctx.Err() == nil {
					w.log.Warn("update the rank project's event subjects", "error", err)
					retryFilters = time.Now().Add(rankRetryBase)
				} else if err == nil {
					subscribed = projects
				}
			}
		}
		if !expires.IsZero() && !time.Now().Before(expires) {
			id := fmt.Sprintf("delivery-rank-expired:%s:%s:%d", w.dispatchProject, w.bootID, expiryID)
			w.applyRankFact(ctx, id, intake.RankExpired{At: expires})
			expires = time.Time{}
			continue
		}
		if !time.Now().Before(retryRead) {
			retryRead = time.Time{}
			if ask, ok := w.admission.TakeRankAsk(); ok {
				read := w.fetchDeliveryRank(ctx, ask)
				id := fmt.Sprintf("delivery-rank:%s:%s:%d", ask.Project, w.bootID, ask.ID)
				w.applyRankFact(ctx, id, read)
				if taken, _ := w.admission.RankDecision(); taken != ask.ID {
					failures++
					retryRead = time.Now().Add(backoff.Wait(rankRetryBase, failures))
				}
				continue
			}
		}
		if !waitForRank(ctx, w.rankWake, expires, retryFilters, retryRead) {
			return
		}
	}
}

// waitForRank waits until a commit wakes the reader or the first outstanding deadline passes.
func waitForRank(ctx context.Context, wake <-chan struct{}, deadlines ...time.Time) bool {
	var next time.Time
	for _, at := range deadlines {
		if !at.IsZero() && (next.IsZero() || at.Before(next)) {
			next = at
		}
	}
	var fire <-chan time.Time
	if !next.IsZero() {
		timer := time.NewTimer(time.Until(next))
		defer timer.Stop()
		fire = timer.C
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
	readCtx, cancel := context.WithTimeout(ctx, issueRead)
	defer cancel()
	answer, err := w.dispatch.DeliveryRank(readCtx, ask.Project, ask.Returned, ask.Starting)
	fact := intake.RankDecisionRead{Ask: ask, At: w.clockNow()}
	switch {
	case errors.Is(err, dispatch.ErrNoDeliveryRankRoute):
		fact.Unread = "Dispatch has no delivery-rank route: it runs a release before the reader release"
	case err != nil:
		fact.Unread = fmt.Sprintf("Dispatch did not answer the read: %v", err)
	case answer.Unread != nil:
		fact.Unread = fmt.Sprintf("Dispatch could not read the decision: %s: %s", answer.Unread.Code, answer.Unread.Reason)
	default:
		fact.Answer = answer.Decision
	}
	return fact
}

// applyRankFact retries the fact, not the network call. It keeps the same id if the store
// cannot say whether the transaction committed.
func (w *workflowRuntime) applyRankFact(ctx context.Context, id string, fact intake.Fact) {
	for failures := 1; ctx.Err() == nil; failures++ {
		if _, err := intake.ApplyFact(ctx, w.pool, "delivery-rank", id, fact, w.handlers...); err != nil {
			w.log.Warn("apply delivery rank", "event_id", id, "error", err)
			if backoff.Sleep(ctx, backoff.Wait(rankRetryBase, failures)) != nil {
				return
			}
		} else {
			return
		}
	}
}
