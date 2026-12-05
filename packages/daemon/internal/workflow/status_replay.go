package workflow

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// rememberStatusDecision runs in the transaction that counts the new decision.
// An earlier attempt can still land whether its row was dropped or is still queued.
func (e *Engine) rememberStatusDecision(ctx context.Context, tx pgx.Tx, call intake.StatusCall, decision callWrite, row int64, dropped []record.DroppedStatusWrite) error {
	key := decision.issue.Key
	replay, err := e.store.StatusReplay(ctx, tx, key)
	if err != nil {
		return err
	}
	pending, err := e.store.StatusAttemptsBefore(ctx, tx, key, row)
	if err != nil {
		return err
	}
	if replay == nil && len(pending) == 0 && !slices.ContainsFunc(dropped, func(d record.DroppedStatusWrite) bool { return d.SentAfter != nil }) {
		return nil
	}
	var write record.StatusWrite
	if row == 0 {
		// A call that needed no Dispatch write still decided to keep the issue in work.
		write = record.OrdinaryStatusWrite("todo", decision.observed, "")
		write.Controller = call.Op == intake.SetStatusCall
		write.ObservedSeq, write.Call, write.Caller = decision.issue.Seq, string(call.Op), call.Caller
	} else {
		var found bool
		write, found, err = e.store.QueuedStatusWrite(ctx, tx, row, key)
		if err != nil || !found {
			return err
		}
	}
	if replay == nil {
		replay = &record.StatusReplay{}
	}
	for _, d := range dropped {
		if d.SentAfter != nil {
			if pending == nil {
				pending = make(map[int64]record.StatusObservation)
			}
			pending[d.Row] = record.StatusObservation{MovedStatus: record.MovedStatus{Issue: key, Status: d.Status}, Seq: *d.SentAfter}
		}
	}
	for id, sent := range pending {
		if replay.Pending == nil {
			replay.Pending = make(map[int64]record.StatusObservation, len(pending))
		}
		replay.Pending[id] = sent
	}
	if row == 0 {
		replay.Previous = nil
	} else if replay.Write.Status != "" {
		replay.Previous = append([]record.StatusDecision{{Row: replay.Row, Write: replay.Write}}, replay.Previous...)
		replay.Previous = slices.DeleteFunc(replay.Previous, func(prior record.StatusDecision) bool {
			return slices.ContainsFunc(dropped, func(d record.DroppedStatusWrite) bool { return prior.Row == d.Row })
		})
	}
	write.Moved = nil // A replay asks Dispatch to plan against its current links.
	replay.Row, replay.Write = row, write
	return e.resumeStatusDecision(ctx, tx, key, replay)
}

// replayStatusEcho recognizes a move an earlier attempt may have written when no live
// request accounts for it. A person's move supersedes any saved decision. A confirmed
// answer names its row; a stream echo carries only the resulting status and sequence.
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
		// A confirmed write at a later sequence fences out earlier requests,
		// even if none of them targeted the status it wrote.
		if fact.StatusRow != 0 && replay.ExpireBefore(fact.Seq) {
			return false, record.SaveStatusReplay(ctx, tx, e.store, issue.Key, replay)
		}
		return false, nil
	}
	if fact.StatusRow == 0 {
		if issue.StatusOwner != 0 && fact.Status == issue.Status {
			return false, nil
		}
		explained, err := e.store.StatusSendExplains(ctx, tx, issue.Key, fact.Status, fact.Seq)
		if err != nil || explained {
			return false, err
		}
	}
	// These requests were fenced before this move on their own issue. They can no
	// longer make a named step after it, even if more than one could have made it.
	replay.ExpireBefore(fact.Seq)
	if replay.Write.Status == "" || fact.Status == replay.Write.Status {
		if len(replay.Previous) > 0 {
			replay.Echo = fact.Seq
		}
		return false, record.SaveStatusReplay(ctx, tx, e.store, issue.Key, replay)
	}
	if err := e.keepStatus(ctx, tx, issue, fact); err != nil {
		return false, err
	}
	if replay.Row != 0 {
		replay.Echo = fact.Seq
		return true, record.SaveStatusReplay(ctx, tx, e.store, issue.Key, replay)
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
	if err != nil || replay == nil {
		return err
	}
	if replay.Row != row {
		for i, prior := range replay.Previous {
			if prior.Row != row {
				continue
			}
			if kept {
				replay.Previous[i].Row = 0
				replay.Previous = replay.Previous[:i+1]
			} else {
				replay.Previous = slices.Delete(replay.Previous, i, i+1)
			}
			return record.SaveStatusReplay(ctx, tx, e.store, key, replay)
		}
		return nil
	}
	switch {
	case kept:
		replay.Row, replay.Previous = 0, nil
	case len(replay.Previous) != 0:
		prior := replay.Previous[0]
		replay.Row, replay.Write = prior.Row, prior.Write
		replay.Previous = replay.Previous[1:]
	default:
		replay.Row, replay.Write, replay.Echo = 0, record.StatusWrite{}, 0
	}
	return e.resumeStatusDecision(ctx, tx, key, replay)
}

func (e *Engine) resumeStatusDecision(ctx context.Context, tx pgx.Tx, key string, replay *record.StatusReplay) error {
	if replay.Row == 0 && replay.Echo != 0 {
		issue, err := e.store.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		if issue != nil && issue.DispatchStatus != replay.Write.Status {
			return e.queueStatusReplay(ctx, tx, key, replay)
		}
		replay.Echo = 0
	}
	return record.SaveStatusReplay(ctx, tx, e.store, key, replay)
}

// A late run sends nothing, but the recorded attempt from an earlier run can still land.
func (e *Engine) rememberLateStatusAttempt(ctx context.Context, tx pgx.Tx, issue *record.Issue, row int64, status string) error {
	if issue == nil {
		return nil
	}
	attempt, _, err := e.store.OutboxAttempt(ctx, tx, row)
	if err != nil || !attempt.Open() {
		return err
	}
	var body struct {
		Seq     int64 `json:"expected_sequence"`
		NoRoute bool  `json:"no_route"`
	}
	if err := json.Unmarshal(attempt.Body, &body); err != nil {
		return err
	}
	if body.NoRoute || body.Seq < issue.LastDispatchSeq {
		return nil
	}
	replay, err := e.store.StatusReplay(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	if replay == nil {
		replay = &record.StatusReplay{}
	}
	if replay.Pending == nil {
		replay.Pending = make(map[int64]record.StatusObservation)
	}
	replay.Pending[row] = record.StatusObservation{MovedStatus: record.MovedStatus{Issue: issue.Key, Status: status}, Seq: body.Seq}
	return record.SaveStatusReplay(ctx, tx, e.store, issue.Key, replay)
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
	write.Generation, write.Entry = 0, 0
	write.ObservedStatus, write.DispatchStatus = issue.DispatchStatus, issue.DispatchStatus
	if write.CallFenced() {
		// The unexplained write is now part of this decision's reading. In
		// particular, the decision's own earlier receipt must not refuse its retry.
		write.ObservedSeq = max(write.ObservedSeq, issue.LastDispatchSeq)
	}
	if issue.Status != write.Status {
		if err := e.countOwnWrite(ctx, tx, *issue, write.Status, false, ReturnOptions{}); err != nil {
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
	return record.SaveStatusReplay(ctx, tx, e.store, key, replay)
}
