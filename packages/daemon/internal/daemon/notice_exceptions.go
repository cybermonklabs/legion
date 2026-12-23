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
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// noticeExceptionSubjects is where the Envoy listener reports a role-lane forward it could not
// complete: notifications.envoy.exceptions.<the original role topic>
// (packages/envoy/cmd/listener/delivery.go, publishDeliveryException). A role topic is outside the
// notification stream, so the report goes over core NATS and reaches only a subscriber connected
// when it is sent. The role topic has two forms while every reader takes both
// (dispatch://INFRA-3862), the role alone and its project first, so the subscription takes every
// name under the role lanes' prefix, which the daemon's grant names whole (natsgrant.Daemon), and
// exceptionNotice reads either form.
const noticeExceptionSubjects = "notifications.envoy.exceptions." + notify.RoleTopicPrefix + ">"

// Registration and notice timings read through sessiontiming from the shared contracts
// declarations. listenerSessionTTL is the live window the listener applies to a session's last
// registration, the same declaration session.LiveWindow reads
// (packages/envoy/internal/session/state.go). Past it a holder is unresponsive and keeps its role
// claim to the gone horizon; a delivery to it fails that attempt and releases nothing.
// listenerClaimStale is the contracts.SessionClaimStale duration that the daemon reads through
// sessiontiming.ClaimStale for noticeReholdDelays; it is not a listener freshness window.
// The plugin refreshes its registration every pluginHeartbeat (sessiontiming.Heartbeat).
const (
	listenerSessionTTL = sessiontiming.LiveWindow
	listenerClaimStale = sessiontiming.ClaimStale
	pluginHeartbeat    = sessiontiming.Heartbeat
)

// noticeReholdDelays is how long each copy of a notice whose forward failed waits: the nth copy
// waits the nth delay after the report of the one before it, except that a copy goes at once when
// copyDueAtOnce says so. The first catches a quick relaunch, the second one heartbeat later, and
// the last is sent once the clean stop of a stopped session's registration (daemon_sessions.go,
// cleanSessionStop) has had time to land, past both durations with a minute to spare. A holder
// that is only unresponsive keeps the row on the outbox's backoff instead. That copy then either
// reaches the relaunched session or is refused (notify.ErrNoHolder) and held by the executor
// until a session holds the role again, so nothing is dropped while the architect's claim lives.
// There are three, as the TypeScript daemon re-sends one at most three times (processes.ts,
// resendToRootArchitect): a holder that keeps its registration alive but never confirms a
// delivery would otherwise be sent copies without end, and the report of its last copy is logged
// and queues nothing.
var noticeReholdDelays = [...]time.Duration{30 * time.Second, pluginHeartbeat, max(listenerSessionTTL, listenerClaimStale) + time.Minute}

// errNoticeException is a report the listener sent that cannot be read as the failed forward of
// a notice.
var errNoticeException = errors.New("malformed role-lane exception")

// subscribeNoticeExceptions subscribes rehold to every role-lane exception on conn.
func subscribeNoticeExceptions(conn *nats.Conn, rehold func(data []byte)) (*nats.Subscription, error) {
	sub, err := conn.Subscribe(noticeExceptionSubjects, func(msg *nats.Msg) { rehold(msg.Data) })
	if err != nil {
		return nil, fmt.Errorf("subscribe to role-lane exceptions: %w", err)
	}
	return sub, nil
}

