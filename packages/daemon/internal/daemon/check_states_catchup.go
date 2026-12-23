package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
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
// failed to apply, whose payload this release does not read whole (intake.ErrUnreadableCheckState)
// or whose state word it does not know (intake.ErrUnknownCheckStateWord), so the next boot reads
// that event again. Every issue starts at 0, the default of the migration that adds the cursor, so
// the first catch-up of each issue after the release reads its log from the start. An issue the
// workflow records only after the boot, or brings back from done or a linger then, is read from its
// cursor by the row the write that brought it in queued (record.CheckStatesRead,
// readCheckStatesOf), page by page as here, without waiting for the next boot.
//
// Only the logs that ran past their cursor are read. Every event Dispatch appends to an issue's
// log raises the issue's last_seq in the append's own transaction, so the boot's listing
// (workflowRuntime.reconcile, dispatch.IssueSummary.LastSeq) says which logs hold an event after
// their cursor; the listing is read after the durable consumers were opened, so an event appended
// after it is theirs to deliver. An issue the listing does not name is read from its cursor.

// checkStatesReaders is how many issues' logs the boot's catch-up of check states reads side by
// side. The catch-up's time is its waits for Dispatch's answers, at least one per issue it reads,
// so it overlaps them: each issue's pages stay in order on one reader, every fact a reader applies
// still takes intake's one fact lock, and each reader holds at most one pooled connection at a
// time.
const checkStatesReaders = 16

// checkStatesIssue is one issue the boot's catch-up of check states reads: its key and its cursor.
type checkStatesIssue struct {
	key    string
	cursor int64
}

// checkStatesProgress is how far one boot's catch-up of check states read one issue's log: after,
// the sequence of the last event it handled (applied, passed over or held below), or the last
// sequence of the last page it read, which the next page is read after; failed, the lowest
// sequence of a state event the next boot reads again, one whose fact failed to apply or whose
// payload or state word this release does not read, 0 for none; saved, the cursor the store holds
// as this boot read it or last wrote it; and done, whether it finished the issue, caught up or
// passed over. The boot keeps it across the retries of its attempt
// (workflowRuntime.checkStatesRead), so a retry reads on after the last event an attempt handled,
// even where an event the next boot reads again holds the cursor below it, and writes the page
// cursor an attempt lost after it handled events that write nothing, even where the retry's page
// is empty.
type checkStatesProgress struct {
	after, failed, saved int64
	done                 bool
}

// cursor is the issue's cursor that p leaves: just below failed, so the next boot reads that event
// again, or after where no event failed.
func (p checkStatesProgress) cursor() int64 {
	if p.failed > 0 {
		return p.failed - 1
	}
	return p.after
}

// holdBelow keeps the cursor p leaves below seq, a state event the next boot reads again.
func (p *checkStatesProgress) holdBelow(seq int64) {
	if p.failed == 0 || seq < p.failed {
		p.failed = seq
	}
}

// catchUpCheckStates catches up the check states of every issue of the project that the workflow
// records, is not done and does not linger, before the durable consumers start. An issue in any
// phase is read: the workflow's handler holds the state of an issue in any phase it records, and
// the workflow core decides from it only the move of a task that stands in testing (workflow's
// checkState). A done or lingering issue has no head left to test (statesCaughtUp). An issue
// whose log, as the boot's listing read it, runs no further than its cursor has nothing to read
// (listedSeqs) and is finished without a read; the others are read checkStatesReaders at a time.
//
// Each page of an issue's log follows the retry rule of every boot catch-up (readWithRetries): a
// page Dispatch refuses is read again for an error Dispatch may stop giving, then the issue is
// passed over, logged, with its cursor where the pages before it left it, so the next boot reads
// on from there; Dispatch not answering at all, a page's own deadline passing or a deadline of the
// listing makes the attempt transient, and the boot's readiness retry waits it out. How far it read
// each issue, and whether it finished it, caught up or passed over, is remembered across those
// retries (checkStatesRead), so a retry reads on after the last event it handled. The first read
// that fails the attempt ends the others at their next read or fact, each keeping what it applied.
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
			if !statesCaughtUp(issue) {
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
	unread := make([]string, 0, len(issues))
	for _, issue := range issues {
		progress, ok := w.checkStatesRead[issue.key]
		if !ok {
			// The listing is judged against the cursor as the boot found it, once: an issue an
			// earlier attempt began reading is read on from where that attempt left it.
			progress = &checkStatesProgress{after: issue.cursor, saved: issue.cursor}
			if listed, named := w.listedSeqs[issue.key]; named && listed <= issue.cursor {
				progress.done = true
			}
			w.checkStatesRead[issue.key] = progress
		}
		if !progress.done {
			unread = append(unread, issue.key)
		}
	}
	// Each reader owns the progress of the issues it reads; the map itself is only read here, and
	// written above, before any reader starts. Each takes a hold mark of its own (pg.Worker), so
	// one reader's transaction does not refuse another its connection. Every issue is handed out,
	// and one handed out after the attempt ended fails with that end, so the attempt succeeds only
	// when every reader read its issue.
	group, reading := errgroup.WithContext(ctx)
	group.SetLimit(checkStatesReaders)
	for _, key := range unread {
		progress := w.checkStatesRead[key]
		group.Go(func() error {
			if err := reading.Err(); err != nil {
				return err
			}
			if err := w.catchUpIssueStates(pg.Worker(reading, pg.ClassBoot), key, progress); err != nil {
				return err
			}
			progress.done = true
			return nil
		})
	}
	if err := group.Wait(); err != nil {
		return err
	}
	w.listedSeqs = nil
	return nil
}

