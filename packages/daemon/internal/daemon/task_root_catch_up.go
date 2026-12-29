package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

var errTaskRootHistoryPending = errors.New("the independent root's exact lifecycle history is not settled")

type orderedTaskRootKey struct{}

type orderedTaskRoot struct {
	issue record.Issue
	actor string
}

func (o *orderedTaskRoot) advance(next *orderedTaskRoot) {
	if o != nil && next != nil {
		o.issue, o.actor = next.issue, next.actor
	}
}

type independentRootCapture struct {
	queue   *taskIssueQueue
	ordered *orderedTaskRoot
}

func (c independentRootCapture) Apply(context.Context, pgx.Tx, intake.Fact) (intake.Result, error) {
	return intake.Result{}, nil
}

func (c independentRootCapture) OpenFact(ctx context.Context) context.Context {
	return ctx
}

func (c independentRootCapture) SettleFact(ctx context.Context, tx pgx.Tx) error {
	next, err := c.queue.readIndependentRootPin(ctx, tx, c.ordered.issue.Key)
	if err != nil {
		return err
	}
	if next != nil {
		pg.OnCommit(ctx, func() { c.ordered.advance(next) })
	}
	return nil
}

func (q *taskIssueQueue) captureIndependentRoot(ordered *orderedTaskRoot) intake.Handler {
	return independentRootCapture{queue: q, ordered: ordered}
}

func (q *taskIssueQueue) pinIndependentRoot(ctx context.Context, key string) (*orderedTaskRoot, error) {
	var pin *orderedTaskRoot
	options := pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}
	if open, joining := pg.CommitOptions(ctx); joining {
		options = open
	}
	if err := store.TransactWith(ctx, q.work.pool, options, func(ctx context.Context, tx pgx.Tx) error {
		read, err := q.readIndependentRootPin(ctx, tx, key)
		if err != nil {
			return err
		}
		pin = read
		return nil
	}); err != nil {
		return nil, fmt.Errorf("pin the independent root %s before reading its history: %w", key, err)
	}
	return pin, nil
}

func (q *taskIssueQueue) readIndependentRootPin(ctx context.Context, tx pgx.Tx, key string) (*orderedTaskRoot, error) {
	issue, err := q.work.records.Issue(ctx, tx, key)
	if err != nil || issue == nil {
		return nil, err
	}
	by, actor, err := q.work.records.IssueStop(ctx, tx, key)
	if err != nil {
		return nil, err
	}
	if by != issue.StoppedBy {
		return nil, errTaskRootHistoryPending
	}
	return &orderedTaskRoot{issue: *issue, actor: actor}, nil
}

func orderedTaskRootOf(ctx context.Context, key string) *orderedTaskRoot {
	ordered, _ := ctx.Value(orderedTaskRootKey{}).(*orderedTaskRoot)
	if ordered == nil || ordered.issue.Key != key {
		return nil
	}
	return ordered
}

func recordedIndependentRoot(issue *record.Issue, project string) bool {
	return issue != nil && issue.Project == project && claim.IsTreeRoot(issue.Key, issue.Tree) &&
		issue.LastDispatchSeq > 0 && issue.Status != record.DoneStatus && !issue.VerifiedClosedRoot() &&
		(issue.HandoutSeq > 0 || issue.CarriesRun() || issue.Status == "in_progress" || issue.DispatchStatus == "in_progress")
}

