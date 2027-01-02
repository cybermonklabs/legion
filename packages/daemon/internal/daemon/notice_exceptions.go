package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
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

// listenerSessionTTL is how long a session's last registration keeps it live to the listener.
const listenerSessionTTL = sessiontiming.LiveWindow

// A task-finished notice holds its architect's session end, its issue's suspension and its linger
// close while its row is in the outbox and does not carry the mark that frees them
// (taskFinishedHoldsClose in record/store.go). The hold is finite and the notice is not. An attempt
// that gives the end up frees the close at once (keepTaskEnd). An attempt that fails and is retried
// has no end of its own: a listener that calls the architect's holder unresponsive keeps that
// holder's claim, so supervision goes on recording the architect as running, a listener that cannot
// be reached answers nothing at all, and teardown would wait for either to come back or for a
// person. taskFinishedUndeliveredAge bounds that hold, whatever the failure, at three session live
// windows of asking: one window is the time a session has to register again before the listener
// stops reading it as live. The asking is counted from the row's first attempt
// (outbox.first_attempt_at, which the claim that starts it writes), never from when the row was
// queued: a pause of the project, a daemon that was down, a backlog of due rows and a stalled
// runner all leave a queued row unasked, and none of that time is time delivery failed. One row
// reads otherwise: a row queued and attempted before that column existed carries no first attempt,
// and the claim leaves it that way rather than stamping a time later than the attempt it really
// made, so its bound counts from its created_at, the earliest that attempt could have been. The
// bound frees the hold, not the notice: the row stays queued and is offered again on its backoff.
const taskFinishedUndeliveredAge = 3 * listenerSessionTTL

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
	if !ok || !isTaskEnd(notice) {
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
	tree treeSnapshot, architect claim.Token, taken notify.Published, published error,
) error {
	if outcome, over := unreadEnd(taken, published); over {
		if published == nil {
			taskEndOutcomeOf(ctx).settle()
		} else {
			taskEndOutcomeOf(ctx).spendKey()
		}
		return r.noticeUnread(ctx, row, payload, tree, architect, outcome)
	}
	_, key := payload.Published(row.ID)
	var refused notify.ErrRefusedByHolder
	var denied notify.ErrPublishDenied
	switch {
	case published == nil:
		taskEndOutcomeOf(ctx).settle()
		r.noticePublished(row, payload, tree.phaseRead, architect)
		if !payload.PacedAt.IsZero() {
			r.wakeRan(row, payload)
		}
		if payload.NamesKept() {
			return r.toldKept(ctx, tree.root.Key, key)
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
		if payload.WorkerWarningFor(architect) && record.InWorkflow(tree.issues[row.Issue]) && !tree.root.Lingers() {
			return wait.Routine(fmt.Errorf("%w: the worker warning for %s waits for %s: %w", errNoticeWaits, row.Issue, architect, published))
		}
		coming, err := r.architectComing(ctx, tree, architect, state)
		if err != nil {
			return err
		}
		if coming {
			return wait.Routine(fmt.Errorf("%w: the architect %s of %s is coming, a start that brings it work queued or its claim made since, so the notice waits: %w",
				errNoticeWaits, architect, row.Issue, published))
		}
		if payload.Kind == record.ProductionVerificationEndedNotice && record.InWorkflow(tree.root) && !tree.root.Lingers() {
			return wait.Routine(fmt.Errorf("%w: the verification notice for %s waits for its architect %s: %w",
				errNoticeWaits, row.Issue, architect, published))
		}
		if err := r.parkDecision(ctx, row.Issue, tree.root.Key, payload, key, row.ID); err != nil {
			return err
		}
		if taskEndSleeps(ctx, payload, taskEndSleep{cause: "its architect will not hold its role again: " + ended, architect: architect, level: slog.LevelInfo}) {
			r.log.Info("outbox notice finished undelivered: its architect will not hold its role again",
				"row", row.ID, "kind", payload.Kind, "issue", row.Issue, "architect", architect, "because", ended)
		}
		return nil
	}
	var delivery string
	if r.pool != nil && r.records != nil {
		if delivery, err = r.noticeDelivery(ctx, row, architect, published); err != nil {
			return fmt.Errorf("read the delivery of the notice for %s to start its architect %s: %w", row.Issue, architect, err)
		}
	}
	if err := r.wakeRootForNotice(ctx, tree, architect, delivery); err != nil {
		return fmt.Errorf("start the architect %s for its notice of %s: %w", architect, row.Issue, err)
	}
	return fmt.Errorf("%w: %s holds no role for %s: %w", errNoticeWaits, architect, row.Issue, published)
}

func (r *outbox) noticeDelivery(ctx context.Context, row record.OutboxRow, architect claim.Token, published error) (string, error) {
	stated := notify.StatedEventID(published)
	if stated == "" {
		return "", nil
	}
	topic := notify.RoleTopicPrefix + string(architect)
	var key string
	if first := row.FirstPublish; first != nil {
		key = first.DedupeKey
		if first.Topic != "" {
			topic = first.Topic
		}
		if target := first.TaskNoticeTarget; target.Session != "" {
			topic = notify.RoleTopicPrefix + target.Role
		}
	} else {
		composed, err := r.sendKey(ctx, row)
		if err != nil {
			return "", err
		}
		key = composed
	}
	session := publisherSession(r.notices)
	if own := listenerwire.DaemonNoticeEventID(session, topic, key); own != stated {
		r.log.Warn("outbox notice names no delivery for its architect's start: the listener states an id that is not the one the daemon gives this attempt",
			"row", row.ID, "issue", row.Issue, "architect", architect, "session", session, "topic", topic, "key", key, "stated", stated, "own", own)
		return "", nil
	}
	return stated, nil
}

func publisherSession(roles notify.Roles) string {
	if keeper, ok := roles.(epochKeeper); ok {
		roles = keeper.Roles
	}
	if named, ok := roles.(interface{ NoticeOrigin() string }); ok {
		return named.NoticeOrigin()
	}
	return ""
}

func (r *outbox) noticeUnread(ctx context.Context, row record.OutboxRow, payload record.Notice, tree treeSnapshot, architect claim.Token, outcome string) error {
	r.log.Info("outbox notice finished with no session told: the decisions it names stay owed",
		"row", row.ID, "kind", payload.Kind, "issue", row.Issue, "architect", architect, "outcome", outcome)
	if payload.NamesKept() {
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

func joinsRootStart(root record.Issue, held supervise.ClaimView, carried []string) bool {
	return held.State != supervise.StateQueued && held.LastStartRow != 0 && len(carried) > 0 && held.Session != "" &&
		!held.StopHolds() && !held.ProjectReleased() && record.InWorkflow(root) && !root.Lingers()
}

func (r *outbox) wakeRootForNotice(ctx context.Context, tree treeSnapshot, architect claim.Token, deliveries ...string) error {
	root := tree.root
	own, err := claim.NewToken(tree.project, root.Key, claim.RoleArchitect)
	if err != nil || own != architect || r.pool == nil || r.records == nil {
		return nil
	}
	held := r.supervisedClaim(architect)
	carried := record.StartDeliveries(deliveries...).IDs()
	taken := joinsRootStart(root, held, carried)
	if !taken && !wakesRoot(root, held) {
		return nil
	}
	return store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		run, err := r.records.RoleRun(ctx, tx, architect, root, claim.RoleArchitect)
		if err != nil {
			return err
		}
		run.Claim = nil
		if taken {
			run.Queued = slices.DeleteFunc(run.Queued, func(start record.QueuedSupervise) bool {
				return start.ID != held.LastStartRow
			})
			return r.joinRootStart(ctx, tx, root, architect, run, carried)
		}
		if _, coming := workflow.ArchitectStartPending(root, 0, run); coming {
			if len(carried) == 0 {
				return nil
			}
			return r.joinRootStart(ctx, tx, root, architect, run, carried)
		}
		start, err := record.NewOutboxRow(root.Key, workflow.SessionWakeRow(root, pods.WakeRoleMessage, string(architect), carried...), r.now())
		if err != nil {
			return err
		}
		if err := r.records.Enqueue(ctx, tx, start); err != nil {
			return err
		}
		pg.OnCommit(ctx, func() {
			r.log.Info("outbox notice starts the root architect whose session ended", "issue", root.Key, "architect", architect, "deliveries", carried)
		})
		return nil
	})
}

func (r *outbox) joinRootStart(ctx context.Context, tx pgx.Tx, root record.Issue, architect claim.Token, run record.RoleRun, carried []string) error {
	joined, err := workflow.JoinQueuedStart(ctx, tx, r.records, run, carried...)
	if err != nil {
		return err
	}
	pg.OnCommit(ctx, func() {
		if joined == 0 {
			r.log.Warn("outbox notice finds the root architect's start ended or full; it does not carry the notice's delivery",
				"issue", root.Key, "architect", architect, "deliveries", carried)
			return
		}
		r.log.Info("outbox notice joins its delivery to the root architect's start",
			"issue", root.Key, "architect", architect, "row", joined, "deliveries", carried)
	})
	return nil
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

func catchUpSuperseded(catchUp record.CatchUp, held supervise.Claim, issue *record.Issue) bool {
	if supervise.SaidReady(held.State) && held.Generation > catchUp.Launch {
		return true
	}
	return issue != nil && issue.Generation > catchUp.Generation
}

type reportedNotice struct {
	issue  string
	notice record.Notice
	key    string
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
	return reportedNotice{issue: issue, notice: notice, key: exception.DedupeKey}, true, nil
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
			if owner, err := noticeRecipient(route.project, route.issues, row, issue, notice, r.ownerRuns(route.coming)); err == nil && slices.Contains(architects, owner) {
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
		var ids []int64
		for _, row := range released {
			moved, err := r.records.ExpediteOutbox(ctx, tx, row, now)
			if err != nil {
				return err
			}
			if moved {
				ids = append(ids, row.ID)
			}
		}
		if len(ids) > 0 {
			pg.OnCommit(ctx, func() {
				r.log.Info("outbox notices released: their architect is ready", "architects", architects, "rows", ids)
			})
		}
		return nil
	}); err != nil {
		return fmt.Errorf("release the notices waiting for %v: %w", architects, err)
	}
	return nil
}
