package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// A task end is owed to the architect role, not to the attempt that offers it and not to the
// session that happens to hold the role. The delivery of a notice has many ways to give a notice
// up: an architect that stopped with its finished tree, an architect that will not hold its role
// again, a holder that refuses the delivery mode, a grant that denies the forward, a listener that
// refuses the message, a copy ladder that ran out, a kept copy that expired. Each of those ends a
// notice with nothing kept but the spec decisions parkDecision keeps, and a task end is no spec
// decision. So the outbox does not trust a branch to keep a task end. It settles a task end only
// on proof that the end is held somewhere now (taskEndOutcome), and keeps it owed on every other
// outcome, whatever the branch that gave it up and whether that branch exists yet.

// taskEndOutcome is what one attempt to deliver a task end proves about it. The code that reaches
// a proof records it; everything else records nothing, and nothing is read as no proof.
type taskEndOutcome struct {
	// settled names what holds the end now, where the attempt proved one: the session that took
	// it, the role's store that keeps it for the next holder, or the copy queued in its place.
	settled string
	// keySpent says that the listener ended the attempt's key for good, so a retry under that key
	// meets the same end and the next attempt must go out under a key of its own.
	keySpent bool
}

type taskEndOutcomeKey struct{}

// withTaskEndOutcome gives ctx the outcome the attempt it runs records into.
func withTaskEndOutcome(ctx context.Context, outcome *taskEndOutcome) context.Context {
	return context.WithValue(ctx, taskEndOutcomeKey{}, outcome)
}

// taskEndOutcomeOf is the outcome the attempt in ctx records into. It is nil where ctx carries
// none, a notice that is no task end, and recording into nil records nothing.
func taskEndOutcomeOf(ctx context.Context) *taskEndOutcome {
	outcome, _ := ctx.Value(taskEndOutcomeKey{}).(*taskEndOutcome)
	return outcome
}

func (o *taskEndOutcome) settle(by string) {
	if o != nil && o.settled == "" {
		o.settled = by
	}
}

func (o *taskEndOutcome) spendKey() {
	if o != nil {
		o.keySpent = true
	}
}

// isTaskEnd says whether a notice is a task end, which is owed to the role until it is held.
func isTaskEnd(notice record.Notice) bool {
	return notice.Kind == record.TaskFinishedNotice && notice.TaskFinished != nil
}

const (
	// taskEndKeptLine is logged, at debug, by each attempt that ends a task end undelivered: the
	// row stays queued and is offered again on its backoff.
	taskEndKeptLine = "outbox task end kept: the attempt did not deliver it, so it stays queued for the role"
	// taskEndCopiedLine is logged when a report of the listener ends a task end that no row holds
	// any more and its answer queued no copy: the copy queued in its place holds it.
	taskEndCopiedLine = "outbox task end kept as a copy: the listener reported it undelivered and nothing else holds it"
	// taskEndRequeuedLine is logged when a report of the listener names a count of copies of a task
	// end that was copied before while no row of that end is queued any more: the copy is queued
	// again, since the one queued before may have settled on an answer that report ends.
	taskEndRequeuedLine = "outbox task end re-held again: the copy queued for this report before holds it no more"
	// taskEndFreedLine is logged once, when the first attempt that ends a task end undelivered
	// frees the close it held.
	taskEndFreedLine = "outbox task end not delivered: it stays queued for the role, its end is posted on its issue, " +
		"and the close it held goes on"
)

// taskEndCloseFreedMarks is the source of the processed mark that records, under a task end's
// mark, that the close the end held is freed. The mark outlives the row: a copy queued later from
// bytes offered before the free reads it, and holds nothing either. The way back of the
// first-attempt column (store migration 20261231013533) leaves it spent, as it leaves the end's own
// mark: it parks the end's row, whose payload keeps its freed close, and the roll-forward puts that
// row back as it was.
const taskEndCloseFreedMarks = "task-finished-close-freed"