func (q *taskIssueQueue) catchUpIndependentRoot(ctx context.Context, snapshot dispatch.WorkflowSnapshot, through int64) (bool, error) {
	if orderedTaskRootOf(ctx, snapshot.Issue) != nil || q.work.records == nil || snapshot.Project != q.work.dispatchProject || !snapshot.Open {
		return false, nil
	}
	pin, err := q.pinIndependentRoot(ctx, snapshot.Issue)
	if err != nil || pin == nil || !recordedIndependentRoot(&pin.issue, snapshot.Project) {
		return false, err
	}
	if !pin.issue.Behind(through) {
		return false, nil
	}
	events, historyErr := intake.ReadTaskIndependentRootHistory(ctx, q.work.dispatch.EventsPage, pin.issue.Key, pin.issue.LastDispatchSeq, through)
	if pin.issue.Parent == nil {
		parentHistory := false
		for _, event := range events {
			if fact, ok := event.Fact.(intake.DispatchIssue); ok && (fact.Parent != "" || event.Change.ParentChanged) {
				parentHistory = true
				break
			}
		}
		if !parentHistory && historyErr == nil {
			return false, nil
		}
	}
	var exactErr error
	readFailed := false
	for i := range events {
		event := &events[i]
		if event.Fact == nil || !event.Change.Resumed && !event.Change.OwnTodo && !event.Change.SessionResume {
			continue
		}
		fact, err := q.readIndependentRootAuthority(ctx, event.Hint)
		if err != nil {
			var unreadable *dispatch.EventLogError
			readFailed = readFailed || !errors.As(err, &unreadable)
			exactErr = errors.Join(exactErr, err)
			continue
		}
		if issue, ok := fact.(intake.DispatchIssue); ok && !claim.KeyOfProject(pin.issue.Project, issue.Key) {
			exactErr = errors.Join(exactErr, fmt.Errorf("Dispatch event %d of %s changed project", event.Hint.Event, pin.issue.Key))
			continue
		}
		event.Fact = fact
	}
	if historyErr != nil || exactErr != nil {
		if len(events) != 0 {
			if err := q.takeIndependentSafetyStops(ctx, pin, events); err != nil {
				return true, err
			}
		}
		var unreadable *dispatch.EventLogError
		if historyErr != nil && !errors.As(historyErr, &unreadable) || readFailed {
			return true, errors.Join(historyErr, exactErr)
		}
		return true, errors.Join(errTaskRootHistoryPending, historyErr, exactErr)
	}
	issues := make([]intake.DispatchIssue, 0, len(events))
	for _, event := range events {
		if fact, ok := event.Fact.(intake.DispatchIssue); ok {
			issues = append(issues, fact)
		}
	}
	if err := store.TransactScoped(ctx, q.work.pool, "settle own writes for the validated independent-root interval", treelock.Exclusive(),
		func(ctx context.Context, tx pgx.Tx) error {
			if err := store.LockAdmission(ctx, tx); err != nil {
				return err
			}
			if err := q.checkIndependentRoot(ctx, tx, pin); err != nil {
				return err
			}
			return intake.SettleOwnWrites(ctx, q.work.pool, pin.issue.Key, pin.issue.LastDispatchSeq, issues, through)
		}); err != nil {
		return true, err
	}
	for i := range events {
		event := &events[i]
		if event.Change.OwnTodo {
			asked, err := q.personMayHaveAskedTodo(ctx, event.Fact.(intake.DispatchIssue))
			if err != nil {
				return true, err
			}
			event.Change.OwnTodo = asked
		}
	}
	var latestStop int64
	var hasClose bool
	for _, event := range events {
		if fact, ok := event.Fact.(intake.DispatchIssue); ok {
			hasClose = hasClose || fact.VerifiedCloseAt != nil
			if event.Change.Parked || event.Change.RemovedLabel {
				latestStop = max(latestStop, fact.Seq)
			}
		}
		if notice, ok := event.Fact.(intake.StopReached); ok {
			latestStop = max(latestStop, notice.Seq)
		}
	}
	if hasClose {
		if err := q.takeIndependentSafetyStops(ctx, pin, events); err != nil {
			return true, err
		}
		return true, q.recoverIndependentRootClose(ctx, snapshot, pin, events, through)
	}
	applyBase := context.WithValue(ctx, orderedTaskRootKey{}, pin)
	for _, event := range events {
		if notice, ok := event.Fact.(intake.StopReached); ok {
			if err := q.applyStopNotice(applyBase, event.Hint.Event, notice); err != nil {
				return true, err
			}
			continue
		}
		fact, ok := event.Fact.(intake.DispatchIssue)
		if !ok {
			continue
		}
		if !pin.issue.Behind(fact.Seq) {
			continue
		}
		applyCtx := applyBase
		fact.TaskRootHistory = &intake.TaskRootHistoryRead{After: pin.issue.LastDispatchSeq, Through: fact.Seq}
		if (event.Change.Resumed || event.Change.OwnTodo || event.Change.SessionResume) && fact.Seq < latestStop {
			write := taskLifecycleWrite(func(ctx context.Context, tx pgx.Tx) error {
				if err := store.LockAdmission(ctx, tx); err != nil {
					return err
				}
				return q.checkIndependentRoot(ctx, tx, pin)
			})
			if _, err := intake.ApplyFact(applyCtx, q.work.pool, "dispatch", intake.DispatchEventID(event.Hint.Event), fact,
				write, q.captureIndependentRoot(pin)); err != nil {
				return true, err
			}
			continue
		}
		if (pin.issue.Phase == phase.Verifying || pin.issue.Phase == phase.Admitted && pin.issue.HandoutSeq > 0) && pin.issue.StoppedBy != "" &&
			(event.Change.Resumed && fact.DispatchUser() != "" || event.Change.OwnTodo) {
			applyCtx = intake.WithTaskIndependentRootProof(applyCtx, &intake.TaskIndependentRootProof{
				Issue: pin.issue.Key, Project: pin.issue.Project, Tree: pin.issue.Tree, Generation: pin.issue.Generation,
				Cursor: pin.issue.LastDispatchSeq, StoppedBy: pin.issue.StoppedBy, StopSeq: pin.issue.StopSeq,
				StopActor: pin.actor, Todo: fact.Seq, Parent: fact.Parent,
			})
		}
		shown := independentEventSnapshot(snapshot, fact)
		if event.Hint.Lifecycle {
			applied, err := q.applyTaskLifecycle(applyCtx, shown, event.Hint, event.Change, fact, false)
			if err != nil {
				return true, err
			}
			if !applied && !event.Change.Parked && !event.Change.RemovedLabel && pin.issue.Behind(fact.Seq) {
				if err := q.applyIndependentObservation(applyCtx, fact, catchUpSource, fmt.Sprintf("refused-todo:%s:%d", fact.Key, fact.Seq)); err != nil {
					return true, err
				}
			}
		} else if err := q.applyIndependentObservation(applyCtx, fact, "dispatch", intake.DispatchEventID(event.Hint.Event)); err != nil {
			return true, err
		}
	}
	if !pin.issue.Behind(through) {
		return true, nil
	}
	return true, store.TransactScoped(ctx, q.work.pool, "settle the independent root's judged history interval", treelock.Exclusive(),
		func(ctx context.Context, tx pgx.Tx) error {
			if err := store.LockAdmission(ctx, tx); err != nil {
				return err
			}
			if err := q.checkIndependentRoot(ctx, tx, pin); err != nil {
				return err
			}
			current, err := q.work.records.Issue(ctx, tx, pin.issue.Key)
			if err != nil || current == nil {
				return err
			}
			current.LastDispatchSeq = through
			if err := q.work.engine.WriteIssue(ctx, tx, *current); err != nil {
				return err
			}
			next, err := q.readIndependentRootPin(ctx, tx, pin.issue.Key)
			if err != nil {
				return err
			}
			if next != nil {
				pg.OnCommit(ctx, func() { pin.advance(next) })
			}
			return nil
		})
}

