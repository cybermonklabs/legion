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
// before the fact transaction starts. If an answer names a new project, the reader adds it to
// the intake decoder's rank project set and reads again before applying the answer. A taken
// decision narrows that set and sets the expiry. A change of the set replaces it in memory, as
// SetRepositories does the repositories, and makes no JetStream call, so the reader gives it no
// timeout and no retry: the set's one refusal is a key that is no project key, which no retry
// changes.
func (w *workflowRuntime) readDeliveryRank(ctx context.Context) {
	setProjects := w.setRankProjects
	if setProjects == nil && w.consumers != nil {
		setProjects = w.consumers.SetRankProjects
	}
	var decided, expiryID uint64
	var expires, retryRead time.Time
	var ranked []string
	var failures int
	for ctx.Err() == nil {
		if id, decision := w.admission.RankDecision(); id != decided {
			decided, failures, retryRead = id, 0, time.Time{}
			expiryID, expires = id, decision.Deadline()
			if projects := w.foreignRankProjects(decision.ReadSet.Projects); setProjects != nil && !slices.Equal(projects, ranked) {
				if err := setProjects(projects); err != nil {
					w.log.Warn("the intake decoder refused the taken rank decision's projects and keeps its earlier set",
						"projects", projects, "kept", ranked, "error", err)
				} else {
					ranked = projects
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
				var read intake.RankDecisionRead
				read, ranked = w.fetchWatchedDeliveryRank(ctx, ask, setProjects, ranked)
				id := fmt.Sprintf("delivery-rank:%s:%s:%d", ask.Project, w.bootID, ask.ID)
				w.applyRankFact(ctx, id, read)
				if taken, _ := w.admission.RankDecision(); taken != ask.ID {
					failures++
					retryRead = time.Now().Add(backoff.Wait(rankRetryBase, failures))
				}
				continue
			}
		}
		if !waitForRank(ctx, w.rankWake, expires, retryRead) {
			return
		}
	}
}

func (w *workflowRuntime) foreignRankProjects(projects map[string]int64) []string {
	return slices.DeleteFunc(slices.Sorted(maps.Keys(projects)), func(project string) bool {
		return project == w.dispatchProject // the decoder always applies its own project's updates
	})
}

// fetchWatchedDeliveryRank reads ask's decision with ranked, the earlier decision's projects,
// still in the intake decoder's rank set. An answer that names a project outside that set adds
// the project and reads again: the decoder gave no fact for an update of that project before the
// add, so only an answer read once the decoder applies the updates of every project it names can
// stand. A set the intake refuses changes nothing, and the read is unread with a reason that
// names the refused key.
func (w *workflowRuntime) fetchWatchedDeliveryRank(ctx context.Context, ask intake.RankAsk, setProjects func([]string) error, ranked []string) (intake.RankDecisionRead, []string) {
	for {
		read := w.fetchDeliveryRank(ctx, ask)
		if setProjects == nil || read.Answer == nil || ctx.Err() != nil {
			return read, ranked
		}
		var missing []string
		for project := range read.Answer.ReadSet.Projects {
			if _, applied := slices.BinarySearch(ranked, project); project != w.dispatchProject && !applied {
				missing = append(missing, project)
			}
		}
		if len(missing) == 0 {
			return read, ranked
		}
		expanded := slices.Concat(ranked, missing)
		slices.Sort(expanded)
		if err := setProjects(expanded); err != nil {
			unread := intake.RankDecisionRead{Ask: ask, Unread: fmt.Sprintf("The intake decoder refused a project the decision reads: %v", err)}
			w.log.Warn("read delivery rank", "project", ask.Project, "reason", unread.Unread)
			return unread, ranked
		}
		ranked = expanded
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

// fetchDeliveryRank reads the ask's decision from Dispatch. The client's own request timeout
// bounds the call. A Dispatch with no delivery-rank route is the one unread answer whose line
// still moves, in the order before the reader release (record.RankReasonNoRoute,
// record.LineBeforeRank), and each such read logs that once.
func (w *workflowRuntime) fetchDeliveryRank(ctx context.Context, ask intake.RankAsk) intake.RankDecisionRead {
	requestedAt := time.Now()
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
	return &record.RankDecision{
		Project: d.Project, Setting: record.RankSetting(d.Setting), Bands: bands, First: d.First, Holders: holders,
		ReadSet:      record.RankReadSet(d.ReadSet),
		HiddenInputs: d.HiddenInputs, ReadAt: d.ReadAt,
		RequestedAt: requestedAt,
	}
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
