package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/programbound"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// The boot's catch-up of check states: the check.state_changed events Dispatch appended to an
// issue's event log while this daemon did not take them — down, or a release that took them as no
// fact — read from that log and applied through the live decoder and the workflow's handler, so
// the states and the heads' sets stand as the live events would have left them.
//
// Each issue keeps a cursor (issues.check_states_seq, record.Store.CheckStatesSeqs): the boot
// reads only the events after it, a page of the log at a time (dispatch.Client.EventsPage). The
// transaction of each state event the boot applies raises the cursor to that event
// (checkStatesCursor), and after each page the cursor is raised to the page's last sequence, past
// the events of other types; neither raise passes just below the first state event whose fact
// failed to apply, or whose state this release does not know (intake.ErrUnknownCheckStateWord), so
// the next boot reads that event again. Every issue starts at 0, the default of the migration that
// adds the cursor, and 20261207134404_check_state_serials sets each back to 0, so the first
// catch-up of each issue after either release reads its log from the start. An issue the workflow
// records only later is read from the start at the boot after that, or before it, by the same
// per-issue read (catchUpIssueStates), where its tester's completion waits on the fence with no
// serial 1 held (readCheckStates). An interrupted runtime read keeps its progress until its retry
// finishes.

// checkStatesIssue is one issue the boot's catch-up of check states reads: its key and its cursor.
type checkStatesIssue struct {
	key    string
	cursor int64
}

// checkStatesProgress is how far one traversal of an issue's log read: after, the sequence of the
// last event it handled (applied, passed over, held back or failed), or the last sequence of the
// last page it read, which the next page is read after; again, the lowest sequence of a state event
// the next boot reads again — one whose fact failed to apply, or one whose state this release does
// not know — 0 for none; saved, the cursor the store holds as this traversal read it or last wrote
// it; and done, whether the boot finished the issue, caught up or passed over. The boot
// (workflowRuntime.checkStatesRead) and the runtime reader (readCheckStates) keep progress across
// retries, so a retry reads on after the last event an attempt handled, even where an event holds
// the cursor below it, and writes the page cursor an attempt lost after it handled events that
// write nothing, even where the retry's page is empty.
type checkStatesProgress struct {
	after, again, saved int64
	done                bool
}

// cursor is the issue's cursor that p leaves: just below again, so the next boot reads that event
// again, or after where no event is read again.
func (p checkStatesProgress) cursor() int64 {
	if p.again > 0 {
		return p.again - 1
	}
	return p.after
}

// catchUpCheckStates catches up the check states of every issue of the project that the workflow
// records, is not done and does not linger, one after another, before the durable consumers start.
// The workflow's handler holds the state of an issue in any phase it records; a state event can
// move only an issue in testing whose tester completed (workflow's checkState and redecideTesting).
// A done or lingering issue has no head left to test.
//
// Each page of an issue's log follows the retry rule of every boot catch-up (readWithRetries): a
// page Dispatch refuses is read again for an error Dispatch may stop giving, then the issue is
// passed over, logged, with its cursor where the pages before it left it, so the next boot reads
// on from there; Dispatch not answering at all, a page's own deadline passing or a deadline of the
// listing makes the attempt transient, and the boot's readiness retry waits it out. How far it read
// each issue, and whether it finished it, caught up or passed over, is remembered across those
// retries (checkStatesRead), so a retry reads on after the last event it handled.
func (w *workflowRuntime) catchUpCheckStates(ctx context.Context) error {
	if w.dispatch == nil {
		return nil
	}
	var issues []checkStatesIssue
	listing, cancel := context.WithTimeout(ctx, programbound.Of(&bootTimeout))
	err := store.TransactWith(listing, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		recorded, err := w.records.Issues(ctx, tx)
		if err != nil {
			return err
		}
		keys := make([]string, 0, len(recorded))
		for _, issue := range recorded {
			if issue.Phase == phase.Done || issue.Lingers() {
				continue
			}
			keys = append(keys, issue.Key)
		}
		cursors, err := w.records.CheckStatesSeqs(ctx, tx, keys)
		if err != nil {
			return err
		}
		issues = make([]checkStatesIssue, 0, len(keys))
		for _, key := range keys {
			issues = append(issues, checkStatesIssue{key: key, cursor: cursors[key]})
		}
		return nil
	})
	cancel()
	if err != nil {
		if ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
			return &dispatch.TransientError{Err: fmt.Errorf("list the issues whose check states to catch up: %w", err)}
		}
		return fmt.Errorf("list the issues whose check states to catch up: %w", err)
	}
	if w.checkStatesRead == nil {
		w.checkStatesRead = map[string]*checkStatesProgress{}
	}
	for _, issue := range issues {
		progress, ok := w.checkStatesRead[issue.key]
		if !ok {
			progress = &checkStatesProgress{after: issue.cursor, saved: issue.cursor}
			w.checkStatesRead[issue.key] = progress
		}
		if progress.done {
			continue
		}
		if err := w.catchUpIssueStates(ctx, issue.key, progress); err != nil {
			return err
		}
		progress.done = true
	}
	return nil
}