// keepTaskEnd settles the attempt of a task end. An attempt that proved the end held settles, and
// an error the outbox retries is retried. Any other outcome keeps the end: a nil the attempt
// returned without a proof, a finish it asked for and a refusal the outbox reads as permanent. The
// first such attempt frees the close the end holds, since no holder is taking the end now, and
// says so on the issue. An attempt whose key the listener ended spends that key, so the next goes
// out under a key of its own. The row is then retried as a wait, whose cause is text alone, so
// nothing downstream reads it as the finish or the refusal it replaces.
func (r *outbox) keepTaskEnd(ctx context.Context, row record.OutboxRow, notice record.Notice, outcome *taskEndOutcome, err error) error {
	var finished *finishedWith
	switch {
	case err == nil && outcome.settled != "":
		return nil
	case err != nil && !errors.As(err, &finished) && !permanentRefusal(row, err):
		return err
	}
	cause := "the attempt ended with no session taking it"
	if err != nil {
		cause = storetext.FarSideError(err.Error())
	}
	told := []any{"row", row.ID, "kind", notice.Kind, "issue", row.Issue, "task", notice.TaskFinished.Task,
		"ended", notice.TaskFinished.Ended, "attempts", row.Attempts + 1, "cause", cause}
	r.freeTaskFinishedClose(ctx, row, notice, taskEndNotDeliveredPost(row.Issue, notice, cause), taskEndFreedLine, told)
	if outcome.keySpent {
		if err := r.countAttempt(ctx, row); err != nil {
			return fmt.Errorf("the end of task %s of %s was not delivered under a key the listener ended, and moving it to a key of its own did not commit: %w",
				notice.TaskFinished.Task, row.Issue, err)
		}
		told = append(told, "key", "ended; the next attempt goes out under a key of its own")
	}
	r.log.Debug(taskEndKeptLine, told...)
	return wait.Routine(fmt.Errorf("%w: the end of task %s of %s was not delivered and stays owed to the role (%s)",
		errNoticeWaits, notice.TaskFinished.Task, row.Issue, cause))
}

func taskEndNotDeliveredPost(issue string, notice record.Notice, cause string) string {
	return fmt.Sprintf("%s\n\nLegion has not given this to the architect of %s: no session that holds the role takes it now. "+
		"The end of the architect's session, the suspension of the issue and its linger close, which this notice held, no "+
		"longer wait for it and go on. The notice itself stays queued, and Legion gives it to the session that next holds "+
		"the role. The delivery ended with: %s", strings.TrimSpace(notice.Reason), issue, cause)
}

// freeTaskFinishedClose frees the close a task end holds (taskFinishedHoldsClose in
// record/store.go), once. The commit that frees it spends the end's freed mark, frees every other
// row of the end queued now, a copy queued before the free among them, and queues, on the end's own
// issue, the comment post. It holds the lock of the end's close from its first statement and runs
// at read committed (lockTaskEndClose), so a copy queued while it runs is among the rows it frees
// or reads its mark. A close already freed frees nothing and posts nothing, a row of an end that
// another row freed first frees its own hold and posts nothing more, and where the comment or the
// free cannot be written the close stays held and a later attempt tries again. line is logged as an
// error when the close is freed.
func (r *outbox) freeTaskFinishedClose(ctx context.Context, row record.OutboxRow, notice record.Notice, post, line string, told []any) {
	if notice.TaskFinished.CloseFreed {
		return
	}
	posted, err := record.NewOutboxRow(row.Issue, record.MessagePost{Body: post}, r.now().UTC())
	if err != nil {
		r.log.Error("outbox task-finished notice keeps its close held: the comment that names its end is no row the outbox takes",
			append(told, "comment_error", err)...)
		return
	}
	freed, first := false, true
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		first = true
		if err := lockTaskEndClose(ctx, tx, notice.TaskFinished.Mark); err != nil {
			return err
		}
		if freed, err = r.records.FreeTaskFinishedClose(ctx, tx, row.ID, row.LeaseToken); err != nil || !freed {
			return err
		}
		if mark := notice.TaskFinished.Mark; mark != "" {
			if first, err = r.records.MarkProcessed(ctx, tx, taskEndCloseFreedMarks, mark); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `update outbox set payload = jsonb_set(payload, '{taskFinished,closeFreed}', 'true'::jsonb)
				where kind = $1 and payload->>'kind' = $2 and payload->'taskFinished'->>'mark' = $3
				and not coalesce((payload->'taskFinished'->>'closeFreed')::boolean, false)`,
				string(record.OutboxKindNotice), string(record.TaskFinishedNotice), mark); err != nil {
				return fmt.Errorf("free the close the other rows of the end %s hold: %w", mark, err)
			}
		}
		if !first {
			return nil
		}
		return r.records.Enqueue(ctx, tx, posted)
	}); err != nil {
		r.log.Error("outbox task-finished notice keeps its close held: the end of its hold is not recorded",
			append(told, "free_error", err)...)
		return
	}
	if freed && first {
		r.log.Error(line, told...)
	}
}

// taskEndCloseFreed reads whether the close of the task end notice is freed: its own payload says
// so, or the freed mark of its end is spent (freeTaskFinishedClose). It takes the lock of the end's
// close before it reads the mark (lockTaskEndClose).
func (r *outbox) taskEndCloseFreed(ctx context.Context, tx pgx.Tx, notice record.Notice) (bool, error) {
	end := notice.TaskFinished
	if end.CloseFreed || end.Mark == "" {
		return end.CloseFreed, nil
	}
	if err := lockTaskEndClose(ctx, tx, end.Mark); err != nil {
		return false, err
	}
	return r.records.Processed(ctx, tx, taskEndCloseFreedMarks, end.Mark)
}

