package workflow

import (
	"context"
	"maps"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// rememberStatusDecision saves the newest decision and any open requests it supersedes.
// It runs in the transaction that drops the old rows and queues the new count.
func (e *Engine) rememberStatusDecision(ctx context.Context, tx pgx.Tx, key string, row int64, dropped map[int64]record.StatusObservation) error {
	old, err := e.store.StatusReplay(ctx, tx, key)
	if err != nil || old == nil && len(dropped) == 0 {
		return err
	}
	if row == 0 {
		return e.store.SetStatusReplay(ctx, tx, key, nil)
	}
	write, found, err := e.store.QueuedStatusWrite(ctx, tx, row, key)
	if err != nil || !found {
		return err
	}
	pending := make(map[int64]record.StatusObservation)
	if old != nil {
		maps.Copy(pending, old.Pending)
	}
	maps.Copy(pending, dropped)
	return e.store.SetStatusReplay(ctx, tx, key, &record.StatusReplay{Row: row, Write: write, Pending: pending})
}

// replayStatusEcho recognizes a move to a dropped request's target when no live request
// accounts for it. A person's move supersedes any saved decision. A confirmed answer
// names its row; a stream echo carries only the resulting status and sequence.
func (e *Engine) replayStatusEcho(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchIssue) (bool, error) {
	if !fact.StatusMove && fact.Status == issue.DispatchStatus {
		return false, nil
	}
	replay, err := e.store.StatusReplay(ctx, tx, issue.Key)
	if err != nil || replay == nil {
		return false, err
	}
	if !fact.DaemonActor {
		return false, e.store.SetStatusReplay(ctx, tx, issue.Key, nil)
	}
	var landed int64
	for row, sent := range replay.Pending {
		if fact.Status == sent.Status && fact.Seq > sent.Seq && (fact.StatusRow == 0 || fact.StatusRow == row) {
			landed = max(landed, row)
		}
	}
	if landed == 0 {
		return false, nil
	}
	if fact.StatusRow == 0 {
		if issue.StatusOwner != 0 && fact.Status == issue.Status {
			return false, nil
		}
		explained, err := e.store.StatusSendExplains(ctx, tx, issue.Key, fact.Status)
		if err != nil || explained {
			return false, err
		}
	}
	// These requests were fenced before this move on their own issue. They can no
	// longer make a named step after it, even if more than one could have made it.
	for row, sent := range replay.Pending {
		if sent.Seq < fact.Seq {
			delete(replay.Pending, row)
		}
	}
	if fact.Status == replay.Write.Status {
		return false, e.putStatusReplay(ctx, tx, issue.Key, replay)
	}
	if err := e.keepStatus(ctx, tx, issue, fact); err != nil {
		return false, err
	}
	if replay.Row != 0 {
		replay.Echo = fact.Seq
		return true, e.putStatusReplay(ctx, tx, issue.Key, replay)
	}
	return true, e.queueStatusReplay(ctx, tx, issue.Key, replay)
}

// statusDecisionEnded records the answer before the outbox deletes the row. If an echo
// arrived between the last read and this answer, it uses the same replay path as a later echo.
func (e *Engine) statusDecisionEnded(ctx context.Context, tx pgx.Tx, key string, row int64, kept bool) error {
	if row == 0 {
		return nil
	}
	replay, err := e.store.StatusReplay(ctx, tx, key)
	if err != nil || replay == nil || replay.Row != row {
		return err
	}
	if !kept {
		return e.store.SetStatusReplay(ctx, tx, key, nil)
	}
	replay.Row = 0
	if replay.Echo != 0 {
		issue, err := e.store.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		if issue != nil && issue.DispatchStatus != replay.Write.Status {
			return e.queueStatusReplay(ctx, tx, key, replay)
		}
		replay.Echo = 0
	}
	return e.putStatusReplay(ctx, tx, key, replay)
}

func (e *Engine) queueStatusReplay(ctx context.Context, tx pgx.Tx, key string, replay *record.StatusReplay) error {
	issue, err := e.store.Issue(ctx, tx, key)
	if err != nil || issue == nil {
		return err
	}
	write := replay.Write
	// Dispatch judges the saved option against its current links and status groups.
	// Do not resurrect the old row's predictions about its other issues.
	write.Moved, write.After = nil, 0
	write.Generation, write.Entry, write.Returns = 0, 0, 0
	write.ObservedStatus, write.DispatchStatus = issue.DispatchStatus, issue.DispatchStatus
	if write.CallFenced() {
		// The unexplained write is now part of this decision's reading. In
		// particular, the decision's own earlier receipt must not refuse its retry.
		write.ObservedSeq = max(write.ObservedSeq, issue.LastDispatchSeq)
	}
	if issue.Status != write.Status {
		if err := e.countOwnWrite(ctx, tx, *issue, write.Status, false); err != nil {
			return err
		}
	}
	row, err := record.EnqueueCountedStatus(ctx, tx, e.store, key, write, e.now())
	if err != nil {
		return err
	}
	if err := e.store.SetStatusOwner(ctx, tx, key, row, write.UnlinkChildren); err != nil {
		return err
	}
	replay.Row, replay.Echo = row, 0
	return e.putStatusReplay(ctx, tx, key, replay)
}

func (e *Engine) putStatusReplay(ctx context.Context, tx pgx.Tx, key string, replay *record.StatusReplay) error {
	if len(replay.Pending) == 0 && replay.Echo == 0 {
		replay = nil
	}
	return e.store.SetStatusReplay(ctx, tx, key, replay)
}
