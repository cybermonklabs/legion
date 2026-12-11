package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The boot's catch-up of check states: the check.state_changed events Dispatch appended to an
// issue's event log while this daemon did not take them — down, or a release that took them as no
// fact — read from that log and applied through the live decoder and the workflow's handler, so
// the states and the heads' sets stand as the live events would have left them.
//
// Each issue keeps a cursor (issues.check_states_seq, record.Store.CheckStatesSeqs): the boot
// reads only the events after it, a page of the log at a time (dispatch.Client.EventsPage), and
// after each page it applied raises the cursor to that page's last sequence, or to just below the
// first state event it reads again at the next boot — one whose fact failed to apply, or one whose
// state this release does not know (intake.ErrUnknownCheckStateWord) — so the next boot reads that
// event again. Every issue starts at 0, the default of the migration that adds the cursor, and
// 20261207134404_check_state_serials sets each back to 0, so the first catch-up of each issue
// after either release reads its log from the start. An issue the workflow records only later is
// read from the start at the boot after that, or before it, by the same per-issue read
// (catchUpIssueStates), where its tester's completion waits on the fence with no serial 1 held
// (readCheckStates). An interrupted runtime read keeps its page progress until its retry finishes.

// checkStatesIssue is one issue the boot's catch-up of check states reads: its key and its cursor.
type checkStatesIssue struct {
	key    string
	cursor int64
}