func (q *taskIssueQueue) readIndependentRootAuthority(ctx context.Context, hint intake.IssueHint) (intake.Fact, error) {
	raw, found, err := q.work.dispatch.IssueEvent(ctx, hint.Issue, hint.Event)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, &dispatch.EventLogError{Seq: hint.Revision,
			Err: fmt.Errorf("Dispatch event %d of %s at revision %d is unavailable", hint.Event, hint.Issue, hint.Revision)}
	}
	fact, err := intake.ReadTaskIssueFact(ctx, func(context.Context, string, int64) (json.RawMessage, bool, error) {
		return raw, true, nil
	}, hint)
	if err != nil {
		return nil, &dispatch.EventLogError{Seq: hint.Revision, Err: err}
	}
	return fact, nil
}

func (q *taskIssueQueue) checkIndependentRoot(ctx context.Context, tx pgx.Tx, ordered *orderedTaskRoot) error {
	current, err := q.work.records.Issue(ctx, tx, ordered.issue.Key)
	if err != nil {
		return err
	}
	_, actor, err := q.work.records.IssueStop(ctx, tx, ordered.issue.Key)
	if err != nil {
		return err
	}
	before := ordered.issue
	if current == nil || current.Key != before.Key || current.Project != before.Project || current.Tree != before.Tree ||
		!claim.IsTreeRoot(current.Key, current.Tree) || current.Generation != before.Generation ||
		current.LastDispatchSeq != before.LastDispatchSeq || current.StoppedBy != before.StoppedBy || current.StopSeq != before.StopSeq ||
		actor != ordered.actor || intake.ParentKey(current.Parent) != intake.ParentKey(before.Parent) {
		return errTaskRootHistoryPending
	}
	return nil
}

func (q *taskIssueQueue) applyIndependentObservation(ctx context.Context, fact intake.DispatchIssue, source, id string) error {
	ordered := orderedTaskRootOf(ctx, fact.Key)
	write := taskLifecycleWrite(func(ctx context.Context, tx pgx.Tx) error {
		if err := store.LockAdmission(ctx, tx); err != nil {
			return err
		}
		return q.checkIndependentRoot(ctx, tx, ordered)
	})
	handlers := append([]intake.Handler{write}, q.lifecycleHandlers...)
	handlers = append(handlers, q.captureIndependentRoot(ordered))
	_, err := intake.ApplyFact(ctx, q.work.pool, source, id, fact, handlers...)
	return err
}

