package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// status is the executor of a Dispatch status row, the daemon's one way of writing an issue's
// status (R20, R24 and R26 of dispatch://INFRA-3320; decisions 6, 11 and 12 of
// dispatch://INFRA-4730). run has checked the row's fence on the record before it reaches here:
// a row of an earlier run or phase entry finishes there, unwritten. A row that names the row it
// follows (record.StatusWrite.After) waits until that row has finished. A row with an option of
// the status-change route whose attempt is still open sends that attempt again as it is, with no
// read of Dispatch first (changeStatus). Otherwise the row reads the issue, settles what its kind
// settles against that read, posts its reason, and writes at the sequence of its last read
// (writeStatus), each write only once the record has seen Dispatch's events up to that sequence
// and still stands at the row's run and phase entry (readStands).
func (r *outbox) status(ctx context.Context, row record.OutboxRow, payload record.StatusWrite, settled *bool) error {
	if r.dispatch == nil {
		return errors.New("dispatch status executor has no Dispatch client")
	}
	if r.beforeStatusWrite != nil {
		r.beforeStatusWrite(row)
	}
	defer r.issueLocks.Lock(row.Issue)()
	if row.ID != 0 && r.issueLocks != nil {
		var leased bool
		err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			leased, err = r.records.OutboxLeased(ctx, tx, row.ID, row.LeaseToken)
			return err
		})
		if err != nil || !leased {
			return err
		}
	}
	rule, err := ruleFor(payload.Kind)
	if err != nil {
		return fmt.Errorf("outbox row %d: %w", row.ID, err)
	}
	if r.statusRowChecked != nil {
		r.statusRowChecked(ctx, row)
	}
	if err := r.awaitAfter(ctx, row, payload); err != nil {
		return err
	}
	if payload.HasOption() {
		attempt, err := r.attemptOf(ctx, row)
		if err != nil {
			return err
		}
		if attempt.Open() {
			return r.changeStatus(ctx, row, payload, rule, nil, attempt, settled)
		}
	}
	// A status call's row is held to its caller's reading first (callFence): a status move someone
	// other than the daemon made after that reading is Dispatch's refusal of the write, told to the
	// caller. The row goes on from the fence's own read of the issue, so it writes at the sequence
	// the fence checked.
	var issue dispatch.Issue
	if payload.CallFenced() {
		var done bool
		if issue, done, err = r.callFence(ctx, row, payload, rule, settled); err != nil || done {
			return err
		}
	} else if issue, err = r.dispatch.IssueRow(ctx, row.Issue); err != nil {
		return fmt.Errorf("read Dispatch issue %s before status write: %w", row.Issue, err)
	}
	if payload.Kind == record.ReassertStatusRow && payload.ObservedSeq > 0 &&
		issue.LastSeq == payload.ObservedSeq && issue.Status != payload.ObservedStatus {
		// A failed acceptance request may still land. Posting at this sequence fences it.
		if err := r.message(ctx, row, record.MessagePost{Body: fmt.Sprintf(
			"The daemon's %s write of %s may not have landed when it was made: this message ends any chance that it lands later. "+
				"If it landed before this message, the daemon writes %s back.",
			payload.ObservedStatus, row.Issue, payload.Status)}); err != nil {
			return err
		}
		if issue, err = r.dispatch.IssueRow(ctx, row.Issue); err != nil {
			return fmt.Errorf("read %s after fencing its acceptance write: %w", row.Issue, err)
		}
	}
	if protected, err := r.overAcceptance(ctx, row, payload, issue); err != nil || protected {
		return err
	}
	proceed, err := rule.firstAttempt(ctx, r, row, payload, issue)
	if err != nil || !proceed {
		return err
	}
	// For a fenced call, callFence has already decided which Dispatch moves supersede it.
	// The generic status comparison cannot tell an earlier daemon write from a person's move.
	if !payload.CallFenced() && statusMoved(rule, payload, issue) {
		return nil
	}
	// A write's reason goes on the issue first, so it is there before the status moves the issue:
	// a done write's before the close, and a workflow move's before the move it explains.
	// It is posted as this row's message, so a retry after a failed write finds it and posts none.
	// The post is an event of the issue and moves its sequence, so the issue read above is stale
	// the moment it lands and the write is fenced on a read made after it (writeStatus). Fenced on
	// the older read, the first write of every row carrying a reason would be refused
	// (ISSUE_CHANGED) and pay another issue read, and for an ordinary row a record read, before
	// making the write that was always going to land. The post's own event reaches the consumer as
	// every event does and moves the issue's cursor (record.Issue.SeenSeq), so it holds the wait
	// before the write (readStands) no longer than the consumer takes to deliver it.
	//
	// A reason Dispatch refuses the same way on every attempt (dispatch.PermanentRefusal, a block
	// over its own bound among them) must not cost the issue its status, which is the write its
	// lifecycle stands on: the status is written all the same, and the refusal goes back wrapped
	// (statusWriteFailure) so the row is finished refused with the architect told that the status
	// stands. Any other failure of the post goes back as it is and the row retries on its backoff.
	var refused error
	if payload.Reason != "" {
		if maySend, err := r.statusSendAllowed(ctx, row, payload, issue, nil); err != nil || !maySend {
			return err
		}
		if err := r.message(ctx, row, record.MessagePost{Body: payload.Reason}); err != nil {
			if _, permanent := dispatch.PermanentRefusal(err); !permanent {
				return err
			}
			refused = err
		}
		if issue, err = r.dispatch.IssueRow(ctx, row.Issue); err != nil {
			return fmt.Errorf("read Dispatch issue %s after posting the reason of its status write: %w", row.Issue, err)
		}
	}
	if err := r.writeStatus(ctx, row, payload, rule, issue, settled); err != nil {
		return &statusWriteFailure{err: err, wrote: statusWrites{reason: refused == nil && payload.Reason != ""}}
	}
	// The status stands, so a reason Dispatch refused for good is reported with that fact rather
	// than retried: the row is finished refused and the architect told which of the two writes
	// the issue holds (statusRefusalTold).
	if refused != nil {
		return &statusWriteFailure{err: refused, wrote: statusWrites{status: true}}
	}
	return nil
}

// overAcceptance protects a committed acceptance from a stale repair or rollback.
// A fresh status call is judged by its own sequence and ownership fence.
func (r *outbox) overAcceptance(ctx context.Context, row record.OutboxRow, payload record.StatusWrite, shown dispatch.Issue) (bool, error) {
	if payload.CallFenced() || payload.Status == shown.Status ||
		(payload.Kind != record.OrdinaryStatusRow && payload.Kind != record.ReassertStatusRow) {
		return false, nil
	}
	if !record.AcceptedStatus(shown.Status) {
		return false, nil
	}
	current, err := r.recordedIssue(ctx, row.Issue)
	if err != nil || current == nil {
		return false, err
	}
	return shown.Status == record.DoneStatus && current.Status == record.DoneStatus ||
		shown.Status != record.DoneStatus && record.Accepted(*current), nil
}

// statusWriteReads bounds how often one status row reads its issue again after Dispatch refused
// the write at the sequence that row read (ISSUE_CHANGED). Every event moves an issue's sequence,
// the daemon's own message posts among them, so a refusal usually says only that the read was
// overtaken and the next one wins; a run of them is an issue being edited faster than the daemon
// writes, which the row's own backoff waits out rather than this loop spinning on.
const statusWriteReads = 3

// writeStatus writes payload's status on the sequence of the read this row has just made
// (dispatch.Client.SetStatusAt), so a change Dispatch recorded after that read is refused rather
// than written over (dispatch://INFRA-714/spec R4). The sequence is the read's, never the one the
// phase decision saw: every event moves it, the daemon's own posts included, so a row carrying
// that older number would be refused almost every time. A row with an option of the
// status-change route is written there instead (changeStatus).
//
// Each write waits until the record has seen Dispatch's events up to the read's sequence, and
// is made only while the record still stands at the row's run and phase entry (readStands): the
// read can show a stop and a return the daemon has not yet applied, whose entry the row must not
// write across (R20 of dispatch://INFRA-3320).
//
// A write whose kind waits for its parent (statusRowRule.waitsForParent: a set-back into work)
// waits one more thing (awaitParentInWork): that Dispatch shows the issue's parent in work where
// the record has it in work, since Dispatch's parent rule (R24 of dispatch://INFRA-3320) refuses a
// child's write into work under a parent out of work. A row whose parent has a write into work
// queued is not claimable until that write has finished (record's outboxInOrder); the wait covers
// a parent whose own event, and so whose row, the daemon has not yet applied.
//
// ISSUE_CHANGED is no failure of the write and no permanent refusal (dispatch.PermanentRefusal),
// so nothing is dropped over it. The row reads the issue again, a status call's row in its fence
// (callFence), and writes again only while that fresh read passes the rule its own kind is judged
// by (stillWanted). A read already at the status the row carries is this write's work, done by
// someone else; a read at any status the row does not take the issue at (statusMoved) is a change
// made after the row's read, which the row never writes over, whether it took the issue out of the
// workflow or moved it along within one. A PARENT_STATUS_CONFLICT and a 403
// LEGION_STATUS_SCOPE_REQUIRED are the refusals the row answers itself (statusRefusal).
//
// What this read never does is reach the engine. Dispatch's read says what the issue is now and
// never who wrote it, so the engine would have to take every change it shows for a person's, and
// two of the daemon's own rows exist precisely because a change was not a person's: a session's
// own close or park, which the re-assert undoes, would be taken for a person's move of the issue
// out of Legion's work, freeing its slot. A change Dispatch recorded reaches the engine through its
// own event, with its actor (dispatch://INFRA-714/spec R4); this read decides one thing, whether
// to write.
//
// rule is the row's kind's rule, which its caller resolved once for the row (ruleFor) before
// anything was written. It is resolved there rather than here, at the refusal that first asks
// for it, so a kind nobody gave a rule fails its row before the first write and reaches Dispatch
// with nothing, whichever path brought the row here.
func (r *outbox) writeStatus(ctx context.Context, row record.OutboxRow, payload record.StatusWrite, rule statusRowRule, read dispatch.Issue, settled *bool) error {
	if payload.HasOption() {
		// The row's last attempt, ended, numbers the next: its key is never sent again.
		attempt, err := r.attemptOf(ctx, row)
		if err != nil {
			return err
		}
		attempt.Body = nil
		return r.changeStatus(ctx, row, payload, rule, &read, attempt, settled)
	}
	for range statusWriteReads {
		// A status Dispatch already shows is this row's work, done: the write is not made again,
		// and the row counts as written. The repair queues a row on every turn while the record's
		// own DispatchStatus is stale (status_repair.go), so without this the daemon would write
		// a status Dispatch holds once a turn for as long as that staleness lasts.
		if read.Status == payload.Status {
			r.log.Info("outbox status write found Dispatch already at its status and wrote nothing",
				"row", row.ID, "issue", row.Issue, "status", payload.Status)
			return r.finishPlainStatus(ctx, row, payload, read, false, settled)
		}
		if stands, err := r.readStands(ctx, row, payload, rule, read); err != nil || !stands {
			return err
		}
		if err := r.awaitParentInWork(ctx, row, payload, rule, read); err != nil {
			return err
		}
		written, sent, err := r.sendPlainStatus(ctx, row, payload, read)
		if !sent {
			return err
		}
		r.logCallWrite(row, payload, read.LastSeq, err)
		if err == nil {
			return r.finishPlainStatus(ctx, row, payload, written, true, settled)
		}
		if answered, err := r.statusRefusal(ctx, row, payload, rule, err); answered {
			return err
		}
		var refusal *dispatch.Error
		if !errors.As(err, &refusal) || refusal.Code != "ISSUE_CHANGED" {
			return fmt.Errorf("set Dispatch issue %s to %s: %w", row.Issue, payload.Status, err)
		}
		if payload.CallFenced() {
			var done bool
			if read, done, err = r.callFence(ctx, row, payload, rule, settled); err != nil || done {
				return err
			}
		} else if read, err = r.dispatch.IssueRow(ctx, row.Issue); err != nil {
			return fmt.Errorf("read Dispatch issue %s again after it changed under the status write: %w", row.Issue, err)
		}
		if read.Status == payload.Status {
			r.log.Info("outbox status write found Dispatch already at its status after the issue changed under it",
				"row", row.ID, "issue", row.Issue, "status", payload.Status)
			return r.finishPlainStatus(ctx, row, payload, read, false, settled)
		}
		if wanted, err := r.rereadWanted(ctx, row, payload, rule, read); err != nil || !wanted {
			return err
		}
	}
	return fmt.Errorf("set Dispatch issue %s to %s: it changed under each of the %d reads this attempt made",
		row.Issue, payload.Status, statusWriteReads)
}

