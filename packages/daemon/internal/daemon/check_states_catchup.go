package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// The boot's catch-up of check states: the check.state_changed events Dispatch appended to an
// issue's event log while this daemon did not take them — down, or a release that took them as no
// fact — read from that log and applied through the live decoder and the workflow's handler, so
// the states and the heads' sets stand as the live events would have left them.
//
// Each issue keeps a cursor (issues.check_states_seq, record.Store.CheckStatesSeqs): the boot
// reads only the events after it, a page of the log at a time (dispatch.Client.EventsPage), and
// after each page it applied raises the cursor to that page's last sequence, or to just below the
// first state event whose fact failed to apply, so the next boot reads that event again. Every
// issue starts at 0, the default of the migration that adds the cursor, so the first catch-up of
// each issue after the release reads its log from the start, and an issue the workflow records
// only later is read from the start at the boot after that.

// checkStatesIssue is one issue the boot's catch-up of check states reads: its key and its cursor.
type checkStatesIssue struct {
	key    string
	cursor int64
}

// checkStatesProgress is how far one boot's catch-up of check states read one issue's log: after,
// the last sequence of the last page it read and applied, which the next page is read after;
// failed, the lowest sequence of a state event whose fact failed to apply, 0 for none; and done,
// whether it finished the issue, caught up or passed over. The boot keeps it across the retries of
// its attempt (workflowRuntime.checkStatesRead), so a retry reads on after the pages already
// applied, even where a failed event holds the cursor below them.
type checkStatesProgress struct {
	after, failed int64
	done          bool
}

// cursor is the issue's cursor that p leaves: just below failed, so the next boot reads the failed
// event again, or after where no event failed.
func (p checkStatesProgress) cursor() int64 {
	if p.failed > 0 {
		return p.failed - 1
	}
	return p.after
}

// catchUpCheckStates catches up the check states of every issue of the project that the workflow
// records, is not done and does not linger, one after another, before the durable consumers start.
// An issue in any phase is read: the workflow's handler holds the state of an issue in any phase
// it records, and moves none (workflow's checkState). A done or lingering issue has no head left
// to test.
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

// catchUpIssueStates reads key's event log on from progress a page at a time, each page under the
// retry rule of every boot catch-up (readWithRetries), so each page read and the applications of
// its events have a deadline of their own, and what a page applied is kept, in the cursor and in
// progress, whatever a later page meets. It returns after the log's last page, when readWithRetries
// passes over the issue, or with the error that fails the boot's attempt, progress then holding
// the page the retry reads next.
func (w *workflowRuntime) catchUpIssueStates(ctx context.Context, key string, progress *checkStatesProgress) error {
	// Planted fault 3 of v-boot-reads-missed-events-ci: the whole log under one budget, as at #7022
	// eae7e0d7, the cursor raised only once all of it is read and applied.
	_, err := w.readWithRetries(ctx, key, "the check states of an issue", func(attempt context.Context) error {
		events, err := w.dispatch.EventsAfter(attempt, key, progress.after)
		if err != nil {
			return fmt.Errorf("read the events of %s after %d: %w", key, progress.after, err)
		}
		var read, failed int64
		for _, event := range events {
			var header struct {
				Seq  int64  `json:"seq"`
				Type string `json:"type"`
			}
			if err := json.Unmarshal(event, &header); err != nil {
				return fmt.Errorf("read the events of %s: %w", key, err)
			}
			read = max(read, header.Seq)
			if header.Type != "check.state_changed" {
				continue
			}
			fact, unread, err := intake.DecodeDispatchEvent(w.dispatchProject, key, event)
			if err != nil {
				w.log.Warn("boot catch-up passed over a state event it could not read", "issue", key, "seq", header.Seq, "error", err)
				continue
			}
			if len(unread) > 0 {
				w.log.Warn("boot catch-up read a state event with fields it took as unknown", "issue", key, "seq", header.Seq, "unread", unread)
			}
			if err := w.applyCheckStateCatchUp(attempt, key, header.Seq, fact); err != nil {
				if attempt.Err() != nil {
					return err
				}
				w.log.Error("boot catch-up failed to apply a state event, and reads it again at the next boot", "issue", key, "seq", header.Seq, "error", err)
				if failed == 0 || header.Seq < failed {
					failed = header.Seq
				}
			}
		}
		through := read
		if failed > 0 {
			through = failed - 1
		}
		if through <= progress.after {
			return nil
		}
		return store.TransactWith(attempt, w.pool, pgx.TxOptions{}, func(ctx context.Context, tx pgx.Tx) error {
			return w.records.SetCheckStatesSeq(ctx, tx, key, through)
		})
	})
	return err
}

// catchUpStatesPage reads the page of key's event log after progress.after, applies every
// check.state_changed event in it, raises the cursor to the page's last sequence, or to just below
// the lowest sequence of a state event whose fact failed to apply, and only then moves progress past
// the page, so an attempt that ends before that reads the same page again. It says whether the log
// may hold more events after the page.
//
// It treats each event as the live Dispatch consumer does. An event of any other type is passed
// over before it is decoded: the issue's other events are the live consumer's and the asks'
// catch-up's. A state event the decoder refuses is logged and passed over for good, since the live
// consumer terminates it as poison. A state event whose fact fails to apply — the handler's error,
// or the database's — is logged, and the rest of the log is still applied, but the cursor stays
// just below it, so the next boot reads it again, as the live consumer retries it until it
// applies; that matters once an outage outlasts the notification stream's retention, when the
// event log is the only place the event is still held. Only the attempt's own end (ctx) stops it.
func (w *workflowRuntime) catchUpStatesPage(ctx context.Context, key string, progress *checkStatesProgress) (bool, error) {
	page, err := w.dispatch.EventsPage(ctx, key, progress.after)
	if err != nil {
		return false, fmt.Errorf("read the events of %s after %d: %w", key, progress.after, err)
	}
	failed := progress.failed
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
		if err != nil {
			w.log.Warn("boot catch-up passed over a state event it could not read", "issue", key, "seq", header.Seq, "error", err)
			continue
		}
		if len(unread) > 0 {
			w.log.Warn("boot catch-up read a state event with fields it took as unknown", "issue", key, "seq", header.Seq, "unread", unread)
		}
		if err := w.applyCheckStateCatchUp(ctx, key, header.Seq, fact); err != nil {
			if ctx.Err() != nil {
				return false, err
			}
			w.log.Error("boot catch-up failed to apply a state event, and reads it again at the next boot", "issue", key, "seq", header.Seq, "error", err)
			if failed == 0 || header.Seq < failed {
				failed = header.Seq
			}
		}
	}
	read := checkStatesProgress{after: page.Last, failed: failed}
	if cursor := read.cursor(); cursor > progress.cursor() {
		if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{}, func(ctx context.Context, tx pgx.Tx) error {
			return w.records.SetCheckStatesSeq(ctx, tx, key, cursor)
		}); err != nil {
			return false, err
		}
	}
	progress.after, progress.failed = read.after, read.failed
	return page.More, nil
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