// checkStatesProgress is how far one traversal of an issue's log read: after, the last sequence
// of the last page it read and applied, which the next page is read after; again, the lowest
// sequence of a state event the next boot reads again — one whose fact failed to apply, or one
// whose state this release does not know — 0 for none; done, whether the boot finished the
// issue, caught up or passed over; and before, what the daemon held at each head the traversal
// names before its first event applied there (catchUpBefore). The boot
// (workflowRuntime.checkStatesRead) and the runtime reader (readCheckStates) keep progress across
// retries, even where an event holds the cursor below it.
type checkStatesProgress struct {
	after, again int64
	done         bool
	before       catchUpBefore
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
// retries (checkStatesRead), so a retry reads on from the page it stopped at.
func (w *workflowRuntime) catchUpCheckStates(ctx context.Context) error {
	if w.dispatch == nil {
		return nil
	}
	var issues []checkStatesIssue
	listing, cancel := context.WithTimeout(ctx, bootTimeout)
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
			progress = &checkStatesProgress{after: issue.cursor}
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

// catchUpBefore is what the daemon held of one issue's checks at each head the issue's catch-up
// read state events of, read before the catch-up applied the first of them there, by repository
// and head. It outlives pages and retries of the issue's catch-up within one boot
// (catchUpCheckStates), so a retry after the events applied still tells the failures they left
// standing, and a later page's pass replaces an earlier page's failure before anything is told.
type catchUpBefore map[statesHead]workflow.StatesAt

// statesHead is one head of one repository, a key of catchUpBefore.
type statesHead struct{ repo, head string }

// caughtUpState is one state event of an issue's log the catch-up applies: its sequence and its
// decoded fact.
type caughtUpState struct {
	seq  int64
	fact intake.Fact
}

// catchUpIssueStates reads key's event log on from progress a page at a time, each page under the
// retry rule of every boot catch-up (readWithRetries), so each page read and the applications of
// its events have a deadline of their own, and what a page applied is kept, in the cursor and in
// progress, whatever a later page meets. It returns after the log's last page, when readWithRetries
// passes over the issue, or with the error that fails the boot's attempt, progress then holding
// the page the retry reads next. Outside the boot, readIssueStates runs it, and readCheckStates
// retains transient failures for another read after a delay.
//
// A live state event tells the implementer of a failed CI job at once (workflow's checkState).
// Here a later event of the same log can replace that failure: a failure and then a pass of the
// same check, both appended while the daemon was down, or read again after a way back reset the
// cursor. So the events apply under workflow.CatchingUpStates, which tells nobody, and once the
// traversal ends or passes over an unreadable page the engine tells each failure that stands and
// was not held before (workflow's TellStandingCIFailures), in its own retried transaction after
// the pages' cursor writes. progress.before is what the daemon held at each head the events name
// before the first of them applied (catchUpBefore); a head this attempt reads that before does
// not hold yet is read before any event of it applies (readStatesBefore). A boot that stops
// after the events applied and before that transaction commits leaves those failures untold:
// the next boot holds them already when it reads before.
func (w *workflowRuntime) catchUpIssueStates(ctx context.Context, key string, progress *checkStatesProgress) error {
	for {
		more := false
		skipped, err := w.readWithRetries(ctx, key, "the check states of an issue", func(attempt context.Context) error {
			var err error
			more, err = w.catchUpStatesPage(attempt, key, progress)
			return err
		})
		if err != nil {
			return err
		}
		if skipped || !more {
			break
		}
	}
	if len(progress.before) == 0 {
		return nil
	}
	heads := slices.SortedFunc(maps.Values(progress.before), func(a, b workflow.StatesAt) int {
		return cmp.Or(strings.Compare(a.Repo, b.Repo), strings.Compare(a.Head, b.Head))
	})
	_, err := w.readWithRetries(ctx, key, "the failures left by the check states catch-up", func(attempt context.Context) error {
		return store.TransactWith(attempt, w.pool, pgx.TxOptions{}, func(ctx context.Context, tx pgx.Tx) error {
			return w.engine.TellStandingCIFailures(ctx, tx, key, heads)
		})
	})
	if err == nil {
		progress.before = nil
	}
	return err
}

// catchUpStatesPage reads the page of key's event log after progress.after, applies every
// check.state_changed event in it, raises the cursor to the page's last sequence, or to just below
// the lowest sequence of a state event the next boot reads again, and only then moves progress past
// the page, so an attempt that ends before that reads the same page again. It says whether the log
// may hold more events after the page. The traversal's pre-application states survive the page
// (catchUpBefore).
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
// event, so the next boot reads it again, as the live consumer retries it until it applies.
// That matters once an outage outlasts the notification stream's retention, when the event log
// is the only place the event is still held. Either event holds only the cursor: progress still
// moves past the page, so this boot, a retry of its attempt included, reads and applies the pages
// after it. Only the attempt's own end (ctx) stops it. Events apply under CatchingUpStates so only
// the failures left standing are told afterward (catchUpIssueStates).
func (w *workflowRuntime) catchUpStatesPage(ctx context.Context, key string, progress *checkStatesProgress) (bool, error) {
	page, err := w.dispatch.EventsPage(ctx, key, progress.after)
	if err != nil {
		return false, fmt.Errorf("read the events of %s after %d: %w", key, progress.after, err)
	}
	// again is the lowest sequence of a state event the next boot reads again, on this page or an
	// earlier one, 0 for none.
	again := progress.again
	readAgain := func(seq int64) {
		if again == 0 || seq < again {
			again = seq
		}
	}
	var states []caughtUpState
	for _, event := range page.Events {
		var header struct {
			Seq  int64  `json:"seq"`
			Type string `json:"type"`
		}
		if err := json.Unmarshal(event, &header); err != nil {
			return false, fmt.Errorf("read the events of %s: %w", key, err)
		}
		if header.Type != "check.state_changed" {
			continue
		}
		fact, unread, err := intake.DecodeDispatchEvent(w.dispatchProject, key, event)
		if errors.Is(err, intake.ErrUnknownCheckStateWord) {
			w.log.Warn("boot catch-up holds back a state event whose state this release does not know, and reads it again at the next boot",
				"issue", key, "seq", header.Seq, "error", err)
			readAgain(header.Seq)
			continue
		}
		if err != nil {
			w.log.Warn("boot catch-up passed over a state event it could not read", "issue", key, "seq", header.Seq, "error", err)
			continue
		}
		if len(unread) > 0 {
			w.log.Warn("boot catch-up read a state event with fields it took as unknown", "issue", key, "seq", header.Seq, "unread", unread)
		}
		states = append(states, caughtUpState{seq: header.Seq, fact: fact})
	}
	if progress.before == nil {
		progress.before = catchUpBefore{}
	}
	if err := w.readStatesBefore(ctx, key, states, progress.before); err != nil {
		return false, err
	}
	catchingUp := workflow.CatchingUpStates(ctx)
	for _, state := range states {
		if err := w.applyCheckStateCatchUp(catchingUp, key, state.seq, state.fact); err != nil {
			if ctx.Err() != nil {
				return false, err
			}
			w.log.Error("boot catch-up failed to apply a state event, and reads it again at the next boot", "issue", key, "seq", state.seq, "error", err)
			readAgain(state.seq)
		}
	}
	read := checkStatesProgress{after: page.Last, again: again}
	if cursor := read.cursor(); cursor > progress.cursor() {
		if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{}, func(ctx context.Context, tx pgx.Tx) error {
			return w.records.SetCheckStatesSeq(ctx, tx, key, cursor)
		}); err != nil {
			return false, err
		}
	}
	progress.after, progress.again = read.after, read.again
	return page.More, nil
}

// readStatesBefore adds to before what the daemon holds of issue's checks at each head that
// states name and before does not hold yet, in one read-only transaction (catchUpBefore), before
// any of this page's events apply.
func (w *workflowRuntime) readStatesBefore(ctx context.Context, issue string, states []caughtUpState, before catchUpBefore) error {
	var unread []statesHead
	for _, state := range states {
		event, ok := state.fact.(intake.DispatchCheckState)
		if !ok || event.Unreadable != "" {
			continue
		}
		at := statesHead{repo: event.Repo, head: event.Head}
		if _, ok := before[at]; !ok && !slices.Contains(unread, at) {
			unread = append(unread, at)
		}
	}
	if len(unread) == 0 {
		return nil
	}
	return store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		for _, at := range unread {
			held, err := w.records.HeadStates(ctx, tx, issue, at.repo, at.head)
			if err != nil {
				return fmt.Errorf("read the states of %s at %s of %s before its catch-up: %w", issue, at.head, at.repo, err)
			}
			before[at] = workflow.StatesAt{Repo: at.repo, Head: at.head, States: held.States}
		}
		return nil
	})
}

