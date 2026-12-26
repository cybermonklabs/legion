package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/roleholder"
	"github.com/sjawhar/envoy/sessiontiming"
	"github.com/sjawhar/envoy/subjectforms"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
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
	var exception listenerwire.RoleLaneException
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
		r.unfamiliarReason(ctx, exception, "event_id", envelope.EventID)
		return nil
	}
	if err := r.reholdNotice(ctx, reported, exception.Reason, exception.RecipientSession); err != nil {
		return fmt.Errorf("re-hold the notice of exception %s: %w", envelope.EventID, err)
	}
	return nil
}

func (r *outbox) noticeAnswered(ctx context.Context, row record.OutboxRow, payload record.Notice,
	tree treeSnapshot, architect claim.Token, published error,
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
		source := cmp.Or(payload.ResendOf, row.ID)
		notice = notice.WithPacingOf(payload)
		reported := reportedNotice{issue: row.Issue, notice: notice, row: source, createdAt: row.CreatedAt, architect: architect, claims: row.ID}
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
	return r.noReaderRecordEnded(ctx, row.Issue, row.ID, notice, recipient, "", outcome)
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

func (r *outbox) noReaderRecordEnded(ctx context.Context, issue string, row int64, notice record.Notice, recipient store.NoReaderRecipient, mark, outcome string) error {
	observed, ok := noReaderNoticeRow(row, notice)
	if !ok {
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
	key := record.OutboxKey(reported.row)
	issue, notice := reported.issue, reported.notice
	observed := cmp.Or(notice.ResendOf, reported.row)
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
			if err := r.parkDecision(ctx, issue, root, notice, key, reported.row); err != nil {
				return err
			}
			if err := r.tellControllerOfKeptPod(ctx, issue, reported.row, notice, key, reported.architect, "it stopped with its finished tree"); err != nil {
				return err
			}
			readState := reported.readState
			onceCommitted(ctx, func() {
				const line = "outbox notice not re-held: its architect stopped with its finished tree"
				if readState == nil {
					r.log.Info(line, "issue", issue, "kind", notice.Kind, "topic", topic, "key", key, "reason", reason, "state", held.State,
						"stopping", held.Stopping)
					return
				}
				r.log.Info(line, "issue", issue, "kind", notice.Kind, "topic", topic, "key", key, "reason", reason, "state", held.State,
					"stopping", held.Stopping, "read_state", *readState)
			})
			return r.noReaderRecordEnded(ctx, issue, observed, notice, store.NoReaderArchitect, mark, "not delivered: its architect stopped with its finished tree")
		}
	}
	if notice.Resends >= len(noticeReholdDelays) {
		return r.endNotice(ctx, reported, reason, "outbox notice not re-held again: it was queued again the most times a notice is",
			fmt.Sprintf("not delivered: the listener could not forward it (%s), and it was sent again the most times a notice is", reason))
	}
	due := r.now().Add(noticeReholdDelays[notice.Resends])
	if copyDueAtOnce(held.Claim, notice.Resends, recipient) {
		due = r.now()
	}
	notice.Resends++
	notice.ResendOf = reported.row
	row, err := record.NewOutboxRow(issue, notice, due)
	if err != nil {
		return fmt.Errorf("the copy is a notice the outbox refuses: %w", err)
	}
	row.CreatedAt = reported.createdAt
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
		readState := reported.readState
		pg.OnCommit(ctx, func() {
			const line = "outbox notice re-held: the listener could not forward it to its architect's session"
			if readState == nil {
				r.log.Info(line, "issue", issue, "kind", notice.Kind, "topic", topic, "key", key, "reason", reason)
				return
			}
			r.log.Info(line, "issue", issue, "kind", notice.Kind, "topic", topic, "key", key, "reason", reason, "read_state", *readState)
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
		if notice.CatchUp != nil && notice.CatchUp.Kept != nil && reported.claims != 0 {
			id, err := r.records.EnqueueID(ctx, tx, row)
			if err != nil {
				return err
			}
			return r.records.MoveKeptClaims(ctx, tx, reported.claims, id)
		}
		return r.records.Enqueue(ctx, tx, row)
	}
	if notice.Kind == record.WorkspaceNoReaderNotice {
		err = store.TransactScoped(ctx, r.pool, "re-hold a no-reader notice", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
			if goOn, err := markPublish(ctx, tx); err != nil || !goOn {
				return err
			}
			if _, err := store.ReopenNoReaderNoticeTx(ctx, tx, observed); err != nil {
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
		readState := reported.readState
		onceCommitted(ctx, func() {
			const line = "outbox catch-up not re-held: a newer catch-up supersedes it; what it named is handed over"
			if readState == nil {
				r.log.Info(line, "issue", issue, "key", key, "generation", notice.CatchUp.Generation, "launch", notice.CatchUp.Launch,
					"reason", reason)
				return
			}
			r.log.Info(line, "issue", issue, "key", key, "generation", notice.CatchUp.Generation, "launch", notice.CatchUp.Launch,
				"reason", reason, "read_state", *readState)
		})
	}
	return nil
}

func (r *outbox) endNotice(ctx context.Context, reported reportedNotice, reason, line, outcome string) error {
	key := record.OutboxKey(reported.row)
	issue, notice := reported.issue, reported.notice
	topic, readState := notify.RoleTopicPrefix+string(reported.architect), reported.readState
	onceCommitted(ctx, func() {
		if readState == nil {
			r.log.Warn(line, "issue", issue, "kind", notice.Kind, "topic", topic, "key", key, "reason", reason, "resends", notice.Resends)
			return
		}
		r.log.Warn(line, "issue", issue, "kind", notice.Kind, "topic", topic, "key", key, "reason", reason, "resends", notice.Resends,
			"read_state", *readState)
	})
	if notice.CatchUp != nil && notice.CatchUp.Kept != nil {
		return r.spentKept(ctx, issue, reported.claims, key)
	}
	return r.noReaderRecordEnded(ctx, issue, cmp.Or(notice.ResendOf, reported.row), notice, store.NoReaderArchitect, reholdMark(key, notice.Resends), outcome)
}

func (r *outbox) issueTree(ctx context.Context, issue string) (root string, lingers bool, err error) {
	options := pgx.TxOptions{AccessMode: pgx.ReadOnly}
	if pg.CommitScoped(ctx) {
		options = pgx.TxOptions{}
	}
	err = store.TransactWith(ctx, r.pool, options, func(ctx context.Context, tx pgx.Tx) error {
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
	row       int64
	createdAt time.Time
	architect claim.Token
	claims    int64
	readState *string
}

func (r *outbox) exceptionNotice(ctx context.Context, exception listenerwire.RoleLaneException) (reportedNotice, bool, error) {
	row, createdAt, ok := record.ParseOutboxKey(exception.DedupeKey)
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
	if err != nil || !isNotice || kind != notice.Kind {
		return reportedNotice{}, false, nil
	}
	if !createdAt.IsZero() {
		kept, err := store.PublishedNoticeKeyKept(ctx, r.pool, exception.DedupeKey)
		if err != nil || !kept {
			return reportedNotice{}, false, err
		}
	}
	return reportedNotice{issue: issue, notice: notice, row: row, createdAt: createdAt, architect: architect, readState: exception.ReadState}, true, nil
}

func onceCommitted(ctx context.Context, fn func()) {
	if pg.CommitScoped(ctx) {
		pg.OnCommit(ctx, fn)
		return
	}
	fn()
}

func (r *outbox) unfamiliarReason(ctx context.Context, exception listenerwire.RoleLaneException, idKey, id string) {
	onceCommitted(ctx, func() {
		const line = "outbox notice report of a reason this daemon does not know: nothing is queued again and nothing ends"
		if exception.ReadState == nil {
			r.log.Warn(line, "reason", exception.Reason, "key", exception.DedupeKey, "topic", exception.OriginalTopic, idKey, id)
			return
		}
		r.log.Warn(line, "reason", exception.Reason, "key", exception.DedupeKey, "topic", exception.OriginalTopic,
			"read_state", *exception.ReadState, idKey, id)
	})
}

const (
	storedLost             = "lost"
	storedExpired          = "expired"
	storedRecipientRefused = "recipient_refused"
)

func (r *outbox) settleStoredNotice(ctx context.Context, stored intake.KeptNotice) error {
	if r.supervisor == nil {
		return errors.New("stored notice settlement has no claim supervisor")
	}
	reported, ok, err := r.exceptionNotice(ctx, stored.Exception)
	if err != nil {
		return fmt.Errorf("read whether this daemon published the notice of stored notice %s: %w", stored.ID, err)
	}
	if !ok {
		r.unsettledOwnSend(ctx, stored)
		return nil
	}
	switch reason := stored.Exception.Reason; reason {
	case storedLost:
		return r.reholdNotice(ctx, reported, reason, stored.Exception.RecipientSession)
	case storedExpired, storedRecipientRefused:
		return r.endNotice(ctx, reported, reason, "outbox notice ended undelivered: Envoy reported it "+reason,
			fmt.Sprintf("not delivered: its stored notice ended it (%s)", reason))
	}
	r.unfamiliarReason(ctx, stored.Exception, "notice", stored.ID)
	return nil
}

var daemonKeyPrefixes = []string{"legion-outbox:", "legion-answer:", "legion-update-ask:"}

func (r *outbox) unsettledOwnSend(ctx context.Context, stored intake.KeptNotice) {
	exception := stored.Exception
	switch exception.Reason {
	case storedLost, storedExpired, storedRecipientRefused:
	default:
		return
	}
	if !slices.ContainsFunc(daemonKeyPrefixes, func(prefix string) bool { return strings.HasPrefix(exception.DedupeKey, prefix) }) {
		return
	}
	kind, issue, named := parseNoticeSummary(exception.PayloadSummary)
	onceCommitted(ctx, func() {
		const line = "stored notice of this daemon's own send that it does not settle: nothing is queued again and nothing ends"
		key, reason, lane, readState := exception.DedupeKey, exception.Reason, exception.OriginalTopic, exception.ReadState
		switch {
		case named && readState != nil:
			r.log.Warn(line, "key", key, "reason", reason, "lane", lane, "issue", issue, "kind", kind, "read_state", *readState, "notice", stored.ID)
		case named:
			r.log.Warn(line, "key", key, "reason", reason, "lane", lane, "issue", issue, "kind", kind, "notice", stored.ID)
		case readState != nil:
			r.log.Warn(line, "key", key, "reason", reason, "lane", lane, "read_state", *readState, "notice", stored.ID)
		default:
			r.log.Warn(line, "key", key, "reason", reason, "lane", lane, "notice", stored.ID)
		}
	})
}

type storedNotices struct{ w *workflowRuntime }

func (h storedNotices) Apply(ctx context.Context, _ pgx.Tx, fact intake.Fact) (intake.Result, error) {
	stored, ok := fact.(intake.KeptNotice)
	if !ok {
		return intake.Result{}, nil
	}
	if h.w.outbox == nil {
		return intake.Result{}, errors.New("a stored notice reached the workflow before its outbox was attached")
	}
	return intake.Result{}, h.w.outbox.settleStoredNotice(ctx, stored)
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
