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
// reads only the events after it, and raises it to the last sequence it read, or to just below the
// first state event whose fact failed to apply, so the next boot reads that event again. Every
// issue starts at 0, the default of the migration that adds the cursor, so the first catch-up of
// each issue after the release reads its log from the start, and an issue the workflow records
// only later is read from the start at the boot after that.

// checkStatesIssue is one issue the boot's catch-up of check states reads: its key and its cursor.
type checkStatesIssue struct {
	key    string
	cursor int64
}

// catchUpCheckStates catches up the check states of every issue of the project that the workflow
// records, is not done and does not linger, one after another, before the durable consumers start.
// An issue in any phase is read: the workflow's handler holds the state of an issue in any phase
// it records, and moves none (workflow's checkState). A done or lingering issue has no head left
// to test.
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
		before := statesBefore{}
		if _, err := w.readWithRetries(ctx, issue.key, "the check states of an issue", func(attempt context.Context) error {
			return w.catchUpIssueStates(attempt, issue, before)
		}); err != nil {
			return err
		}
		w.checkStatesCaughtUp[issue.key] = struct{}{}
	}
	return nil
}

// statesBefore is what the daemon held of one issue's checks at each head the issue's catch-up
// read state events of, read before the catch-up applied the first of them there, by repository
// and head. It outlives a retry of the issue's catch-up within one boot (catchUpCheckStates), so a
// retry after the events applied still tells the failures they left standing.
type statesBefore map[statesHead]workflow.StatesAt

// statesHead is one head of one repository, a key of statesBefore.
type statesHead struct{ repo, head string }

// caughtUpState is one state event of an issue's log the catch-up applies: its sequence and its
// decoded fact.
type caughtUpState struct {
	seq  int64
	fact intake.Fact
}

// catchUpIssueStates reads issue's event log after its cursor, applies every check.state_changed
// event in it, tells the implementer of each failure the events left standing, and raises the
// cursor to the last sequence it read, or to just below the lowest sequence of a state event whose
// fact failed to apply.
//
// It treats each event as the live Dispatch consumer does. An event of any other type is passed
// over before it is decoded: the issue's other events are the live consumer's and the asks'
// catch-up's. A state event the decoder refuses is logged and passed over for good, since the live
// consumer terminates it as poison. A state event whose fact fails to apply — the handler's error,
// or the database's — is logged, and the rest of the log is still applied, but the cursor stops
// just below it, so the next boot reads it again, as the live consumer retries it until it
// applies; that matters once an outage outlasts the notification stream's retention, when the
// event log is the only place the event is still held. Only the boot's own end (ctx) stops it.
//
// A live state event tells the implementer of a failed CI job at once (workflow's checkState).
// Here a later event of the same log can replace that failure: a failure and then a pass of the
// same check, both appended while the daemon was down, or read again after a way back reset the
// cursor. So the events apply under workflow.CatchingUpStates, which tells nobody, and once all
// of them are applied the engine tells each failure that stands and was not held before
// (workflow's TellStandingCIFailures), in the transaction that raises the cursor. before is what
// the daemon held at each head the events name before the first of them applied (statesBefore);
// a head this attempt reads that before does not hold yet is read now, before any event of it
// applies. A boot that stops after the events applied and before that transaction commits leaves
// those failures untold: the next boot holds them already when it reads before.
func (w *workflowRuntime) catchUpIssueStates(ctx context.Context, issue checkStatesIssue, before statesBefore) error {
	events, err := w.dispatch.EventsAfter(ctx, issue.key, issue.cursor)
	if err != nil {
		return fmt.Errorf("read the events of %s after %d: %w", issue.key, issue.cursor, err)
	}
	var read, failed int64
	var states []caughtUpState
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
		if err != nil {
			w.log.Warn("boot catch-up passed over a state event it could not read", "issue", issue.key, "seq", header.Seq, "error", err)
			continue
		}
		if len(unread) > 0 {
			w.log.Warn("boot catch-up read a state event with fields it took as unknown", "issue", issue.key, "seq", header.Seq, "unread", unread)
		}
		states = append(states, caughtUpState{seq: header.Seq, fact: fact})
	}
	if err := w.readStatesBefore(ctx, issue.key, states, before); err != nil {
		return err
	}
	catchingUp := workflow.CatchingUpStates(ctx)
	for _, state := range states {
		if err := w.applyCheckStateCatchUp(catchingUp, issue.key, state.seq, state.fact); err != nil {
			if ctx.Err() != nil {
				return err
			}
			w.log.Error("boot catch-up failed to apply a state event, and reads it again at the next boot", "issue", issue.key, "seq", state.seq, "error", err)
			if failed == 0 || state.seq < failed {
				failed = state.seq
			}
		}
	}
	through := read
	if failed > 0 {
		through = failed - 1
	}
	if len(before) == 0 && through <= issue.cursor {
		return nil
	}
	heads := slices.SortedFunc(maps.Values(before), func(a, b workflow.StatesAt) int {
		return cmp.Or(strings.Compare(a.Repo, b.Repo), strings.Compare(a.Head, b.Head))
	})
	return store.TransactWith(ctx, w.pool, pgx.TxOptions{}, func(ctx context.Context, tx pgx.Tx) error {
		if err := w.engine.TellStandingCIFailures(ctx, tx, issue.key, heads); err != nil {
			return err
		}
		if through <= issue.cursor {
			return nil
		}
		return w.records.SetCheckStatesSeq(ctx, tx, issue.key, through)
	})
}

// readStatesBefore adds to before what the daemon holds of issue's checks at each head that
// states name and before does not hold yet, in one read-only transaction (statesBefore).
func (w *workflowRuntime) readStatesBefore(ctx context.Context, issue string, states []caughtUpState, before statesBefore) error {
	var unread []statesHead
	for _, state := range states {
		event, ok := state.fact.(intake.DispatchCheckState)
		if !ok {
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
