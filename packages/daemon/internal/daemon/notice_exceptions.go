package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/sessiontiming"
	"github.com/sjawhar/envoy/subjectforms"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const (
	listenerSessionTTL = sessiontiming.LiveWindow
	listenerClaimStale = sessiontiming.ClaimStale
	pluginHeartbeat    = sessiontiming.Heartbeat
)

var noticeReholdDelays = [...]time.Duration{30 * time.Second, pluginHeartbeat, max(listenerSessionTTL, listenerClaimStale) + time.Minute}

// A task-finished notice holds its architect's session end, its issue's suspension and its linger
// close while its row is in the outbox and does not carry the mark that frees them
// (taskFinishedHoldsClose in record/store.go). The hold is finite and the notice is not. An attempt
// that gives the end up frees the close at once (keepTaskEnd). An attempt that fails and is retried
// has no end of its own: a listener that calls the architect's holder unresponsive keeps that
// holder's claim, so supervision goes on recording the architect as running, a listener that cannot
// be reached answers nothing at all, and teardown would wait for either to come back or for a
// person. taskFinishedUndeliveredAge bounds that hold, whatever the failure, at three session live
// windows of asking: one window is the time a session has to register again before the listener
// stops reading it as live, and the re-hold ladder above spends about eight minutes over its three
// copies inside the first two. The asking is counted from the row's first attempt
// (outbox.first_attempt_at, which the claim that starts it writes), never from when the row was
// queued: a pause of the project, a daemon that was down, a backlog of due rows and a stalled
// runner all leave a queued row unasked, and none of that time is time delivery failed. One row
// reads otherwise: a row queued and attempted before that column existed carries no first attempt,
// and the claim leaves it that way rather than stamping a time later than the attempt it really
// made, so its bound counts from its created_at, the earliest that attempt could have been. A copy
// the re-hold ladder queues is a row of its own and counts from its own first attempt. The bound
// frees the hold, not the notice: the row stays queued and is offered again on its backoff.
const taskFinishedUndeliveredAge = 3 * max(listenerSessionTTL, listenerClaimStale)

const taskFinishedUndeliveredLine = "outbox task-finished notice is undelivered a bound after its first attempt: it stays queued " +
	"for delivery, its task's end is posted on its issue, and the close it held goes on"

func taskFinishedNoticeOf(row record.OutboxRow) (record.Notice, bool) {
	if row.Kind != record.OutboxKindNotice {
		return record.Notice{}, false
	}
	payload, err := record.DecodeOutboxPayload(row)
	if err != nil {
		return record.Notice{}, false
	}
	notice, ok := payload.(record.Notice)
	if !ok || notice.Kind != record.TaskFinishedNotice || notice.TaskFinished == nil {
		return record.Notice{}, false
	}
	return notice, true
}

// freeUndeliveredTaskFinishedClose frees the close a task-finished notice holds once delivery has
// failed for taskFinishedUndeliveredAge or more after the row's first attempt, whatever the failure:
// a holder the listener calls unresponsive, a listener that cannot be reached, a publish whose answer
// could not be read. The notice is not ended: its row stays queued, the caller retries it on its
// backoff as before, and a holder that answers later takes it. An attempt whose row records no
// earlier one never frees it, also where the claim of an attempt that never settled, a daemon
// stopped while it ran, wrote the first attempt long before. A row that predates the first-attempt
// column carries none, and falls back to its created_at, which is the earliest its first attempt
// could have been. A null is never read as the zero time, which would free every such hold at once,
// so a row with neither time keeps its hold. The commit that frees the close queues, on the notice's
// own issue, the comment that names the task's end and the delivery that failed, and the line it
// logs is an error. It frees a close once (freeTaskFinishedClose): a notice whose close is freed
// holds nothing more, and its later failures are retried with no second comment.
func (r *outbox) freeUndeliveredTaskFinishedClose(ctx context.Context, row record.OutboxRow, cause error) {
	notice, ok := taskFinishedNoticeOf(row)
	if !ok || notice.TaskFinished.CloseFreed || row.Attempts < 1 {
		return
	}
	since := row.CreatedAt
	if row.FirstAttemptAt != nil {
		since = *row.FirstAttemptAt
	}
	if since.IsZero() {
		return
	}
	since = since.UTC()
	age := r.now().UTC().Sub(since)
	if age < taskFinishedUndeliveredAge {
		return
	}
	kept := storetext.FarSideError(cause.Error())
	told := []any{"row", row.ID, "kind", notice.Kind, "issue", row.Issue, "task", notice.TaskFinished.Task,
		"ended", notice.TaskFinished.Ended, "attempts", row.Attempts + 1, "queued_at", row.CreatedAt,
		"first_attempt_at", since, "age", age.Round(time.Second).String(),
		"bound", taskFinishedUndeliveredAge.String(), "error", kept}
	r.freeTaskFinishedClose(ctx, row, notice, taskFinishedUndeliveredPost(row.Issue, notice, age, since, kept), taskFinishedUndeliveredLine, told)
}

