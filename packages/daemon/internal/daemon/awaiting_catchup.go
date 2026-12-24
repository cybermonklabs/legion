package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/httpoutage"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

type catchUpRoot struct {
	issue     record.Issue
	gates     []record.DesignGate
	cursor    int64
	hasCursor bool
	mirrored  map[string]bool
}

const (
	catchUpAttempts   = 3
	catchUpRetryDelay = 2 * time.Second
)

func (w *workflowRuntime) slottedIssues(ctx context.Context, tx pgx.Tx) (map[string]struct{}, error) {
	slots, err := w.records.Slots(ctx, tx)
	if err != nil {
		return nil, fmt.Errorf("list admission slots: %w", err)
	}
	slotted := make(map[string]struct{}, len(slots))
	for _, slot := range slots {
		slotted[slot.Issue] = struct{}{}
	}
	return slotted, nil
}

func (w *workflowRuntime) holdForCatchUp(ctx context.Context, tx pgx.Tx) error {
	if w.dispatch == nil {
		return nil
	}
	issues, err := w.records.Issues(ctx, tx)
	if err != nil {
		return fmt.Errorf("list the roots to catch up: %w", err)
	}
	gates, err := w.rootGates(ctx, tx, issues)
	if err != nil {
		return err
	}
	slotted, err := w.slottedIssues(ctx, tx)
	if err != nil {
		return err
	}
	var keys []string
	for _, issue := range issues {
		_, holds := slotted[issue.Key]
		if _, done := w.caughtUp[caughtUpKey(issue)]; record.CatchesUp(issue, gates[issue.Key], holds) && !done {
			keys = append(keys, issue.Key)
		}
	}
	w.admission.HoldForCatchUp(keys...)
	return nil
}

func (w *workflowRuntime) rootGates(ctx context.Context, tx pgx.Tx, issues []record.Issue) (map[string]record.TreeGate, error) {
	gates, err := record.ReadTreeGates(ctx, tx, w.records, issues, w.gatedSteps)
	if err != nil {
		return nil, fmt.Errorf("read the design gates of the roots to catch up: %w", err)
	}
	return gates, nil
}

func caughtUpKey(issue record.Issue) string {
	return issue.Key + "/generation-" + strconv.FormatUint(issue.Generation, 10)
}

func (w *workflowRuntime) catchUpAwaiting(ctx context.Context) error {
	if w.dispatch == nil {
		return nil
	}
	var roots []catchUpRoot
	listing, cancel := context.WithTimeout(ctx, bootTimeoutOf(ctx))
	err := store.TransactWith(listing, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		issues, err := w.records.Issues(ctx, tx)
		if err != nil {
			return err
		}
		gates, err := w.rootGates(ctx, tx, issues)
		if err != nil {
			return err
		}
		slotted, err := w.slottedIssues(ctx, tx)
		if err != nil {
			return err
		}
		for _, issue := range issues {
			if _, holds := slotted[issue.Key]; !record.CatchesUp(issue, gates[issue.Key], holds) {
				continue
			}
			root := catchUpRoot{issue: issue, mirrored: map[string]bool{}}
			for _, step := range record.DesignSteps {
				if gate, ok := gates[issue.Key].Rows[step]; ok {
					root.gates = append(root.gates, gate)
				}
			}
			if root.cursor, root.hasCursor, err = w.records.CaughtUpSeq(ctx, tx, issue.Key); err != nil {
				return err
			}
			if len(root.gates) > 0 {
				asks, err := w.records.RootAsks(ctx, tx, []string{issue.Key})
				if err != nil {
					return err
				}
				for _, ask := range asks[issue.Key] {
					for _, gate := range root.gates {
						if ask.GateRequestOf(gate.ArtifactID) {
							root.mirrored[gate.ArtifactID] = true
						}
					}
				}
			}
			roots = append(roots, root)
		}
		return nil
	})
	cancel()
	if err != nil {
		if ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
			return &dispatch.TransientError{Err: fmt.Errorf("list the roots to catch up: %w", err)}
		}
		return fmt.Errorf("list the roots to catch up: %w", err)
	}
	if w.caughtUp == nil {
		w.caughtUp = map[string]struct{}{}
	}
	reading := make(map[string]struct{}, len(roots))
	for _, root := range roots {
		reading[root.issue.Key] = struct{}{}
	}
	for _, key := range w.admission.CatchUpHeld() {
		if _, ok := reading[key]; !ok {
			w.admission.ReleaseCatchUp(key)
		}
	}
	for _, root := range roots {
		done := caughtUpKey(root.issue)
		if _, ok := w.caughtUp[done]; ok {
			continue
		}
		if err := w.catchUpWithRetries(ctx, root); err != nil {
			return err
		}
		w.caughtUp[done] = struct{}{}
	}
	return nil
}