// catchUpIssueStates reads key's event log on from progress a page at a time, each page under the
// retry rule of every boot catch-up (readWithRetries), so each page read and the applications of
// its events have a deadline of their own, and what each event applied is kept, in the cursor and
// in progress, whatever a later event or page meets. It returns after the log's last page, when
// readWithRetries passes over the issue, or with the error that fails the boot's attempt, progress
// then holding the last event the retry reads on after.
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
// catch-up's. A state event whose issue or serial the decoder cannot read is logged and passed over
// for good, since the live consumer terminates it as poison and no release can tie it to a serial.
// A state event whose issue and serial read but whose payload does not read whole
// (intake.ErrUnreadableCheckState), or whose state word this release does not know
// (intake.ErrUnknownCheckStateWord), is logged, and the rest of the log is still applied, but the
// cursor stays just below it: the live consumer terminates it too, and its serial stays unheld, so
// the log is the one place a release that reads it finds it, and the testing move's fence waits for
// that serial (record.Store.StatesFenceReached). A state event whose fact fails to apply — the
// handler's error, or the database's — is logged and held below the same way. The live consumer
// retries such an event until it applies or the intake gives it up at its bound and keeps it for a
// replay, and an outage can outlast the notification stream's retention, so the event log can be
// the only place the event is still held. Only the attempt's own end (ctx) stops it.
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
	end := checkStatesProgress{after: page.Last, failed: progress.failed}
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
// answers the cursor that transaction left, 0 where the event was passed over or held below, and
// returns only the attempt's own end (ctx); an event whose payload or state word this release does
// not read, or whose application failed, lowers progress.failed to seq.
func (w *workflowRuntime) catchUpStateEvent(ctx context.Context, key string, seq int64, event json.RawMessage, progress *checkStatesProgress) (int64, error) {
	fact, unread, err := intake.DecodeDispatchEvent(w.dispatchProject, key, event)
	if errors.Is(err, intake.ErrUnreadableCheckState) || errors.Is(err, intake.ErrUnknownCheckStateWord) {
		w.log.Warn("catch-up of check states read a state event whose payload or state word this release does not read, and reads it again at the next boot", "issue", key, "seq", seq, "error", err)
		progress.holdBelow(seq)
		return 0, nil
	}
	if err != nil {
		w.log.Warn("catch-up of check states passed over a state event whose issue or serial it could not read", "issue", key, "seq", seq, "error", err)
		return 0, nil
	}
	if len(unread) > 0 {
		w.log.Warn("catch-up of check states read a state event with fields it took as unknown", "issue", key, "seq", seq, "unread", unread)
	}
	raised := checkStatesProgress{after: seq, failed: progress.failed}
	if err := w.applyCheckStateCatchUp(ctx, key, seq, raised.cursor(), fact); err != nil {
		if ctx.Err() != nil {
			return 0, err
		}
		w.log.Error("catch-up of check states failed to apply a state event, and reads it again at the next boot", "issue", key, "seq", seq, "error", err)
		progress.holdBelow(seq)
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
