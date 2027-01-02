package admit

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func (a *operation) lockRankState(ctx context.Context, tx pgx.Tx) (record.RankState, error) {
	if err := store.LockAdmission(ctx, tx); err != nil {
		return record.RankState{}, err
	}
	return a.store.RankState(ctx, tx, a.project)
}

func (a *operation) putRankState(ctx context.Context, tx pgx.Tx, state record.RankState) error {
	stood, err := a.lastStands(ctx, tx)
	if err != nil {
		return err
	}
	if err := a.store.PutRankState(ctx, tx, a.project, state); err != nil {
		return err
	}
	if !stood {
		return nil
	}
	read := a.last.passRead
	if read.writes, read.counted, err = a.store.JudgedWrites(ctx, tx); err != nil {
		return err
	}
	a.last = &passJudgement{passRead: read}
	return nil
}

func (a *operation) markBoot(ctx context.Context, tx pgx.Tx) error {
	state, err := a.lockRankState(ctx, tx)
	if err != nil {
		return err
	}
	if state.Unread != nil && state.Unread.Reason == record.RankReasonBoot {
		return nil
	}
	state.Unread = a.unreadFor(state.Unread, record.RankReasonBoot)
	return a.putRankState(ctx, tx, state)
}

func (a *operation) unreadFor(before *record.RankUnread, reason string) *record.RankUnread {
	since := a.now()
	if before != nil {
		since = before.Since
	}
	return &record.RankUnread{Reason: reason, Since: since}
}

func (a *operation) applyOrder(ctx context.Context, tx pgx.Tx, fact intake.Fact) (bool, error) {
	if read, answered := fact.(intake.OrderRead); answered {
		return a.applyOrderRead(ctx, tx, read)
	}
	order, event := fact.(intake.RankOrder)
	if !event || order.Project != a.project {
		return false, nil
	}
	return a.applyRankOrder(ctx, tx, order)
}

// applyRankOrder takes the order of an event. An event can come late, so an order at a revision that the daemon has read
// already changes nothing, except that the daemon's own order counts again after a start.
func (a *operation) applyRankOrder(ctx context.Context, tx pgx.Tx, order intake.RankOrder) (bool, error) {
	state, err := a.lockRankState(ctx, tx)
	if err != nil {
		return false, err
	}
	if stored := state.Decision; stored.Keys() != nil && order.Revision <= stored.Revision() {
		if order.Revision < stored.Revision() || state.Unread == nil || stored.Committed == nil || !slices.Equal(order.Keys, stored.Committed.Keys) {
			return false, nil
		}
	}
	return true, a.putRankState(ctx, tx, record.RankState{Decision: a.committed(order.Revision, order.Keys)})
}

func (a *operation) committed(revision int64, keys []string) *record.RankDecision {
	return &record.RankDecision{Project: a.project, Setting: record.BoardRankAlone,
		Committed: &record.KeyOrder{Revision: revision, Keys: keys}}
}

// applyOrderRead takes what a read of Dispatch gave. The order that the daemon has counts until another one takes its
// place in this transaction: a read that gives none only says why there is nothing newer.
func (a *operation) applyOrderRead(ctx context.Context, tx pgx.Tx, read intake.OrderRead) (bool, error) {
	state, err := a.lockRankState(ctx, tx)
	if err != nil {
		return false, err
	}
	if read.Failed != "" {
		if unread := state.Unread; unread != nil && read.Failed != record.RankReasonNoRoute &&
			(unread.Reason == record.RankReasonBoot || unread.Reason == record.RankReasonNoRoute) {
			return false, nil
		}
		return a.keepRankOrder(ctx, tx, state, read.Failed)
	}
	stored, work := state.Decision, read.Work
	counted := state.Unread == nil && stored.Keys() != nil
	if counted && work.Revision < stored.Revision() {
		return false, nil
	}
	keys := record.StartOrder(work, stored.Keys())
	if keys == nil {
		return a.keepRankOrder(ctx, tx, state, "Dispatch can read no order of the project: "+noOrderReason(*work.Unread))
	}
	decision := a.committed(work.Revision, keys)
	if work.Unread != nil {
		decision = &record.RankDecision{Project: a.project, Setting: record.BoardRankAlone, Ranks: decision.Committed,
			NoOrder: noOrderReason(*work.Unread), ReadAt: a.now()}
	}
	sameSource := counted && stored.NoOrder == decision.NoOrder && (stored.Committed == nil) == (decision.Committed == nil)
	if sameSource && stored.NoNewer == nil && stored.Revision() == work.Revision && slices.Equal(stored.Keys(), keys) {
		return false, nil
	}
	if !sameSource && work.Unread != nil {
		pg.OnCommit(ctx, func() {
			a.log.Warn("admission: Dispatch can read no order of the project, so the ranks in its answer order the line",
				"project", a.project, "reason", decision.NoOrder, "unread_ranks", len(work.Ranks.Unread))
		})
	}
	return !counted || !slices.Equal(stored.Keys(), keys), a.putRankState(ctx, tx, record.RankState{Decision: decision})
}

// keepRankOrder leaves the daemon the order that it has, and says why it has read nothing newer. After a start the order
// counts again once Dispatch has answered, but not by a read that failed.
func (a *operation) keepRankOrder(ctx context.Context, tx pgx.Tx, state record.RankState, reason string) (bool, error) {
	warn := func(what string) {
		pg.OnCommit(ctx, func() { a.log.Warn("admission: "+what, "project", a.project, "reason", reason) })
	}
	if state.Decision.Keys() == nil {
		if state.Unread != nil && state.Unread.Reason == reason {
			return false, nil
		}
		if reason == record.RankReasonNoRoute {
			warn("Dispatch has no route for the order of the project, so the line takes the order of before that route")
		} else {
			warn("the daemon has no order of the project, so nothing starts from the line")
		}
		state.Unread = a.unreadFor(state.Unread, reason)
		return true, a.putRankState(ctx, tx, state)
	}
	kept := *state.Decision
	if state.Unread == nil && kept.NoNewer != nil && kept.NoNewer.Reason == reason {
		return false, nil
	}
	warn("the daemon read no newer order of the project, so the one that it has orders the line")
	kept.NoNewer = a.unreadFor(kept.NoNewer, reason)
	return state.Unread != nil, a.putRankState(ctx, tx, record.RankState{Decision: &kept})
}

func noOrderReason(unread issues.RankUnread) string { return unread.Code + ": " + unread.Reason }
