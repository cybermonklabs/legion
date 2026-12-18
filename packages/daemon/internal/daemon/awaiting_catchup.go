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
	"github.com/sjawhar/legion/daemon/internal/programbound"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// The boot catch-up of the roots whose own architect runs or waits on a person (at admitted in a
// slot with their design gate never opened, or in awaiting_person): what a root's durable Dispatch
// stream may not have delivered while this daemon was down, read from the root's Dispatch event
// log and applied through the live decoder and handlers, so the record — the asks' mirror, the
// architect's hand-backs, the gate, the answers — stands as the live events would have left it.
// Each root is held out of admission's decision whether it waits on a person from
// before the boot's own admission pass until its window is applied (admit's HoldForCatchUp), and
// one pass then decides it, so no root enters awaiting_person or is told in place halfway through
// what it missed.
//
// Each root keeps a cursor (record.Store.CaughtUpSeq): the boot reads only the events after it,
// and raises it to the issue's latest sequence it read, or to just below the first event whose
// fact failed to apply, so the next boot reads that event again (catchUpWindow). A root recorded
// before the cursor existed, and given no work by this release since, has none: its first
// catch-up replays nothing and only sets the cursor, since a daemon of an earlier release applied
// everything before it live, and a replay of that history through this release's handlers would
// read old hand-backs as new. A root recorded since, or handed work by this release since (an
// admission, a re-admission, a resume: record.Store.StartHandout), starts at 0 and reads from its
// last handout; a re-admission sets the cursor back to 0, so a new generation never replays the
// old one's tail. A gate whose document has no approval request in the asks' mirror — one an
// earlier release registered before the mirror existed, or one whose request the daemon never
// saw an event of — has the request Dispatch shows open on its document mirrored, which declares
// the architect's hand-back when the request waits on the person (workflow's gateRequestFound).

// catchUpRoot is one root the boot's catch-up reads: its record, the design gates it holds, one
// for each step registered (gates, in step order, empty for none), its cursor (cursor, and
// whether it has one at all), and the documents whose approval request the mirror already holds
// (mirrored).
type catchUpRoot struct {
	issue     record.Issue
	gates     []record.DesignGate
	cursor    int64
	hasCursor bool
	// mirrored holds each gate document the asks' mirror already holds an approval request of.
	mirrored map[string]bool
}

// catchUpAttempts is how many times a boot catch-up of one issue — a root's (catchUpAwaiting), or
// an issue's check states (catchUpCheckStates) — reads Dispatch again when Dispatch answers it
// with an error it may stop giving (a 5xx, 408 or 429) before it skips that issue
// (readWithRetries); catchUpRetryDelay is the wait between two attempts.
const (
	catchUpAttempts   = 3
	catchUpRetryDelay = 2 * time.Second
)

// slottedIssues is the key of every issue holding an admission slot.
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

// holdForCatchUp holds every root the catch-up will read (record.CatchesUp), and has not finished
// in an earlier attempt of this boot, out of admission's decision whether it waits on a person,
// inside the boot's reconcile transaction and before its admission pass. Without a Dispatch client
// nothing is caught up, and nothing is held.
//
// The boot must read every root that pass can move, or it would decide one on a mirror of its
// asks that has not caught up with what Dispatch recorded while the daemon was down — a person's
// answer given then would read as unanswered, and the root would enter awaiting_person; and a
// tree a shorter list releases would be started at a document version a waiting event supersedes,
// which nothing moves back. A root waiting in line for its first slot is not one of them: its gate
// stands at no open step, its architect has never run and has handed nothing back, its admission is
// a handout of its own, and the event log below that handout is history this release must not
// replay.
//
// What the catch-up costs, per boot and for each root whose design this list reads as open: the
// root's own event window, read a page at a time from its cursor (Events, one call for a root
// nothing happened to, more where a window is long); one read of each gate's document, one call
// per registered step, where the mirror holds no approval request for it (bindGateRequest); and
// the hold itself, which keeps that root out of the boot's own admission pass — no pass decides
// whether it waits on a person, and none resumes it once answered, until the catch-up applies its
// window and releases it, which the same boot does. While held, the root keeps its place
// within its band of Dispatch's delivery rank, among the issues whose work came back, oldest first.
// The cost is the boot's reads and a pass of latency, not a lost turn.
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