func taskFinishedUndeliveredPost(issue string, notice record.Notice, age time.Duration, since time.Time, cause string) string {
	return fmt.Sprintf("%s\n\nLegion has not given this to the architect of %s. It first offered the notice at %s and has "+
		"offered it for %s since, which is more than its bound of %s, and no delivery has succeeded. "+
		"The notice stays queued, and Legion offers it again on its retry schedule. The end of the architect's session, the "+
		"suspension of the issue and its linger close, which this notice held, no longer wait for it and go on. The last "+
		"delivery error was: %s", strings.TrimSpace(notice.Reason), issue, since.Format(time.RFC3339), age.Round(time.Second),
		taskFinishedUndeliveredAge, cause)
}

func (r *outbox) noticeAnswered(ctx context.Context, row record.OutboxRow, payload record.Notice,
	tree treeSnapshot, architect claim.Token, sentKey string, taken notify.Published, published error,
) error {
	if outcome, over := unreadEnd(taken, published); over {
		if published == nil {
			taskEndOutcomeOf(ctx).settle("the role's store keeps it for the next holder")
		} else {
			taskEndOutcomeOf(ctx).spendKey()
		}
		return r.noticeUnread(ctx, row, payload, tree, architect, outcome)
	}
	notice, key := payload.Published(row.ID)
	if first := row.FirstPublish; first != nil {
		var sent record.Notice
		if err := json.Unmarshal([]byte(first.Payload), &sent); err != nil {
			return firstPublishUnreadable{fmt.Errorf("read the notice outbox row %d sent first: %w", row.ID, err)}
		}
		// The saved bytes are what the holder was offered, and they predate any mark the row has
		// taken since. A freed close is such a mark: taskFinishedHoldsClose reads closeFreed out
		// of the payload, so a copy made from the saved bytes would hold the close once more and
		// the teardown the bound released would wait all over again. The durable mark wins.
		if sent.TaskFinished != nil && payload.TaskFinished != nil && payload.TaskFinished.CloseFreed {
			sent.TaskFinished.CloseFreed = true
		}
		notice = sent
	}
	var notDelivered notify.ErrNotDelivered
	var refused notify.ErrRefusedByHolder
	var denied notify.ErrPublishDenied
	switch {
	case published == nil:
		taskEndOutcomeOf(ctx).settle("its architect's session took it")
		r.noticePublished(row, payload, tree.phaseRead, architect)
		if !payload.PacedAt.IsZero() {
			r.wakeRan(row, payload)
		}
		if payload.CatchUp != nil && payload.CatchUp.Kept != nil {
			return r.toldKept(ctx, tree.root.Key, key)
		}
		return nil
	case errors.As(published, &notDelivered) && notDelivered.Reason == notify.ReasonReceiptTimeout:
		notice = notice.WithPacingOf(payload)
		reported := reportedNotice{issue: row.Issue, notice: notice, key: sentKey, architect: architect, claims: row.ID,
			attempt: row.ID, inFlightHolds: true}
		if err := r.reholdNotice(ctx, reported, notDelivered.Reason, notDelivered.Holder); err != nil {
			return fmt.Errorf("re-hold the notice for %s that its architect %s did not take: %w", row.Issue, architect, err)
		}
		return nil
	case errors.As(published, &refused):
		r.log.Warn("outbox notice finished undelivered: its architect's session does not advertise the delivery mode",
			"row", row.ID, "kind", payload.Kind, "issue", row.Issue, "architect", architect, "holder", refused.Holder, "error", published)
		return nil
	case errors.As(published, &denied):
		r.log.Warn("outbox notice finished undelivered: the listener's NATS grant denied the forward to its architect",
			"row", row.ID, "kind", payload.Kind, "issue", row.Issue, "architect", architect, "reason", denied.Message)
		return nil
	case errors.Is(published, notify.ErrHolderUnresponsive):
		return wait.Errorf("the notice for %s waits for its architect %s, whose session is %s: %w",
			row.Issue, architect, notify.StateUnresponsive, published)
	case !errors.Is(published, notify.ErrNoHolder):
		return fmt.Errorf("publish notice for %s to its architect %s: %w", row.Issue, architect, published)
	}
	if payload.Kind == record.RefreshHeldNotice && record.InWorkflow(tree.root) && !tree.root.Lingers() {
		return wait.Routine(fmt.Errorf("%w: the held refresh of %s waits for architect %s to return: %w",
			errNoticeWaits, row.Issue, architect, published))
	}
	held, err := r.heldClaim(ctx, nil, architect)
	if err != nil {
		return err
	}
	state := held.State
	if ended := architectEnded(tree, state); ended != "" {
		coming, err := r.architectComing(ctx, tree, architect, state)
		if err != nil {
			return err
		}
		if coming {
			return wait.Routine(fmt.Errorf("%w: the architect %s of %s is coming, a start that brings it work queued or its claim made since, so the notice waits: %w",
				errNoticeWaits, architect, row.Issue, published))
		}
		if err := r.parkDecision(ctx, row.Issue, tree.root.Key, payload, key, row.ID); err != nil {
			return err
		}
		r.log.Info("outbox notice finished undelivered: its architect will not hold its role again",
			"row", row.ID, "kind", payload.Kind, "issue", row.Issue, "architect", architect, "because", ended)
		return nil
	}
	if err := r.wakeRootForNotice(ctx, tree, architect); err != nil {
		return fmt.Errorf("start the architect %s for its notice of %s: %w", architect, row.Issue, err)
	}
	return fmt.Errorf("%w: %s holds no role for %s: %w", errNoticeWaits, architect, row.Issue, published)
}