// sendPlainStatus records the PATCH's fence before sending. The PATCH is not a
// keyed retry, but it can still commit after a later call drops its row.
func (r *outbox) sendPlainStatus(ctx context.Context, row record.OutboxRow, payload record.StatusWrite, read dispatch.Issue) (dispatch.Issue, bool, error) {
	body, err := json.Marshal(newStatusChangeBody(payload, read.LastSeq))
	if err != nil {
		return dispatch.Issue{}, false, err
	}
	attempt := record.OutboxAttempt{Number: 1, Body: body}
	if allowed, err := r.statusSendAllowed(ctx, row, payload, read, &attempt); err != nil || !allowed {
		return dispatch.Issue{}, false, err
	}
	written, err := r.dispatch.SetStatusAt(ctx, read, payload.Status)
	var refusal *dispatch.Error
	if errors.As(err, &refusal) && !sentAgain(err, refusal) {
		if endErr := r.endStatusAttempt(ctx, row, attempt.Number, nil); endErr != nil {
			return dispatch.Issue{}, false, endErr
		}
	}
	return written, true, err
}

// rereadWanted checks a fresh read before retrying. A fenced call has already checked who moved
// the issue (callFence); it only needs to check that its count still stands on the record.
func (r *outbox) rereadWanted(ctx context.Context, row record.OutboxRow, payload record.StatusWrite, rule statusRowRule, read dispatch.Issue) (bool, error) {
	if payload.CallFenced() {
		return r.writeStands(ctx, row, payload, read)
	}
	if statusMoved(rule, payload, read) {
		r.log.Info("outbox status write finished without writing: its issue was moved to another status after the row read it",
			"row", row.ID, "issue", row.Issue, "status", payload.Status, "observed", payload.ObservedStatus, "dispatch", read.Status)
		return false, nil
	}
	return rule.stillWanted(ctx, r, row, payload, read)
}

// readStands is the wait and the check each write of a status row makes after the read it is
// fenced on (R20 of dispatch://INFRA-3320; decision 11 of dispatch://INFRA-4730): the record has
// seen Dispatch's events up to the read's sequence (awaitSeen), and only then is the row's run and
// phase entry checked on the record again (outlived), so a stop and a return Dispatch recorded
// before the read, which the daemon had not applied yet, are applied and refuse the write rather
// than being written across. Then the row's kind asks whether the record, as those events left
// it, still stands where the write takes the issue (statusRowRule.recordStands). A stop raises no
// phase entry, so a person's icebox and backlog after an ordinary todo was queued pass the fence
// and leave Dispatch at the backlog the row observed, and Dispatch's sequence fence passes a read
// made after them. The stop dropped the row (record.Store.DropStatusWrites), but a row whose run
// had read Dispatch by then runs on from memory. Without the check, its write and echo
// could take the stopped issue back into Legion's work.
// The record shows the stop, so the write is refused. It answers false, having logged the finish, when the
// write is of an earlier run or phase entry or the record no longer stands where it takes the
// issue, and a wait while the record has not seen the read's sequence yet. The seam a test holds a
// read row at (statusRowRead) runs first.
func (r *outbox) readStands(ctx context.Context, row record.OutboxRow, payload record.StatusWrite, rule statusRowRule, read dispatch.Issue) (bool, error) {
	if r.statusRowRead != nil {
		r.statusRowRead(ctx, row, read.LastSeq)
	}
	if err := r.awaitSeen(ctx, row, read.LastSeq); err != nil {
		return false, err
	}
	if late, err := r.outlived(ctx, row, payload); err != nil || late {
		if err == nil && payload.TracksCount && payload.CountsStatus() {
			return false, errLateStatusWrite
		}
		return false, err
	}
	return rule.recordStands(ctx, r, row, payload, read)
}

// statusSeenWait is how long one run of a status row waits for the Dispatch consumer to see the
// sequence its read gave before it reads the issue's event log instead (awaitSeen): long enough
// for the consumer to deliver the events a read just overtook, its own reason message's first,
// and short beside the row's lease, which its run renews.
const statusSeenWait = 5 * time.Second

// statusSeenPoll is how often that wait reads the record's cursor.
const statusSeenPoll = 25 * time.Millisecond

// awaitSeen waits until the record of row's issue has seen Dispatch's events up to seq, the
// sequence the row's read gave (decision 11 of dispatch://INFRA-4730): its cursor
// (record.Issue.SeenSeq), which the consumer moves with every event of the issue it handles or
// drops, whatever its kind, has reached seq. It reads the cursor until seenWait has passed, and
// then once reads the issue's event log past the cursor (dispatch.Client.EventsAfter): when every
// event up to seq is one the consumer applied or one no handler takes
// (intake.DispatchEventsSeen), the record has had all of them — the events the consumer handled
// before the cursor was kept are read so — and the cursor is moved to seq. Otherwise the row
// waits on its backoff. An issue the daemon records nothing of, and an outbox with no store,
// wait for nothing: there is no record to have applied anything.
func (r *outbox) awaitSeen(ctx context.Context, row record.OutboxRow, seq int64) error {
	if r.pool == nil {
		return nil
	}
	deadline := time.Now().Add(r.seenWait)
	for {
		issue, err := r.recordedIssue(ctx, row.Issue)
		if err != nil {
			return err
		}
		if issue == nil || issue.SeenSeq >= seq {
			return nil
		}
		if !time.Now().Before(deadline) {
			return r.seenInTheLog(ctx, row, issue.SeenSeq, seq)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(statusSeenPoll):
		}
	}
}

// seenInTheLog is awaitSeen's read of the issue's event log past the cursor seen, up to seq.
func (r *outbox) seenInTheLog(ctx context.Context, row record.OutboxRow, seen, seq int64) error {
	events, err := r.dispatch.EventsAfter(ctx, row.Issue, seen)
	if err != nil {
		return fmt.Errorf("read the events of %s after %d, which the record has not seen: %w", row.Issue, seen, err)
	}
	applied, err := intake.DispatchEventsSeen(ctx, r.pool, row.Issue, events, seq)
	if err != nil {
		return err
	}
	if !applied {
		return wait.Errorf("outbox status row %d of %s read Dispatch at sequence %d and the record has applied its events only to %d: the write waits until it has",
			row.ID, row.Issue, seq, seen)
	}
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.AdvanceSeenSeq(ctx, tx, row.Issue, seq)
	}); err != nil {
		return fmt.Errorf("record that the events of %s up to %d were seen: %w", row.Issue, seq, err)
	}
	return nil
}

// awaitParentInWork holds a write whose kind waits for its parent (statusRowRule.waitsForParent: a
// set-back into work) of an issue whose Dispatch parent is still in Legion's work in the daemon's
// record while Dispatch shows that parent out of work: when a session moves a parent and its child
// out of work together (with include_children), Dispatch emits the child's event first, so the
// child's set-back can run before the parent's event has reached the daemon and queued the
// parent's set-back (which outboxInOrder otherwise holds the child behind). Waiting here avoids a
// PARENT_STATUS_CONFLICT refusal during that window; once the parent's set-back lands (or a
// person's move takes the parent out of Legion's work in the record), this passes. It is also the
// one wait of a child the Dispatch copy names no parent of (record's outboxParentSQL), which
// outboxInOrder holds behind nothing: the parent waited on is the one Dispatch's own read of the
// child names (read.Parent), never the record's issues.parent, so a child taken out from under its
// parent waits for nothing of it.
func (r *outbox) awaitParentInWork(ctx context.Context, row record.OutboxRow, payload record.StatusWrite, rule statusRowRule, read dispatch.Issue) error {
	if !rule.waitsForParent(payload) {
		return nil
	}
	above := parentKey(read.Parent)
	if r.pool == nil || above == "" || above == row.Issue {
		return nil
	}
	parentRec, err := r.recordedIssue(ctx, above)
	if err != nil {
		return err
	}
	if parentRec == nil || !record.InLegionsWork(*parentRec) {
		return nil
	}
	parent, err := r.dispatch.IssueRow(ctx, above)
	if err != nil {
		if _, permanent := dispatch.PermanentRefusal(err); permanent {
			return nil
		}
		return fmt.Errorf("read Dispatch parent %s before setting %s back to %s: %w", above, row.Issue, payload.Status, err)
	}
	if !record.InWorkStatus(parent.Status) {
		return wait.Errorf("outbox status row %d of %s waits for its parent %s (Dispatch shows %s, record shows %s) to be in work before setting %s back to %s",
			row.ID, row.Issue, above, parent.Status, parentRec.Status, row.Issue, payload.Status)
	}
	return nil
}

// awaitAfter holds a row that names the row it follows (record.StatusWrite.After) until that row
// has finished: a child's write released in the same wave as its parent's waits for the parent's
// (decision 5 of dispatch://INFRA-4730), which runs on its own issue's lane.
func (r *outbox) awaitAfter(ctx context.Context, row record.OutboxRow, payload record.StatusWrite) error {
	if payload.After == 0 || r.pool == nil {
		return nil
	}
	var queued bool
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		queued, err = r.records.OutboxQueued(ctx, tx, payload.After)
		return err
	}); err != nil {
		return fmt.Errorf("read whether the write %s follows is done: %w", row.Issue, err)
	}
	if queued {
		return wait.Errorf("outbox status row %d of %s waits for row %d, the write it follows, to finish", row.ID, row.Issue, payload.After)
	}
	return nil
}

// statusScopeCode is Dispatch's code of the 403 it answers a status write of an issue carrying
// the legion label made with a token that lacks the scope its DISPATCH_LEGION_STATUS_SCOPE asks
// for (R26 of dispatch://INFRA-3320). No mechanism shares a value between this module and
// Dispatch's, so the two spellings change together.
const statusScopeCode = "LEGION_STATUS_SCOPE_REQUIRED"

// roleHolderForbiddenCode is Dispatch's code of the 403 it answers a publication of an issue's
// role holders from a token it does not take as the daemon's own (putIssueRoleHolders in
// packages/envoy/internal/dispatch/api/issue_role_holders.go; R26 of dispatch://INFRA-3320). With
// DISPATCH_LEGION_STATUS_SCOPE on, Dispatch takes a publication only from a token that proves the
// session legion-daemon:<PROJECT> of the issue's project and holds the legion-status scope. The
// secrets broker grants that scope only to the token it mints for a BROKER_EXCHANGE_ACCOUNTS entry
// that names PROJECT and fixes that session (isLegionDaemon in
// packages/envoy/internal/cipher/exchange/exchange.go), so no bearer that dispatch_token_file names
// passes. With the setting off, Dispatch answers it a publication whose actor is not that session.
// The two spellings change together, as statusScopeCode's do.
const roleHolderForbiddenCode = "ROLE_HOLDER_FORBIDDEN"