func (q *taskIssueQueue) takeIndependentSafetyStops(ctx context.Context, pin *orderedTaskRoot, events []intake.TaskIndependentRootEvent) error {
	if pin == nil || !recordedIndependentRoot(&pin.issue, q.work.dispatchProject) {
		return nil
	}
	applyBase := context.WithValue(ctx, orderedTaskRootKey{}, pin)
	for _, event := range events {
		if notice, ok := event.Fact.(intake.StopReached); ok {
			if err := q.applyStopNotice(applyBase, event.Hint.Event, notice); err != nil {
				return err
			}
			continue
		}
		fact, ok := event.Fact.(intake.DispatchIssue)
		if !ok || !event.Change.Parked && !event.Change.RemovedLabel {
			continue
		}
		stopCustody, err := q.prepareTaskStop(ctx, fact.Key, event.Hint.Event, fact.Seq, event.Change)
		if err != nil {
			return err
		}
		if stopCustody == nil {
			continue
		}
		if err := store.TransactScoped(ctx, q.work.pool, "take safety custody before independent-root history settles", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
			if err := store.LockAdmission(ctx, tx); err != nil {
				return err
			}
			if err := q.checkIndependentRoot(ctx, tx, pin); err != nil {
				return err
			}
			current, err := stopCustody.mark(ctx, tx, q.work.records)
			if err != nil || current == nil {
				return err
			}
			if len(stopCustody.changed) != 0 {
				ctx, settle := intake.OpenSettlers(stopCustody.context(ctx), q.lifecycleHandlers...)
				if err := q.work.engine.ApplyTaskSafetyStop(ctx, tx, *current, fact); err != nil {
					return err
				}
				if err := settle(ctx, tx); err != nil {
					return err
				}
			}
			next, err := q.readIndependentRootPin(ctx, tx, pin.issue.Key)
			if err != nil {
				return err
			}
			if next != nil {
				pg.OnCommit(ctx, func() { pin.advance(next) })
			}
			return nil
		}); err != nil {
			if errors.Is(err, errTaskStopOutdated) {
				q.work.log.Info("issue worker: a stop older than the issue's current run leaves that run", "issue", fact.Key,
					"seq", fact.Seq, "event_id", intake.DispatchEventID(event.Hint.Event))
				continue
			}
			return err
		}
		if err := q.finishTaskStop(ctx, stopCustody); err != nil {
			return err
		}
	}
	return nil
}

func (q *taskIssueQueue) recoverIndependentRootClose(ctx context.Context, snapshot dispatch.WorkflowSnapshot, pin *orderedTaskRoot,
	events []intake.TaskIndependentRootEvent, through int64,
) error {
	proof, err := intake.ReadTaskIndependentRootRecovery(pin.issue, pin.actor, through, events)
	if err != nil {
		return errors.Join(errTaskRootHistoryPending, err)
	}
	current, err := q.work.taskRootIssueAt(ctx, snapshot.Issue, snapshot.Project, snapshot.Status, snapshot.Revision)
	if err != nil {
		return err
	}
	if !snapshot.Open || !snapshot.Labeled || snapshot.Status != "todo" || !current.HandedOver {
		return errTaskRootHistoryPending
	}
	ctx = intake.WithTaskIndependentRootProof(ctx, proof)
	ctx = intake.WithTaskClosedPeriod(ctx, proof.Recovery)
	ctx = context.WithValue(ctx, orderedTaskRootKey{}, pin)
	todo := proof.Recovery.Issue
	shown := independentEventSnapshot(snapshot, todo)
	applied, err := q.applyTaskLifecycle(ctx, shown, proof.Recovery.Hint, proof.Recovery.Change, todo, false)
	if err != nil {
		return err
	}
	if !applied {
		return errTaskRootHistoryPending
	}
	return nil
}

func (q *taskIssueQueue) applyIndependentClosedPeriod(ctx context.Context, tx pgx.Tx, proof *intake.TaskIndependentRootProof) error {
	first, err := q.work.records.MarkProcessed(ctx, tx, "dispatch", intake.DispatchEventID(proof.Close.Event))
	if err != nil {
		return err
	}
	if first {
		if _, err := intake.ApplyHandlers(ctx, tx, proof.Close.Fact, q.lifecycleHandlers); err != nil {
			return err
		}
	}
	for _, observed := range slices.Concat(proof.Recovery.Failures, proof.Recovery.Retractions) {
		first, err := q.work.records.MarkProcessed(ctx, tx, "dispatch-closed-check-recovery", intake.DispatchEventID(observed.Event))
		if err != nil {
			return err
		}
		if first {
			if err := q.work.engine.KeepClosedCheckFailure(ctx, tx, observed.Fact.(intake.DispatchResultChanged)); err != nil {
				return err
			}
		}
	}
	return nil
}

func independentEventSnapshot(snapshot dispatch.WorkflowSnapshot, fact intake.DispatchIssue) dispatch.WorkflowSnapshot {
	snapshot = missedEventSnapshot(snapshot, fact)
	snapshot.Revision = fact.Seq
	snapshot.Parent = nil
	if fact.Parent != "" {
		snapshot.Parent = &dispatch.WorkflowTaskReference{Issue: fact.Parent}
	}
	return snapshot
}