func (r *outbox) noticeUnread(ctx context.Context, row record.OutboxRow, payload record.Notice, tree treeSnapshot, architect claim.Token, outcome string) error {
	r.log.Info("outbox notice finished with no session told: the decisions it names stay owed",
		"row", row.ID, "kind", payload.Kind, "issue", row.Issue, "architect", architect, "outcome", outcome)
	if payload.CatchUp != nil && payload.CatchUp.Kept != nil {
		_, key := payload.Published(row.ID)
		return r.writeSettlement(ctx, tree.root.Key, row.ID, func(ctx context.Context, tx pgx.Tx) error {
			first, err := r.records.MarkProcessed(ctx, tx, record.KeptUnreadSource, key)
			if err != nil {
				return err
			}
			if _, err := r.records.ReleaseKeptClaims(ctx, tx, row.ID); err != nil || !first {
				return err
			}
			forgotten, err := r.forgottenFor(ctx, tx, row.Issue, key, *payload.CatchUp)
			if err != nil || len(forgotten.Decisions) == 0 && forgotten.Approved == 0 {
				return err
			}
			return r.returnUnread(ctx, tx, row.Issue, payload, forgotten, false)
		})
	}
	return nil
}

func wakesRoot(root record.Issue, held supervise.ClaimView) bool {
	return held.State == supervise.StateQueued && held.Session != "" && !held.StopHolds() && record.InWorkflow(root) && !root.Lingers()
}