// catchUpIssueStates reads key's event log on from progress a page at a time, each page under the
// retry rule of every boot catch-up (readWithRetries), so each page read and the applications of
// its events have a deadline of their own, and what each event applied is kept, in the cursor and
// in progress, whatever a later event or page meets. It returns after the log's last page, when
// readWithRetries passes over the issue, or with the error that fails the boot's attempt, progress
// then holding the last event the retry reads on after. Outside the boot, readIssueStates runs it,
// and readCheckStates retains transient failures for another read after a delay.
func (w *workflowRuntime) catchUpIssueStates(ctx context.Context, key string, progress *checkStatesProgress) error {
	for {
		more := false
		skipped, err := w.readWithRetries(ctx, key, "the check states of an issue", func(attempt context.Context) error {
			var err error
			more, err = w.catchUpStatesPage(attempt, key, progress)
			return err
		})
		if err != nil || skipped || !more {
			return err
		}
	}
}

// catchUpStatesPage reads the page of key's event log after progress.after and applies every
// check.state_changed event in it, moving progress past each event as it handles it, so an attempt
// that ends inside the page leaves its retry to read on after the last event it handled. The
// transaction of each state event raises the cursor to that event, and after the page the cursor
// is raised to the page's last sequence, each raise no higher than just below the lowest sequence
// of a state event the next boot reads again (checkStatesProgress.cursor). It says whether the log
// may hold more events after the page.
//
// It treats each event as the live Dispatch consumer does. An event of any other type is passed
// over before it is decoded: the issue's other events are the live consumer's and the asks'
// catch-up's. A state event with no readable identity is logged and passed over for good, since
// the live consumer terminates it as poison and the decoder cannot tie its serial to the issue.
// If the identity reads but the rest does not, the catch-up applies the same serial-only fact as
// the live consumer: the serial counts toward the fence without changing any set or state. An
// otherwise readable state event with a state word this release does not know
// (intake.ErrUnknownCheckStateWord) leaves its serial unheld and holds the cursor just below it.
// Each boot reads it again; once a release reads the word, it holds the state and serial and
// decides the move again. If a fact fails to apply — the handler's error, or the database's —
// the error is logged and the rest of the log is still applied. The cursor stays just below that
// event, so the next boot reads it again. The live consumer retries such an event until it
// applies or the intake gives it up at its bound and keeps it for a replay, and an outage can
// outlast the notification stream's retention, so the event log can be the only place the event
// is still held. Either event holds only the cursor: progress still moves past it, so this boot,
// a retry of its attempt included, reads and applies the events after it. Only the attempt's own
// end (ctx) stops it.
func (w *workflowRuntime) catchUpStatesPage(ctx context.Context, key string, progress *checkStatesProgress) (bool, error) {
	page, err := w.dispatch.EventsPage(ctx, key, progress.after)
	if err != nil {
		return false, fmt.Errorf("read the events of %s after %d: %w", key, progress.after, err)
	}
	for _, event := range page.Events {
		var header struct {
			Seq  int64  `json:"seq"`
			Type string `json:"type"`
		}
		if err := json.Unmarshal(event, &header); err != nil {
			return false, fmt.Errorf("read the events of %s: %w", key, err)
		}
		if header.Type == "check.state_changed" {
			cursor, err := w.catchUpStateEvent(ctx, key, header.Seq, event, progress)
			if err != nil {
				return false, err
			}
			if cursor > progress.saved {
				progress.saved = cursor
			}
		}
		progress.after = header.Seq
	}
	end := checkStatesProgress{after: page.Last, again: progress.again}
	if cursor := end.cursor(); cursor > progress.saved {
		if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{}, func(ctx context.Context, tx pgx.Tx) error {
			return w.records.SetCheckStatesSeq(ctx, tx, key, cursor)
		}); err != nil {
			return false, err
		}
		progress.saved = cursor
	}
	progress.after = page.Last
	return page.More, nil
}

