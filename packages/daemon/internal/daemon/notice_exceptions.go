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

	"github.com/sjawhar/envoy/roleholder"
	"github.com/sjawhar/envoy/sessiontiming"
	"github.com/sjawhar/envoy/subjectforms"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/wait"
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
	refusal := classifyRoleRefusal(published)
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
		reported := reportedNotice{issue: row.Issue, notice: notice, row: source, createdAt: row.CreatedAt, architect: architect, leased: row}
		if err := r.reholdNotice(ctx, reported, notDelivered.Reason, notDelivered.Holder); err != nil {
			return fmt.Errorf("re-hold the notice for %s that its architect %s did not take: %w", row.Issue, architect, err)
		}
		return nil
	case errors.As(published, &refused):
		return newRoleRefusalEnd(published, "not delivered: its architect's session does not take the notice's delivery mode", func() {
			r.log.Error("outbox notice finished undelivered: its architect's session does not advertise the delivery mode",
				"row", row.ID, "kind", payload.Kind, "issue", row.Issue, "architect", architect, "holder", refused.Holder, "error", published)
		})
	case errors.As(published, &denied):
		return newRoleRefusalEnd(published, "not delivered: the listener's NATS grant denied the forward to its architect", func() {
			r.log.Error("outbox notice finished undelivered: the listener's NATS grant denied the forward to its architect",
				"row", row.ID, "kind", payload.Kind, "issue", row.Issue, "architect", architect, "reason", denied.Message, "error", published)
		})
	case refusal != nil:
		return r.roleRefusalEndOf(refusal, "notice", "row", row.ID, "kind", payload.Kind, "issue", row.Issue, "architect", architect)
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
		if err := r.endUndeliveredNotice(ctx, row, tree.root.Key, payload, notice, key, architect, ended); err != nil {
			return err
		}
		r.log.Info("outbox notice finished undelivered: its architect will not hold its role again",
			"row", row.ID, "kind", payload.Kind, "issue", row.Issue, "architect", architect, "because", ended)
		return noticeEndedLocally{outcome: fmt.Sprintf("not delivered: its architect %s will not hold its role again: %s", architect, ended)}
	}
	return fmt.Errorf("%w: %s holds no role for %s: %w", errNoticeWaits, architect, row.Issue, published)
}

func noReaderNoticeRow(row int64, notice record.Notice) (int64, bool) {
	if notice.Kind != record.WorkspaceNoReaderNotice {
		return 0, false
	}
	return cmp.Or(notice.ResendOf, row), true
}

const refusedNoReaderOutcome = "not delivered: the listener refused the message itself: "

// noReaderEnd selects the record write for a row whose finish ends a notice of a pod no path can
// read undelivered: a refusal's end (finishRefused), outcome how the refusal ended the notice, for
// the listener's refusal of the message itself refusedNoReaderOutcome and the refusal as the row
// and its ERROR line keep it; or the local end of a notice nobody will hear (noticeEndedLocally,
// finishEndedNotice), outcome why. Only architect and controller notices are decoded.
// noReaderNoticeRow selects the original row, so a copy a re-hold queued writes the record of the
// row it copies, and noReaderRecordEndedTx writes the end for that row's recipient, with no moment
// of delivery. The write takes the project barrier (store.EndNoReaderNoticeTx), so endNotice and
// endRefusedNoReader run it under the runner, exclusive, before the delete in the finish's own
// transaction, and both commit together or neither does: a re-hold of an earlier publish that
// commits before the end clears the record and queues a copy, which then meets the end and writes
// no record, so a record written before the finish would be left with no outcome. Other rows
// return no write.
func (r *outbox) noReaderEnd(row record.OutboxRow, outcome string) (func(context.Context, pgx.Tx) error, error) {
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
		return r.noReaderRecordEndedTx(ctx, tx, row.Issue, observed, recipient, "", outcome)
	}, nil
}