func (r *outbox) wakeRootForNotice(ctx context.Context, tree treeSnapshot, architect claim.Token) error {
	root := tree.root
	own, err := claim.NewToken(tree.project, root.Key, claim.RoleArchitect)
	if err != nil || own != architect || r.pool == nil || r.records == nil {
		return nil
	}
	held := r.supervisedClaim(architect)
	if !wakesRoot(root, held) {
		return nil
	}
	return store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		run, err := r.records.RoleRun(ctx, tx, architect, root, claim.RoleArchitect)
		if err != nil {
			return err
		}
		run.Claim = nil
		if _, coming := workflow.ArchitectStartPending(root, 0, run); coming {
			return nil
		}
		start, err := record.NewOutboxRow(root.Key, workflow.SessionWakeRow(root, pods.WakeRoleMessage, string(architect)), r.now())
		if err != nil {
			return err
		}
		if err := r.records.Enqueue(ctx, tx, start); err != nil {
			return err
		}
		pg.OnCommit(ctx, func() {
			r.log.Info("outbox notice starts the root architect whose session ended", "issue", root.Key, "architect", architect)
		})
		return nil
	})
}

func reholdMark(key string, resends int) string {
	return fmt.Sprintf("%s#%d", key, resends)
}

const reholdMarks = "envoy-exception"

func (r *outbox) noticePublished(row record.OutboxRow, payload record.Notice, read *closeWaitRead, architect claim.Token) {
	fields := []any{"row", row.ID, "kind", payload.Kind, "issue", row.Issue, "architect", architect}
	if payload.CatchUp != nil {
		fields = append(fields, "generation", payload.CatchUp.Generation, "launch", payload.CatchUp.Launch, "issues", len(payload.CatchUp.Issues))
	}
	if read != nil {
		fields = append(fields, read.fields()...)
	}
	r.log.Info("outbox notice published", fields...)
}

func (r *outbox) reholdNotice(ctx context.Context, reported reportedNotice, reason, recipient string) error {
	source, _, _, ok := record.ParseOutboxKey(reported.key)
	if !ok {
		return fmt.Errorf("re-hold the notice for %s: the key %q of the attempt it copies names no outbox row", reported.issue, reported.key)
	}
	key := record.OutboxKey(source)
	issue, notice := reported.issue, reported.notice
	topic := notify.RoleTopicPrefix + string(reported.architect)
	if notice.Resends < 0 {
		r.log.Warn("outbox notice not re-held: it names a negative count of copies sent",
			"issue", issue, "kind", notice.Kind, "topic", topic, "key", key, "reason", reason, "resends", notice.Resends)
		return nil
	}
	held, err := r.heldClaim(ctx, nil, reported.architect)
	if err != nil {
		return err
	}
	if held.ProjectReleased() || !holdsRole(held) || supervise.RunsNothingState(held.State) {
		root, lingers, err := r.issueTree(ctx, issue)
		if err != nil {
			return err
		}
		stopped := stoppedWithTree(lingers, held)
		if lingers && !stopped && held.ProjectReleased() {
			_, starts, err := r.bootStartComing(ctx, held)
			if err != nil {
				return err
			}
			stopped = !starts
		}
		if stopped {
			if err := r.parkDecision(ctx, issue, root, notice, key, source); err != nil {
				return err
			}
			r.log.Info("outbox notice not re-held: its architect stopped with its finished tree",
				"issue", issue, "kind", notice.Kind, "topic", topic, "key", key, "reason", reason, "state", held.State, "stopping", held.Stopping)
			return nil
		}
	}
	if notice.Resends >= len(noticeReholdDelays) {
		r.log.Warn("outbox notice not re-held again: it was queued again the most times a notice is",
			"issue", issue, "kind", notice.Kind, "topic", topic, "key", key, "reason", reason, "resends", notice.Resends)
		return r.endNotice(ctx, reported, fmt.Sprintf("not delivered: the listener could not forward it (%s), and it was sent again the most times a notice is", reason))
	}
	return r.queueNoticeCopy(ctx, reported, reason, recipient, held.Claim, noticeReholdDelays[notice.Resends])
}