// rehold queues a notice again when a listener of a release before the confirmed publish route
// (packages/envoy/cmd/listener/confirmed.go) reports that its forward to the owning architect's
// session did not complete after it answered the publish 200: the forward failed
// (`delivery_failed`), the holder lapsed between the two (`no_holder`), or the session the
// listener forwarded to did not confirm it in time (`receipt_timeout`). A listener of this
// release answers no `receipt_timeout`: no session confirms a forward any more, and every
// forward the stream did not store is `delivery_failed` (dispatch://INFRA-771). The reason is
// still handled here because a listener of the deployed, older build raises it until the rollout
// finishes. Such a listener sends a
// role message on its role lane, which forwards it once and reports a failure on
// noticeExceptionSubjects instead of answering it; a listener of the confirmed route answers the
// publish itself, and the notice executor re-holds from that answer (notice). Both run one policy,
// reholdNotice. The subscription stays while a deployment may run an earlier listener.
//
// rehold reads the report: an envelope the listener itself sent, whose payload names a reason it
// knows and a notice of this daemon's outbox to an architect of this project (exceptionNotice). A
// report about another daemon's publish, another project, a role that is not an architect, or
// anything but a notice changes nothing. The exception lane has no redelivery, so a report that
// cannot be read is logged by the caller and dropped.
//
// The listener also reports a publish it refused before forwarding anything, because no live
// session held the role (`unclaimed`, `holder_lapsed`), and the executor's own notice publishes
// are among those. Such a report queues nothing and logs nothing above debug: the publish was
// answered 404, so its row is still held and retries on its own backoff, and a copy would send
// the notice twice. A reason other than these five is a later listener's, which this daemon does
// not know: the report is logged once, with its reason and the original message's dedupe key, and
// changes nothing (unfamiliarReason). A read state the report carries changes no outcome either:
// it is named beside the reason on the line of a copy the re-hold queues (reholdNotice).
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
		// The listener refused this publish itself, before forwarding anything, because no live
		// session held the role, and answered it 404 (notify.ErrNoHolder). The executor that sent it
		// still holds the row and retries it on its own backoff (errNoticeWaits), or finishes it once
		// the architect will not hold its role again, so a copy queued here would send the notice
		// twice. These reasons are never a re-hold, and they are no reason this daemon does not
		// know: a positive match on the shared list the listener and notify.Publish both read
		// (roleholder), so the switch below logs every other reason it does not know
		// (unfamiliarReason). It logs at debug alone: at hundreds of unheld roles, anything louder
		// is a line every few hundred milliseconds about a state the executor already handles.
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