// roleHolderNotProvenCode is Dispatch's code of the 403 it answers a publication of an issue's
// role holders on a project whose proven_sessions is on, from a token that does not prove the
// session legion-daemon:<PROJECT> (putIssueRoleHolders, after the body's checks and the read of
// the issue). publishRoleHolders reads it as it reads roleHolderForbiddenCode. The two spellings
// change together, as statusScopeCode's do.
const roleHolderNotProvenCode = "ROLE_HOLDER_NOT_PROVEN"

// statusScopeRefusedLine is statusRefusal's line for each 403 LEGION_STATUS_SCOPE_REQUIRED of a
// status write (statusScopeCode), logged with the code and the issue.
const statusScopeRefusedLine = "outbox status write refused by Dispatch: the daemon's token lacks the scope Dispatch asks of a Legion issue's status; the write is kept and written again"

// roleHolderRefusedLine is publishRoleHolders' line for each 403 ROLE_HOLDER_FORBIDDEN or
// ROLE_HOLDER_NOT_PROVEN of a publication (roleHolderForbiddenCode, roleHolderNotProvenCode),
// logged with the code and the issue.
const roleHolderRefusedLine = "outbox role-holder publication refused by Dispatch: the daemon's token does not prove the daemon's own session with the legion-status scope; the publication is kept and written again"

// statusRefusal answers the two refusals of a status write that the row decides itself rather
// than as dispatch.PermanentRefusal reads them, and says whether err was one of them; the error it
// answers is the row's. A PARENT_STATUS_CONFLICT (R24 of dispatch://INFRA-3320) ends the row by
// the fact the row's kind makes of it (statusRowRule.parentRuleFact): on a close, the refused close
// (intake.CloseRefused), which keeps the record's pending close and tells the architect the
// children Dispatch named; on any other write, the undo of the status the record counted before
// its echo (intake.StatusRefused, decision 12 of dispatch://INFRA-4730).
// A 403 LEGION_STATUS_SCOPE_REQUIRED keeps the row, as every 403 is kept, to be written again with
// backoff once the daemon's token holds the scope: each refusal logs a line naming the code and
// the issue, and the first refusal in this daemon's run of it or of a role-holder publication's
// ROLE_HOLDER_FORBIDDEN or ROLE_HOLDER_NOT_PROVEN queues the controller's one status-scope notice
// (tellStatusScopeOnce).
func (r *outbox) statusRefusal(ctx context.Context, row record.OutboxRow, payload record.StatusWrite, rule statusRowRule, err error) (bool, error) {
	var refusal *dispatch.Error
	if !errors.As(err, &refusal) {
		return false, nil
	}
	switch {
	case dispatch.ParentStatusConflict(err):
		return true, r.parentRuleRefused(ctx, row, payload, rule, refusal)
	case refusal.Status == http.StatusForbidden && refusal.Code == statusScopeCode:
		r.log.Warn(statusScopeRefusedLine,
			"row", row.ID, "issue", row.Issue, "status", payload.Status, "code", refusal.Code)
		written := fmt.Errorf("set Dispatch issue %s to %s: %w", row.Issue, payload.Status, err)
		if tellErr := r.tellStatusScopeOnce(ctx, row, fmt.Sprintf(
			"Dispatch refused the daemon's status write on %s with %d %s. Dispatch takes a write of a Legion issue's status from a token that holds the legion-status scope, and the token the daemon writes Dispatch with does not hold it. The daemon keeps the write and writes it again. Every later status write of the daemon waits the same way. %s",
			row.Issue, refusal.Status, refusal.Code, statusScopeRemedy(row.Issue))); tellErr != nil {
			return true, errors.Join(written, tellErr)
		}
		return true, written
	}
	return false, nil
}

// parentRuleRefused is a PARENT_STATUS_CONFLICT on row's write, applied as the fact its kind
// makes of it (statusRowRule.parentRuleFact), under an id of the row's own (parentRuleFactID) so a
// run that applies it again after a lost finish changes nothing more. The row then finishes.
//
// A write that names issues its option moves (record.StatusWrite.Moved) reads them first
// (movedToUndo), and the one fact takes back the named issue's count and each moved issue's that
// Dispatch did not move, so the refusal and the settle of the row's end are one (settleMoved
// finds the fact applied). Any other permanent refusal of a counting row takes back the same
// counts in the settle's own fact (settleMoved, intake.MovedSettled.Kept), even if the row names
// no moved issues. A read that fails applies nothing and is the row's error: the row runs again
// and Dispatch decides the write again, which stays consistent since the record still counts
// it. Applied before the reads, the refusal would undo the named issue, and the write it refused
// would then be sent again. If Dispatch took it, the named issue would have a status the record
// had taken back, with its queued row holding back the echo.
func (r *outbox) parentRuleRefused(ctx context.Context, row record.OutboxRow, payload record.StatusWrite, rule statusRowRule, refusal *dispatch.Error) error {
	named := make([]string, 0, len(refusal.Issues))
	for _, issue := range refusal.Issues {
		if issue.Status == "" {
			named = append(named, issue.Key)
			continue
		}
		named = append(named, fmt.Sprintf("%s (%s)", issue.Key, issue.Status))
	}
	undo, err := r.applyRefusal(ctx, row, payload, refusal, func(undo []record.MovedStatus) intake.Fact {
		return rule.parentRuleFact(row, payload, named, undo)
	})
	if err != nil {
		return err
	}
	r.log.Warn("outbox status write refused by Dispatch's parent status rule; the row ends and its caller is told",
		"row", row.ID, "issue", row.Issue, "status", payload.Status, "kind", payload.Kind, "code", refusal.Code, "issues", named, "unmoved", undo)
	return nil
}

// applyRefusal applies Dispatch's refusal code of row's write as the fact fact makes of undo, the
// issues the write's option moves that Dispatch shows unmoved, read first where the write names
// any (movedToUndo), under the row's own refusal id (parentRuleFactID), so a run that applies it
// again after a lost finish changes nothing more (parentRuleRefused, callWriteRefused). It answers
// undo, which its caller's log line names.
func (r *outbox) applyRefusal(ctx context.Context, row record.OutboxRow, payload record.StatusWrite, refusal *dispatch.Error, fact func(undo []record.MovedStatus) intake.Fact) ([]record.MovedStatus, error) {
	code := refusal.Code
	if r.pool == nil {
		return nil, fmt.Errorf("outbox row %d: Dispatch refused the write of %s on %s with %s, and this outbox has no store to record it in", row.ID, payload.Status, row.Issue, code)
	}
	var undo []record.MovedStatus
	if payload.Moved != nil && !payload.TracksCount {
		var err error
		if undo, err = r.movedToUndo(ctx, row, *payload.Moved); err != nil {
			return nil, fmt.Errorf("outbox row %d: Dispatch refused the write of %s on %s with %s, which is applied once the issues its option moved are read: %w",
				row.ID, payload.Status, row.Issue, code, err)
		}
	}
	application := fact(undo)
	if status, ok := application.(intake.StatusRefused); ok && payload.TracksCount {
		var err error
		status.Shown, err = r.statusAnswers(ctx, row, payload, statusEntryIssues(refusal.Changed), true)
		if err != nil {
			return nil, err
		}
		application = status
	}
	if _, err := intake.ApplyFact(ctx, r.pool, "outbox", parentRuleFactID(row), application, r.handlers...); err != nil {
		return nil, fmt.Errorf("apply Dispatch's refusal of the write of %s on %s: %w", payload.Status, row.Issue, err)
	}
	return undo, nil
}

// parentRuleFactID is the id the fact of Dispatch's PARENT_STATUS_CONFLICT on row's write is
// applied under (parentRuleRefused), which settleMoved reads to know that fact settled the row's
// moved issues.
func parentRuleFactID(row record.OutboxRow) string {
	return fmt.Sprintf("status-refused:%s:%d", row.Issue, row.ID)
}

// movedSettledFactID is the id the settle of the issues row's write's option moves is applied
// under (settleMoved), so a run that settles again after a lost finish changes nothing more.
func movedSettledFactID(row record.OutboxRow) string {
	return fmt.Sprintf("status-moved:%s:%d", row.Issue, row.ID)
}

// statusScopeRemedy is the end of the controller's status-scope notice for a refused write on
// issue: the three changes a person makes so that the daemon's token holds the legion-status
// scope, and so proves the daemon's own session, legion-daemon:<PROJECT> (dispatch.DaemonSession),
// with that scope. Under cybermonklabs/legion#4601 the secrets broker alone grants the scope, to
// the token it mints for a BROKER_EXCHANGE_ACCOUNTS entry that names one project and fixes the
// session legion-daemon:<that project> (isLegionDaemon in
// packages/envoy/internal/cipher/exchange/exchange.go; writeProjectScope in
// packages/envoy/internal/cipher/oauth/exchange.go). Dispatch reads it only on a broker token
// named to one project (brokerTokenActor in packages/envoy/internal/dispatch/api/broker_token.go),
// and no personal token or bearer can hold it (model.ScopeLegionStatus), so the bearer
// dispatch_token_file names is no fix. A broker release without #4601 grants no such scope, so
// the notice names the change by which a person knows the release, and the scopes whoami answers
// for the daemon's token once it holds the scope.
func statusScopeRemedy(issue string) string {
	return fmt.Sprintf("A person must give the daemon a Dispatch token that holds the legion-status scope. Only the secrets broker mints such a token, for the daemon's own account entry. No bearer token that dispatch_token_file names can hold the scope. The person makes three changes. First, run the daemon with dispatch_token_broker: true in place of dispatch_token_file. Second, give the daemon's ServiceAccount a BROKER_EXCHANGE_ACCOUNTS entry that names the project %s and fixes the session %s. Third, run a secrets broker release that has the change that added the legion-status scope to the broker, cybermonklabs/legion pull request #4601. A token that the broker mints for that entry after that release holds the scope, and an earlier token does not. For a token that holds the scope, Dispatch's GET /api/v1/whoami answers \"scopes\": [\"legion-status\"].",
		claim.KeyProject(issue), dispatch.DaemonSession(issue))
}

// tellStatusScopeOnce queues the controller's status-scope notice of row's refusal, whose reason
// names the code and the issue and tells a person the three changes that give the daemon a token
// that holds the legion-status scope (statusScopeRemedy), unless this daemon's run has queued it
// already: one notice for the run, whichever of the three refusals it is told of comes first
// (statusRefusal's LEGION_STATUS_SCOPE_REQUIRED, publishRoleHolders' ROLE_HOLDER_FORBIDDEN and
// ROLE_HOLDER_NOT_PROVEN; decision 12 of dispatch://INFRA-4730, and
// dispatch://INFRA-4730/comment/14e96b87-f9a1-4b67-8fda-7d0c6605be9b for ROLE_HOLDER_NOT_PROVEN).
// The notice is queued in a transaction of its own whose commit wakes its lane; a queue that fails
// leaves the notice to the next refusal.
func (r *outbox) tellStatusScopeOnce(ctx context.Context, row record.OutboxRow, reason string) error {
	if !r.scopeTold.CompareAndSwap(false, true) {
		return nil
	}
	if r.pool == nil {
		r.scopeTold.Store(false)
		return fmt.Errorf("outbox row %d: no store to queue the controller's status-scope notice in", row.ID)
	}
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return record.EnqueueFenced(ctx, tx, r.records, row.Issue,
			record.ControllerNotice{Kind: record.StatusScopeNotice, Reason: reason}, r.now().UTC())
	}); err != nil {
		r.scopeTold.Store(false)
		return err
	}
	return nil
}