// queueNoticeCopy queues the copy of reported that the listener could not forward, due delay from
// now, or at once where copyDueAtOnce says the holder of the role is ready for it. The copy counts
// one more copy sent, names the row it copies and goes out under that row's key. Each count of
// copies of a row is queued once: its mark (reholdMark) is spent in the commit that queues it, and
// a second report of the same count queues nothing. The bytes the listener reports predate any
// mark the row took since, so a copy of a task end reads whether the close of its end was freed
// (taskEndCloseFreed) and carries that, or it would hold the close once more. That read takes the
// lock of the end's close first, and the commit runs at read committed, so a free of that close in
// flight either commits before the read, which then sees its mark, or waits for this commit and
// frees the copy with the other rows of the end (lockTaskEndClose). A commit that queues the copy
// records that a copy holds the notice (taskEndOutcome).
//
// A spent mark of a task end is no such proof. It says a copy was queued once, not that one holds
// the end now: that copy may have settled since on an answer a later report ends. So a second
// report of the same count finds the end held only where a row of it is queued (endRowQueued), and
// queues the copy again where none is.
func (r *outbox) queueNoticeCopy(ctx context.Context, reported reportedNotice, reason, recipient string, held supervise.Claim, delay time.Duration) error {
	source, createdAt, refusals, ok := record.ParseOutboxKey(reported.key)
	if !ok {
		return fmt.Errorf("queue the copy of the notice for %s: the key %q of the attempt it copies names no outbox row", reported.issue, reported.key)
	}
	key := record.OutboxKey(source)
	issue, notice := reported.issue, reported.notice
	mark := reholdMark(key, notice.Resends)
	topic := notify.RoleTopicPrefix + string(reported.architect)
	due := r.now().Add(delay)
	if copyDueAtOnce(held, notice.Resends, recipient) {
		due = r.now()
	}
	notice.Resends++
	notice.ResendOf = source
	superseded, copied, unread := false, false, false
	markPublish := func(ctx context.Context, tx pgx.Tx) (bool, error) {
		if notice.CatchUp != nil {
			recorded, err := r.records.Issue(ctx, tx, issue)
			if err != nil {
				return false, err
			}
			if superseded = catchUpSuperseded(*notice.CatchUp, held, recorded); superseded {
				return false, nil
			}
			if notice.CatchUp.Kept != nil {
				if unread, err = r.records.Processed(ctx, tx, record.KeptUnreadSource, key); err != nil || unread {
					return false, err
				}
			}
		}
		fresh, err := r.records.MarkProcessed(ctx, tx, reholdMarks, mark)
		if err != nil {
			return false, err
		}
		if !fresh {
			if !isTaskEnd(notice) {
				copied = true
				return false, nil
			}
			queued, err := endRowQueued(ctx, tx, source, reported)
			if err != nil || queued {
				copied = queued
				return false, err
			}
			pg.OnCommit(ctx, func() {
				r.log.Warn(taskEndRequeuedLine, "issue", issue, "task", notice.TaskFinished.Task, "topic", topic, "key", key,
					"reason", reason, "resends", notice.Resends)
			})
			return true, nil
		}
		pg.OnCommit(ctx, func() {
			r.log.Info("outbox notice re-held: the listener could not forward it to its architect's session",
				"issue", issue, "kind", notice.Kind, "topic", topic, "key", key, "reason", reason)
		})
		return true, nil
	}
	queue := func(ctx context.Context, tx pgx.Tx) error {
		if notice.GoalCheck != nil {
			pending, err := r.records.GoalCheckNoticePending(ctx, tx, issue, notice.GoalCheck.Opening, reported.claims)
			if err != nil || pending {
				if pending {
					pg.OnCommit(ctx, func() {
						r.log.Info("outbox goal-check notice not re-held: another notice of its opening already waits",
							"issue", issue, "key", key, "opening", notice.GoalCheck.Opening)
					})
				}
				return err
			}
		}
		if isTaskEnd(notice) && !notice.TaskFinished.CloseFreed {
			freed, err := r.taskEndCloseFreed(ctx, tx, notice)
			if err != nil {
				return err
			}
			if freed {
				end := *notice.TaskFinished
				end.CloseFreed = true
				notice.TaskFinished = &end
			}
		}
		row, err := record.NewOutboxRow(issue, notice, due)
		if err != nil {
			return fmt.Errorf("the copy is a notice the outbox refuses: %w", err)
		}
		row.CreatedAt, row.Refusals = createdAt, refusals
		id, err := r.records.EnqueueID(ctx, tx, row)
		if err != nil {
			return err
		}
		if createdAt.IsZero() {
			if _, err := r.records.MarkProcessed(ctx, tx, record.LegacyNoticeCopySource, strconv.FormatInt(id, 10)); err != nil {
				return err
			}
		}
		copied = true
		if notice.CatchUp != nil && notice.CatchUp.Kept != nil {
			return r.records.MoveKeptClaims(ctx, tx, reported.claims, id)
		}
		return nil
	}
	requeue := func(ctx context.Context, tx pgx.Tx) error {
		if goOn, err := markPublish(ctx, tx); err != nil || !goOn {
			return err
		}
		return queue(ctx, tx)
	}
	// A kept catch-up writes what it claims, so its copy takes the kept transaction's locks
	// (store.TransactKept). A kept catch-up is no task end, so it reads no close of an end. Every other
	// copy commits at read committed, the isolation the lock of an end's close needs (lockTaskEndClose).
	var err error
	if notice.CatchUp != nil && notice.CatchUp.Kept != nil {
		err = store.TransactKept(ctx, r.pool, "copy a catch-up with what it claims", requeue)
	} else {
		err = store.TransactWith(pg.InClass(ctx, pg.ClassFacts), r.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, requeue)
	}
	if err != nil {
		return err
	}
	if unread {
		r.log.Info("outbox catch-up not re-held: it ended unread, and the decisions it named are owed again by themselves",
			"issue", issue, "key", key, "generation", notice.CatchUp.Generation, "launch", notice.CatchUp.Launch, "reason", reason)
	}
	if copied {
		taskEndOutcomeOf(ctx).settle("a copy of it is queued")
	}
	if superseded {
		if notice.CatchUp.Kept != nil {
			if err := r.handOverUntold(ctx, issue, reported.claims, key); err != nil {
				return err
			}
		}
		r.log.Info("outbox catch-up not re-held: a newer catch-up supersedes it; what it named is handed over",
			"issue", issue, "key", key, "generation", notice.CatchUp.Generation, "launch", notice.CatchUp.Launch, "reason", reason)
	}
	return nil
}