// noticeAnswered is what the listener's answer to one notice publish decides for its row:
// published is that answer, payload the row's own Notice, which gives the notice as it went out
// and the key of its row's marks (Notice.Published; the publish itself goes under
// Notice.PublishKey), and tree the snapshot the row was routed against.
//
// A publish the listener took writes one line naming the architect it reached (noticePublished).
//
// A delivery its architect's session did not confirm (504 `receipt_timeout`) is queued again as a
// copy of its own (reholdNotice). A holder that does not advertise the notice's delivery mode, and
// a forward the listener's own NATS grant denies, refuse every attempt until something outside
// this daemon changes, so each finishes undelivered with one log line rather than holding every
// later notice to that architect behind the fence. A holder only unresponsive — its session past
// the listener's live window and still inside its gone horizon — holds the role yet, so its notice
// is kept whole: no copy is spent and no slot of the re-hold schedule with it, and the row waits
// (wait.ErrWaiting), tried again on the outbox's backoff until the session's heartbeats land,
// which is what reaches a session stalled under box load once it answers again
// (dispatch://INFRA-392). That answer is logged as the wait it is, naming the holder and the
// state the listener reported it in: a session that will answer for itself is no failure of the
// row's, so it costs no error line per attempt, where a publish that did fail still costs one.
// A role no session holds is held for its architect while that architect's claim can hold it
// again, or while its claim has ended (no claim, failed or retired) and a start that brings it
// work is queued, or, with no claim, it has just made one (architectComing), and finishes
// undelivered once nobody will. The listener's refusal of the message itself
// (notify.ErrMessageRefused) is returned as the run's failure and ends the row at that run, with one
// ERROR line and no follow-up of the kind (messageRefused, permanentRefusal, finishRefused) but the
// record below. Any other failure is the row's, retried on its backoff. A notice of a pod that no
// path can read writes how each ending handled here that finishes its row ended on the store's
// record of that read (noReaderNoticeEnded), and its refused finish writes that the listener refused
// it (refusedNoReaderEnd); where the re-hold queues a copy, the copy writes the record when it ends,
// and where it queues none, the re-hold writes it (reholdNotice). A delivery
// writes nothing over a report of the same publish's failed forward that a re-hold already
// handled, since an earlier listener can send that report before its answer reaches this
// executor (noReaderNoticeDelivered).
func (r *outbox) noticeAnswered(ctx context.Context, row record.OutboxRow, payload record.Notice,
	tree treeSnapshot, architect claim.Token, published error,
) error {
	// Keep the key of the row's local marks (Notice.Published), not the key sent to the listener
	// (Notice.PublishKey). A copy queued after a retry must carry the notice that retry sent,
	// decoded from the row's first publish rather than recomposed from its queued payload.
	notice, key := payload.Published(row.ID)
	if first := row.FirstPublish; first != nil {
		// Into a value of its own: a decode onto the notice above would leave every field the kept
		// bytes do not name as the row's payload states it.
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
		// The architect has the catch-up and reads its whole context from it, so this attempt is
		// the wake the pacing held the row for, and the line it writes is written here: once for
		// the row, whatever the attempts before it met (wakeRan).
		if !payload.PacedAt.IsZero() {
			r.wakeRan(row, payload)
		}
		// The decisions the catch-up named and this row claims are told: the telling is recorded
		// under the key of its row (Notice.Published), before anything forgets them, and the settle
		// after this run forgets them, but for a kept approval that a text published under the key
		// withheld, which the delivery marked before that publish (toldKept, settleTold,
		// withheldKept).
		if payload.CatchUp != nil && payload.CatchUp.Kept != nil {
			return r.toldKept(ctx, tree.root.Key, key)
		}
		return r.noReaderNoticeDelivered(ctx, row, payload, reholdMark(key, payload.Resends))
	case errors.As(published, &notDelivered) && notDelivered.Reason == notify.ReasonReceiptTimeout:
		// The notice went out under the key of the row it copies, or of this row
		// (Notice.PublishKey). The copy takes over this row's claims on the decisions it names
		// (claims).
		source := cmp.Or(payload.ResendOf, row.ID)
		// Nothing woke the architect here — its session never took the notice — so the wake this
		// row is waits for the copy, and the copy carries the account the pacing gave this row to
		// write that one line with (record.Notice.WithPacingOf). The publish strips it again
		// (Notice.Published), and the copy's own next_at stays the re-send delay: the reservation
		// is spent, and what is carried over is the account of it the line reports. Without this
		// the copy publishes and no "supervise: wake ran" is written at all, so the operator's
		// own check neither counts that wake nor builds its window (scripts/wake-windows.py).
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
		// An architect whose claim has ended may still be coming: its start can be queued, as a
		// root's first start waits behind its branch row while that row's notice runs, and a failed
		// child architect starts again at its child's next phase start. Such a notice is held for
		// it (errNoticeWaits), never finished as delivered to nobody. The claim is read once above
		// and passed to both checks, so they judge one claim, and for a claim this daemon
		// supervises none of, a start that makes its claim after that read is the second read's to
		// see (architectComing).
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
	return fmt.Errorf("%w: %s holds no role for %s: %w", errNoticeWaits, architect, row.Issue, published)
}

// noReaderNoticeEnded writes how the notice row row of a pod no path can read ended for recipient,
// on the store's record of that read (store.EndNoReaderNoticeTx): outcome is store.NoReaderDelivered
// where the listener took the controller's publish, at this run's moment, or the reason the row
// ended undelivered. The architect's delivery is noReaderNoticeDelivered's, which a re-hold's
// report of the same publish fences. A notice of any other kind writes nothing. The record names
// the row the store queued with it, so a copy the re-hold queued (record.Notice.ResendOf) writes
// the record of the row it copies. The outbox deletes a row it finishes, so this record is the one
// word of how the notice ended that stays; a write that fails fails the run, and the row runs
// again. A row that waits writes nothing. A row whose copy is queued in its place, or that a
// re-hold ends with no copy, writes nothing here either: the re-hold clears the record while the
// copy waits, or writes how the notice ended (reholdNotice). The controller's row writes the
// controller's record (controllerNotice), never the architect's. A row the listener refused for the
// message itself writes its record in its refused finish's own transaction instead
// (refusedNoReaderEnd).
func (r *outbox) noReaderNoticeEnded(ctx context.Context, row record.OutboxRow, notice record.Notice, recipient store.NoReaderRecipient, outcome string) error {
	return r.noReaderRecordEnded(ctx, row.Issue, row.ID, notice, recipient, "", outcome)
}

// noReaderNoticeRow selects the record's original outbox row for a notice of a pod no path can
// read, and returns false for any other notice kind. A re-held copy names its original in ResendOf.
func noReaderNoticeRow(row int64, notice record.Notice) (int64, bool) {
	if notice.Kind != record.WorkspaceNoReaderNotice {
		return 0, false
	}
	return cmp.Or(notice.ResendOf, row), true
}

// refusedNoReaderOutcome starts the outcome refusedNoReaderEnd writes on the store's record of a
// read of a pod no path can read, for a notice whose message the listener refused for the message
// itself; the refusal, as the row keeps it, follows it.
const refusedNoReaderOutcome = "not delivered: the listener refused the message itself: "

// refusedNoReaderEnd selects the record write for a row whose message the listener refused
// (messageRefused, finishRefused). Only architect and controller notices are decoded.
// noReaderNoticeRow selects the original row, and noReaderRecordEndedTx writes the end for that
// row's recipient, as it does for ordinary endings. The outcome includes the refusal as the row
// and its ERROR line keep it (kept), with no moment of delivery. endRefusedNoReader runs the write
// before the delete in the finish's own transaction, under the runner, so both commit together or
// neither does. Other rows return no write.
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

// noReaderNoticeDelivered writes that the listener took the publish of row, the notice of a pod no
// path can read, unless a re-hold already handled a report of that same publish's failed forward
// (mark, which reholdNotice marks processed): an earlier listener can send that report before its
// HTTP answer reaches this executor, and the re-hold then queued a copy, whose record says no
// delivery while it waits, or wrote that the notice ended undelivered, and this answer overwrites
// neither. It reads the mark under the project barrier held exclusive, and a re-hold of such a
// notice marks and writes the record under it too, so the two commit one after the other: a
// report whose mark this read misses writes after this delivery, and its record stands. A notice
// of any other kind writes nothing.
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

// reholdMark is the processed mark of one publish of a notice, under the key of the row its publish
// names (record.OutboxKey, as record.Notice.Published gives it) and the copies sent before it: the
// mark reholdNotice takes for the report of that publish's failed forward, and
// noReaderNoticeDelivered reads.
func reholdMark(key string, resends int) string {
	return fmt.Sprintf("%s#%d", key, resends)
}

// reholdMarks is the namespace of the processed marks of reported failed forwards (reholdMark).
// reholdNotice and noReaderRecordEnded mark under it, and noReaderNoticeDelivered reads under it:
// that read finds a re-hold's mark only in the namespace the re-hold wrote it in.
const reholdMarks = "envoy-exception"

// noReaderRecordEnded ends notice in a transaction of its own. noReaderNoticeRow selects its
// original row, and noReaderRecordEndedTx writes outcome for recipient. A re-hold names the mark
// of the publish it answers (reholdNotice), marked processed in the same transaction, so a second
// report writes nothing over a later copy's end.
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

// noReaderRecordEndedTx writes outcome for recipient on the record of observed, in a transaction
// that holds the project barrier (store.EndNoReaderNoticeTx refuses any other). A delivery
// records this run's moment; an undelivered ending records none. A re-hold's mark is processed
// first in the same transaction, and a duplicate mark writes nothing. A missing record is logged
// only once the transaction commits (noReaderUnrecorded, pg.OnCommit).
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

// noReaderUnrecorded is the line of a write of how issue's notice row observed of a pod no path can
// read ended for recipient, as outcome, that found no record naming the row: the way back's delete
// of the records leaves none (store.EndNoReaderNoticeTx).
func (r *outbox) noReaderUnrecorded(issue string, observed int64, recipient store.NoReaderRecipient, outcome string) {
	r.log.Warn("outbox notice of a pod that no path can read names no record of that read", "row", observed, "issue", issue,
		"recipient", recipient, "outcome", outcome)
}

// noticePublished is the one line a notice the listener took writes: its kind, its issue, its row
// and the architect claim it reached, for a catch-up the generation it states, the launch it was
// written for and how many issues it lists, and for a close-wait notice the phase and the status
// of its issue the delivery read and the moment of that read (read). It is written on the attempt
// that publishes, so once per publish: a row that waited or failed before writes nothing for those
// attempts, and a copy a re-hold queues is a row of its own, which writes its own line when it
// publishes. It is how the daemon's log shows which architect each notice reached, a
// sub-architect's catch-up at its launch among them.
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

// reholdNotice queues reported's notice again after a publish its architect's session did not
// take: the publish, under the dedupe key of reported's row (record.Notice.PublishKey), went to the
// architect's role topic, the listener named reason, and recipient is the session it forwarded to
// ("" when it named none). It runs from a role-lane exception of an earlier listener (rehold) and
// from the 504 `receipt_timeout` answer of a confirmed publish route of a listener older than
// dispatch://INFRA-771, which this daemon still handles until that rollout finishes (a listener
// of this release answers `delivery_failed` instead). A session that
// stopped running but is still registered produced a receipt_timeout there: the listener
// forwarded to it
// and waited for a receipt that never came. So does the relaunch window, until the claim's agent
// has taken the Envoy role back. Every such failure is queued, a late receipt from the claim's own
// session too: a Go relaunch resumes the claim's session id, so a failure naming it cannot tell the
// stopped process from the relaunched one.
//
// The notice goes back through the executor as a new row of its issue, counted in its Resends,
// so it is routed, fenced and held as any notice is, and it is published under the dedupe key of
// the row it copies (Notice.PublishKey). Its Resends count changes the payload, so the listener
// does not treat the copy as a repeat of the original.
// A copy of a catch-up the pacing held carries that row's reserved moments, so that the publish
// which does reach the architect writes the one wake line (noticeAnswered); a copy an earlier
// listener's report queues carries none, and is owed none, because that publish was answered and
// wrote the line already.
// A copy is due at once when copyDueAtOnce says so, and otherwise after the next of
// noticeReholdDelays. It is queued again once per delay; the failure of its last copy is logged
// and queues nothing. Each published copy of a row is queued again once, marked processed under
// the row's local key and the copy's count: a publish whose 200 was lost is retried under the
// same key, an earlier listener reports each failed forward under a fresh event id, and during a
// rollout one publish can draw both a 504 from one listener and an exception from another, which
// queue one copy between them.
//
// The publish's row finishes once the listener answers, and an earlier listener reports a failed
// forward only after its receipt window (two seconds, longer while forwards queue behind others on
// its role lane). A notice to the same architect written before the copy is queued is not held
// behind the failed one, so it can arrive before the copy. A catch-up a newer one superseded
// (catchUpSuperseded) is not queued again: its copy would arrive after the fresh catch-up, so what
// it named is handed over to that fresh catch-up instead (workflow.Engine.HandOverKept, through
// supersededKept), the copy that would have carried its claims on never being written. Nor is
// a notice whose architect stopped with its finished tree (stoppedWithTree): nothing of the close
// is sent to it, and a person's spec decision such a notice reports goes to the controller instead
// (parkDecision), as does a notice of the issue pod's disk (tellControllerOfKeptPod). Those checks
// read the claim from memory, outside ApplyFact's lock, which the
// ready handler holds, so a copy can still lose the race to a ready; the notice executor checks
// again when it runs the row. An owner-step that is not queued again writes no end of its notice
// here: the row the executor runs ends it as it finishes (finishOwnerStep), and an earlier
// listener reports a failed forward only after that finish.
//
// A notice of a pod that no path can read has how it ended on the store's record of that read,
// under the row the store queued with it (observed). A re-hold that queues no copy, since the
// architect stopped with its finished tree or the copies are spent, writes there that the notice
// ended undelivered (noReaderRecordEnded). An earlier listener reports a failed forward after its
// answer to the publish wrote delivered (noticeAnswered), so that write goes over the delivery. The
// write marks the publish processed under the mark a copy is queued under, so a second report of
// the same publish writes nothing over the end a later copy wrote. A re-hold that queues a copy
// clears the record in the same transaction (store.ReopenNoReaderNoticeTx), so the record says no
// delivery while the copy waits, and the copy writes it when it ends.
//
// It runs too from a stored notice that says the message was lost (settleStoredNotice), inside that
// notice's fact transaction: each of its transactions joins that one, so the copy commits with the
// notice's processed mark, and each of its lines is written once that transaction commits
// (onceCommitted). A read state the report or the notice carries (reportedNotice.readState) is
// named beside the reason on each of its lines, and selects nothing.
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
	if held.ProjectReleased() || !holdsRole(held) {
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
			// Each line here takes its attributes as arguments, never a spread []any: the
			// architecture check's walk (scripts/e2e/lib/role-proof, elemNode) reads a spread []any
			// as every value of that element type the program holds, a socket among them, which a
			// synctest test that reaches the line would then hold.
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
	// The re-hold is its own transaction, so it owns the commit hook the row's write registers
	// (projectRecords, pg.OnCommit), as ApplyFact does for a fact's rows, and the hook that
	// logs the copy it queued. A no-reader notice's re-hold re-opens its record, which takes the
	// barrier (store.ReopenNoReaderNoticeTx), so it runs under the runner, exclusive, and its body
	// alone re-opens; the re-hold of any other notice takes no barrier and cannot reach the re-open.
	// markPublish answers whether the re-hold goes on: a superseded catch-up and a publish marked
	// already write nothing more.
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
	// queue writes the copy. A copy of a catch-up whose row still claims decisions (the confirmed
	// route's answer, in the row's own run) takes those claims over before the row finishes and its
	// deletion releases them, so no other start or catch-up names what the copy will.
	queue := func(ctx context.Context, tx pgx.Tx) error {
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
		// The copy this re-hold would have queued is the only thing that would have taken the row's
		// claims on (MoveKeptClaims), so what the row named is handed over here exactly as a
		// superseded catch-up's own ending hands it over (supersededKept): unclaimed, and named at
		// once by a fresh catch-up while the root has an architect to tell. Only a root's catch-up
		// names kept decisions, and it is enqueued on the root whose tree it states
		// (workflow.QueueCatchUp), so the row's issue is that root. The hand-over is its own
		// transaction, after this one: a receipt timeout marks no telling, so the told check
		// supersededKept makes answers no here unless an earlier run of this row published.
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

// endNotice ends reported's notice undelivered and queues no copy of it, the publish under the
// dedupe key of reported's row having drawn reason: the last copy of a re-hold whose copies are
// spent (reholdNotice), and a stored notice that says the message expired or its recipient refused
// it (settleStoredNotice). One warning line, line, says why once its transaction commits
// (onceCommitted), with the same fields either way, the read state the report or the notice
// carries named beside the reason. No copy carries a catch-up's claims on now, so what it named is
// handed over rather than left to the row's deletion (spentKept): while the root has an architect
// to hear it, a fresh catch-up of that architect's launch claims and names it; while it has none
// (lingering, out of the workflow, waiting for its slot), nothing is written and the decisions
// wait KEPT for the root's next start or ready to name (CatchUpTheTreesOwed). A notice of a pod
// that no path can read has outcome written on the store's record of that read
// (noReaderRecordEnded), under the mark of the publish a copy would have been queued under.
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

// issueTree is the root of the tree of issue, as recorded, and whether that tree lingers or has
// closed. An issue that is not recorded has no tree to finish. The read is a read-only
// transaction of its own, but inside a stored notice's fact transaction (settleStoredNotice), which
// a read-only transaction cannot join: there it reads in that transaction.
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

// catchUpSuperseded says whether a newer catch-up than catchUp exists for its architect, the
// architect of the catch-up's own issue: held, that claim as this daemon supervises it, has said it
// is ready at a later launch than the one catchUp was written for, and that launch's ready wrote
// one (workflow's claimReady), queued or delivered; or issue, the catch-up's own issue as recorded
// now, is at a later generation — a root re-admitted, or a child re-entered — whose start writes
// one, whether it finds the claim running or relaunches it. Neither holds for a catch-up that may
// be the architect's only one: a claim relaunching or not yet ready has had no later ready, and
// one its later ready will write drops the queued copy. The newer catch-up was composed from what
// nobody claimed, so the superseded one's decisions are its own to hand over rather than leave
// with its row (the outbox's notice, workflow.Engine.HandOverKept).
func catchUpSuperseded(catchUp record.CatchUp, held supervise.Claim, issue *record.Issue) bool {
	if supervise.SaidReady(held.State) && held.Generation > catchUp.Launch {
		return true
	}
	return issue != nil && issue.Generation > catchUp.Generation
}

// copyDueAtOnce says whether the next copy of a notice is due at once, given held, the architect's
// claim as this daemon supervises it (the zero Claim when it does not), resends, the copies of the
// notice already sent, and recipient, the session the report (or the listener's 504 answer, as its
// holder) names. A copy is due at once when the architect's agent has said it is ready
// (supervise.SaidReady), and it is the first copy or its report names a session other than the
// one the claim is ready on: that ready has passed, so no release (releaseWaiting) would make the
// copy due, and every later notice to the architect would wait behind it. The first covers a
// relaunch that reported ready inside the receipt window; a later copy that failed on another
// session went where the role no longer is. A later copy whose report names no session (the
// listener names none for no_holder, or when it could not read the holder) says nothing about
// where the role went. It waits its delay, as does a later copy that failed on the claim's own
// ready session and every copy while the claim has not reported ready, so a claim that reads live
// while its session hears nothing (a reconnecting connection, a death the supervisor has not seen)
// keeps the notice for the whole schedule instead of spending its copies in seconds.
func copyDueAtOnce(held supervise.Claim, resends int, recipient string) bool {
	if !supervise.SaidReady(held.State) {
		return false
	}
	return resends == 0 || recipient != "" && !held.HoldsSession(recipient)
}

// reportedNotice is the notice a failed publish was, as exceptionNotice reads it from a report or
// the notice executor knows it when the listener answers: its issue, the notice as it was
// published, the outbox row its dedupe key names and that row's created_at (the zero time for a
// key of a release before, which names none), and the architect whose role topic it went to.
type reportedNotice struct {
	issue     string
	notice    record.Notice
	row       int64
	createdAt time.Time
	architect claim.Token
	// claims is the outbox row still running that claims the decisions the notice names (the
	// confirmed route's answer, in the row's own run), 0 when that row has already finished (an
	// earlier listener's report).
	claims int64
	// readState is the report's read state as its writer wrote it
	// (listenerwire.RoleLaneException.ReadState): nil where it wrote none, and a present value,
	// the empty string among them, kept verbatim. It is named beside the reason on the line of
	// the notice's outcome, never inside the notice, and decides nothing.
	readState *string
}

// exceptionNotice reads the notice a report is about: a publish of this daemon's outbox to the
// role topic of an architect of this project, in either form of
// the lane's name (the role alone, or this daemon's Dispatch project and then the role), whose
// summary is the executor's own "<kind> on <issue>" for an issue of this project and whose payload
// is that notice. The lane's token is an architect's where the agent it ends in is the architect
// (claim.Token.Cut), never by its last word: a role of an owner's plan may be named `x-architect`,
// and its token ends as an architect's does. The dedupe key names a row of this store where the
// store kept it as a key it published a notice under (store.KeepPublishedNoticeKey), its row's id
// and created_at: the row is gone by the time a listener reports, and a store made afresh,
// restored or cloned counts its ids on from a number another store's daemon published under. A key
// of a release before names the id alone (record.ParseOutboxKey), and is this store's. ok is false
// for a report about anything else, a lane of another project and a key this store did not
// publish among them.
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
	return reportedNotice{issue: issue, notice: notice, row: row, createdAt: createdAt, architect: architect, readState: exception.ReadState}, true, nil
}

// onceCommitted runs fn once the transaction ctx carries commits (pg.OnCommit), and at once on a
// context no transaction scopes. A stored notice is settled inside its fact transaction
// (settleStoredNotice), so a line of its outcome is written by the commit that applies it, and once
// however often a transaction that rolled back is tried again; a report of an earlier listener
// (rehold) runs in no transaction, so its lines are written as it is read.
func onceCommitted(ctx context.Context, fn func()) {
	if pg.CommitScoped(ctx) {
		pg.OnCommit(ctx, fn)
		return
	}
	fn()
}

// unfamiliarReason logs a report or a stored notice whose reason this daemon does not know, a
// later writer's, once (onceCommitted): the reason, the original message's dedupe key, the read
// state where the writer gave one, then idKey and id, which name the report. Nothing else is done
// with it: no copy is queued and nothing ends, and its caller returns no error, so a stored notice
// is acknowledged and the next one on the durable proceeds.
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

// The reasons a stored notice gives for a message Envoy kept and did not deliver
// (intake.KeptNotice): lost, expired, or refused by the session it reached. Envoy's
// bus.KeptExpiryFinalReasonLost, KeptExpiryFinalReasonExpired and
// KeptExpiryFinalReasonRecipientRefused name them, which this module cannot import.
const (
	storedLost             = "lost"
	storedExpired          = "expired"
	storedRecipientRefused = "recipient_refused"
)

// settleStoredNotice applies a notice Envoy stored for this project's daemon (intake.KeptNotice)
// inside its fact transaction, which marked the notice's complete id processed before it
// (intake.ApplyFact): the notice applies once by that id, however often it is delivered, and its
// effect commits before its message is acknowledged. As a report of an earlier listener does
// (rehold), it acts only on a notice of this daemon's outbox to an architect of this project
// (exceptionNotice), and it decides by the notice's reason alone:
//
//   - lost: the message is queued again as a forward that failed is (reholdNotice), with its
//     copies, their delays and the line of the copy it queues;
//   - expired, recipient_refused: the notice ends as the last copy of a re-hold ends (endNotice),
//     with no copy and one warning line;
//   - any other reason, a later writer's: one line names it (unfamiliarReason), and nothing else
//     is done; the fact commits, so the message is acknowledged and the next notice proceeds.
//
// A notice of a reason it knows about any other send of this daemon's own writes one warning line
// and applies nothing (unsettledOwnSend).
//
// The read state the notice carries never selects an outcome: absent, `unknown`, a value this
// daemon does not know and the empty string all take the reason's, a notice an import or a
// recovery left uncertain the same as any other, and a present value is named beside the reason
// on the outcome's line.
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

// daemonKeyPrefixes open the dedupe keys this daemon sends role messages under: an outbox row's
// (record.OutboxPublishKey, and record.OutboxKey of a release before it), the answer loop's
// (answerloop's answerDedupePrefix) and an update ask's (record.UpdateAskKey). A stored notice's
// body keeps the key of the message as the daemon sent it, so the key begins with one.
var daemonKeyPrefixes = []string{"legion-outbox:", "legion-answer:", "legion-update-ask:"}

// unsettledOwnSend logs, once (onceCommitted), a stored notice of a reason the daemon knows that
// exceptionNotice does not settle and whose dedupe key is of this daemon's own send
// (daemonKeyPrefixes): an outbox notice to the controller or another lane, an answer, an update ask,
// or an architect's notice whose key is past store.PublishedNoticeKeyRetention. Only an architect's
// notice within that retention is queued again, so this one applies nothing. The line names the
// dedupe key, the reason and the lane, the issue and kind where the summary names them as the
// outbox's notices do, the read state where its writer gave one, and the notice's complete id. A
// notice of any other key, or of a reason the daemon does not know, writes nothing.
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

// storedNotices is the workflow's handler of the notices Envoy stores for this daemon, which the
// intake's kept durable delivers (intake.KeptNotice): it settles each through the workflow's outbox
// inside the notice's fact transaction (outbox.settleStoredNotice), and passes over every other
// fact. The handlers are built before the outbox is attached (workflowRuntime.attach), and the
// consumers run only after it; a notice the outbox could not reach yet fails, and its message is
// delivered again.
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

// releaseWaiting makes due at once every notice waiting for a later attempt that goes to one of
// architects now (noticeArchitect), once their claims are ready: each agent said it can be
// prompted (supervise.SaidReady), having booted or taken its Envoy role back. A boot's ready comes
// before the name — the session claims its role at its first turn — so a notice this releases, and
// the catch-up that same ready writes, can still be refused no_holder and wait the outbox's own
// backoff (fault.Backoff, one second doubling to a cap of 64) until the name is taken. What
// the release ends is the wait for the architect, not the wait for the role. That covers a copy
// waiting out its re-send delay, whichever session it failed on (a Go relaunch resumes the
// claim's session file, so the relaunched agent registers the very session id the stopped one
// had), and a notice held on the outbox's backoff while nobody held the role. A copy waiting
// minutes for a stopped session's registration to lapse would otherwise hold back every later
// notice to that architect behind the fence, after the architect is back. Released, the notices
// go in the order they were written, ahead of the ones behind them. The waiting notices and their
// trees are one repeatable read, each tree read once; the fence is not read, since a release only
// makes a notice due and its send still passes the fence.
//
// A catch-up the wake pacing still holds to its turn is left where it stands: its wait is not the
// architect being away — the architect is running, which is why a start wrote a catch-up instead
// of launching one — but the turn the operator's rate gave this wake, and a ready that pulled it
// forward would let a whole restart's worth of catch-ups out in the minute the first architect
// reported ready, which is the wave the pacing exists to spread. What is held back is the row
// whose reserved moment is still ahead of now (record.Notice.PacedAt), not every row the pacing
// ever marked: a catch-up whose turn came and whose attempt then failed waits on a backoff of its
// own, and that wait is one a ready releases like any other, since the pacing has had its say.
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
	// The release is its own transaction, so it owns the commit hooks the expedites register
	// (projectRecords, pg.OnCommit), each released notice's lane woken once they commit, and the
	// hook that logs the release.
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
