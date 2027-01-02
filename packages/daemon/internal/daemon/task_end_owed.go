package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store/storetext"
	"github.com/cybermonklabs/legion/packages/daemon/internal/wait"
)

// A task end is owed to the architect role, not to the attempt that offers it and not to the
// session that happens to hold the role. The delivery of a notice has many ways to give a notice
// up: an architect that will not hold its role again, a holder that refuses the delivery mode, a
// grant that denies the forward, a listener that refuses the message, a kept copy that expired.
// Each of those ends a notice with nothing kept but the spec decisions parkDecision keeps, and a
// task end is no spec decision. So the outbox does not trust a branch to keep a task end. It settles
// a task end only on proof that the end is held somewhere now (taskEndOutcome), and keeps it owed
// on every other outcome, whatever the branch that gave it up and whether that branch exists yet.

// taskEndOutcome is what one attempt to deliver a task end proves about it. The code that reaches
// a proof records it; everything else records nothing, and nothing is read as no proof.
type taskEndOutcome struct {
	// settled says that the attempt proved the end held now: a session took it, or the role's
	// store keeps it for the next holder.
	settled bool
	// keySpent says that the listener ended the attempt's key for good, so a retry under that key
	// meets the same end and the next attempt must go out under a key of its own.
	keySpent bool
	// sleep is what the attempt met that says no holder of the role comes soon (taskEndSleeps), so
	// the end is tried again only after taskEndSleepRetry.
	sleep *taskEndSleep
}