func (w *workflowRuntime) catchUpAttempt(parent context.Context) func(context.Context) error {
	return catchUpAttemptOf(parent, w.catchUpAwaiting)
}

func (w *workflowRuntime) checkStatesAttempt(parent context.Context) func(context.Context) error {
	return catchUpAttemptOf(parent, w.catchUpCheckStates)
}

func catchUpAttemptOf(parent context.Context, catchUp func(context.Context) error) func(context.Context) error {
	return func(attempt context.Context) error {
		err := catchUp(attempt)
		if err != nil && parent.Err() == nil &&
			errors.Is(attempt.Err(), context.DeadlineExceeded) &&
			errors.Is(err, context.DeadlineExceeded) && !dispatch.TransportRefusal(err) {
			return &dispatch.TransientError{Err: fmt.Errorf("the catch-up attempt reached its own bound while the daemon runs: %w", err)}
		}
		return err
	}
}

func (w *workflowRuntime) catchUpWithRetries(ctx context.Context, root catchUpRoot) error {
	skipped, err := w.readWithRetries(ctx, root.issue.Key, "a root", func(attempt context.Context) error { return w.catchUpRoot(attempt, root) })
	if !skipped {
		return err
	}
	return w.finishCatchUp(ctx, root, 0)
}

func (w *workflowRuntime) readWithRetries(ctx context.Context, key, what string, read func(context.Context) error) (bool, error) {
	bound := w.catchUpRootTimeout
	if bound == 0 {
		bound = bootTimeoutOf(ctx)
	}
	delay := w.catchUpRetryDelay
	if delay == 0 {
		delay = catchUpRetryDelay
	}
	for attempt := 1; ; attempt++ {
		attemptCtx, cancel := context.WithTimeout(ctx, bound)
		err := read(attemptCtx)
		cancel()
		refusal, answered := dispatchAnswered(err)
		switch {
		case ctx.Err() != nil:
			if dispatch.TransportRefusal(err) {
				return false, errors.Join(ctx.Err(), err)
			}
			return false, ctx.Err()
		case err == nil:
			return false, nil
		case dispatch.TransportRefusal(err):
			return false, err
		case answered && httpoutage.Is(refusal.Status) && attempt < catchUpAttempts:
			w.log.Warn("boot catch-up reads "+what+" again after Dispatch refused it", "issue", key, "attempt", attempt, "error", err)
			select {
			case <-ctx.Done():
				return false, ctx.Err()
			case <-time.After(delay):
			}
			continue
		case answered:
			w.log.Error("boot catch-up skipped "+what+" Dispatch keeps refusing; its live events still reach it", "issue", key,
				"status", refusal.Status, "attempts", attempt, "error", err)
			return true, nil
		case dispatch.Unreachable(err):
			return false, err
		case errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled):
			return false, &dispatch.TransientError{Err: fmt.Errorf("catch up %s: %w", key, err)}
		}
		w.log.Warn("boot catch-up skipped "+what+" it could not read; its live events still reach it", "issue", key, "error", err)
		return true, nil
	}
}

func dispatchAnswered(err error) (*dispatch.Error, bool) {
	var transient *dispatch.TransientError
	var refusal *dispatch.Error
	if err == nil || errors.As(err, &transient) || !errors.As(err, &refusal) {
		return nil, false
	}
	return refusal, true
}

func (w *workflowRuntime) catchUpRoot(ctx context.Context, root catchUpRoot) error {
	current, err := w.dispatch.IssueRow(ctx, root.issue.Key)
	if err != nil {
		return fmt.Errorf("read the latest sequence of %s: %w", root.issue.Key, err)
	}
	through := current.LastSeq
	bindErr := w.bindGateRequest(ctx, root, through)
	if from, replay := catchUpFrom(root); replay && through > from {
		read, failed, err := w.catchUpWindow(ctx, root, from)
		if err != nil {
			return errors.Join(bindErr, err)
		}
		through = max(through, read)
		if failed > 0 {
			through = failed - 1
		}
	}
	if bindErr != nil {
		return bindErr
	}
	return w.finishCatchUp(ctx, root, through)
}

func catchUpFrom(root catchUpRoot) (int64, bool) {
	switch {
	case !root.hasCursor:
		return 0, false
	case root.cursor > 0:
		return root.cursor, true
	}
	return root.issue.HandoutSeq, true
}

func (w *workflowRuntime) bindGateRequest(ctx context.Context, root catchUpRoot, since int64) error {
	if since <= 0 {
		return nil
	}
	for _, gate := range root.gates {
		if root.mirrored[gate.ArtifactID] {
			continue
		}
		approval, err := w.dispatch.Approval(ctx, gate.ArtifactID)
		if err != nil {
			return fmt.Errorf("read the approval of %s for %s: %w", gate.ArtifactID, root.issue.Key, err)
		}
		if approval.AskID == "" {
			continue
		}
		fact := intake.GateRequestFound{Issue: root.issue.Key, Generation: root.issue.TreeRun(), ArtifactID: gate.ArtifactID,
			RequestAsk: approval.AskID, WaitsOnAgent: approval.WaitingOn == "agent", Since: since}
		if err := w.applyCatchUp(ctx, fmt.Sprintf("gate-request:%s:%d:%s:%d", root.issue.Key, root.issue.TreeRun(), approval.AskID, since), fact); err != nil {
			return err
		}
	}
	return nil
}