// changeStatus writes payload, a row with an option, on Dispatch's status-change route
// (dispatch.Client.ChangeStatus; decision 6 of dispatch://INFRA-4730), under Dispatch's request-key
// rule: a key holds the first body it was sent with, a stored answer is answered again for it, and
// a 5xx, a 401, a 408 and a 429 release it. Each attempt has a key of its own, made of the row's
// id and the attempt's number, and is recorded with the body it sends, expected_sequence included
// (record.OutboxAttempt), before it is sent, so no attempt ever sends a changed body under a key
// it used. attempt is the row's open attempt, which goes again as it is, with no read of Dispatch
// first; read is the issue as the row's caller last read it, nil for none.
//
// The same key and body go again on a later run after no answer, a transport failure, a 5xx, a
// 401, a 408, a 429, a codeless 4xx from whatever stands in front of Dispatch, the router's 404 of
// a Dispatch older than the route (execute makes it a wait), or a 409 KEY_IN_FLIGHT, after its
// Retry-After: Dispatch finishes, from the recovery point the route binds at each step, what the
// run that stopped left. Every other refusal is a stored answer and ends the attempt, the committed
// steps' entries it carries applied (applyEntries): after ISSUE_CHANGED — whole, or at a later
// step — the row reads Dispatch again, a status call's row in its fence (callFence), whose read
// the new attempt goes on from, and starts a new attempt at the new sequence, which finishes
// the rest, since the route leaves each issue already in the status's group as it is; after
// KEY_COMMITTED, a run that wrote and kept no answer, the same, its write read as landed; after
// KEY_REUSED, which these rules never cause, the same once the line is logged; a
// PARENT_STATUS_CONFLICT and a 403 LEGION_STATUS_SCOPE_REQUIRED as statusRefusal answers them;
// and any other code as dispatch.PermanentRefusal reads it, a kept one's next run sending a new
// attempt, since the stored answer would only be replayed. The key layer's codes are read here,
// before PermanentRefusal, which reads each of them as final. A 2xx applies its entries and ends
// the row. A named issue Dispatch already shows at the row's status is written all the same: its
// own step may have committed while a later one was refused.
func (r *outbox) changeStatus(ctx context.Context, row record.OutboxRow, payload record.StatusWrite, rule statusRowRule, read *dispatch.Issue, attempt record.OutboxAttempt, settled *bool) error {
	for range statusWriteReads {
		var sent statusChangeBody
		firstSend := !attempt.Open()
		if attempt.Open() {
			if err := json.Unmarshal(attempt.Body, &sent); err != nil {
				return fmt.Errorf("outbox row %d: its attempt %s holds a body that does not decode: %w", row.ID, attemptKey(row, attempt.Number), err)
			}
		} else {
			if read == nil {
				issue, done, err := r.readStatusChangeAttempt(ctx, row, payload, rule, settled)
				if err != nil || done {
					return err
				}
				read = &issue
				if read.Status != payload.Status {
					if wanted, err := r.rereadWanted(ctx, row, payload, rule, *read); err != nil || !wanted {
						return err
					}
				}
			}
			if stands, err := r.readStands(ctx, row, payload, rule, *read); err != nil || !stands {
				return err
			}
			sent = newStatusChangeBody(payload, read.LastSeq)
			body, err := json.Marshal(sent)
			if err != nil {
				return fmt.Errorf("encode the status change of %s: %w", row.Issue, err)
			}
			attempt = record.OutboxAttempt{Number: attempt.Number + 1, Body: body}
		}
		refusal, answer, err := r.sendAttempt(ctx, row, payload, &attempt, sent, firstSend || sent.NoRoute, settled)
		if err != nil || answer == nil {
			return err
		}
		key := attemptKey(row, attempt.Number)
		if refusal == nil || sentAgain(answer, refusal) {
			if refusal != nil && refusal.Code == keyInFlight {
				return wait.Until(r.now().UTC().Add(max(refusal.RetryAfter, time.Second)), fmt.Sprintf(
					"outbox status row %d of %s sends its attempt %s again once Dispatch's first run of it has ended (%s)", row.ID, row.Issue, key, refusal.Code))
			}
			return fmt.Errorf("change Dispatch issue %s to %s under %s: %w", row.Issue, payload.Status, key, answer)
		}
		switch refusal.Code {
		case "ISSUE_CHANGED", keyCommitted:
			read = nil
			continue
		case keyReused:
			r.log.Error("outbox status change sent under a key another body used; the row reads Dispatch and starts a new attempt",
				"row", row.ID, "issue", row.Issue, "key", key, "error", answer)
			read = nil
			continue
		}
		if answered, err := r.statusRefusal(ctx, row, payload, rule, answer); answered {
			return err
		}
		return fmt.Errorf("change Dispatch issue %s to %s under %s: %w", row.Issue, payload.Status, key, answer)
	}
	return fmt.Errorf("change Dispatch issue %s to %s: it changed under each of the %d attempts this run made",
		row.Issue, payload.Status, statusWriteReads)
}

// readStatusChangeAttempt reads the issue before a new attempt and says whether the call fence
// has already ended the row.
func (r *outbox) readStatusChangeAttempt(ctx context.Context, row record.OutboxRow, payload record.StatusWrite, rule statusRowRule, settled *bool) (dispatch.Issue, bool, error) {
	if payload.CallFenced() {
		return r.callFence(ctx, row, payload, rule, settled)
	}
	issue, err := r.dispatch.IssueRow(ctx, row.Issue)
	if err != nil {
		return dispatch.Issue{}, false, fmt.Errorf("read Dispatch issue %s for a new attempt of its status change: %w", row.Issue, err)
	}
	return issue, false, nil
}

// callFence holds the row of a status call (record.StatusWrite.CallFenced: set_status,
// release_children, rerun_child) to the reading its caller decided the status on
// (record.StatusWrite.ObservedSeq; daemon API contract entry 20261129202346), before the row's
// first write and again after each ISSUE_CHANGED of a later one. The route checked that reading
// when it was called, against the daemon's copy of Dispatch; this fence covers the time after the
// route answered, in which a write made inside the route, as main makes it, had already landed. So
// only a change that write would have written over refuses this one: a status move by someone
// other than the daemon (readingOvertaken). The daemon's own status moves, claim releases and
// message posts refuse nothing. Neither does a person's edit that does not move the status.
// The row writes at the sequence of its newest read (writeStatus, changeStatus). A status
// move by someone else after the caller's sequence, or a caller's sequence above the issue's
// last_seq, makes the row write at the caller's sequence instead. Dispatch then refuses it
// ISSUE_CHANGED rather than the daemon writing over a move its caller did not see
// (callWriteRefused, decision 12 of dispatch://INFRA-4730): the record takes back what it
// counted and the caller is told. callFence returns the issue as read and whether the run is
// done, as it is once it wrote at the caller's sequence, whatever Dispatch answered. If the run
// goes on, it sends the write at the sequence this fence checked, so a later event causes
// ISSUE_CHANGED rather than being missed. A write on the status-change route logs its answer
// as changeStatus does (sendAttempt).
func (r *outbox) callFence(ctx context.Context, row record.OutboxRow, payload record.StatusWrite, rule statusRowRule, settled *bool) (dispatch.Issue, bool, error) {
	issue, err := r.dispatch.IssueRow(ctx, row.Issue)
	if err != nil {
		return dispatch.Issue{}, false, fmt.Errorf("read Dispatch issue %s before the status write at its caller's reading: %w", row.Issue, err)
	}
	if maySend, err := r.statusSendAllowed(ctx, row, payload, issue, nil); err != nil || !maySend {
		return issue, true, err
	}
	if issue.LastSeq == payload.ObservedSeq {
		return issue, false, nil
	}
	if overtaken, err := r.readingOvertaken(ctx, row, payload, issue); err != nil || !overtaken {
		return issue, false, err
	}
	if !payload.HasOption() {
		written, sent, err := r.sendPlainStatus(ctx, row, payload, dispatch.Issue{Key: row.Issue, Status: issue.Status, LastSeq: payload.ObservedSeq})
		if !sent {
			return issue, true, err
		}
		r.logCallWrite(row, payload, payload.ObservedSeq, err)
		if err == nil {
			return issue, true, r.finishPlainStatus(ctx, row, payload, written, true, settled)
		}
		return issue, true, r.callWriteRefused(ctx, row, payload, rule, err)
	}
	// The status-change route takes the write under a request key of its own attempt, recorded
	// with the body before it is sent (changeStatus): a run that ends before Dispatch answers sends
	// the same attempt again.
	attempt, err := r.attemptOf(ctx, row)
	if err != nil {
		return issue, false, err
	}
	sent := newStatusChangeBody(payload, payload.ObservedSeq)
	body, err := json.Marshal(sent)
	if err != nil {
		return issue, false, fmt.Errorf("encode the status change of %s at its caller's reading: %w", row.Issue, err)
	}
	attempt = record.OutboxAttempt{Number: attempt.Number + 1, Body: body}
	refusal, answer, err := r.sendAttempt(ctx, row, payload, &attempt, sent, true, settled)
	switch {
	case err != nil || answer == nil:
		return issue, true, err
	case refusal == nil || sentAgain(answer, refusal):
		return issue, true, fmt.Errorf("change Dispatch issue %s to %s under %s at its caller's reading %d: %w",
			row.Issue, payload.Status, attemptKey(row, attempt.Number), payload.ObservedSeq, answer)
	}
	return issue, true, r.callWriteRefused(ctx, row, payload, rule, answer)
}

// readingOvertaken reports that a caller's sequence is ahead of the issue or that
// a later status write overtook it. That write may be a person's or a different
// caller's recorded write (rememberCallWrites), but not a phase status set by
// the workflow. Comments, labels, and other edits that leave status alone do not count.
func (r *outbox) readingOvertaken(ctx context.Context, row record.OutboxRow, payload record.StatusWrite, issue dispatch.Issue) (bool, error) {
	if issue.LastSeq < payload.ObservedSeq {
		return true, nil
	}
	if r.pool != nil && row.ID != 0 {
		var overtaken bool
		err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			overtaken, err = r.records.StatusCallWriteAfter(ctx, tx, row.Issue, payload.ObservedSeq, row.ID)
			return err
		})
		if err != nil || overtaken {
			return overtaken, err
		}
	}
	change, found, err := r.changeAfter(ctx, row, payload.ObservedSeq, "after its caller's reading %d", func(change intake.StatusChange) bool {
		return change.DaemonActor || !change.Changed
	})
	if err != nil || !found {
		return false, err
	}
	r.log.Info("outbox status write of a status call: someone other than the daemon moved its issue's status after its caller's reading, so the write goes at that reading",
		"row", row.ID, "issue", row.Issue, "call", payload.Call, "sequence", payload.ObservedSeq, "event", change.Seq, "actor", change.Actor.Name())
	return true, nil
}

// callWriteRefused answers Dispatch's refusal err of a status call's write at its caller's reading
// (callFence). ISSUE_CHANGED is Dispatch's refusal of the write (decision 12 of
// dispatch://INFRA-4730), applied as the StatusRefused fact under the row's own refusal id
// (applyRefusal), so the settle of the row's end finds it applied: it takes back the count on
// the row's issue and on each issue its option moves that Dispatch shows unmoved (movedToUndo), and
// tells the caller, the controller for set_status and the issue's architect for the architect
// routes. The refusals the row answers itself (statusRefusal) are answered so, and any other is the
// row's failure, finished as every status row's refusal is.
func (r *outbox) callWriteRefused(ctx context.Context, row record.OutboxRow, payload record.StatusWrite, rule statusRowRule, err error) error {
	var refusal *dispatch.Error
	if !errors.As(err, &refusal) || refusal.Code != "ISSUE_CHANGED" {
		if answered, err := r.statusRefusal(ctx, row, payload, rule, err); answered {
			return err
		}
		return &statusWriteFailure{err: fmt.Errorf("set Dispatch issue %s to %s at its caller's reading %d: %w", row.Issue, payload.Status, payload.ObservedSeq, err)}
	}
	undo, err := r.applyRefusal(ctx, row, payload, refusal, func(undo []record.MovedStatus) intake.Fact {
		fact := statusRefusedFact(row, payload, nil, undo)
		fact.Code = refusal.Code
		return fact
	})
	if err != nil {
		return err
	}
	r.log.Warn("outbox status write of a status call refused by Dispatch at its caller's reading; the row ends and its caller is told",
		"row", row.ID, "issue", row.Issue, "status", payload.Status, "call", payload.Call, "sequence", payload.ObservedSeq, "code", refusal.Code, "unmoved", undo)
	return nil
}

