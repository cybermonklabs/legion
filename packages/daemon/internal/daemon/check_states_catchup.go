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

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/programbound"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The boot's catch-up of check states: the check.state_changed events Dispatch appended to an
// issue's event log while this daemon did not take them — down, or a release that took them as no
// fact — read from that log and applied through the live decoder and the workflow's handler, so
// the states and the heads' sets stand as the live events would have left them.
//
// Every issue keeps a durable cursor, recorded or not (record.Store.CheckStatesSeqs): a recorded
// issue on its row (issues.check_states_seq), any other in check_state_cursors. The catch-up reads
// an issue's log after that cursor, a page at a time (dispatch.Client.EventsPage), and advances it
// only after the corresponding facts commit. A failed or unknown state event holds the cursor
// below that event so the next boot reads it again. It reads an issue's log only where Dispatch's
// project listing names a last sequence above the cursor (dispatch.IssueSummary.LastSeq), so a
// quiet issue costs a boot no read. Migration 20261207134404 sets every recorded issue's cursor back
// to 0, so the first boot after the upgrade reads each recorded issue's log from the start.
//
// The listing also names issues the workflow has not recorded, whose live events the workflow
// holds even without an issue row (workflow's checkState). The boot reads, before the durable
// consumers start, only the recorded issues that are not done and do not linger, the only ones
// with a testing move to decide (catchUpCheckStates). It reads every other issue of the listing,
// unrecorded, done or lingering, after the consumers start (catchUpListedCheckStates), so a project
// of many such issues, every cursor at 0 on the first boot after the upgrade, holds no consumer
// back. An unrecorded issue moves nothing until it is recorded and its tester completes, and that
// move waits on its fence until the read holds every serial through the test record's.

// checkStatesIssue is one issue whose check states the boot's catch-up reads: its key, its durable
// cursor, and lastSeq, the last sequence of its event log Dispatch's listing names, -1 for a
// recorded issue the listing does not name.
type checkStatesIssue struct {
	key             string
	cursor, lastSeq int64
}

// caughtUp says whether the listing names no event of i's log after its cursor.
func (i checkStatesIssue) caughtUp() bool {
	return i.lastSeq >= 0 && i.lastSeq <= i.cursor
}

// progress is how far the catch-up has read i's log before its first page: its cursor, finished
// already where the listing names no event after it.
func (i checkStatesIssue) progress() *checkStatesProgress {
	return &checkStatesProgress{after: i.cursor, saved: i.cursor, done: i.caughtUp()}
}

// checkStatesProgress is how far one traversal of an issue's log read: after, the sequence of the
// last event it handled (applied, passed over, held back or failed), or the last sequence of the
// last page it read, which the next page is read after; again, the lowest sequence of a state event
// the next boot reads again — one whose fact failed to apply, or one whose state this release does
// not know — 0 for none; saved, the cursor the store holds as this traversal read it or last wrote
// it; done, whether the boot finished the issue, caught up or passed over; and before, what the
// daemon held at each head the traversal names before its first event applied there
// (catchUpBefore). The boot (workflowRuntime.checkStatesRead) and the read after the consumers
// start (catchUpListedCheckStates) keep progress across retries, so a retry reads on after the
// last event an attempt handled, even where an event holds the cursor below it, writes the page
// cursor an attempt lost after it handled events that write nothing, even where the retry's page
// is empty, and still tells the failures the events an earlier attempt applied left standing.
type checkStatesProgress struct {
	after, again, saved int64
	done                bool
	before              catchUpBefore
}

// cursor is the issue's cursor that p leaves: just below again, so the next boot reads that event
// again, or after where no event is read again.
func (p checkStatesProgress) cursor() int64 {
	if p.again > 0 {
		return p.again - 1
	}
	return p.after
}