// applyCheckStateCatchUp applies fact, the state event at seq of issue's log, under a processed id
// that names this boot (bootID), so the catch-up applies every state event it reads, whether or not
// processed_events records the event from the live consumer (`dispatch-<event id>`) or from an
// earlier boot's catch-up. Skipping a recorded event instead, as the asks' catch-up skips one it
// applied before, would lose states for good after the ways back of the check states' migrations:
// they drop the tables and the cursor and leave processed_events, so the roll-forward's first
// catch-up reads every log from the start and would find each state event this release applied
// before the ways back recorded. Applying one again is safe: the store keeps a state and a head's
// set only over a lower sequence (record.Store.PutCheckState, PutCheckSet), so an event the store
// already holds changes nothing. Within one boot the id is the same, so a retry of the boot's
// attempt does not apply an event twice. What it costs is one fact transaction per state event a
// boot reads after the cursor, at a boot, before any consumer applies a fact.
func (w *workflowRuntime) applyCheckStateCatchUp(ctx context.Context, issue string, seq int64, fact intake.Fact) error {
	id := fmt.Sprintf("check-states-catch-up:%s:%d:%s", issue, seq, w.bootID)
	if _, err := intake.ApplyFact(ctx, w.pool, catchUpSource, id, fact, w.handlers...); err != nil {
		return fmt.Errorf("apply %s: %w", id, err)
	}
	return nil
}

// queueCheckStatesRead queues a read of issue's event log for readCheckStates, the engine's
// Config.ReadCheckStates: a tester's completion of issue committed whose testing move waits on
// its fence while the daemon holds no serial 1 of issue (workflow's askFirstStates). It only
// records the read and wakes it, so the completion's fact returns without waiting on Dispatch.
func (w *workflowRuntime) queueCheckStatesRead(issue string) {
	w.checkStateReads.add(issue)
}

// readCheckStates makes each read queueCheckStatesRead queued, until ctx ends: each wake takes
// every issue queued since the last one, in key order. An interrupted read keeps its page progress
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
// is nil, or resuming after its last applied page otherwise. It returns that progress even on an
// error. Every page follows the same retry rule, every state event is applied as the live consumer
// applies it, and the cursor stays below the first event the next boot reads again. Each event it
// applies decides the testing move again, once every serial through the record's is held.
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
		progress = &checkStatesProgress{after: cursors[key]}
	}
	from := progress.after
	if err := w.catchUpIssueStates(ctx, key, progress); err != nil {
		return progress, err
	}
	w.log.Info("read the check states of an issue whose testing move waits", "issue", key, "from", from, "through", progress.after,
		"cursor", progress.cursor())
	return progress, nil
}