// logCallWrite leaves the log line of one write of a status call's row (intake.StatusWriteLanded,
// intake.StatusWriteNotLanded; daemon API contract entry 20261129202346), err being Dispatch's
// answer to the write fenced on seq: the route, the issue, the status, the caller and the
// sequence, and for a write Dispatch did not take its code, DISPATCH_FAILED for one that failed
// before Dispatch answered, and its error. A row no status call queued leaves none.
func (r *outbox) logCallWrite(row record.OutboxRow, payload record.StatusWrite, seq int64, err error) {
	if payload.Call == "" {
		return
	}
	named := []any{"route", payload.Call, "issue", row.Issue, "status", payload.Status, "caller", payload.Caller, "sequence", seq, "row", row.ID}
	if err == nil {
		r.log.Info(intake.StatusWriteLanded, named...)
		return
	}
	code := "DISPATCH_FAILED"
	var refusal *dispatch.Error
	if errors.As(err, &refusal) && refusal.Code != "" {
		code = refusal.Code
	}
	r.log.Warn(intake.StatusWriteNotLanded, append(named, "code", code, "error", err.Error())...)
}

// The request-key layer's codes (packages/envoy/internal/dispatch/api/request_keys.go): a repeat
// whose first run still runs, a run that wrote and kept no answer, and another body under a used
// key. No mechanism shares a value between this module and Dispatch's, so the spellings change
// together.
const (
	keyInFlight  = "KEY_IN_FLIGHT"
	keyCommitted = "KEY_COMMITTED"
	keyReused    = "KEY_REUSED"
)

// sentAgain says whether Dispatch's answer err leaves the attempt open, to be sent again under its
// key with its body (changeStatus): an answer the key layer stored nothing for — a 5xx, a 401, a
// 408 and a 429 release the key, a codeless 4xx is from whatever stands in front of Dispatch, and
// the router's 404 of a Dispatch older than the route ran no handler — and a 409 KEY_IN_FLIGHT,
// whose first run still holds the key.
func sentAgain(err error, refusal *dispatch.Error) bool {
	switch {
	case refusal.Status >= 500, refusal.Code == "", dispatch.NoRoute(err), refusal.Code == keyInFlight:
		return true
	}
	switch refusal.Status {
	case http.StatusUnauthorized, http.StatusRequestTimeout, http.StatusTooManyRequests:
		return true
	}
	return false
}

// statusChangeBody is the body an attempt of a status change sends, as the row keeps it
// (record.OutboxAttempt.Body): what of dispatch.StatusChange the route's body carries, the actor
// aside, which the client adds to every write.
type statusChangeBody struct {
	Status           string `json:"status"`
	ExpectedSequence int64  `json:"expected_sequence,omitempty"`
	IncludeChildren  bool   `json:"include_children,omitempty"`
	UnlinkChildren   bool   `json:"unlink_children,omitempty"`
	IncludeParent    bool   `json:"include_parent,omitempty"`
	// NoRoute is stored only in the outbox. No handler ran for any send under this key.
	NoRoute bool `json:"no_route,omitempty"`
}

// newStatusChangeBody is the body of an attempt of payload's status change fenced on seq.
func newStatusChangeBody(payload record.StatusWrite, seq int64) statusChangeBody {
	return statusChangeBody{Status: payload.Status, ExpectedSequence: seq,
		IncludeChildren: payload.IncludeChildren, UnlinkChildren: payload.UnlinkChildren, IncludeParent: payload.IncludeParent}
}

// sendAttempt records the body under the fact lock and sends it on Dispatch's status-change
// route under the attempt's own key (attemptKey), then takes Dispatch's
// answer as changeStatus says. A 2xx applies its entries (applyEntries). An answer that sends the
// attempt again under its key (sentAgain), or no answer, applies nothing and leaves *attempt open.
// A definitive answer applies the steps that committed before it. A terminal
// refusal keeps the retry key until the row finishes settling; other answers
// that call for a new attempt close the key here. It returns the Dispatch error
// in answer, and any failure to record or apply the answer in err.
func (r *outbox) sendAttempt(ctx context.Context, row record.OutboxRow, payload record.StatusWrite, attempt *record.OutboxAttempt, sent statusChangeBody, noEarlierSend bool, settled *bool) (refusal *dispatch.Error, answer, err error) {
	if sent.NoRoute {
		// Mark the pending send ambiguous before it can leave the daemon.
		sent.NoRoute = false
		attempt.Body, err = json.Marshal(sent)
		if err != nil {
			return nil, nil, err
		}
	}
	if maySend, err := r.statusSendAllowed(ctx, row, payload, dispatch.Issue{}, attempt); err != nil || !maySend {
		return nil, nil, err
	}
	key := attemptKey(row, attempt.Number)
	result, answer := r.dispatch.ChangeStatus(ctx, row.Issue, dispatch.StatusChange{Status: sent.Status, ExpectedSequence: sent.ExpectedSequence,
		IncludeChildren: sent.IncludeChildren, UnlinkChildren: sent.UnlinkChildren, IncludeParent: sent.IncludeParent, IdempotencyKey: key})
	if answer == nil {
		if err := r.rememberCallWrites(ctx, row, payload, result.Changed); err != nil {
			return nil, nil, err
		}
		r.logCallWrite(row, payload, sent.ExpectedSequence, nil)
		if err := r.applyEntries(ctx, row, key, payload, result.Changed); err != nil {
			return nil, nil, err
		}
		if r.pool != nil && payload.TracksCount {
			if err := r.settleCounts(ctx, row, payload, result.Changed, true, nil); err != nil {
				return nil, nil, err
			}
			*settled = true
		}
		return nil, nil, r.endStatusAttempt(ctx, row, attempt.Number, result.Changed)
	}
	if noEarlierSend && dispatch.NoRoute(answer) {
		sent.NoRoute = true
		body, err := json.Marshal(sent)
		if err != nil {
			return nil, answer, err
		}
		return nil, answer, r.recordStatusAttemptAnswer(ctx, row, &record.OutboxAttempt{Number: attempt.Number, Body: body}, nil)
	}
	if !errors.As(answer, &refusal) || sentAgain(answer, refusal) {
		return refusal, answer, nil
	}
	if err := r.rememberCallWrites(ctx, row, payload, refusal.Changed); err != nil {
		return refusal, answer, err
	}
	if err = r.applyEntries(ctx, row, key, payload, refusal.Changed); err != nil {
		return refusal, answer, err
	}
	terminal := refusal.Code != keyCommitted && refusal.Code != keyReused && permanentRefusal(row, answer)
	if terminal {
		// Keep the key and body on a live row through settlement and finish.
		// If settlement waits for events, Dispatch returns this refusal again.
		err = r.recordStatusAttemptAnswer(ctx, row, nil, refusal.Changed)
	} else {
		attempt.Body = nil
		err = r.endStatusAttempt(ctx, row, attempt.Number, refusal.Changed)
	}
	if err != nil {
		return refusal, answer, err
	}
	r.logCallWrite(row, payload, sent.ExpectedSequence, answer)
	return refusal, answer, nil
}

// endStatusAttempt records an answer. For a dropped request, keep the later
// decision if Dispatch changed the issue and its echo has not been applied.
func (r *outbox) endStatusAttempt(ctx context.Context, row record.OutboxRow, attempt int, entries []dispatch.StatusChangeEntry) error {
	return r.recordStatusAttemptAnswer(ctx, row, &record.OutboxAttempt{Number: attempt}, entries)
}

// A nil attempt preserves a live row's retry body while recording the answer of a dropped row.
func (r *outbox) recordStatusAttemptAnswer(ctx context.Context, row record.OutboxRow, attempt *record.OutboxAttempt, entries []dispatch.StatusChangeEntry) error {
	if r.pool == nil || row.ID == 0 {
		return nil
	}
	return store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := intake.SerializeFacts(ctx, tx); err != nil {
			return err
		}
		leased, err := r.records.OutboxLeased(ctx, tx, row.ID, row.LeaseToken)
		if err != nil {
			return err
		}
		if leased {
			if attempt == nil {
				return nil
			}
			return r.records.PutOutboxAttempt(ctx, tx, row.ID, row.LeaseToken, *attempt)
		}
		replay, err := r.records.StatusReplay(ctx, tx, row.Issue)
		if err != nil || replay == nil {
			return err
		}
		if _, pending := replay.Pending[row.ID]; !pending {
			return nil
		}
		for _, entry := range entries {
			if entry.Key == row.Issue && entry.Issue != nil {
				issue, err := r.records.Issue(ctx, tx, row.Issue)
				if err != nil || issue != nil && entry.Issue.LastSeq > issue.LastDispatchSeq {
					return err
				}
			}
		}
		delete(replay.Pending, row.ID)
		return record.SaveStatusReplay(ctx, tx, r.records, row.Issue, replay)
	})
}

// attemptKey is the request key of row's attempt number (record.OutboxAttempt.Number, counted from
// 1): `outbox-<issue>-<row id>-<attempt number>`. The issue keeps two daemons that share a
// Dispatch token but no database from naming two writes alike.
func attemptKey(row record.OutboxRow, number int) string {
	return fmt.Sprintf("outbox-%s-%d-%d", row.Issue, row.ID, number)
}

// attemptOf is row's attempt as the outbox holds it (record.OutboxAttempt): the zero one in an
// outbox with no store, whose rows send every attempt anew.
func (r *outbox) attemptOf(ctx context.Context, row record.OutboxRow) (record.OutboxAttempt, error) {
	if r.pool == nil {
		return record.OutboxAttempt{}, nil
	}
	var attempt record.OutboxAttempt
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		attempt, _, err = r.records.OutboxAttempt(ctx, tx, row.ID)
		return err
	}); err != nil {
		return record.OutboxAttempt{}, fmt.Errorf("read the attempt of outbox row %d: %w", row.ID, err)
	}
	return attempt, nil
}