// catchUpStateEvent applies the check.state_changed event at seq of key's log as catchUpStatesPage
// says, raising key's cursor in the event's own transaction no higher than progress lets it. It
// answers the cursor that transaction left, 0 where the event was passed over, held back for its
// state word or its fact failed, and returns only the attempt's own end (ctx); an event held back
// or whose application failed lowers progress.again to seq.
func (w *workflowRuntime) catchUpStateEvent(ctx context.Context, key string, seq int64, event json.RawMessage, progress *checkStatesProgress) (int64, error) {
	readAgain := func() {
		if progress.again == 0 || seq < progress.again {
			progress.again = seq
		}
	}
	fact, unread, err := intake.DecodeDispatchEvent(w.dispatchProject, key, event)
	if errors.Is(err, intake.ErrUnknownCheckStateWord) {
		w.log.Warn("boot catch-up holds back a state event whose state this release does not know, and reads it again at the next boot",
			"issue", key, "seq", seq, "error", err)
		readAgain()
		return 0, nil
	}
	if err != nil {
		w.log.Warn("boot catch-up passed over a state event it could not read", "issue", key, "seq", seq, "error", err)
		return 0, nil
	}
	if len(unread) > 0 {
		w.log.Warn("boot catch-up read a state event with fields it took as unknown", "issue", key, "seq", seq, "unread", unread)
	}
	raised := checkStatesProgress{after: seq, again: progress.again}
	if err := w.applyCheckStateCatchUp(ctx, key, seq, raised.cursor(), fact); err != nil {
		if ctx.Err() != nil {
			return 0, err
		}
		w.log.Error("boot catch-up failed to apply a state event, and reads it again at the next boot", "issue", key, "seq", seq, "error", err)
		readAgain()
		return 0, nil
	}
	return raised.cursor(), nil
}

// applyCheckStateCatchUp applies fact, the state event at seq of issue's log, under a processed id
// that names this boot (bootID), so the catch-up applies every state event it reads, whether or not
// processed_events records the event from the live consumer (`dispatch-<event id>`) or from an
// earlier boot's catch-up, and raises issue's cursor to cursor in the fact's own transaction
// (checkStatesCursor). Skipping a recorded event instead, as the asks' catch-up skips one it
// applied before, would lose states for good after the ways back of the check states' migrations:
// they drop the tables and the cursor and leave processed_events, so the roll-forward's first
// catch-up reads every log from the start and would find each state event this release applied
// before the ways back recorded. Applying one again is safe: the store keeps a state and a head's
// set only over a lower sequence (record.Store.PutCheckState, PutCheckSet), so an event the store
// already holds changes nothing. Within one boot the id is the same, so a retry of the boot's
// attempt does not apply an event twice. What it costs is one fact transaction per state event a
// boot reads after the cursor, at a boot, before any consumer applies a fact.
func (w *workflowRuntime) applyCheckStateCatchUp(ctx context.Context, issue string, seq, cursor int64, fact intake.Fact) error {
	id := fmt.Sprintf("check-states-catch-up:%s:%d:%s", issue, seq, w.bootID)
	handlers := append(w.handlers[:len(w.handlers):len(w.handlers)], checkStatesCursor{records: w.records, issue: issue, seq: cursor})
	if _, err := intake.ApplyFact(ctx, w.pool, catchUpSource, id, fact, handlers...); err != nil {
		return fmt.Errorf("apply %s: %w", id, err)
	}
	return nil
}