// taskEndSleep is an outcome of a task end's attempt that says no holder of the role comes soon:
// its cause, the architect the attempt found where it found one, and the level keepTaskEnd says it
// at (taskEndSleepsLine).
type taskEndSleep struct {
	cause     string
	architect claim.Token
	level     slog.Level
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

func (o *taskEndOutcome) settle() {
	if o != nil {
		o.settled = true
	}
}

func (o *taskEndOutcome) spendKey() {
	if o != nil {
		o.keySpent = true
	}
}

// taskEndSleepRetry is how long a task end that no holder of the role comes for soon waits between
// its attempts (taskEndSleeps). The end stays owed all the while, and the architect that becomes
// ready for it makes it due at once (releaseNotices).
const taskEndSleepRetry = time.Hour

// taskEndSleepsLine is the line keepTaskEnd logs when it puts a task end to sleep, once a stretch.
const taskEndSleepsLine = "outbox task end stays owed: no holder comes soon"

// taskEndSleeps is called by the branches of a notice's delivery whose outcome says that no holder
// of the role comes soon: an architect that will not hold its role again, one that stopped with its
// finished tree, and a notice with no architect to route to. It says whether the branch logs its
// own line. A notice that is no task end ends there and logs it. A task end stays owed, so its
// branch logs nothing: taskEndSleeps records sleep in the attempt's outcome, and keepTaskEnd puts
// the end to sleep and says so.
func taskEndSleeps(ctx context.Context, notice record.Notice, sleep taskEndSleep) bool {
	outcome := taskEndOutcomeOf(ctx)
	if outcome == nil || !isTaskEnd(notice) {
		return true
	}
	outcome.sleep = &sleep
	return false
}

// sleepTaskEnd puts the task end row to sleep for taskEndSleepRetry. It logs taskEndSleepsLine at
// the first attempt of the stretch alone: the attempts after it find the sleep for the same cause in
// the row's last error (taskEndSleepsText).
func (r *outbox) sleepTaskEnd(ctx context.Context, row record.OutboxRow, notice record.Notice, sleep taskEndSleep) error {
	next := r.nowFor(row.Kind).UTC().Add(taskEndSleepRetry)
	text := taskEndSleepsText(row, notice, sleep.cause)
	if row.LastError != storetext.FarSideError(text) {
		told := []any{"row", row.ID, "issue", row.Issue, "task", notice.TaskFinished.Task, "ended", notice.TaskFinished.Ended}
		if sleep.architect != "" {
			told = append(told, "architect", sleep.architect)
		}
		r.log.Log(ctx, sleep.level, taskEndSleepsLine, append(told, "cause", sleep.cause, "next_attempt", next)...)
	}
	return wait.Routine(wait.Until(next, text))
}

// taskEndSleepsText is the wait of a task end that sleeps for cause. The row keeps it as its last
// error, which is how an operator finds the ends that sleep.
func taskEndSleepsText(row record.OutboxRow, notice record.Notice, cause string) string {
	return fmt.Sprintf("the end of task %s of %s stays owed to the role: no holder comes soon, so it is tried again every %s (%s)",
		notice.TaskFinished.Task, row.Issue, taskEndSleepRetry, cause)
}

// isTaskEnd says whether a notice is a task end, which is owed to the role until it is held.
func isTaskEnd(notice record.Notice) bool {
	return notice.Kind == record.TaskFinishedNotice && notice.TaskFinished != nil
}

// taskEndSentTo is the architect that an earlier attempt of the task end row sent its saved
// publication to, where the row holds one that names its topic. That attempt's answer may not have
// come back, so the architect's session may hold the end. The listener knows a message again only
// by its key and the session it gave it to (bus.MsgIDKey), so the same key sent to another
// architect would reach that architect's session as a second notice of the end. So the end goes
// again to the architect it was sent to, under its key, until an answer settles it, drops the saved
// publication (a refusal, such as no holder, or a key the listener ended) or finishes the row. Only
// then does the next attempt compose it for the architect of its plan now.
func taskEndSentTo(row record.OutboxRow, notice record.Notice) (claim.Token, bool) {
	if !isTaskEnd(notice) || row.FirstPublish == nil {
		return "", false
	}
	role, ok := strings.CutPrefix(row.FirstPublish.Topic, notify.RoleTopicPrefix)
	return claim.Token(role), ok && role != ""
}

// resendTaskEnd sends the saved publication of the task end row again to architect, the architect
// it was sent to (taskEndSentTo), and reads the answer as any attempt's. It skips the routing of a
// first send: a send already made is settled only by an answer about it. It keeps the order of a
// first send, behind the earlier notices that go to the same architect (earlierNoticeFor), and its
// check that the role's claim holds the session it records (heldBack). Where the claim does not,
// the row waits and tries the same architect again: that refusal is the outbox's own and says
// nothing of the earlier send, so the end goes to no other architect on it. A role that no session
// holds, as the listener answers, drops the saved publication, so the next attempt goes to the
// architect of the plan now, and it wakes no architect for the send.
func (r *outbox) resendTaskEnd(ctx context.Context, row record.OutboxRow, payload record.Notice, tree treeSnapshot, architect claim.Token) error {
	if err := r.waitForEarlierNotice(row, tree, architect, r.ownerRuns(tree.coming)); err != nil {
		return err
	}
	first := *row.FirstPublish
	if err := r.heldBack(ctx, first.Topic, first.DedupeKey); err != nil {
		return wait.Routine(fmt.Errorf("%w: the end of task %s of %s waits to go again to %s, whose claim the outbox does not "+
			"publish to now; its earlier send is unanswered, so it goes to no other architect: %v", errNoticeWaits,
			payload.TaskFinished.Task, row.Issue, architect, err))
	}
	taken, published := r.sendPublication(ctx, row, first.Topic, first, json.RawMessage(first.Payload), false, nil)
	if errors.Is(published, notify.ErrNoHolder) {
		if !errors.Is(published, notify.ErrPublishRefused) {
			if err := r.countAttempt(ctx, row); err != nil {
				return fmt.Errorf("%w; dropping the saved publication of outbox row %d did not confirm its commit: %w", published, row.ID, err)
			}
		}
		return wait.Routine(fmt.Errorf("%w: the end of task %s of %s went again to %s, whose role no session holds now, "+
			"so its next attempt goes to the architect of its plan now: %w", errNoticeWaits, payload.TaskFinished.Task, row.Issue, architect, published))
	}
	return r.noticeAnswered(ctx, row, payload, tree, architect, taken, published)
}

const (
	taskEndKeptLine  = "outbox task end kept: the attempt did not deliver it, so it stays queued for the role"
	taskEndFreedLine = "outbox task end not delivered: it stays queued for the role, its end is posted on its issue, " +
		"and the close it held goes on"
)

// keepTaskEnd settles the attempt of a task end. An attempt that proved the end held settles, and
// an error the outbox retries is retried. Any other outcome keeps the end: a nil the attempt
// returned without a proof, a finish it asked for and a refusal the outbox reads as permanent. The
// first such attempt frees the close the end holds, since no holder is taking the end now, and
// says so on the issue. An attempt whose key the listener ended spends that key, so the next goes
// out under a key of its own. The row is then retried as a wait, whose cause is text alone, so
// nothing downstream reads it as the finish or the refusal it replaces. An attempt that met an
// outcome saying no holder of the role comes soon (taskEndSleeps) sleeps instead (sleepTaskEnd).
func (r *outbox) keepTaskEnd(ctx context.Context, row record.OutboxRow, notice record.Notice, outcome *taskEndOutcome, err error) error {
	var finished *finishedWith
	switch {
	case err == nil && outcome.settled:
		return nil
	case err != nil && !errors.As(err, &finished) && !permanentRefusal(row, err):
		return err
	}
	cause := "the attempt ended with no session taking it"
	switch {
	case err != nil:
		cause = storetext.FarSideError(err.Error())
	case outcome.sleep != nil:
		cause = outcome.sleep.cause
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
	if err == nil && outcome.sleep != nil {
		return r.sleepTaskEnd(ctx, row, notice, *outcome.sleep)
	}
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
// record/store.go), once. The commit that frees it marks the row's close freed and queues, on the
// end's own issue, the comment post. A close already freed frees nothing and posts nothing, and
// where the comment or the free cannot be written the close stays held and a later attempt tries
// again. line is logged as an error when the close is freed.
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
	freed := false
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if freed, err = r.records.FreeTaskFinishedClose(ctx, tx, row.ID, row.LeaseToken); err != nil || !freed {
			return err
		}
		return r.records.Enqueue(ctx, tx, posted)
	}); err != nil {
		r.log.Error("outbox task-finished notice keeps its close held: the end of its hold is not recorded",
			append(told, "free_error", err)...)
		return
	}
	if freed {
		r.log.Error(line, told...)
	}
}