// lockTaskEndClose takes, until tx ends, the lock of the close of the task end whose mark is mark.
// The commit that frees that close (freeTaskFinishedClose) takes it before its first write, and the
// commit that queues a copy of the end takes it before it reads the freed mark (taskEndCloseFreed);
// both run at read committed, so each statement after the lock reads what the other committed.
// Without it, a copy could read the mark before the free commits and be queued after the free's
// update read the rows of the end: it would carry no freed close and hold the teardowns once more,
// until an attempt of its own frees it. A task end with no mark has no freed mark to read and frees
// no row beside its own, so it takes nothing.
func lockTaskEndClose(ctx context.Context, tx pgx.Tx, mark string) error {
	if mark == "" {
		return nil
	}
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtext('legion.task-end-close'), hashtext($1::text))`, mark); err != nil {
		return fmt.Errorf("lock the close of the end %s: %w", mark, err)
	}
	return nil
}

// keepReportedTaskEnd keeps a task end that a stored notice of the listener ended undelivered,
// after the stored notice's answer ran. The row that published it, or a copy of that row, holds it
// while either is still queued: that row is retried on its own. Otherwise nothing holds the end any
// more, so a copy is queued in its place, due after the last delay of the re-hold ladder; its
// delivery is the outbox's, under the same keep.
//
// A row an attempt holds under its lease holds nothing here (endRowQueued): a stored notice
// reports, later, the end of a copy the store kept, while the attempt in flight may hold the answer
// that the store keeps that copy, and finish its row on it once this commit is in.
func (r *outbox) keepReportedTaskEnd(ctx context.Context, reported reportedNotice, reason string) error {
	if !isTaskEnd(reported.notice) {
		return nil
	}
	source, _, _, ok := record.ParseOutboxKey(reported.key)
	if !ok {
		return fmt.Errorf("keep the end of task %s of %s: the key %q of the attempt it copies names no outbox row",
			reported.notice.TaskFinished.Task, reported.issue, reported.key)
	}
	reported.inFlightHolds = false
	queued, err := store.ReadOnly(ctx, r.pool, "read whether a notice row or a copy of it is queued", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		return endRowQueued(ctx, tx, source, reported)
	})
	if err != nil || queued {
		return err
	}
	held, err := r.heldClaim(ctx, nil, reported.architect)
	if err != nil {
		return err
	}
	copied := &taskEndOutcome{}
	if err := r.queueNoticeCopy(withTaskEndOutcome(ctx, copied), reported, reason, "", held.Claim, noticeReholdDelays[len(noticeReholdDelays)-1]); err != nil {
		return fmt.Errorf("keep the end of task %s of %s as a copy: %w", reported.notice.TaskFinished.Task, reported.issue, err)
	}
	if copied.settled != "" {
		told := func() {
			r.log.Info(taskEndCopiedLine, "issue", reported.issue, "task", reported.notice.TaskFinished.Task,
				"ended", reported.notice.TaskFinished.Ended, "key", reported.key, "reason", reason, "resends", reported.notice.Resends+1)
		}
		// A stored notice is settled inside the commit of its fact (storedNotices), and the copy's
		// write joins that commit, which can still fail after the copy's write returned. So the
		// line waits for that commit, as the stored notice's own lines do, and a copy that never
		// committed says nothing. A caller outside any commit has nothing left to wait for.
		if pg.CommitScoped(ctx) {
			pg.OnCommit(ctx, told)
		} else {
			told()
		}
	}
	return nil
}

// endRowQueued reads, in tx, whether a notice row of the end that the row source began is queued:
// source itself or a copy of it, other than the row whose own attempt reports the end
// (reported.attempt), which holds nothing once that attempt settles. A row that an attempt holds
// under a lease counts only where reported.inFlightHolds says so, whether or not that lease has run
// out: an attempt finishes its row on the answer it holds, and its finish reads its lease token, not
// the lease's time (finishLease). A row queued again while its attempt ran counts all the same,
// since that finish frees it to run again.
func endRowQueued(ctx context.Context, tx pgx.Tx, source int64, reported reportedNotice) (bool, error) {
	var queued bool
	err := tx.QueryRow(ctx, `select exists (select 1 from outbox where kind = $1
		and (id = $2 or (payload->>'resend_of')::bigint = $2) and id <> $3
		and ($4 or lease_token = '' or lease_token like '%' || $5))`,
		string(record.OutboxKindNotice), source, reported.attempt, reported.inFlightHolds, record.QueuedAgainMark).Scan(&queued)
	if err != nil {
		return false, fmt.Errorf("read whether a notice row of row %d is queued: %w", source, err)
	}
	return queued, nil
}
