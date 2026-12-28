package daemon

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/roleholder"
	"github.com/sjawhar/envoy/sessiontiming"
	"github.com/sjawhar/envoy/subjectforms"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const noticeExceptionSubjects = "notifications.envoy.exceptions." + notify.RoleTopicPrefix + ">"

const (
	listenerSessionTTL = sessiontiming.LiveWindow
	listenerClaimStale = sessiontiming.ClaimStale
	pluginHeartbeat    = sessiontiming.Heartbeat
)

var noticeReholdDelays = [...]time.Duration{30 * time.Second, pluginHeartbeat, max(listenerSessionTTL, listenerClaimStale) + time.Minute}

var errNoticeException = errors.New("malformed role-lane exception")

type roleLaneException struct {
	OriginalTopic    string `json:"original_topic"`
	EventID          string `json:"event_id"`
	Reason           string `json:"reason"`
	RecipientSession string `json:"recipient_session"`
	PayloadSummary   string `json:"payload_summary"`
	Payload          string `json:"payload"`
	DedupeKey        string `json:"dedupe_key"`
}

func subscribeNoticeExceptions(conn *nats.Conn, rehold func(data []byte)) (*nats.Subscription, error) {
	sub, err := conn.Subscribe(noticeExceptionSubjects, func(msg *nats.Msg) { rehold(msg.Data) })
	if err != nil {
		return nil, fmt.Errorf("subscribe to role-lane exceptions: %w", err)
	}
	return sub, nil
}

func (r *outbox) rehold(ctx context.Context, data []byte) error {
	if r.supervisor == nil {
		return errors.New("notice re-hold has no claim supervisor")
	}
	var envelope struct {
		EventID string `json:"event_id"`
		Source  string `json:"source"`
		Payload string `json:"payload"`
	}
	if err := json.Unmarshal(data, &envelope); err != nil {
		return fmt.Errorf("%w: decode the envelope: %w", errNoticeException, err)
	}
	if envelope.Source != "envoy" || strings.TrimSpace(envelope.EventID) == "" {
		return fmt.Errorf("%w: envelope %q from source %q", errNoticeException, envelope.EventID, envelope.Source)
	}
	var exception roleLaneException
	if err := json.Unmarshal([]byte(envelope.Payload), &exception); err != nil {
		return fmt.Errorf("%w: decode exception %s: %w", errNoticeException, envelope.EventID, err)
	}
	reported, ok, err := r.exceptionNotice(ctx, exception)
	if err != nil {
		return fmt.Errorf("read whether this daemon published the notice of exception %s: %w", envelope.EventID, err)
	}
	if !ok {
		return nil
	}
	if roleholder.IsNoHolderReason(exception.Reason) {
		r.log.Debug("outbox notice not re-held: the listener refused its publish, and its row retries on its own",
			"issue", reported.issue, "kind", reported.notice.Kind, "topic", exception.OriginalTopic,
			"key", exception.DedupeKey, "reason", exception.Reason)
		return nil
	}
	switch exception.Reason {
	case "delivery_failed", "no_holder", "receipt_timeout":
	default:
		return fmt.Errorf("%w: exception %s names reason %q", errNoticeException, envelope.EventID, exception.Reason)
	}
	if err := r.reholdNotice(ctx, reported, exception.Reason, exception.RecipientSession); err != nil {
		return fmt.Errorf("re-hold the notice of exception %s: %w", envelope.EventID, err)
	}
	return nil
}