// checkStatesCursor is the last handler of each state event the boot's catch-up applies
// (applyCheckStateCatchUp): it raises issue's cursor to seq in the fact's own transaction, so the
// cursor passes the event only once its fact commits, and an attempt that ends after the event
// keeps it passed. An event applied again within the boot is a duplicate, which runs no handler:
// its first application raised the cursor.
type checkStatesCursor struct {
	records record.Store
	issue   string
	seq     int64
}

func (c checkStatesCursor) Apply(ctx context.Context, tx pgx.Tx, _ intake.Fact) (intake.Result, error) {
	return intake.Result{}, c.records.SetCheckStatesSeq(ctx, tx, c.issue, c.seq)
}

// queueCheckStatesRead queues a read of issue's event log for readCheckStates, the engine's
// Config.ReadCheckStates: a tester's completion of issue committed whose testing move waits on
// its fence while the daemon holds no serial 1 of issue (workflow's askFirstStates). It only
// records the read and wakes it, so the completion's fact returns without waiting on Dispatch.
func (w *workflowRuntime) queueCheckStatesRead(issue string) {
	w.checkStateReads.add(issue)
}

// readCheckStates makes each read queueCheckStatesRead queued, until ctx ends: each wake takes
// every issue queued since the last one, in key order. An interrupted read keeps its progress
// and is queued again on a transient failure, even after page one holds serial 1. Each batch tries
// every queued issue before waiting to retry, so one failing issue cannot keep the rest unread.
// A completed traversal is removed even if an unknown word or failed application holds its cursor
// back: those events are read again at the next boot, not in a runtime retry loop.
func (w *workflowRuntime) readCheckStates(ctx context.Context) {
	unfinished := map[string]*checkStatesProgress{}
	delay := w.catchUpRetryDelay
	if delay == 0 {
		delay = catchUpRetryDelay
	}
	for {
		issues, ok := w.checkStateReads.take(ctx)
		if !ok {
			return
		}
		retry := false
		for _, issue := range issues {
			if ctx.Err() != nil {
				return
			}
			progress, err := w.readIssueStates(ctx, issue, unfinished[issue])
			if ctx.Err() != nil {
				return
			}
			if dispatch.Unreachable(err) {
				unfinished[issue] = progress
				w.checkStateReads.add(issue)
				retry = true
				w.log.Warn("the read of the check states of an issue whose testing move waits failed; retained for retry",
					"issue", issue, "retryIn", delay, "error", err)
				continue
			}
			delete(unfinished, issue)
			if err != nil {
				w.log.Warn("the read of the check states of an issue whose testing move waits failed; its next boot reads them", "issue", issue, "error", err)
			}
		}
		if retry {
			select {
			case <-ctx.Done():
				return
			case <-time.After(delay):
			}
		}
	}
}

// readIssueStates reads key's event log through the boot catch-up's own per-issue read
// (catchUpIssueStates), starting at its durable cursor (record.Store.CheckStatesSeqs) when progress
// is nil, or resuming after the last event it handled otherwise. It returns that progress even on
// an error. Every page follows the same retry rule, every state event is applied as the live
// consumer applies it, and the cursor stays below the first event the next boot reads again. Each
// event it applies decides the testing move again, once every serial through the record's is held.
func (w *workflowRuntime) readIssueStates(ctx context.Context, key string, progress *checkStatesProgress) (*checkStatesProgress, error) {
	if w.dispatch == nil {
		return progress, nil
	}
	if progress == nil {
		var cursors map[string]int64
		if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			cursors, err = w.records.CheckStatesSeqs(ctx, tx, []string{key})
			return err
		}); err != nil {
			return nil, fmt.Errorf("read the check states cursor of %s: %w", key, err)
		}
		progress = &checkStatesProgress{after: cursors[key], saved: cursors[key]}
	}
	from := progress.after
	if err := w.catchUpIssueStates(ctx, key, progress); err != nil {
		return progress, err
	}
	w.log.Info("read the check states of an issue whose testing move waits", "issue", key, "from", from, "through", progress.after,
		"cursor", progress.cursor())
	return progress, nil
}