func (r *outbox) endNotice(ctx context.Context, reported reportedNotice, outcome string) error {
	source, _, _, ok := record.ParseOutboxKey(reported.key)
	if !ok {
		return fmt.Errorf("end the notice for %s: the key %q of the attempt that ended names no outbox row (%s)", reported.issue, reported.key, outcome)
	}
	key, notice := record.OutboxKey(source), reported.notice
	if notice.CatchUp != nil && notice.CatchUp.Kept != nil {
		return r.handOverUntold(ctx, reported.issue, reported.claims, key)
	}
	return nil
}

func (r *outbox) issueTree(ctx context.Context, issue string) (root string, lingers bool, err error) {
	err = store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		recorded, err := r.records.Issue(ctx, tx, issue)
		if err != nil || recorded == nil {
			return err
		}
		root = recorded.Tree
		lingers, err = record.TreeLingers(ctx, r.records, tx, recorded.Tree)
		return err
	})
	if err != nil {
		return "", false, fmt.Errorf("read the tree of %s: %w", issue, err)
	}
	return root, lingers, nil
}

func catchUpSuperseded(catchUp record.CatchUp, held supervise.Claim, issue *record.Issue) bool {
	if supervise.SaidReady(held.State) && held.Generation > catchUp.Launch {
		return true
	}
	return issue != nil && issue.Generation > catchUp.Generation
}

func copyDueAtOnce(held supervise.Claim, resends int, recipient string) bool {
	if !supervise.SaidReady(held.State) {
		return false
	}
	return resends == 0 || recipient != "" && !held.HoldsSession(recipient)
}

type reportedNotice struct {
	issue     string
	notice    record.Notice
	key       string
	architect claim.Token
	claims    int64
	// attempt is the row whose own attempt reports the notice, 0 for a stored notice. That row
	// settles on what this report queues, so it holds nothing of a task end (endRowQueued).
	attempt int64
	// inFlightHolds says that a row an attempt holds under its lease holds a task end: the report
	// repeats the answer that attempt got, so it keeps its row on it. A stored notice does not.
	inFlightHolds bool
}