func (r *outbox) noticeAnswered(ctx context.Context, row record.OutboxRow, payload record.Notice,
	tree treeSnapshot, architect claim.Token, sentKey string, published error,
) error {
	notice, key := payload.Published(row.ID)
	if first := row.FirstPublish; first != nil {
		var sent record.Notice
		if err := json.Unmarshal([]byte(first.Payload), &sent); err != nil {
			return fmt.Errorf("read the notice outbox row %d sent first: %w", row.ID, err)
		}
		notice = sent
	}
	var notDelivered notify.ErrNotDelivered
	var refused notify.ErrRefusedByHolder
	var denied notify.ErrPublishDenied
	switch {
	case published == nil:
		r.noticePublished(row, payload, tree.phaseRead, architect)
		if !payload.PacedAt.IsZero() {
			r.wakeRan(row, payload)
		}
		if payload.CatchUp != nil && payload.CatchUp.Kept != nil {
			return r.toldKept(ctx, tree.root.Key, key)
		}
		return r.noReaderNoticeDelivered(ctx, row, payload, reholdMark(key, payload.Resends))
	case errors.As(published, &notDelivered) && notDelivered.Reason == notify.ReasonReceiptTimeout:
		notice = notice.WithPacingOf(payload)
		reported := reportedNotice{issue: row.Issue, notice: notice, key: sentKey, architect: architect, claims: row.ID}
		if err := r.reholdNotice(ctx, reported, notDelivered.Reason, notDelivered.Holder); err != nil {
			return fmt.Errorf("re-hold the notice for %s that its architect %s did not take: %w", row.Issue, architect, err)
		}
		return nil
	case errors.As(published, &refused):
		r.log.Warn("outbox notice finished undelivered: its architect's session does not advertise the delivery mode",
			"row", row.ID, "kind", payload.Kind, "issue", row.Issue, "architect", architect, "holder", refused.Holder, "error", published)
		return r.noReaderNoticeEnded(ctx, row, payload, store.NoReaderArchitect,
			"not delivered: its architect's session does not take the notice's delivery mode")
	case errors.As(published, &denied):
		r.log.Warn("outbox notice finished undelivered: the listener's NATS grant denied the forward to its architect",
			"row", row.ID, "kind", payload.Kind, "issue", row.Issue, "architect", architect, "reason", denied.Message)
		return r.noReaderNoticeEnded(ctx, row, payload, store.NoReaderArchitect,
			"not delivered: the listener's NATS grant denied the forward to its architect")
	case errors.Is(published, notify.ErrHolderUnresponsive):
		return wait.Errorf("the notice for %s waits for its architect %s, whose session the listener reports %s: %w",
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
		if err := r.tellControllerOfKeptPod(ctx, row.Issue, row.ID, notice, key, architect, ended); err != nil {
			return err
		}
		r.log.Info("outbox notice finished undelivered: its architect will not hold its role again",
			"row", row.ID, "kind", payload.Kind, "issue", row.Issue, "architect", architect, "because", ended)
		return r.noReaderNoticeEnded(ctx, row, payload, store.NoReaderArchitect,
			fmt.Sprintf("not delivered: its architect %s will not hold its role again: %s", architect, ended))
	}
	if err := r.wakeRootForNotice(ctx, tree, architect); err != nil {
		return fmt.Errorf("start the architect %s for its notice of %s: %w", architect, row.Issue, err)
	}
	return fmt.Errorf("%w: %s holds no role for %s: %w", errNoticeWaits, architect, row.Issue, published)
}

func (r *outbox) wakeRootForNotice(ctx context.Context, tree treeSnapshot, architect claim.Token) error {
	root := tree.root
	own, err := claim.NewToken(tree.project, root.Key, claim.RoleArchitect)
	if err != nil || own != architect || r.pool == nil || r.records == nil {
		return nil
	}
	held := r.supervisedClaim(architect)
	if held.State != supervise.StateQueued || held.Session == "" || !record.InWorkflow(root) || root.Lingers() {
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

func (r *outbox) noReaderNoticeEnded(ctx context.Context, row record.OutboxRow, notice record.Notice, recipient store.NoReaderRecipient, outcome string) error {
	return r.noReaderRecordEnded(ctx, row.Issue, cmp.Or(notice.ResendOf, row.ID), notice, recipient, "", outcome)
}

func noReaderNoticeRow(row int64, notice record.Notice) (int64, bool) {
	if notice.Kind != record.WorkspaceNoReaderNotice {
		return 0, false
	}
	return cmp.Or(notice.ResendOf, row), true
}

const refusedNoReaderOutcome = "not delivered: the listener refused the message itself: "

func (r *outbox) refusedNoReaderEnd(row record.OutboxRow, kept string) (func(context.Context, pgx.Tx) error, error) {
	recipient := store.NoReaderArchitect
	switch row.Kind {
	case record.OutboxKindNotice:
	case record.OutboxKindControllerNotice:
		recipient = store.NoReaderController
	default:
		return nil, nil
	}
	payload, err := record.DecodeOutboxPayload(row)
	if err != nil {
		return nil, fmt.Errorf("decode outbox row %d: %w", row.ID, err)
	}
	var notice record.Notice
	switch value := payload.(type) {
	case record.Notice:
		notice = value
	case record.ControllerNotice:
		notice = record.Notice(value)
	}
	observed, ok := noReaderNoticeRow(row.ID, notice)
	if !ok {
		return nil, nil
	}
	return func(ctx context.Context, tx pgx.Tx) error {
		return r.noReaderRecordEndedTx(ctx, tx, row.Issue, observed, recipient, "", refusedNoReaderOutcome+kept)
	}, nil
}

func (r *outbox) noReaderNoticeDelivered(ctx context.Context, row record.OutboxRow, notice record.Notice, mark string) error {
	observed, ok := noReaderNoticeRow(row.ID, notice)
	if !ok {
		return nil
	}
	reported := false
	if err := store.TransactScoped(ctx, r.pool, "record a no-reader notice", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) (err error) {
		if reported, err = r.records.Processed(ctx, tx, reholdMarks, mark); err != nil || reported {
			return err
		}
		return r.noReaderRecordEndedTx(ctx, tx, row.Issue, observed, store.NoReaderArchitect, "", store.NoReaderDelivered)
	}); err != nil {
		return fmt.Errorf("record the delivery of the architect's notice row %d of %s's pod that no path can read: %w", observed, row.Issue, err)
	}
	if reported {
		r.log.Info("outbox notice of a pod that no path can read: the publish was answered after a report of its failed forward, which stands",
			"row", observed, "issue", row.Issue, "mark", mark)
	}
	return nil
}

func reholdMark(key string, resends int) string {
	return fmt.Sprintf("%s#%d", key, resends)
}

const reholdMarks = "envoy-exception"

func (r *outbox) noReaderRecordEnded(ctx context.Context, issue string, observed int64, notice record.Notice, recipient store.NoReaderRecipient, mark, outcome string) error {
	if notice.Kind != record.WorkspaceNoReaderNotice {
		return nil
	}
	if err := store.TransactScoped(ctx, r.pool, "end a no-reader notice", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		return r.noReaderRecordEndedTx(ctx, tx, issue, observed, recipient, mark, outcome)
	}); err != nil {
		return fmt.Errorf("record how the %s's notice row %d of %s's pod that no path can read ended: %w", recipient, observed, issue, err)
	}
	return nil
}

func (r *outbox) noReaderRecordEndedTx(ctx context.Context, tx pgx.Tx, issue string, observed int64, recipient store.NoReaderRecipient, mark, outcome string) error {
	if mark != "" {
		fresh, err := r.records.MarkProcessed(ctx, tx, reholdMarks, mark)
		if err != nil || !fresh {
			return err
		}
	}
	recorded, err := store.EndNoReaderNoticeTx(ctx, tx, recipient, observed, outcome, r.now().UTC())
	if err != nil {
		return err
	}
	if !recorded {
		pg.OnCommit(ctx, func() {
			r.noReaderUnrecorded(issue, observed, recipient, outcome)
		})
	}
	return nil
}

func (r *outbox) noReaderUnrecorded(issue string, observed int64, recipient store.NoReaderRecipient, outcome string) {
	r.log.Warn("outbox notice of a pod that no path can read names no record of that read", "row", observed, "issue", issue,
		"recipient", recipient, "outcome", outcome)
}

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
	source, createdAt, refusals, ok := record.ParseOutboxKey(reported.key)
	if !ok {
		return fmt.Errorf("re-hold the notice for %s: the key %q of the attempt it copies names no outbox row", reported.issue, reported.key)
	}
	key := record.OutboxKey(source)
	issue, notice := reported.issue, reported.notice
	mark := reholdMark(key, notice.Resends)
	topic := notify.RoleTopicPrefix + string(reported.architect)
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
			if err := r.tellControllerOfKeptPod(ctx, issue, source, notice, key, reported.architect, "it stopped with its finished tree"); err != nil {
				return err
			}
			r.log.Info("outbox notice not re-held: its architect stopped with its finished tree",
				"issue", issue, "kind", notice.Kind, "topic", topic, "key", key, "reason", reason, "state", held.State, "stopping", held.Stopping)
			return r.noReaderRecordEnded(ctx, issue, source, notice, store.NoReaderArchitect, mark, "not delivered: its architect stopped with its finished tree")
		}
	}
	if notice.Resends >= len(noticeReholdDelays) {
		r.log.Warn("outbox notice not re-held again: it was queued again the most times a notice is",
			"issue", issue, "kind", notice.Kind, "topic", topic, "key", key, "reason", reason, "resends", notice.Resends)
		if notice.CatchUp != nil && notice.CatchUp.Kept != nil {
			return r.spentKept(ctx, issue, reported.claims, key)
		}
		return r.noReaderRecordEnded(ctx, issue, source, notice, store.NoReaderArchitect, mark,
			fmt.Sprintf("not delivered: the listener could not forward it (%s), and it was sent again the most times a notice is", reason))
	}
	due := r.now().Add(noticeReholdDelays[notice.Resends])
	if copyDueAtOnce(held.Claim, notice.Resends, recipient) {
		due = r.now()
	}
	notice.Resends++
	notice.ResendOf = source
	var copied record.OutboxPayload = notice
	if reported.proof != nil {
		copied = record.ClosedChildCheckNotice{Notice: notice, Proof: *reported.proof}
	}
	row, err := record.NewOutboxRow(issue, copied, due)
	if err != nil {
		return fmt.Errorf("the copy is a notice the outbox refuses: %w", err)
	}
	row.CreatedAt, row.Refusals = createdAt, refusals
	superseded := false
	markPublish := func(ctx context.Context, tx pgx.Tx) (bool, error) {
		if notice.CatchUp != nil {
			recorded, err := r.records.Issue(ctx, tx, issue)
			if err != nil {
				return false, err
			}
			if superseded = catchUpSuperseded(*notice.CatchUp, held.Claim, recorded); superseded {
				return false, nil
			}
		}
		fresh, err := r.records.MarkProcessed(ctx, tx, reholdMarks, mark)
		if err != nil || !fresh {
			return false, err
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
		id, err := r.records.EnqueueID(ctx, tx, row)
		if err != nil {
			return err
		}
		if createdAt.IsZero() {
			if _, err := r.records.MarkProcessed(ctx, tx, record.LegacyNoticeCopySource, strconv.FormatInt(id, 10)); err != nil {
				return err
			}
		}
		if notice.CatchUp != nil && notice.CatchUp.Kept != nil && reported.claims != 0 {
			return r.records.MoveKeptClaims(ctx, tx, reported.claims, id)
		}
		return nil
	}
	if notice.Kind == record.WorkspaceNoReaderNotice {
		err = store.TransactScoped(ctx, r.pool, "re-hold a no-reader notice", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
			if goOn, err := markPublish(ctx, tx); err != nil || !goOn {
				return err
			}
			if _, err := store.ReopenNoReaderNoticeTx(ctx, tx, source); err != nil {
				return err
			}
			return queue(ctx, tx)
		})
	} else {
		err = store.Transact(pg.InClass(ctx, pg.ClassFacts), r.pool, func(ctx context.Context, tx pgx.Tx) error {
			if goOn, err := markPublish(ctx, tx); err != nil || !goOn {
				return err
			}
			return queue(ctx, tx)
		})
	}
	if err != nil {
		return err
	}
	if superseded {
		if notice.CatchUp.Kept != nil && reported.claims != 0 {
			if err := r.supersededKept(ctx, issue, reported.claims, key); err != nil {
				return err
			}
		}
		r.log.Info("outbox catch-up not re-held: a newer catch-up supersedes it; what it named is handed over",
			"issue", issue, "key", key, "generation", notice.CatchUp.Generation, "launch", notice.CatchUp.Launch, "reason", reason)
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
	// proof is the proof a closed-child check notice was offered with, which its copy carries.
	proof *record.ClosedChildNoticeProof
}