// applyEntries applies to the record each entry of a status-change answer under key, a 2xx's or
// the committed steps a refusal carries (dispatch://INFRA-4730's t4 rule), as the daemon's own
// status write (intake.OwnWriteFact): the step's issue, at the step's sequence, written by the
// daemon. An entry is applied only to an issue the daemon records whose record stands below the
// entry's issue's sequence, so an entry whose event the stream delivered first changes nothing;
// and an entry of an issue other than the row's only where the record stands at the entry's
// previous_last_seq, since a record below it has events before the step the stream has yet to
// deliver, which the entry would leave unread. The entry of the row's own issue, where the daemon
// records nothing of it, is applied as any landed write of such an issue is (applyUnrecordedWrite).
// Every other entry is left to the events, as is an answer late at the status row's fence.
// Each entry is applied under an id of its own, so a run that applies it again changes nothing more.
func (r *outbox) applyEntries(ctx context.Context, row record.OutboxRow, key string, payload record.StatusWrite, entries []dispatch.StatusChangeEntry) error {
	if r.pool == nil {
		return nil
	}
	for _, entry := range entries {
		if entry.Issue == nil {
			continue
		}
		recorded, err := r.recordedIssue(ctx, entry.Key)
		if err != nil {
			return err
		}
		if recorded == nil && entry.Key == row.Issue {
			r.applyUnrecordedWrite(ctx, row, payload, *entry.Issue)
			continue
		}
		if recorded != nil && entry.Issue.LastSeq <= recorded.LastDispatchSeq {
			// The event has stood already. Its receipt can still tell us which
			// decision wrote it and which dropped requests can no longer commit.
			if payload.TracksCount && entry.Key == row.Issue && entry.Issue.LastSeq > entry.PreviousLastSeq {
				if err := r.expireReplacedRequests(ctx, row, entry.Issue.LastSeq); err != nil {
					return err
				}
			}
			continue
		}
		if recorded == nil ||
			entry.Key != row.Issue && recorded.LastDispatchSeq != entry.PreviousLastSeq {
			continue
		}
		fact := intake.OwnWriteFact(*entry.Issue)
		fact.Delivered.StatusRow = row.ID
		if entry.Key == row.Issue && payload.CallFenced() && !payload.TracksCount {
			fact.Delivered.StatusCounted = true
		}
		if _, err := intake.ApplyOutboxFact(ctx, r.pool, fmt.Sprintf("status-change:%s:%s:%d", key, entry.Key, entry.Issue.LastSeq),
			fact, row.Issue, payload, r.handlers...); err != nil {
			return fmt.Errorf("apply the status change of %s that %s committed: %w", entry.Key, key, err)
		}
	}
	return nil
}

func (r *outbox) expireReplacedRequests(ctx context.Context, row record.OutboxRow, seq int64) error {
	return store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := intake.SerializeFacts(ctx, tx); err != nil {
			return err
		}
		replay, err := r.records.StatusReplay(ctx, tx, row.Issue)
		if err != nil || replay == nil || replay.Row != row.ID || !replay.ExpireBefore(seq) {
			return err
		}
		return record.SaveStatusReplay(ctx, tx, r.records, row.Issue, replay)
	})
}

// applyOwnWrite records Dispatch's successful reply to a status call before the row finishes.
// The reply confirms the count; it does not apply the move again. An older daemon echo cannot
// then undo the count after the outbox row has gone. Other plain writes still apply their reply
// only where the daemon records nothing of the issue (applyUnrecordedWrite).
func (r *outbox) applyOwnWrite(ctx context.Context, row record.OutboxRow, payload record.StatusWrite, written dispatch.Issue) error {
	return r.applyOwnStatus(ctx, row, payload, written, true)
}

func (r *outbox) finishPlainStatus(ctx context.Context, row record.OutboxRow, payload record.StatusWrite, shown dispatch.Issue, changed bool, settled *bool) error {
	if changed && shown.Key == "" && r.pool != nil && payload.TracksCount {
		// Dispatch accepted the PATCH but returned no issue. Wait for the read's
		// events without applying the read as the caller's own write.
		answers := make(map[string]*dispatch.Issue)
		issue, err := r.statusAnswerRead(ctx, row, row.Issue, answers)
		if err != nil {
			return err
		}
		if issue != nil {
			if err := r.awaitSeen(ctx, row, issue.LastSeq); err != nil {
				return err
			}
		}
		if err := r.settleCountAnswers(ctx, row, payload, answers, true, nil); err != nil {
			return err
		}
		*settled = true
		var entries []dispatch.StatusChangeEntry
		if issue != nil {
			// Keep a dropped request's replay pending until the record sees
			// the read's sequence. The read does not identify the writer.
			entries = []dispatch.StatusChangeEntry{{Key: row.Issue, Issue: issue}}
		}
		return r.endStatusAttempt(ctx, row, 1, entries)
	}
	var err error
	if changed {
		err = r.applyOwnWrite(ctx, row, payload, shown)
	} else {
		err = r.applyOwnStatus(ctx, row, payload, shown, false)
	}
	// Only recorded, tracked answers run the count settlement in applyOwnStatus.
	*settled = err == nil && r.pool != nil && payload.TracksCount && shown.Key != ""
	return err
}

// applyOwnStatus confirms a successful status answer without counting it again.
// A changed caller's answer also records the sequence it wrote.
func (r *outbox) applyOwnStatus(ctx context.Context, row record.OutboxRow, payload record.StatusWrite, written dispatch.Issue, changed bool) error {
	if r.pool == nil || written.Key == "" {
		return nil
	}
	if !changed && payload.TracksCount {
		// A matching read confirms the target, not who moved it there.
		if err := r.awaitSeen(ctx, row, written.LastSeq); err != nil {
			return err
		}
		return r.settleCounts(ctx, row, payload, []dispatch.StatusChangeEntry{{Key: written.Key, Issue: &written}}, true, nil)
	}
	if payload.CallFenced() || payload.TracksCount {
		entries := []dispatch.StatusChangeEntry{{Key: written.Key, Issue: &written}}
		if changed {
			if err := r.rememberCallWrites(ctx, row, payload, entries); err != nil {
				return err
			}
		}
		if err := r.applyEntries(ctx, row, fmt.Sprintf("plain:%d", row.ID), payload, entries); err != nil {
			return err
		}
		if payload.TracksCount {
			if err := r.settleCounts(ctx, row, payload, entries, true, nil); err != nil {
				return err
			}
		}
		if changed && !payload.HasOption() {
			return r.endStatusAttempt(ctx, row, 1, entries)
		}
		return nil
	}
	recorded, err := r.recordedIssue(ctx, written.Key)
	if err != nil || recorded != nil {
		return err
	}
	r.applyUnrecordedWrite(ctx, row, payload, written)
	return nil
}

// rememberCallWrites records which caller wrote each Dispatch sequence before releasing the lane.
// A request that completed after its row was dropped does not fence the call that dropped it.
func (r *outbox) rememberCallWrites(ctx context.Context, row record.OutboxRow, payload record.StatusWrite, entries []dispatch.StatusChangeEntry) error {
	if r.pool == nil || row.ID == 0 || !payload.CallFenced() || len(entries) == 0 {
		return nil
	}
	return store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := intake.SerializeFacts(ctx, tx); err != nil {
			return err
		}
		queued, err := r.records.OutboxLeased(ctx, tx, row.ID, row.LeaseToken)
		if err != nil || !queued {
			return err
		}
		for _, entry := range entries {
			if entry.Issue == nil || payload.UnlinkChildren && entry.Key != row.Issue {
				continue
			}
			if err := r.records.RecordStatusCallWrite(ctx, tx, entry.Key, entry.Issue.LastSeq, row.ID); err != nil {
				return err
			}
		}
		return nil
	})
}

// applyUnrecordedWrite applies written, Dispatch's answer to row's landed write of an issue the
// daemon records nothing of, as the daemon's own write (intake.ApplyOwnStatusWrite, readied as the
// issue's event is, workflowRuntime.prepareObserved): a write an API route queued of an issue it
// could not count on a record, such as the controller's set_status todo on an issue carrying the
// legion label, which this records and admission stands in the waiting line before the write's
// event arrives (decision 5 of dispatch://INFRA-4730). The write has landed, so a record that does
// not take the answer is logged and left to the write's event, and the row ends.
func (r *outbox) applyUnrecordedWrite(ctx context.Context, row record.OutboxRow, payload record.StatusWrite, written dispatch.Issue) {
	refusal, err := intake.ApplyOwnStatusWrite(ctx, r.pool, fmt.Sprintf("status-write:%s:%d:%d", written.Key, row.ID, written.LastSeq),
		r.dispatchProject, written, payload, r.prepare, r.handlers...)
	if err == nil && refusal == nil {
		return
	}
	attrs := []any{"row", row.ID, "issue", written.Key, "status", written.Status}
	if err != nil {
		attrs = append(attrs, "error", err)
	} else {
		attrs = append(attrs, "code", refusal.Code, "reason", refusal.Message)
	}
	r.log.Warn("outbox status write landed, but the record did not take Dispatch's answer; the write's event records it", attrs...)
}

// statusRowRule is what one kind of status row (record.StatusRowKind) does: what its first
// attempt settles against the issue Dispatch shows, the rule its retry is judged by once Dispatch
// has refused that write (ISSUE_CHANGED), which status Dispatch shows supersedes the write, whether
// the record still stands where each write takes the issue, whether the write waits for the
// issue's parent in work, and the fact Dispatch's parent rule refusing the write applies. Every
// decision that varies by kind lives on one value, and this interface asks for each, so a kind
// given one and not another does not build. A kind with a first attempt of its own and no retry
// rule, or the reverse, would bring back the silence the kinds exist to end: the half nobody wrote
// is lent to the row by whichever branch it falls through to, so the row is judged by a rule
// written for another kind and nothing says so. Permanent refusals outside the parent rule
// use CountsStatus to decide whether to take back counts (settleMoved). The caller or
// architect is told (statusRefusalTold).
type statusRowRule interface {
	// firstAttempt settles what this kind has to settle before the row's first write, against
	// the issue as Dispatch shows it, and says whether that write is still to be made. A rule
	// that has finished the row itself — the write is not wanted, or this kind makes its own —
	// answers proceed false, and the row ends with the error it returns.
	firstAttempt(ctx context.Context, r *outbox, row record.OutboxRow, payload record.StatusWrite, issue dispatch.Issue) (proceed bool, err error)
	// stillWanted says whether a row whose write Dispatch refused may write again. The caller
	// has already taken the two answers every kind shares — the status is the row's own, so
	// someone else did this work, or it is neither the row's nor the one it observed, so
	// somebody moved the issue since — and what is left is the question each kind answers
	// differently.
	//
	// Every kind but the ordinary one is queued at a status that reads as out of the workflow, and
	// for them the ordinary rule reads backwards: a person's handover brings an issue into the
	// workflow, a re-assert undoes a session's own move out of it, and a close is the move out. Asking
	// record.OutOfWorkflow of any of them would finish it without writing and log that its issue
	// had left a workflow it never entered, or had left one this very row exists to put it back
	// in.
	stillWanted(ctx context.Context, r *outbox, row record.OutboxRow, payload record.StatusWrite, read dispatch.Issue) (bool, error)
	// supersededBy says whether Dispatch showing shown, a status the row neither carries nor took
	// the issue at, supersedes the row's write: a move made after the row was queued, which the
	// row never writes over (statusMoved).
	supersededBy(shown string) bool
	// recordStands says whether the record, once it has seen Dispatch's events up to read, the
	// read the write is fenced on, still stands where the row's write takes the issue
	// (readStands): a move the engine took since the row was queued, which the write would land
	// over, finishes it unwritten. It is asked before each write, its first included.
	recordStands(ctx context.Context, r *outbox, row record.OutboxRow, payload record.StatusWrite, read dispatch.Issue) (bool, error)
	// waitsForParent says whether payload's write waits, before it is made, until Dispatch shows
	// the issue's parent in work where the record has it in work (awaitParentInWork).
	waitsForParent(payload record.StatusWrite) bool
	// parentRuleFact is the fact Dispatch's parent rule refusing the row's write
	// (PARENT_STATUS_CONFLICT) applies (parentRuleRefused): named is each issue Dispatch named,
	// with its status where Dispatch gave one, and undo each issue the write's option moves that
	// Dispatch shows unmoved (movedToUndo), whose count the fact takes back too.
	parentRuleFact(row record.OutboxRow, payload record.StatusWrite, named []string, undo []record.MovedStatus) intake.Fact
}