func (r *outbox) exceptionNotice(ctx context.Context, exception listenerwire.RoleLaneException) (reportedNotice, bool, error) {
	row, createdAt, _, ok := record.ParseOutboxKey(exception.DedupeKey)
	if !ok {
		return reportedNotice{}, false, nil
	}
	lane, isRole := strings.CutPrefix(exception.OriginalTopic, notify.RoleTopicPrefix)
	if !isRole {
		return reportedNotice{}, false, nil
	}
	project, token, legacy := subjectforms.CanonicalRole(lane)
	architect := claim.Token(token)
	_, agent, _ := architect.Cut()
	ours, _ := architect.Project()
	if (!legacy && project != r.dispatchProject) || ours != r.project || agent != claim.Agent(claim.RoleArchitect) {
		return reportedNotice{}, false, nil
	}
	kind, issue, found := parseNoticeSummary(exception.PayloadSummary)
	if !found || !claim.IsIssueKey(issue) || !strings.HasPrefix(issue, r.dispatchProject+"-") {
		return reportedNotice{}, false, nil
	}
	if kind == record.ClosedCheckFailedNotice {
		return r.closedChildException(ctx, exception, reportedNotice{issue: issue, key: exception.DedupeKey, architect: architect}, row, createdAt)
	}
	payload, err := record.DecodeOutboxPayload(record.OutboxRow{
		ID: row, Kind: record.OutboxKindNotice, Issue: issue, Payload: []byte(exception.Payload),
	})
	notice, isNotice := payload.(record.Notice)
	if err != nil || !isNotice || kind != notice.Kind || notice.Resends < 0 {
		return reportedNotice{}, false, nil
	}
	if !createdAt.IsZero() {
		kept, err := store.PublishedNoticeKeyKept(ctx, r.pool, exception.DedupeKey)
		if err != nil || !kept {
			return reportedNotice{}, false, err
		}
	}
	return reportedNotice{issue: issue, notice: notice, key: exception.DedupeKey, architect: architect}, true, nil
}

// closedChildException reads the stored notice of a closed-child check notice's publish. The publish
// carried the plain notice alone, so the stored notice is about the daemon's own only while its key,
// which names its time, is kept with the notice offered under it (keepClosedChildNotice), for the
// issue its summary names, and only where the notice it carries is that notice but for its count of
// copies, which the marks hold (closedChildCopiesMarked). Nothing is read from Dispatch or from the
// child's ancestry as it stands now.
func (r *outbox) closedChildException(ctx context.Context, exception listenerwire.RoleLaneException, reported reportedNotice, row int64, createdAt time.Time) (reportedNotice, bool, error) {
	if createdAt.IsZero() {
		return reportedNotice{}, false, nil
	}
	offered, kept, err := store.KeptPublishedNotice(ctx, r.pool, exception.DedupeKey)
	if err != nil || !kept || offered == nil {
		return reportedNotice{}, false, err
	}
	var stored publishedClosedChildNotice
	if err := json.Unmarshal(offered, &stored); err != nil {
		return reportedNotice{}, false, fmt.Errorf("read the closed-child check notice kept with %s: %w", exception.DedupeKey, err)
	}
	payload, err := record.DecodeOutboxPayload(record.OutboxRow{ID: row, Kind: record.OutboxKindNotice, Issue: stored.Issue, Payload: stored.Notice})
	closed, isClosed := payload.(record.ClosedChildCheckNotice)
	if err != nil || !isClosed {
		return reportedNotice{}, false, fmt.Errorf("read the closed-child check notice kept with %s: %+v is not one (%v)", exception.DedupeKey, payload, err)
	}
	sent, err := record.DecodePublishedNotice([]byte(exception.Payload))
	if err != nil || stored.Issue != reported.issue || sent.Resends < 0 {
		return reportedNotice{}, false, nil
	}
	claimed := sent.Resends
	sent.Resends = 0
	if same, err := sameNotice(sent, closed.Notice); err != nil || !same {
		return reportedNotice{}, false, err
	}
	if marked, err := r.closedChildCopiesMarked(ctx, row, claimed); err != nil || !marked {
		return reportedNotice{}, false, err
	}
	reported.notice = closed.Notice
	reported.notice.Resends = claimed
	return reported, true, nil
}