// rootGates is the design gate of every tree root among issues, by key, in one read: what the
// predicate above asks of each of them, and what the catch-up itself reads the root's registered
// steps from. Every root has an entry, carrying the steps the deployment gates and whatever rows
// that root holds, so a root whose architect has still to write its design reads as the gate it
// is (record.TreeGate).
func (w *workflowRuntime) rootGates(ctx context.Context, tx pgx.Tx, issues []record.Issue) (map[string]record.TreeGate, error) {
	gates, err := record.ReadTreeGates(ctx, tx, w.records, issues, w.gatedSteps)
	if err != nil {
		return nil, fmt.Errorf("read the design gates of the roots to catch up: %w", err)
	}
	return gates, nil
}

// caughtUpKey names a root's catch-up in this boot: its key and generation.
func caughtUpKey(issue record.Issue) string {
	return issue.Key + "/generation-" + strconv.FormatUint(issue.Generation, 10)
}

// catchUpAwaiting catches up every root the boot holds (holdForCatchUp), one after another. Each
// fact's id names what it read (an event's sequence, the request a read found), so a second catch-up
// of the same state is dropped as processed. A live delivery of an event the catch-up already
// applied is a duplicate with no read-back where the catch-up marked the event's Dispatch id
// (applyCatchUp); otherwise, for a fact the live path prepares, it is read back and finds the
// mirror row as fresh as itself.
//
// Each root gets a deadline of its own (bootTimeout), and a root it finished — caught up, or
// skipped — is remembered across the boot's retries (caughtUp), so a retry resumes after it.
// A root whose own deadline passes, or one Dispatch does not answer at all
// (dispatch.TransientError), makes the attempt transient: the readiness retry resumes at that
// root, held until it finishes. catchUpAttempt classifies the attempt's own bound.
// A root Dispatch answers with an error, or one the catch-up cannot read for another reason,
// is logged and skipped, after catchUpAttempts reads for an error Dispatch may stop giving (a 5xx,
// 408, 429) and at once for a credential refusal (401, 403) or anything else: its hold is released
// and admission decides it on the record as it stands, and its live events still reach it. A root
// the boot held that the catch-up no longer reads (the reconcile moved it out) is released too.
func (w *workflowRuntime) catchUpAwaiting(ctx context.Context) error {
	if w.dispatch == nil {
		return nil
	}
	var roots []catchUpRoot
	listing, cancel := context.WithTimeout(ctx, programbound.Of(&bootTimeout))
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

// catchUpAttempt is the attempt of the boot's catch-up of the roots that run or wait on a person
// (catchUpAwaiting), its own bound classified by catchUpAttemptOf, so readiness resumes after the
// roots it finished.
func (w *workflowRuntime) catchUpAttempt(parent context.Context) func(context.Context) error {
	return catchUpAttemptOf(parent, w.catchUpAwaiting)
}

// checkStatesAttempt is the attempt of the boot's catch-up of check states (catchUpCheckStates),
// its own bound classified by catchUpAttemptOf, so readiness reads on after the last event it
// handled (checkStatesRead).
func (w *workflowRuntime) checkStatesAttempt(parent context.Context) func(context.Context) error {
	return catchUpAttemptOf(parent, w.catchUpCheckStates)
}

// catchUpAttemptOf runs catchUp, one of the boot's catch-ups, as its readiness probe's attempt, and
// makes the attempt's own bound transient while the daemon runs (parent), so readiness runs it
// again and the retry resumes after what the attempt finished. A stop ends the boot; a transport
// refusal, even joined with the deadline, is returned unchanged.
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

// catchUpWithRetries catches up one root under the retry rule of every boot catch-up
// (readWithRetries), and returns only what makes the boot's attempt fail. A root that rule passes
// over is released as it stands. catchUpAttempt classifies the attempt's own bound.
func (w *workflowRuntime) catchUpWithRetries(ctx context.Context, root catchUpRoot) error {
	skipped, err := w.readWithRetries(ctx, root.issue.Key, "a root", func(attempt context.Context) error { return w.catchUpRoot(attempt, root) })
	if !skipped {
		return err
	}
	return w.finishCatchUp(ctx, root, 0)
}

// readWithRetries runs read, a boot catch-up of the one issue key or of one page of its event log,
// under a deadline of its own for each attempt (catchUpRootTimeout, bootTimeout when unset),
// reading Dispatch again for an error it may stop giving, and says whether the catch-up passes
// over that issue. It returns only what makes the boot's attempt fail: its context's end,
// Dispatch not answering at all, which the boot waits out, or a TLS failure of Dispatch's
// transport (dispatch.TransportRefusal), which stops the start, even beside a read of the issue
// Dispatch did not answer, as it does at every other boot probe of Dispatch. A transport refusal
// after its context's end is returned joined with that end. Every other error is logged, naming
// the issue as what (`a root`), and passes over the issue: after catchUpAttempts reads for an
// error Dispatch may stop giving on its own, an outage (httpoutage.Is: a 5xx, a 408 or a 429),
// and at once for a credential refusal (401, 403), which waits on an operator, or a coded 4xx,
// which waits on nothing at all.
func (w *workflowRuntime) readWithRetries(ctx context.Context, key, what string, read func(context.Context) error) (bool, error) {
	bound := w.catchUpRootTimeout
	if bound == 0 {
		bound = programbound.Of(&bootTimeout)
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

// dispatchAnswered is the refusal Dispatch answered err with, when Dispatch answered at all: an
// *Error that no transport failure (TransientError) carries.
func dispatchAnswered(err error) (*dispatch.Error, bool) {
	var transient *dispatch.TransientError
	var refusal *dispatch.Error
	if err == nil || errors.As(err, &transient) || !errors.As(err, &refusal) {
		return nil, false
	}
	return refusal, true
}

// catchUpRoot catches up one root: it reads the issue's latest sequence on Dispatch, mirrors the
// approval request Dispatch shows open on a gate's document the mirror holds none of (as of that
// sequence), applies its event log's window — the events after its cursor, or after its last
// handout for a root with a cursor of 0, and none at all for a root with no cursor — and then
// finishes it (finishCatchUp). The request's read and the window are independent: one failing
// still runs the other, and the root is finished only when both succeeded, so a failed read
// leaves its cursor where it was. A window with an event its handlers failed on finishes the root
// with the cursor just below the first such event, so the next boot reads it again.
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

// catchUpFrom is the sequence a root's event log is read after, and whether it is read at all: its
// cursor; for a cursor of 0, its last handout; and no read for a root with no cursor, whose first
// catch-up after the deploy replays nothing.
//
// A cursor below the root's last handout (a resume after its last catch-up) is read from the
// cursor, not from the handout: the handout is the highest sequence the record held, not proof
// that every event below it arrived, since the durable stream may deliver out of order. Replaying
// the events between the two is safe: a hand-back at or below the handout declares nothing, a
// review placed before the wait began answers nothing, and a changes request already told is not
// told again (its processed key is per generation, and a re-admission restarts the cursor).
//
// A cursor of 0 has no such bound of the root's own: below its handout lie the events of an
// earlier generation (a re-admission) or of the time before the root was handed its tree (an
// admission), which a replay would read as this generation's. So it reads from the handout, and
// accepts that an event below the handout the stream has not yet delivered reaches the root from
// the durable consumer, unheld, as every event did before the catch-up existed. The first catch-up
// then raises the cursor (to the issue's latest sequence, or to just below an event that failed),
// so each later boot reads from the cursor.
func catchUpFrom(root catchUpRoot) (int64, bool) {
	switch {
	case !root.hasCursor:
		return 0, false
	case root.cursor > 0:
		return root.cursor, true
	}
	return root.issue.HandoutSeq, true
}

// bindGateRequest reads, for each gate of a root whose document has no approval request in the
// mirror, Dispatch's approval of that document and, when Dispatch shows a request open, applies
// it (intake.GateRequestFound) at since, the issue's sequence read before it.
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

// catchUpWindow applies every ask event (an ask.edited one when it moved an approval request),
// review, document version and Dispatch's verdict on a version (artifact.digest, dispatch://INFRA-6065
// R5) Dispatch recorded on the root after from: it reads the root's event
// log past that point and applies each through the live decoder and the live handlers, with its
// own sequence, so the asks' mirror and the architect's hand-backs stand as the live events would
// have left them. It returns the highest sequence it read, and the lowest sequence of an event
// whose fact failed to apply (0 for none). Each fact's id names the event's sequence and the
// root's generation, so an event an earlier catch-up applied is passed over: one query
// (intake.Applied) reads which of the window's events are applied, and only the rest are decoded
// and applied, one fact transaction each.
//
// The catch-up treats each event as the live Dispatch consumer does. An event of a type the
// catch-up does not read is passed over before it is decoded (an issue's own events are the boot
// listing's), and one the decoder refuses is logged and passed over for good: the live consumer
// gives it up at its first delivery and terminates it. An event whose fact fails to apply — a
// handler's error, or the database's (its transaction or its commit) — is logged, and the rest of
// the window is still applied, so one event never stops a root's catch-up, but the event is not
// passed over: the live consumer retries such an event until it applies or the intake gives it up
// at its bound and keeps it for a replay, and the cursor stops just below it
// (catchUpRoot), so the next boot reads it again. That matters once an outage outlasts the
// notification stream's retention, when the event log is the only place the event is still
// held. An event that fails at every boot keeps the cursor below it, so each boot reads the
// window from it again, Dispatch pages that grow with the root's later events; those events are
// applied once, and later boots pass them over in the one query, so the boot applies only the
// failed event and the root is still finished and decided. Only the boot's own end (ctx) stops
// the window.
func (w *workflowRuntime) catchUpWindow(ctx context.Context, root catchUpRoot, from int64) (read, failed int64, err error) {
	events, err := w.dispatch.EventsAfter(ctx, root.issue.Key, from)
	if err != nil {
		return 0, 0, fmt.Errorf("read the events of %s after %d: %w", root.issue.Key, from, err)
	}
	type windowEvent struct {
		raw  json.RawMessage
		seq  int64
		kind string
		id   string
		// dispatchID is the event's id in Dispatch's feed, which its live delivery names as
		// dispatch-<id> (intake.WithDispatchMark).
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
			"artifact.version", "artifact.approved", "artifact.changes_requested", "artifact.digest", "issue.force_start_requested":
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
		// A fact of an event the live path applies with no preparation is applied as its live
		// delivery would be, so its transaction marks the event's Dispatch id as well
		// (intake.WithDispatchMark), and that delivery, when it comes, is a duplicate with no
		// read-back. A fact the live path prepares is never marked: the catch-up applies every fact
		// unprepared, so its application is not the live one, and the live delivery must still take
		// its read and its preparation. A person's approval is such a fact
		// (DispatchArtifact.PersonApproval: its preparation reads the parked listing, so its live
		// delivery can queue a handover the catch-up cannot), and so is an issue fact
		// (PrepareRepository), which the catch-up does not apply today; a fact that gains a live
		// preparation later joins them here (preparedLive). The decoder answers a fact only for an
		// event whose id is 1 or more (intake.DecodeDispatchEvent), and header read that same id.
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

// finishCatchUp releases root's catch-up hold and applies intake.CatchUpApplied, which raises its
// cursor to through (0 moves none) and on which admission decides it, once. Should the fact fail,
// the hold is taken again, so the boot's retry finds the root as held as before.
func (w *workflowRuntime) finishCatchUp(ctx context.Context, root catchUpRoot, through int64) error {
	w.admission.ReleaseCatchUp(root.issue.Key)
	fact := intake.CatchUpApplied{Issue: root.issue.Key, Through: through}
	if err := w.applyCatchUp(ctx, fmt.Sprintf("caught-up:%s:%d:%d:%s", root.issue.Key, root.issue.Generation, through, w.bootID), fact); err != nil {
		w.admission.HoldForCatchUp(root.issue.Key)
		return err
	}
	return nil
}

// catchUpSource is the source of every fact the boot's catch-up applies, and catchUpEventID the
// processed id of the one eventID names.
const catchUpSource = "daemon"

func catchUpEventID(eventID string) string { return "awaiting-catch-up:" + eventID }

// applyCatchUp applies fact under the catch-up's own id of eventID, with the Dispatch mark ctx
// carries, where it carries one (catchUpWindow).
func (w *workflowRuntime) applyCatchUp(ctx context.Context, eventID string, fact intake.Fact) error {
	if force, ok := fact.(intake.ForceStart); ok {
		prepared, err := w.prepareForceStart(ctx, force)
		if err != nil {
			return err
		}
		fact = prepared
	}
	if _, err := intake.ApplyFact(ctx, w.pool, catchUpSource, catchUpEventID(eventID), fact, w.handlers...); err != nil {
		return fmt.Errorf("apply %s: %w", eventID, err)
	}
	return nil
}

// preparedLive says whether the live Dispatch consumer prepares fact before it applies it (the
// daemon's PrepareRepository and PrepareArtifact): every issue fact, and a person's approval,
// the one review fact whose preparation reads anything (prepareArtifact).
func preparedLive(fact intake.Fact) bool {
	switch fact := fact.(type) {
	case intake.DispatchIssue:
		return true
	case intake.DispatchArtifact:
		return fact.PersonApproval()
	}
	return false
}