// catchUpCheckStates is the boot's probe of check states: it catches up every issue of this
// daemon's project the workflow records that is not done and does not linger, listed or not, one
// after another, before the durable consumers start. It reads an issue's log only where the
// listing names an event after the issue's cursor, or does not name the issue. It keeps every other
// issue the listing names for catchUpListedCheckStates, which reads them after the consumers start.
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
	probed, listed, err := w.checkStatesIssues(ctx)
	if err != nil {
		return err
	}
	w.checkStatesListed = listed
	if w.checkStatesRead == nil {
		w.checkStatesRead = map[string]*checkStatesProgress{}
	}
	for _, issue := range probed {
		progress, ok := w.checkStatesRead[issue.key]
		if !ok {
			progress = issue.progress()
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
// and head. It outlives events, pages and retries of the issue's catch-up within one boot
// (catchUpCheckStates, catchUpListedCheckStates), so a retry after the events applied still tells
// the failures they left standing, and a later event's pass replaces an earlier event's failure
// before anything is told.
type catchUpBefore map[statesHead]workflow.StatesAt

// statesHead is one head of one repository, a key of catchUpBefore.
type statesHead struct{ repo, head string }

// catchUpListedCheckStates catches up, one after another, every issue Dispatch's listing named at
// the boot that its probe did not read (catchUpCheckStates): each issue of the project the
// workflow has not recorded, and each recorded one that is done or lingers. run starts it beside
// the durable consumers, after the boot, so neither holds the other up: a state event a consumer
// delivers while this reads is applied twice at most, and the second application changes nothing,
// since the store keeps a state and a head's set only over a lower sequence and holds a serial
// once. It reads each issue as the probe does (catchUpIssueStates) and writes the same cursors. An
// issue Dispatch does not answer for is read again after catchUpRetryDelay, on after the last event
// its read handled; any other failure is logged, and the next boot reads the issue again after its
// cursor. It returns once every issue is finished, or when ctx ends.
func (w *workflowRuntime) catchUpListedCheckStates(ctx context.Context) {
	delay := w.catchUpRetryDelay
	if delay == 0 {
		delay = catchUpRetryDelay
	}
	read := make(map[string]*checkStatesProgress, len(w.checkStatesListed))
	for {
		retry := false
		for _, issue := range w.checkStatesListed {
			progress, ok := read[issue.key]
			if !ok {
				progress = issue.progress()
				read[issue.key] = progress
			}
			if progress.done {
				continue
			}
			err := w.catchUpIssueStates(ctx, issue.key, progress)
			if ctx.Err() != nil {
				return
			}
			if dispatch.Unreachable(err) {
				retry = true
				w.log.Warn("the catch-up of the check states of a listed issue failed; retained for retry",
					"issue", issue.key, "retryIn", delay, "error", err)
				continue
			}
			progress.done = true
			if err != nil {
				w.log.Warn("the catch-up of the check states of a listed issue failed; its next boot reads them", "issue", issue.key, "error", err)
			}
		}
		if !retry {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}

// checkStatesIssues is every issue whose check states the boot's catch-up reads, each in key order
// with its durable cursor and the last sequence the listing names: probed, each issue of this
// daemon's project the workflow records that is not done and does not linger, whether the listing
// names it or not; and listed, every other issue of the project the listing names. It reads
// Dispatch outside the store transaction. The unpaged listing returns the project's whole issue
// list; it rejects keys of other projects even if Dispatch answers one by mistake.
func (w *workflowRuntime) checkStatesIssues(ctx context.Context) (probed, listed []checkStatesIssue, err error) {
	listing, cancel := context.WithTimeout(ctx, programbound.Of(&bootTimeout))
	summaries, err := w.dispatch.ListIssues(listing, w.dispatchProject, nil)
	cancel()
	if err != nil {
		if ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
			return nil, nil, &dispatch.TransientError{Err: fmt.Errorf("list the project's issues for check states: %w", err)}
		}
		return nil, nil, fmt.Errorf("list the project's issues for check states: %w", err)
	}
	lastSeqs := make(map[string]int64, len(summaries))
	for _, issue := range summaries {
		if claim.IsIssueKey(issue.Key) && claim.KeyOfProject(w.dispatchProject, issue.Key) {
			lastSeqs[issue.Key] = issue.LastSeq
		}
	}
	listing, cancel = context.WithTimeout(ctx, programbound.Of(&bootTimeout))
	err = store.TransactWith(listing, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		recorded, err := w.records.Issues(ctx, tx)
		if err != nil {
			return err
		}
		probes := make(map[string]bool, len(recorded))
		for _, issue := range recorded {
			if claim.KeyOfProject(w.dispatchProject, issue.Key) && issue.Phase != phase.Done && !issue.Lingers() {
				probes[issue.Key] = true
			}
		}
		keys := make([]string, 0, len(lastSeqs)+len(probes))
		for key := range lastSeqs {
			keys = append(keys, key)
		}
		for key := range probes {
			if _, ok := lastSeqs[key]; !ok {
				keys = append(keys, key)
			}
		}
		slices.Sort(keys)
		cursors, err := w.records.CheckStatesSeqs(ctx, tx, keys)
		if err != nil {
			return err
		}
		probed, listed = nil, nil
		for _, key := range keys {
			issue := checkStatesIssue{key: key, cursor: cursors[key], lastSeq: -1}
			if lastSeq, ok := lastSeqs[key]; ok {
				issue.lastSeq = lastSeq
			}
			if probes[key] {
				probed = append(probed, issue)
			} else {
				listed = append(listed, issue)
			}
		}
		return nil
	})
	cancel()
	if err != nil {
		if ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
			return nil, nil, &dispatch.TransientError{Err: fmt.Errorf("list the issues whose check states to catch up: %w", err)}
		}
		return nil, nil, fmt.Errorf("list the issues whose check states to catch up: %w", err)
	}
	return probed, listed, nil
}

// catchUpIssueStates reads key's event log on from progress a page at a time, each page under the
// retry rule of every boot catch-up (readWithRetries), so each page read and the applications of
// its events have a deadline of their own, and what each event applied is kept, in the cursor and
// in progress, whatever a later event or page meets. It returns after the log's last page, when
// readWithRetries passes over the issue, or with the error that fails the boot's attempt, progress
// then holding the last event the retry reads on after.
//
// A live state event tells the implementer of a failed CI job at once (workflow's checkState).
// Here a later event of the same log can replace that failure: a failure and then a pass of the
// same check, both appended while the daemon was down, or read again after a way back reset the
// cursor. So the events apply under workflow.CatchingUpStates, which tells nobody, and once the
// traversal ends or passes over an unreadable page the engine tells each failure that stands and
// was not held before (workflow's TellStandingCIFailures), in its own retried transaction after
// the events' and pages' cursor writes. progress.before is what the daemon held at each head the
// events name before the first of them applied (catchUpBefore); a head this attempt reads that
// before does not hold yet is read before any event of it applies (readStateBefore). A boot that
// stops after the events applied and before that transaction commits leaves those failures
// untold: the next boot holds them already when it reads before.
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

// catchUpStatesPage reads the page of key's event log after progress.after and applies every
// check.state_changed event in it, moving progress past each event as it handles it, so an attempt
// that ends inside the page leaves its retry to read on after the last event it handled. The
// transaction of each state event raises the cursor to that event, and after the page the cursor
// is raised to the page's last sequence, each raise no higher than just below the lowest sequence
// of a state event the next boot reads again (checkStatesProgress.cursor). It says whether the log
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
// event, so the next boot reads it again. The live consumer retries such an event until it
// applies or the intake gives it up at its bound and keeps it for a replay, and an outage can
// outlast the notification stream's retention, so the event log can be the only place the event
// is still held. Either event holds only the cursor: progress still moves past it, so this boot,
// a retry of its attempt included, reads and applies the events after it. Only the attempt's own
// end (ctx) stops it. Events apply under CatchingUpStates so only the failures left standing are
// told afterward (catchUpIssueStates).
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

// readStateBefore adds to progress.before what the daemon holds of issue's checks at the head
// fact names, where fact is a readable state event and progress.before does not hold that head
// yet, in a read-only transaction of its own (catchUpBefore), before fact applies. The events of
// a head change only that head's states, so the read before the first of them is what the daemon
// held before the catch-up applied any of them.
func (w *workflowRuntime) readStateBefore(ctx context.Context, issue string, fact intake.Fact, progress *checkStatesProgress) error {
	event, ok := fact.(intake.DispatchCheckState)
	if !ok || event.Unreadable != "" {
		return nil
	}
	at := statesHead{repo: event.Repo, head: event.Head}
	if _, ok := progress.before[at]; ok {
		return nil
	}
	return store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		held, err := w.records.HeadStates(ctx, tx, issue, at.repo, at.head)
		if err != nil {
			return fmt.Errorf("read the states of %s at %s of %s before its catch-up: %w", issue, at.head, at.repo, err)
		}
		if progress.before == nil {
			progress.before = catchUpBefore{}
		}
		progress.before[at] = workflow.StatesAt{Repo: at.repo, Head: at.head, States: held.States}
		return nil
	})
}

// catchUpStateEvent applies the check.state_changed event at seq of key's log as catchUpStatesPage
// says, under workflow.CatchingUpStates once the states before it are read (readStateBefore),
// raising key's cursor in the event's own transaction no higher than progress lets it. It answers
// the cursor that transaction left, 0 where the event was passed over, held back for its state
// word or its fact failed, and returns only the attempt's own end (ctx) or a failed read of the
// states before it; an event held back or whose application failed lowers progress.again to seq.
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
	if err := w.readStateBefore(ctx, key, fact, progress); err != nil {
		return 0, err
	}
	raised := checkStatesProgress{after: seq, again: progress.again}
	if err := w.applyCheckStateCatchUp(workflow.CatchingUpStates(ctx), key, seq, raised.cursor(), fact); err != nil {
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
// attempt does not apply an event twice. What it costs is one fact transaction per state event the
// catch-up reads after the cursor: at a boot, before any consumer applies a fact, for the issues
// its probe reads (catchUpCheckStates), and beside the consumers for the rest of the listing
// (catchUpListedCheckStates).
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
