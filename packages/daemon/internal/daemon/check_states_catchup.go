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
// reads only the events after it, and raises it to the last sequence it read, or to just below the
// first state event it reads again at the next boot — one whose fact failed to apply, or one whose
// state this release does not know (intake.ErrUnknownCheckStateWord) — so the next boot reads that
// event again. Every issue starts at 0, the default of the migration that adds the cursor, and
// 20261130205627_check_state_serials sets each back to 0, so the first catch-up of each issue
// after either release reads its log from the start, and an issue the workflow records only later
// is read from the start at the boot after that.

// checkStatesIssue is one issue the boot's catch-up of check states reads: its key and its cursor.
type checkStatesIssue struct {
	key    string
	cursor int64
}

// catchUpCheckStates catches up the check states of every issue of the project that the workflow
// records, is not done and does not linger, one after another, before the durable consumers start.
// The workflow's handler holds the state of an issue in any phase it records; a state event can
// move only an issue in testing whose tester completed (workflow's checkState and redecideTesting).
// A done or lingering issue has no head left to test.
//
// It follows the retry rule of every boot catch-up (readWithRetries): an issue Dispatch refuses
// is read again for an error Dispatch may stop giving, then passed over, logged, with its cursor
// where it stood, so the next boot reads it again; Dispatch not answering at all, an issue's own
// deadline passing or a deadline of the listing makes the attempt transient, and the boot's
// readiness retry waits it out. An issue it finished, caught up or passed over, is remembered
// across those retries (checkStatesCaughtUp), so a retry resumes after it.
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
	if w.checkStatesCaughtUp == nil {
		w.checkStatesCaughtUp = map[string]struct{}{}
	}
	for _, issue := range issues {
		if _, ok := w.checkStatesCaughtUp[issue.key]; ok {
			continue
		}
		if _, err := w.readWithRetries(ctx, issue.key, "the check states of an issue", func(attempt context.Context) error {
			return w.catchUpIssueStates(attempt, issue)
		}); err != nil {
			return err
		}
		w.checkStatesCaughtUp[issue.key] = struct{}{}
	}
	return nil
}

// catchUpIssueStates reads issue's event log after its cursor, applies every check.state_changed
// event in it, and raises the cursor to the last sequence it read, or to just below the lowest
// sequence of a state event it reads again at the next boot.
//
// It treats each event as the live Dispatch consumer does. An event of any other type is passed
// over before it is decoded: the issue's other events are the live consumer's and the asks'
// catch-up's. A state event with no readable identity is logged and passed over for good, since
// the live consumer terminates it as poison and the decoder cannot tie its serial to the issue.
// If the identity reads but the rest does not, the catch-up applies the same serial-only fact as
// the live consumer: the serial counts toward the fence without changing any set or state. An
// otherwise readable state event with a state word this release does not know
// (intake.ErrUnknownCheckStateWord) leaves its serial unheld and stops the cursor just below it.
// Each boot reads it again; once a release reads the word, it holds the state and serial and
// decides the move again. If a fact fails to apply — the handler's error, or the database's —
// the error is logged and the rest of the log is still applied. The cursor stops just below that
// event, so the next boot reads it again, as the live consumer retries it until it applies.
// That matters once an outage outlasts the notification stream's retention, when the event log
// is the only place the event is still held. Only the boot's own end (ctx) stops it.
func (w *workflowRuntime) catchUpIssueStates(ctx context.Context, issue checkStatesIssue) error {
	events, err := w.dispatch.EventsAfter(ctx, issue.key, issue.cursor)
	if err != nil {
		return fmt.Errorf("read the events of %s after %d: %w", issue.key, issue.cursor, err)
	}
	// again is the lowest sequence of a state event the next boot reads again, 0 for none.
	var read, again int64
	readAgain := func(seq int64) {
		if again == 0 || seq < again {
			again = seq
		}
	}
	for _, event := range events {
		var header struct {
			Seq  int64  `json:"seq"`
			Type string `json:"type"`
		}
		if err := json.Unmarshal(event, &header); err != nil {
			return fmt.Errorf("read the events of %s: %w", issue.key, err)
		}
		read = max(read, header.Seq)
		if header.Type != "check.state_changed" {
			continue
		}
		fact, unread, err := intake.DecodeDispatchEvent(w.dispatchProject, issue.key, event)
		if errors.Is(err, intake.ErrUnknownCheckStateWord) {
			w.log.Warn("boot catch-up holds back a state event whose state this release does not know, and reads it again at the next boot",
				"issue", issue.key, "seq", header.Seq, "error", err)
			readAgain(header.Seq)
			continue
		}
		if err != nil {
			w.log.Warn("boot catch-up passed over a state event it could not read", "issue", issue.key, "seq", header.Seq, "error", err)
			continue
		}
		if len(unread) > 0 {
			w.log.Warn("boot catch-up read a state event with fields it took as unknown", "issue", issue.key, "seq", header.Seq, "unread", unread)
		}
		if err := w.applyCheckStateCatchUp(ctx, issue.key, header.Seq, fact); err != nil {
			if ctx.Err() != nil {
				return err
			}
			w.log.Error("boot catch-up failed to apply a state event, and reads it again at the next boot", "issue", issue.key, "seq", header.Seq, "error", err)
			readAgain(header.Seq)
		}
	}
	through := read
	if again > 0 {
		through = again - 1
	}
	if through <= issue.cursor {
		return nil
	}
	return store.TransactWith(ctx, w.pool, pgx.TxOptions{}, func(ctx context.Context, tx pgx.Tx) error {
		return w.records.SetCheckStatesSeq(ctx, tx, issue.key, through)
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