// ruleFor is the one place a status row's kind is read: a value per kind and no fallback, so a
// kind added to record.StatusRowKinds without one here fails its row, naming itself, rather than
// being judged in silence by whichever rule a default would lend it. An ordinary default reads
// backwards for every other kind, each queued at or writing a status out of the workflow, and
// would drop the very row that exists to bring the issue back into one.
// TestEveryStatusRowKindHasARule holds the list and this switch to each other, and
// TestAStatusRowKindWithNoRuleFailsBothPathsWithoutWriting holds a row of a kind this switch has
// no value for to failing on both paths with nothing written.
func ruleFor(kind record.StatusRowKind) (statusRowRule, error) {
	switch kind {
	case record.OrdinaryStatusRow:
		return ordinaryRule{}, nil
	case record.PersonHandoverStatusRow:
		return personHandoverRule{}, nil
	case record.ReassertStatusRow:
		return reassertRule{}, nil
	case record.CloseStatusRow:
		return closeRule{}, nil
	default:
		return nil, fmt.Errorf("status row kind %q has no rule", kind)
	}
}

// statusMoved says whether somebody moved the issue since the row was queued: Dispatch shows
// neither the status it observed, nor the status its record last saw Dispatch show when it was
// queued (record.StatusWrite.DispatchStatus, which only an ordinary row carries), nor the one the
// row carries, and the row's kind takes the status it shows as a move made after it was queued
// (statusRowRule.supersededBy), so the row's write is superseded. The status an ordinary row
// observed is the one its record counts (R16 of dispatch://INFRA-3320), which an earlier write of
// the issue still queued puts on Dispatch only if it runs: a write of an earlier phase entry
// finishes unwritten at a later one (record.LateAt), and Dispatch then shows what the record last
// saw it show, a move the daemon had already applied and answered before it queued this row, which
// this row writes over. A move the daemon had not applied when it queued the row is at neither,
// and stands.
func statusMoved(rule statusRowRule, payload record.StatusWrite, issue dispatch.Issue) bool {
	if issue.Status == payload.ObservedStatus || issue.Status == payload.Status || payload.DispatchStatus != "" && issue.Status == payload.DispatchStatus {
		return false
	}
	return rule.supersededBy(issue.Status)
}

// statusRefusedFact is the fact a PARENT_STATUS_CONFLICT on row's write applies for every kind but
// the close (statusRowRule.parentRuleFact): the undo of the status the record counted before its
// echo (intake.StatusRefused, decision 12 of dispatch://INFRA-4730), naming named, on the row's
// issue and on each of undo, the issues its option moves that Dispatch shows unmoved. A status
// call's ISSUE_CHANGED at its caller's reading makes the same fact under its own code
// (callWriteRefused).
func statusRefusedFact(row record.OutboxRow, payload record.StatusWrite, named []string, undo []record.MovedStatus) intake.StatusRefused {
	return intake.StatusRefused{Issue: row.Issue, Row: row.ID, Code: "PARENT_STATUS_CONFLICT", Generation: payload.Generation, Entry: payload.Entry, Returns: payload.Returns,
		Status: payload.Status, Issues: named, Controller: payload.Controller, Undo: undo, Call: payload.Call, Seq: payload.ObservedSeq}
}

// ordinaryRule judges the workflow moving an issue along inside the workflow
// (record.OrdinaryStatusRow).
type ordinaryRule struct{}

// firstAttempt settles nothing of its own: an ordinary row's fences are the ones every kind
// shares, which its caller has taken.
func (ordinaryRule) firstAttempt(context.Context, *outbox, record.OutboxRow, record.StatusWrite, dispatch.Issue) (bool, error) {
	return true, nil
}

func (ordinaryRule) stillWanted(ctx context.Context, r *outbox, row record.OutboxRow, payload record.StatusWrite, read dispatch.Issue) (bool, error) {
	return r.statusStillWanted(ctx, row, payload, read)
}

// supersededBy takes any other status Dispatch shows as a move made since.
func (ordinaryRule) supersededBy(string) bool { return true }

// recordStands asks of a write that takes its issue into work across the workflow's edge whether
// the record still stands in Legion's work (writeStands): a stop raises no phase entry, so the
// fence lets such a write through over a stop the record has taken since (R19 and R20 of
// dispatch://INFRA-3320: nothing a person stopped starts by itself). A write out of work asks
// nothing more here: the return that would take the record back into work raises the entry the
// write is fenced on (outlived), and a refused write's retry asks the record (statusStillWanted).
func (ordinaryRule) recordStands(ctx context.Context, r *outbox, row record.OutboxRow, payload record.StatusWrite, read dispatch.Issue) (bool, error) {
	if record.OutOfWorkflow(payload.Status) {
		return true, nil
	}
	return r.writeStands(ctx, row, payload, read)
}

// waitsForParent waits for nothing past the order the outbox keeps of an issue's writes and its
// parent's (record's outboxInOrder): only a set-back runs before its parent's own event can have
// reached the daemon (reassertRule.waitsForParent).
func (ordinaryRule) waitsForParent(record.StatusWrite) bool { return false }

// parentRuleFact undoes the status the record counted (statusRefusedFact).
func (ordinaryRule) parentRuleFact(row record.OutboxRow, payload record.StatusWrite, named []string, undo []record.MovedStatus) intake.Fact {
	return statusRefusedFact(row, payload, named, undo)
}

// personHandoverRule judges a person's handover (record.PersonHandoverStatusRow), which stands
// only while the issue still carries the label that person put on it.
type personHandoverRule struct{}

func (h personHandoverRule) firstAttempt(_ context.Context, r *outbox, row record.OutboxRow, payload record.StatusWrite, issue dispatch.Issue) (bool, error) {
	// A row whose issue has moved since is superseded, which the caller settles for every kind
	// alike, so the label is asked about only while the move this row answers still stands: a
	// person who parked the root since is let stand silently rather than reported as one who
	// took the label off.
	if statusMoved(h, payload, issue) {
		return true, nil
	}
	return r.personHandoverStands(row, issue), nil
}

func (personHandoverRule) stillWanted(_ context.Context, r *outbox, row record.OutboxRow, _ record.StatusWrite, read dispatch.Issue) (bool, error) {
	return r.personHandoverStands(row, read), nil
}

// supersededBy takes any other status Dispatch shows as a move made since, a person's park of the
// root among them.
func (personHandoverRule) supersededBy(string) bool { return true }

// recordStands asks nothing of the record: a handover is counted on no record when it is queued
// (workflow's dispatchArtifact), so the label and the status Dispatch shows say whether it still
// stands (personHandoverStands, statusMoved).
func (personHandoverRule) recordStands(context.Context, *outbox, record.OutboxRow, record.StatusWrite, dispatch.Issue) (bool, error) {
	return true, nil
}

// waitsForParent waits for nothing: a handover is a root's, which has no Dispatch parent
// (intake.DispatchIssue.LabelledTriageRoot).
func (personHandoverRule) waitsForParent(record.StatusWrite) bool { return false }

// parentRuleFact undoes the status the record counted (statusRefusedFact).
func (personHandoverRule) parentRuleFact(row record.OutboxRow, payload record.StatusWrite, named []string, undo []record.MovedStatus) intake.Fact {
	return statusRefusedFact(row, payload, named, undo)
}

// reassertRule judges the daemon setting its own status back over one a session wrote
// (record.ReassertStatusRow).
type reassertRule struct{}

// firstAttempt asks the question of this kind's own before the row's first write: whether the
// status changed after the write this row undoes (setBackOwed). It is asked before the stop at a
// third status that every kind shares (statusMoved), because Dispatch can show the observed status
// again after a later move: the owning architect's icebox and then backlog end where a worker's
// backlog stood, and only the events between them say that the move came. When the issue read it
// is given ends at that write (issue.LastSeq <= payload.ObservedSeq), no event follows the write,
// so the write is owed and the events are not read. A change that lands after that read is refused
// ISSUE_CHANGED by the write, which is fenced on the read's sequence (writeStatus), and stillWanted
// asks setBackOwed then.
func (reassertRule) firstAttempt(ctx context.Context, r *outbox, row record.OutboxRow, payload record.StatusWrite, issue dispatch.Issue) (bool, error) {
	if issue.LastSeq <= payload.ObservedSeq {
		return true, nil
	}
	return r.setBackOwed(ctx, row, payload)
}

func (reassertRule) stillWanted(ctx context.Context, r *outbox, row record.OutboxRow, payload record.StatusWrite, _ dispatch.Issue) (bool, error) {
	// The read shows the status the session wrote, which the caller has just required. The record
	// cannot be consulted for the rest, since the status this row restores is the one the record
	// kept (workflow's keepStatus), and the issue's being out of the workflow in Dispatch's eyes
	// is the very thing being undone. What is left is the question of the first attempt, asked
	// again of the events that came since.
	return r.setBackOwed(ctx, row, payload)
}

// setBackOwed says whether the set-back payload still has a write to make: no event after the
// write it undoes (payload.ObservedSeq) changed the issue's status, other than the daemon's own
// (intake.StatusChange.DaemonActor). A later status change is a move this row must not write
// over: the owning architect's move of a child, which the workflow takes as a person's
// (dispatch://INFRA-3178 R3), a person's, or the session's own next status, which a set-back of
// its own answers. Only Dispatch's log can say that such a change came, because the row runs
// within milliseconds of the write it undoes, before the consumer can apply a later event. A
// comment, a message or a write of the status the issue already shows changes no status, so the
// set-back still writes (intake.StatusChangeOf). The write itself stays fenced on the sequence of
// the issue read made before this check (writeStatus), so a change that lands after that read is
// refused ISSUE_CHANGED, and the retry asks this again. For that reason the first attempt asks
// this only when that read shows an event after the write the row undoes
// (reassertRule.firstAttempt). A row with no sequence, which an earlier release queued, is owed
// its write as that release judged it.
func (r *outbox) setBackOwed(ctx context.Context, row record.OutboxRow, payload record.StatusWrite) (bool, error) {
	if payload.ObservedSeq == 0 {
		return true, nil
	}
	change, found, err := r.changeAfter(ctx, row, payload.ObservedSeq, "after %d before its set-back", func(change intake.StatusChange) bool {
		return !change.Changed || change.DaemonActor
	})
	if err != nil {
		return false, err
	}
	if !found {
		return true, nil
	}
	r.log.Info("outbox set-back finished without writing: the issue's status changed after the write it undoes",
		"row", row.ID, "issue", row.Issue, "seq", change.Seq, "actor", change.Actor.Name())
	return false, nil
}

// changeAfter is the first event of row's issue after seq in Dispatch's log, as
// intake.StatusChangeOf reads it, that skip does not pass over, and whether there is one
// (setBackOwed, readingOvertaken). A failed read names the events it read as after, a format of
// seq, says.
func (r *outbox) changeAfter(ctx context.Context, row record.OutboxRow, seq int64, after string, skip func(intake.StatusChange) bool) (intake.StatusChange, bool, error) {
	events, err := r.dispatch.EventsAfter(ctx, row.Issue, seq)
	if err != nil {
		return intake.StatusChange{}, false, fmt.Errorf("read the Dispatch events of %s "+after+": %w", row.Issue, seq, err)
	}
	for _, raw := range events {
		change, err := intake.StatusChangeOf(raw)
		if err != nil {
			return intake.StatusChange{}, false, fmt.Errorf("read a Dispatch event of %s "+after+": %w", row.Issue, seq, err)
		}
		if !skip(change) {
			return change, true, nil
		}
	}
	return intake.StatusChange{}, false, nil
}

// supersededBy takes any other status Dispatch shows as a move made since: the session's own next
// status, a person's or the owning architect's.
func (reassertRule) supersededBy(string) bool { return true }

// recordStands asks nothing of the record: the status this row restores is the one the record
// kept (workflow's keepStatus), and a move made after the write it undoes is read from Dispatch's
// events (setBackOwed).
func (reassertRule) recordStands(context.Context, *outbox, record.OutboxRow, record.StatusWrite, dispatch.Issue) (bool, error) {
	return true, nil
}