func (w *workflowRuntime) catchUpWindow(ctx context.Context, root catchUpRoot, from int64) (read, failed int64, err error) {
	events, err := w.dispatch.EventsAfter(ctx, root.issue.Key, from)
	if err != nil {
		return 0, 0, fmt.Errorf("read the events of %s after %d: %w", root.issue.Key, from, err)
	}
	type windowEvent struct {
		raw        json.RawMessage
		seq        int64
		kind       string
		id         string
		dispatchID int64
	}
	var window []windowEvent
	var ids []string
	for _, event := range events {
		var header struct {
			ID   int64  `json:"id"`
			Seq  int64  `json:"seq"`
			Type string `json:"type"`
		}
		if err := json.Unmarshal(event, &header); err != nil {
			return 0, 0, fmt.Errorf("read the events of %s: %w", root.issue.Key, err)
		}
		read = max(read, header.Seq)
		switch header.Type {
		case "ask.opened", "ask.answered", "ask.resolved", "ask.handed_back", "ask.edited", "comment.created", "comment.answered",
			"artifact.version", "artifact.approved", "artifact.changes_requested", "artifact.digest":
		default:
			continue
		}
		id := fmt.Sprintf("event:%s:%d:%d", root.issue.Key, root.issue.Generation, header.Seq)
		window = append(window, windowEvent{raw: event, seq: header.Seq, kind: header.Type, id: id, dispatchID: header.ID})
		ids = append(ids, catchUpEventID(id))
	}
	applied, err := intake.Applied(ctx, w.pool, catchUpSource, ids)
	if err != nil {
		return 0, 0, fmt.Errorf("read which events of %s the catch-up applied: %w", root.issue.Key, err)
	}
	for _, event := range window {
		if applied[catchUpEventID(event.id)] {
			continue
		}
		fact, unread, err := intake.DecodeDispatchEvent(w.dispatchProject, root.issue.Key, event.raw)
		if err != nil {
			w.log.Warn("boot catch-up passed over an event it could not read", "issue", root.issue.Key, "seq", event.seq, "type", event.kind, "error", err)
			continue
		}
		if len(unread) > 0 {
			w.log.Warn("boot catch-up read an event with fields it took as unknown", "issue", root.issue.Key, "seq", event.seq, "type", event.kind, "unread", unread)
		}
		if fact == nil {
			continue
		}
		// Reviews and other facts that need no live preparation also mark their Dispatch id,
		// so later live delivery skips read-back. Issue facts need repository and status
		// preparation and must not receive that mark from an unprepared catch-up.
		apply := ctx
		if !preparedLive(fact) {
			apply = intake.WithDispatchMark(ctx, event.dispatchID)
		}
		if err := w.applyCatchUp(apply, event.id, fact); err != nil {
			if ctx.Err() != nil {
				return 0, 0, err
			}
			w.log.Error("boot catch-up failed to apply an event, and reads it again at the next boot", "issue", root.issue.Key, "seq", event.seq, "type", event.kind, "error", err)
			if failed == 0 || event.seq < failed {
				failed = event.seq
			}
		}
	}
	return read, failed, nil
}

func (w *workflowRuntime) finishCatchUp(ctx context.Context, root catchUpRoot, through int64) error {
	w.admission.ReleaseCatchUp(root.issue.Key)
	fact := intake.CatchUpApplied{Issue: root.issue.Key, Through: through}
	if err := w.applyCatchUp(ctx, fmt.Sprintf("caught-up:%s:%d:%d:%s", root.issue.Key, root.issue.Generation, through, w.bootID), fact); err != nil {
		w.admission.HoldForCatchUp(root.issue.Key)
		return err
	}
	return nil
}

const catchUpSource = "daemon"

func catchUpEventID(eventID string) string { return "awaiting-catch-up:" + eventID }

func (w *workflowRuntime) applyCatchUp(ctx context.Context, eventID string, fact intake.Fact) error {
	if _, err := intake.ApplyFact(ctx, w.pool, catchUpSource, catchUpEventID(eventID), fact, w.handlers...); err != nil {
		return fmt.Errorf("apply %s: %w", eventID, err)
	}
	return nil
}

// preparedLive reports which facts need PrepareRepository before the live consumer applies them.
func preparedLive(fact intake.Fact) bool {
	_, issue := fact.(intake.DispatchIssue)
	return issue
}