// closedChildCopiesMarked reports whether the daemon queued the copy of the closed-child check notice
// of row that a stored notice counts itself as. Only an earlier release queued such copies. It wrote
// each one's mark, reholdMark of the count it copies from, in the transaction that queued it, and
// never deleted the mark, so the copy counted n is one of the daemon's where the mark of n-1 is there.
func (r *outbox) closedChildCopiesMarked(ctx context.Context, row int64, claimed int) (bool, error) {
	if claimed == 0 {
		return true, nil
	}
	previous := reholdMark(record.OutboxKey(row), claimed-1)
	return store.ReadOnly(ctx, r.pool, "read the copies of a closed-child check notice", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		return r.records.Processed(ctx, tx, reholdMarks, previous)
	})
}

// sameNotice reports whether two notices encode alike.
func sameNotice(a, b record.Notice) (bool, error) {
	left, err := json.Marshal(a)
	if err != nil {
		return false, fmt.Errorf("encode a published notice: %w", err)
	}
	right, err := json.Marshal(b)
	if err != nil {
		return false, fmt.Errorf("encode a kept notice: %w", err)
	}
	return bytes.Equal(left, right), nil
}

func (r *outbox) beginNoticeAttempt(row record.OutboxRow) {
	if row.Kind != record.OutboxKindNotice {
		return
	}
	r.readiedMu.Lock()
	defer r.readiedMu.Unlock()
	if r.readied == nil {
		r.readied = map[int64][]claim.Token{}
	}
	r.readied[row.ID] = nil
}

func (r *outbox) noteReadied(architects []claim.Token) {
	r.readiedMu.Lock()
	defer r.readiedMu.Unlock()
	for id := range r.readied {
		r.readied[id] = append(r.readied[id], architects...)
	}
}

func (r *outbox) endNoticeAttempt(id int64) []claim.Token {
	r.readiedMu.Lock()
	defer r.readiedMu.Unlock()
	architects := r.readied[id]
	delete(r.readied, id)
	return architects
}

func (r *outbox) releaseWaiting(ctx context.Context, architects ...claim.Token) error {
	r.noteReadied(architects)
	return r.releaseNotices(ctx, 0, architects)
}

func (r *outbox) releaseNotices(ctx context.Context, attempted int64, architects []claim.Token) error {
	now := r.now()
	released := []record.OutboxRow{}
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		waiting, err := r.records.WaitingNotices(ctx, tx, r.dispatchProject, now)
		if err != nil {
			return err
		}
		routes := map[string]noticeRoute{}
		for _, row := range waiting {
			payload, err := record.DecodeOutboxPayload(row)
			if err != nil {
				return fmt.Errorf("decode waiting notice row %d: %w", row.ID, err)
			}
			notice, ok := payload.(record.Notice)
			if !ok || notice.PacedAt.After(now) {
				continue
			}
			if attempted != 0 && row.ID != attempted && notice.Resends > 0 {
				continue
			}
			issue, route, err := r.readNoticeRoute(ctx, tx, row.Issue, routes)
			if errors.Is(err, errNoticeUnroutable) {
				continue
			}
			if err != nil {
				return err
			}
			if owner, err := noticeArchitect(route.project, route.issues, issue, notice, r.ownerRuns(route.coming)); err == nil && slices.Contains(architects, owner) {
				released = append(released, row)
			}
		}
		return nil
	}); err != nil {
		return fmt.Errorf("read the notices waiting for %v: %w", architects, err)
	}
	if len(released) == 0 {
		return nil
	}
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		for _, row := range released {
			if _, err := r.records.ExpediteOutbox(ctx, tx, row, now); err != nil {
				return err
			}
		}
		pg.OnCommit(ctx, func() {
			ids := make([]int64, len(released))
			for i, row := range released {
				ids[i] = row.ID
			}
			r.log.Info("outbox notices released: their architect is ready", "architects", architects, "rows", ids)
		})
		return nil
	}); err != nil {
		return fmt.Errorf("release the notices waiting for %v: %w", architects, err)
	}
	return nil
}