// waitsForParent waits for a set-back into work (record.InWorkStatus) that does not move the
// parent itself (record.StatusWrite.IncludeParent): Dispatch can emit a child's event before its
// parent's, when a session moves both out of work together, so the child's set-back can run before
// the parent's has been queued (awaitParentInWork).
func (reassertRule) waitsForParent(payload record.StatusWrite) bool {
	return !payload.IncludeParent && record.InWorkStatus(payload.Status)
}

// parentRuleFact undoes the status the record counted (statusRefusedFact).
func (reassertRule) parentRuleFact(row record.OutboxRow, payload record.StatusWrite, named []string, undo []record.MovedStatus) intake.Fact {
	return statusRefusedFact(row, payload, named, undo)
}

// closeRule judges the daemon's own close of an issue (record.CloseStatusRow): the done a merge
// or an architect's close_root writes, queued in the transaction that took the record out of the
// workflow.
type closeRule struct{}

// firstAttempt asks the one question a close has of its own (closeStands): whether the close this
// row carries is still the record's. A row's first attempt is not its first chance to be stale —
// an attempt that ended in a backoff, a Dispatch that answered 5xx, or a daemon that restarted
// before the write leaves the row to a fresh attempt hours later — and a person's reopen in that
// time would otherwise be closed again by the write this row has been holding.
func (closeRule) firstAttempt(ctx context.Context, r *outbox, row record.OutboxRow, payload record.StatusWrite, _ dispatch.Issue) (bool, error) {
	return closeStands(ctx, r, row, payload)
}

// stillWanted asks the same question after Dispatch refused the write. A close is written over
// any status in work Dispatch shows (statusMoved), so what is left is whether the close is still
// owed. The ordinary rule cannot be asked here — it drops a row whose issue has left the workflow,
// which is every close, so one refusal would leave the issue open in Dispatch for good behind a
// close nobody ever wrote. That is the reason this kind exists.
func (closeRule) stillWanted(ctx context.Context, r *outbox, row record.OutboxRow, payload record.StatusWrite, _ dispatch.Issue) (bool, error) {
	return closeStands(ctx, r, row, payload)
}

// closeStands says whether the close row still carries the record's own close: the record stands
// at the generation the row names. A person's reopen re-admits the issue in a generation of its
// own, and that close is no longer owed, whichever attempt of the row reaches this question —
// Dispatch holds what the person put there. A row with no generation is one migration
// 20261102003600 gave its kind, queued by a release that fenced the write on nothing: it writes
// as that release wrote it. An issue the daemon keeps no record of is closed as the row says, as
// every other rule judges such an issue by the row and the read alone.
func closeStands(ctx context.Context, r *outbox, row record.OutboxRow, payload record.StatusWrite) (bool, error) {
	if payload.CloseGeneration == 0 {
		return true, nil
	}
	issue, err := r.recordedIssue(ctx, row.Issue)
	if err != nil {
		return false, fmt.Errorf("judge the close queued for %s: %w", row.Issue, err)
	}
	if issue != nil && issue.Generation != payload.CloseGeneration {
		r.log.Info("outbox close finished without writing: the issue was taken back into the workflow in a generation of its own",
			"row", row.ID, "issue", row.Issue, "closed", payload.CloseGeneration, "recorded", issue.Generation)
		return false, nil
	}
	return true, nil
}

// supersededBy takes only a status out of the workflow (record.OutOfWorkflow) as superseding the
// close: a person's stop or close, which ends the run the close was queued for. Any other status
// Dispatch shows is still in work, and the close writes over it: the record still owes the close
// (record.PendingClose) at its run and phase entry, which the write checks once the record has
// applied Dispatch's events up to its read (readStands, closeStands), and nothing writes the close
// again once its row is gone, so the issue would wait in its phase for a done nobody writes. The
// status the close observed is the record's own, which a status write of an earlier phase entry
// the entry fence refused can leave Dispatch behind (R20 and R24 of dispatch://INFRA-3320).
func (closeRule) supersededBy(shown string) bool { return record.OutOfWorkflow(shown) }

// recordStands asks nothing of the record past closeStands: a close is counted on no record before
// Dispatch shows it (workflow's writeClose), so the record stands in work while the close is owed,
// and a stop Dispatch shows supersedes the close (supersededBy).
func (closeRule) recordStands(context.Context, *outbox, record.OutboxRow, record.StatusWrite, dispatch.Issue) (bool, error) {
	return true, nil
}

// waitsForParent waits for nothing: a close writes no status into work, which is what Dispatch's
// parent rule holds to the parent's status (R24); it refuses a close over open children instead
// (parentRuleFact).
func (closeRule) waitsForParent(record.StatusWrite) bool { return false }

// parentRuleFact is the refused close (intake.CloseRefused), which keeps the record's pending close
// and tells the architect the children Dispatch named. A close moves no other issue, so undo is
// always empty.
func (closeRule) parentRuleFact(row record.OutboxRow, payload record.StatusWrite, named []string, _ []record.MovedStatus) intake.Fact {
	return intake.CloseRefused{Issue: row.Issue, Generation: payload.Generation, Entry: payload.Entry, Returns: payload.Returns, Children: named}
}

func (r *outbox) personHandoverStands(row record.OutboxRow, issue dispatch.Issue) bool {
	if issue.HandedOver {
		return true
	}
	r.log.Info("outbox: a person's handover is not written; the label is gone", "row", row.ID, "issue", row.Issue)
	return false
}

// statusStillWanted says whether a row may write its status after its issue changed under it: the
// fresh read shows a status still in the workflow — neither done nor parked
// (record.OutOfWorkflow) — and the record, read as it stands, still has the issue in the
// workflow too. The read is not applied to the record: it carries no actor, and a change Dispatch
// recorded reaches the engine through its own event (writeStatus). A close or a park is the issue's state now, and the status this
// row carries is of a workflow the issue has left, so the row finishes having written nothing. An
// issue the daemon keeps no record of is judged by the read alone.
//
// A row whose status stands on the other side of the workflow's edge from the status the read
// shows (crossesWorkflow) is an API call's write — set_status, rerun_child or release_children
// taking an issue into the workflow or out of it (decision 5 of dispatch://INFRA-4730) — or a
// workflow move over a status out of the workflow that its record last saw Dispatch show
// (record.StatusWrite.DispatchStatus), a session's that the daemon set back, and the rule above
// reads it backwards. Its caller has already finished it where Dispatch shows a status the row does
// not take the issue at (statusMoved), and it is wanted while the record still stands on the side
// of the edge the write's status is on (writeStands).
func (r *outbox) statusStillWanted(ctx context.Context, row record.OutboxRow, payload record.StatusWrite, read dispatch.Issue) (bool, error) {
	if crossesWorkflow(payload, read.Status) {
		return r.writeStands(ctx, row, payload, read)
	}
	left := record.OutOfWorkflow(read.Status)
	if !left {
		issue, err := r.recordedIssue(ctx, row.Issue)
		if err != nil {
			return false, fmt.Errorf("judge the status write of %s: %w", row.Issue, err)
		}
		left = issue != nil && !record.InLegionsWork(*issue)
	}
	if left {
		r.log.Info("outbox status write finished without writing: its issue left the workflow while the write was on its way",
			"row", row.ID, "issue", row.Issue, "status", payload.Status, "dispatch", read.Status)
		return false, nil
	}
	return true, nil
}

// writeStands says whether an ordinary row's write may land over read, the issue as the read the
// write is fenced on shows it, as the record stands (ordinaryRule.recordStands before each write
// into work, statusStillWanted after Dispatch refused any). A write across the workflow's edge
// from the status read shows (crossesWorkflow) is wanted while the record, which counted the write
// before its echo (R16 of dispatch://INFRA-3320), still stands on the side of the edge the write's
// status is on. A move the engine took since has moved the record back across it: a person's
// stop, or the controller's later write, which the write would land over (R19 and R20 of
// dispatch://INFRA-3320). Such a stop dropped the row (record.Store.DropStatusWrites), and a run
// that had read Dispatch by then ends here, unwritten, so neither the write nor its echo takes
// the stopped issue back into Legion's work. A write within one side of the edge crosses no such
// move: a return to work raises the entry it is fenced on (outlived), and a stop Dispatch shows
// supersedes it (statusMoved). An issue the daemon keeps no record of, and every issue of an
// outbox with no store, is judged by the read alone.
func (r *outbox) writeStands(ctx context.Context, row record.OutboxRow, payload record.StatusWrite, read dispatch.Issue) (bool, error) {
	if r.pool == nil || !crossesWorkflow(payload, read.Status) {
		return true, nil
	}
	issue, err := r.recordedIssue(ctx, row.Issue)
	if err != nil {
		return false, fmt.Errorf("judge the status write of %s: %w", row.Issue, err)
	}
	if issue != nil && record.InLegionsWork(*issue) == record.OutOfWorkflow(payload.Status) {
		r.log.Info("outbox status write finished without writing: the record no longer stands where the write takes its issue",
			"row", row.ID, "issue", row.Issue, "status", payload.Status, "record", issue.Status, "dispatch", read.Status)
		return false, nil
	}
	return true, nil
}

// crossesWorkflow says whether payload, an ordinary status row, writes a status on the other side
// of the workflow's edge from shown, the status a read shows that the row takes the issue at
// (statusMoved): its observed status, or the one its record last saw Dispatch show when it was
// queued (record.OutOfWorkflow): a todo over a backlog, a backlog over an in_progress. The
// workflow's own moves write within the workflow from the status they observed, and its closes are
// close rows, so what crosses is an API call's write, or a workflow move over a status out of the
// workflow its record last saw, a session's that the daemon set back (statusStillWanted).
func crossesWorkflow(payload record.StatusWrite, shown string) bool {
	return shown != "" && record.OutOfWorkflow(payload.Status) != record.OutOfWorkflow(shown)
}

// statusSendAllowed checks the lease and count after waits and Dispatch reads.
// A dropped row sends nothing (ruling b3757738, rule 1). A newer caller replaces
// an older caller, but a newer workflow phase status alone does not. Tests can
// use an unqueued row (ID zero), which still checks for a counted stop when fenced.
// This cannot withdraw a request that Dispatch already received.
func (r *outbox) statusSendAllowed(ctx context.Context, row record.OutboxRow, payload record.StatusWrite, read dispatch.Issue, attempt *record.OutboxAttempt) (bool, error) {
	if r.pool == nil || row.ID == 0 && !payload.CallFenced() {
		return true, nil
	}
	var allowed bool
	err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := intake.SerializeFacts(ctx, tx); err != nil {
			return err
		}
		if row.ID != 0 {
			var err error
			allowed, err = r.records.OutboxLeased(ctx, tx, row.ID, row.LeaseToken)
			if err != nil || !allowed {
				return err
			}
		}
		if payload.TracksCount || row.ID == 0 {
			status, owner, found, err := r.records.StatusForSend(ctx, tx, row.Issue)
			if err != nil {
				return err
			}
			switch {
			case !payload.CallFenced():
				// A tracked phase write cannot send after losing its count, including
				// when the daemon no longer records the issue.
				allowed = found && owner == row.ID
			case !found:
				allowed = true
			case row.ID == 0:
				// An unqueued status request may not replace an already-counted newer stop.
				allowed = status == payload.Status || status != read.Status || !record.OutOfWorkflow(status)
			case owner > row.ID:
				// A phase move does not replace the caller's decision. A later caller does.
				hasCall, err := r.records.OutboxRowHasCall(ctx, tx, owner)
				if err != nil {
					return err
				}
				allowed = !hasCall
			}
		}
		if allowed && row.ID != 0 && attempt != nil {
			return r.records.PutOutboxAttempt(ctx, tx, row.ID, row.LeaseToken, *attempt)
		}
		return nil
	})
	return allowed, err
}