func (r *outbox) exceptionNotice(ctx context.Context, exception roleLaneException) (reportedNotice, bool, error) {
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

// closedChildException reads the exception of a closed-child check notice's publish. The publish
// carried the plain notice alone, so the exception is the daemon's own only while its key, which
// names its time, is kept with the notice offered under it (keepClosedChildNotice), for the issue its
// summary names, and only where the notice it carries is that notice but for its count of copies. The
// copy takes the kept notice and its proof: nothing is read from Dispatch or from the child's
// ancestry as it stands now. The count is the marks' (closedChildCopiesMarked), not the sender's.
func (r *outbox) closedChildException(ctx context.Context, exception roleLaneException, reported reportedNotice, row int64, createdAt time.Time) (reportedNotice, bool, error) {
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
	reported.proof = &closed.Proof
	return reported, true, nil
}

// closedChildCopiesMarked reports whether the copies of the closed-child check notice of row that the
// exception path queued are as many as an exception claims, so its copy counts one more. Each copy is
// queued with its mark (reholdMark of the count it copies from), never deleted, and a count's mark is
// written once (reholdNotice), so the marks run from 0 with no gap: the claim n holds where n is 0 or
// the mark of n-1 is there, and the mark of n, which reholdNotice writes, is not. A claim of 0 after
// the first copy, one that skips ahead, and one past the three copies therefore queue nothing more.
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

func (r *outbox) releaseWaiting(ctx context.Context, architects ...claim.Token) error {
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