func (r *outbox) noReaderNoticeDelivered(ctx context.Context, row record.OutboxRow, notice record.Notice, mark string) error {
	observed, ok := noReaderNoticeRow(row.ID, notice)
	if !ok {
		return nil
	}
	reported := false
	if err := store.TransactScoped(ctx, r.pool, "settle a no-reader notice", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		return r.leasedSettle(ctx, row, settleLocks{}, func(ctx context.Context, tx pgx.Tx) (err error) {
			if reported, err = r.records.Processed(ctx, tx, reholdMarks, mark); err != nil || reported {
				return err
			}
			return r.noReaderRecordEndedTx(ctx, tx, row.Issue, observed, store.NoReaderArchitect, "", store.NoReaderDelivered)
		})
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

// noReaderNoticeGone preserves an end recorded by another run and leaves a queued row or copy
// to its current lease. stillOwed reports both a deletion and a lost lease as errNoticeRowGone.
// Only a record left with neither an outcome nor a queued row needs the deleted-row outcome.
func (r *outbox) noReaderNoticeGone(ctx context.Context, row record.OutboxRow, notice record.Notice) error {
	observed, ok := noReaderNoticeRow(row.ID, notice)
	if !ok {
		return nil
	}
	if err := store.TransactScoped(ctx, r.pool, "end a deleted no-reader notice", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		records, err := store.WorkspaceReleaseRecordsTx(ctx, tx, r.project, row.Issue)
		if err != nil {
			return err
		}
		for _, observation := range records.Observations {
			if end := observation.Architect; end.OutboxID == observed && (end.Queued || end.Outcome != "") {
				return nil
			}
		}
		return r.noReaderRecordEndedTx(ctx, tx, row.Issue, observed, store.NoReaderArchitect, "",
			"not delivered: its outbox row was deleted before it ran")
	}); err != nil {
		return fmt.Errorf("record how the %s's notice row %d of %s's pod that no path can read ended: %w", store.NoReaderArchitect, observed, row.Issue, err)
	}
	return nil
}

// endReholdNoticeIn writes the lifecycle outcome and logical end inside the settlement, after
// its lock prelude checked terminal state and took the publish's processed mark.
func (r *outbox) endReholdNoticeIn(ctx context.Context, tx pgx.Tx, reported reportedNotice, outcome string) error {
	if observed, ok := noReaderNoticeRow(reported.row, reported.notice); ok {
		if err := r.noReaderRecordEndedTx(ctx, tx, reported.issue, observed, store.NoReaderArchitect, "", outcome); err != nil {
			return err
		}
	}
	return r.endReportedNoticeIn(ctx, tx, reported)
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
	kept := notice.CatchUp != nil && notice.CatchUp.Kept != nil
	var root string
	stopped := false
	if held.ProjectReleased() || !holdsRole(held) {
		var lingers bool
		var err error
		root, lingers, err = r.issueTree(ctx, issue)
		if err != nil {
			return err
		}
		stopped = stoppedWithTree(lingers, held)
		if lingers && !stopped && held.ProjectReleased() {
			_, starts, err := r.bootStartComing(ctx, held)
			if err != nil {
				return err
			}
			stopped = !starts
		}
	}
	_, decision := record.SpecDecision(notice.Kind)
	lock := settleLocks{kept: kept || stopped && decision, handOver: kept && !stopped}
	ended := false
	settle := func(ctx context.Context, tx pgx.Tx) error {
		// Kept decisions precede the logical key. A report has no row claims; its lock prelude
		// still covers the unclaimed work its settlement may name.
		if err := r.lockSettlement(ctx, tx, issue, reported.leased.ID, lock); err != nil {
			return err
		}
		if reported.leased.ID != 0 {
			if _, err := record.LockLeasedNotice(ctx, tx, reported.leased); err != nil {
				return err
			}
		} else if err := record.LockNoticeSend(ctx, tx, reported.row); err != nil {
			return err
		}
		state, err := record.NoticeSendState(ctx, tx, reported.row)
		if err != nil {
			return err
		}
		processed, err := r.records.Processed(ctx, tx, reholdMarks, mark)
		if err != nil {
			return err
		}
		if state.Ended || processed {
			ended = state.Ended
			// Preserve the relay's diagnostic for a repeated stopped-tree report, without
			// creating a decision or even a processed mark after the logical end.
			if stopped && decision {
				relayed, err := r.records.Processed(ctx, tx, parkedDecisionSource, key)
				if err != nil {
					return err
				}
				if relayed {
					pg.OnCommit(ctx, func() {
						r.log.Info("outbox parked decision handled before under this key",
							"row", reported.row, "kind", notice.Kind, "issue", issue, "root", root, "key", key)
					})
				}
			}
			return nil
		}
		if fresh, err := r.records.MarkProcessed(ctx, tx, reholdMarks, mark); err != nil || !fresh {
			return err
		}
		if stopped {
			if err := r.parkDecisionIn(ctx, tx, issue, root, notice, key, reported.row); err != nil {
				return fmt.Errorf("send the controller the decision %s carried on %s: %w", key, issue, err)
			}
			if err := r.tellControllerOfKeptPodIn(ctx, tx, issue, reported.row, notice, key, reported.architect, "it stopped with its finished tree"); err != nil {
				return fmt.Errorf("send the controller the %s notice of %s: %w", notice.Kind, issue, err)
			}
			// The row's deletion would release these claims; released with the end, a replay of the
			// row after a lost finish holds nothing to hand over and composes nothing, as the
			// successful finish does. A told key keeps them for settleTold, which commits after this
			// transaction: released first, a start or a ready could name the told decisions again.
			if kept && reported.leased.ID != 0 {
				told, err := r.records.Processed(ctx, tx, record.KeptToldSource, key)
				if err != nil {
					return err
				}
				if !told {
					if _, err := r.records.ReleaseKeptClaims(ctx, tx, reported.leased.ID); err != nil {
						return fmt.Errorf("release what outbox row %d named to %s: %w", reported.leased.ID, issue, err)
					}
				}
			}
			pg.OnCommit(ctx, func() {
				r.log.Info("outbox notice not re-held: its architect stopped with its finished tree",
					"issue", issue, "kind", notice.Kind, "topic", topic, "key", key, "reason", reason, "state", held.State, "stopping", held.Stopping)
			})
			return r.endReholdNoticeIn(ctx, tx, reported, "not delivered: its architect stopped with its finished tree")
		}
		if notice.Resends >= len(noticeReholdDelays) {
			// No copy carries the claims on. Reports hand over only unclaimed work; a run
			// hands over its own claims, under the lease the lock prelude just checked.
			if kept {
				if err := r.spentKeptIn(ctx, tx, issue, reported.leased.ID, key); err != nil {
					return fmt.Errorf("settle the decisions outbox row %d named to %s: %w", reported.leased.ID, issue, err)
				}
			}
			pg.OnCommit(ctx, func() {
				r.log.Warn("outbox notice not re-held again: it was queued again the most times a notice is",
					"issue", issue, "kind", notice.Kind, "topic", topic, "key", key, "reason", reason, "resends", notice.Resends)
			})
			outcome := fmt.Sprintf("not delivered: the listener could not forward it (%s), and it was sent again the most times a notice is", reason)
			return r.endReholdNoticeIn(ctx, tx, reported, outcome)
		}
		if notice.CatchUp != nil {
			recorded, err := r.records.Issue(ctx, tx, issue)
			if err != nil {
				return err
			}
			if catchUpSuperseded(*notice.CatchUp, held.Claim, recorded) {
				if kept && reported.leased.ID != 0 {
					if err := r.supersededKeptIn(ctx, tx, reported.leased.ID, key); err != nil {
						return fmt.Errorf("settle the decisions outbox row %d named to %s: %w", reported.leased.ID, issue, err)
					}
				}
				pg.OnCommit(ctx, func() {
					r.log.Info("outbox catch-up not re-held: a newer catch-up supersedes it; what it named is handed over",
						"issue", issue, "key", key, "generation", notice.CatchUp.Generation, "launch", notice.CatchUp.Launch, "reason", reason)
				})
				return r.endReportedNoticeIn(ctx, tx, reported)
			}
		}
		due := r.now().Add(noticeReholdDelays[notice.Resends])
		if copyDueAtOnce(held.Claim, notice.Resends, recipient) {
			due = r.now()
		}
		copied := notice
		copied.Resends++
		copied.ResendOf = reported.row
		row, err := record.NewOutboxRow(issue, copied, due)
		if err != nil {
			return fmt.Errorf("the copy is a notice the outbox refuses: %w", err)
		}
		row.CreatedAt = reported.createdAt
		row.RetryAfterAt = state.RetryAfterAt
		if notice.Kind == record.WorkspaceNoReaderNotice {
			if _, err := store.ReopenNoReaderNoticeTx(ctx, tx, observed); err != nil {
				return err
			}
		}
		pg.OnCommit(ctx, func() {
			r.log.Info("outbox notice re-held: the listener could not forward it to its architect's session",
				"issue", issue, "kind", notice.Kind, "topic", topic, "key", key, "reason", reason)
		})
		if kept && reported.leased.ID != 0 {
			id, err := r.records.EnqueueID(ctx, tx, row)
			if err != nil {
				return err
			}
			return r.records.MoveKeptClaims(ctx, tx, reported.leased.ID, id)
		}
		return r.records.Enqueue(ctx, tx, row)
	}
	// The re-hold is its own transaction, so it owns the commit hooks its writes register
	// (projectRecords, pg.OnCommit), as ApplyFact does for a fact's rows. A settlement that takes
	// kept rows does so under every fact (lockSettlement), and a no-reader notice's record is
	// written under the barrier, so either re-hold runs under the runner; any other takes no barrier.
	if notice.Kind == record.WorkspaceNoReaderNotice || lock.takesKept() {
		err = store.TransactScoped(ctx, r.pool, "re-hold a notice", treelock.Exclusive(), settle)
	} else {
		err = store.Transact(pg.InClass(ctx, pg.ClassFacts), r.pool, settle)
	}
	if err != nil {
		return err
	}
	if ended && reported.leased.ID != 0 {
		return record.ErrNoticeEnded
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
	row       int64
	createdAt time.Time
	architect claim.Token
	// leased is the outbox row the executor holds under its lease when the re-hold is that row's
	// own answer (the confirmed route's receipt timeout, in the row's run): it claims the decisions
	// the notice names, and every write the re-hold makes on its behalf commits under its lease
	// (reholdNotice, leasedSettle). The zero row for an earlier listener's report, whose row has
	// already finished and which no run leases.
	leased record.OutboxRow
}

func (r *outbox) exceptionNotice(ctx context.Context, exception roleLaneException) (reportedNotice, bool, error) {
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
	var notice record.Notice
	decoder := json.NewDecoder(strings.NewReader(exception.Payload))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&notice); err != nil {
		return reportedNotice{}, false, nil
	}
	kind, issue, found := parseNoticeSummary(exception.PayloadSummary)
	if !found || kind != notice.Kind || !claim.IsIssueKey(issue) || !strings.HasPrefix(issue, r.dispatchProject+"-") {
		return reportedNotice{}, false, nil
	}
	if !createdAt.IsZero() {
		kept, err := store.PublishedNoticeKeyKept(ctx, r.pool, exception.DedupeKey)
		if err != nil || !kept {
			return reportedNotice{}, false, err
		}
	}
	return reportedNotice{issue: issue, notice: notice, row: row, createdAt: createdAt, architect: architect}, true, nil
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
			if owner, err := noticeArchitect(route.project, route.issues, issue, notice, r.holdsItsRole); err == nil && slices.Contains(architects, owner) {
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
