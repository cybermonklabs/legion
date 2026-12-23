package daemon

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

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
// and applies nothing (unsettledOwnSend); one of a reason it does not know about such a send writes
// nothing.
//
// The read state the notice carries never selects an outcome: absent, `unknown`, a value this
// daemon does not know and the empty string all take the reason's, a notice an import or a
// recovery left uncertain the same as any other, and a present value is named beside the reason
// on the outcome's line as the writer wrote it (intake.KeptNotice.ReadState).
func (r *outbox) settleStoredNotice(ctx context.Context, stored intake.KeptNotice) error {
	if r.supervisor == nil {
		return errors.New("stored notice settlement has no claim supervisor")
	}
	// The fact's strings reach this handler under the store's text rule, which the read state, named
	// on a line and stored nowhere, does not need.
	stored.Exception.ReadState = stored.ReadState()
	reported, ok, err := r.exceptionNotice(ctx, stored.Exception)
	if err != nil {
		return fmt.Errorf("read whether this daemon published the notice of stored notice %s: %w", stored.ID, err)
	}
	switch reason := stored.Exception.Reason; {
	case reason != storedLost && reason != storedExpired && reason != storedRecipientRefused:
		if ok {
			r.unfamiliarReason(ctx, stored.Exception, "notice", stored.ID)
		}
		return nil
	case !ok:
		r.unsettledOwnSend(ctx, stored)
		return nil
	case reason == storedLost:
		return r.reholdNotice(ctx, reported, reason, stored.Exception.RecipientSession)
	default:
		return r.endNotice(ctx, reported, reason, "outbox notice ended undelivered: Envoy reported it "+reason,
			fmt.Sprintf("not delivered: its stored notice ended it (%s)", reason))
	}
}

// unsettledOwnSend logs, once (onceCommitted), a stored notice of a reason the daemon knows that
// exceptionNotice does not settle and whose dedupe key is of this daemon's own send
// (record.IsDaemonSendKey): an outbox notice to the controller or another lane, an answer, an
// update ask, or an architect's notice whose key is past store.PublishedNoticeKeyRetention. Only an
// architect's notice within that retention is queued again, so this one applies nothing. The line
// names the dedupe key, the reason and the lane, the issue and kind where the summary names them as
// the outbox's notices do, the read state where its writer gave one, and the notice's complete id.
// A notice of any other key writes nothing.
func (r *outbox) unsettledOwnSend(ctx context.Context, stored intake.KeptNotice) {
	exception := stored.Exception
	if !record.IsDaemonSendKey(exception.DedupeKey) {
		return
	}
	kind, issue, named := parseNoticeSummary(exception.PayloadSummary)
	onceCommitted(ctx, func() {
		log := r.readStateLog(exception.ReadState)
		if named {
			log = log.With("issue", issue, "kind", kind)
		}
		log.Warn("stored notice of this daemon's own send that it does not settle: nothing is queued again and nothing ends",
			"key", exception.DedupeKey, "reason", exception.Reason, "lane", exception.OriginalTopic, "notice", stored.ID)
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
