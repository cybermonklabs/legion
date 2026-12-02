package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// The delivery sweep (INFRA-258). A write that delivers to sessions - a send to one session, the
// live view's model and thinking switch, a broadcast's recipients, an issue message to a session,
// a comment's and a document comment's mentions, and a retry from an agent card - commits each
// attempt claimed, with its delivery intent, and sends nothing: the outbox relays the intent
// (dispatch://INFRA-7343). This sweep sends nothing either. The relay is the one sender of this
// build, and an attempt left pending by a build before the delivery intents - its claim lapsed
// and nothing coming for it - is adopted by the outbox's intent pass, which gives it the intent
// it has none of and relays that (adoptOldBuildAttempts in internal/dispatch/outbox). What is
// left here is the two settle passes: the owed attempts nothing can send, and the ones a later
// attempt of their mention superseded.
//
// An attempt is owed when it is its message's latest attempt, or its mention's to send still -
// no later attempt of that mention stands in its place, every later one having failed
// (model.MentionAttemptStandsSQL) - and it is pending, its claim lapsed, and opened over a lease
// ago: every attempt a write opens commits claimed, and the relay renews that claim on the
// attempt and on its intent while it holds the intent (renewPendingIntentClaims in
// internal/dispatch/outbox), so no attempt a live relay holds is owed. owedCommentAttempt and
// owedMessageAttempt spell that, for the passes here and for the adoption's own reads.
//
// An owed attempt nothing can send is settled instead: a comment mention attempt whose
// comment no longer holds its mention, and one whose document is no longer a project's, which the
// comment's owner check refuses for good (ownerStatus). A closed issue is not one of them: a
// message and a comment on a closed issue are delivered like any other (lockIssue,
// lockedCommentAllowingClosed), so an attempt stranded on an issue that closed under it is
// relayed, not settled. A settle fails the attempt with its cause and appends the receipt its row
// owes, in a transaction of its own that takes the owner's lock first and judges the cause again
// under it, so a comment that holds its mention again keeps its attempt owed. A document-gone
// attempt has no owner left to take that lock or that receipt, so its settle fails and the pass
// logs it. The adoption leaves every such attempt to these passes, so neither crowds the other.
//
// A pending mention attempt a later attempt of its mention has already delivered the comment in
// the place of is settled too, superseded rather than relayed: the lane that stood down from it
// gave its claim back and binds to it no more, and the adoption takes only the attempts that
// stand, so without this pass it would stay pending for good (settleSupersededMentions).
//
// The old build's own senders (resumeOwedDelivery, deliverMessageResuming,
// deliverResolvedCommentMention and the mention sender) stay for the reply and delete paths and
// for the two-build window, where the build before this one runs its own sweep against the same
// database; dispatch://INFRA-7180's own pull request deletes them once a release carries this
// one. Every one of them takes a claim-free attempt alone (model.DeliveryClaimFreeSQL), so none
// of them touches an attempt this build's relay holds.

// deliverySweepBatch bounds how many attempts one pass settles, so a pass after a crash that
// stranded many is bounded too; the rest are the next pass's. Each settle pass reads in batches
// of it until none is left.
//
// It also bounds how long a pass can take, and so how long the suggestion-outcome sweep's lease
// is held while it runs. A pass sends nothing now - the outbox's relay is this build's one
// sender - so each of its attempts is one short transaction, and the bound is what keeps a
// backlog of them from holding that lease for a whole pass of its own.
const deliverySweepBatch = 100

// sweepBatchSize is the batch one pass of the delivery sweep reads of each kind: deliverySweepBatch
// on every server the deployment builds, since register sets no sweepBatch, and whatever a test
// set otherwise.
func (s *server) sweepBatchSize() int { return cmp.Or(s.sweepBatch, deliverySweepBatch) }

// The causes an owed attempt nothing can send is settled with (settleUndeliverable).
const (
	undeliverableDocumentGone = "not sent: the document is gone"
	undeliverableMentionGone  = "not sent: the comment no longer mentions this target"
)

// What an owed attempt is, spelled once for the reads that send it and the ones that settle it.
// Each reads the attempt row as d; owedCommentAttempt carries its own window
// (model.MentionSweepWindow), and an owed message attempt is the server's (owedMessageAttempt). A
// var block, not a const one, because each is built from the claim lease's interval at init.
var (
	// owedCommentAttempt is model.OwedMentionAttemptSQL, built from the same lease the outbox's
	// split of a pending attempt reads (model.MentionResumedSQL, which counts beside the attempts
	// a relay adopts every attempt past that lease that is not abandoned - one queued behind a
	// held lane, whose sender writes its claim again, and one a later attempt overtook while its
	// sender holds it, which that sender sends or settles when its lane reaches it). So the
	// outbox holds a session's copy back for every attempt a send is still coming for, an
	// adopted one and a live sender's alike, and waits on no attempt longer than this lease;
	// one no send is coming for while it reads so counts abandoned (model.MentionAbandonedSQL) -
	// the attempt a lane stood down from among them, for as long as the attempt that overtook it
	// is pending - and the outbox publishes that copy rather than waiting on it. Should that
	// overtaking attempt then fail, the stood-down attempt stands again and is the relay's to adopt.
	owedCommentAttempt = `d.state = 'pending' and ` + model.OwedMentionAttemptSQL("d")
	// supersededCommentAttempt holds for a pending mention attempt a later attempt of the same
	// mention has delivered the comment in the place of (model.MentionAttemptDeliveredLaterSQL)
	// and no sender holds. Nothing sends it, since only the attempts that stand are adopted,
	// so this sweep settles it superseded instead (settleSupersededMentions).
	supersededCommentAttempt = `d.state = 'pending' and ` + model.DeliveryClaimFreeSQL +
		` and ` + model.MentionAttemptDeliveredLaterSQL("d")
	// commentAttemptMentionGone holds for an attempt whose comment no longer holds its mention.
	commentAttemptMentionGone = `not exists (
		select 1 from comment_mentions cm where cm.comment_id = d.comment_id and cm.target = d.target
	)`
	// commentAttemptDocumentGone holds for an attempt whose comment's document is no longer a
	// project's, which is how an owner check refuses a document comment's delivery for good
	// (ownerStatus). A closed issue is not one of these: a comment on a closed issue is
	// delivered like any other.
	commentAttemptDocumentGone = `not exists (
		select 1 from comments c
		where c.id = d.comment_id and (
			c.issue_key is not null
			or exists (select 1 from artifacts a where a.id = c.artifact_id and a.issue_key is null)
		)
	)`
	// owedKeyedSend is every keyed send whose key's holder is gone - it never answered, and its
	// lease lapsed or was released - with a targeted message and no attempt at all: the key as k,
	// its message as m, $1 the key's lease and $2 IdempotencyKeyTTL, in seconds. Its first two
	// conditions are the predicate of request_keys_owed_sends (migration 0137), the partial index
	// that keeps this read to the keyed sends still in flight.
	owedKeyedSend = `from request_keys k
		join messages m on m.id = (k.recovery ->> 'message_id')::uuid
		where k.recovery ? 'message_id' and k.status is null
		  and (k.leased_at is null or k.leased_at < now() - make_interval(secs => $1))
		  and k.created_at > now() - make_interval(secs => $2)
		  and m.target is not null
		  and not exists (select 1 from message_deliveries d where d.message_id = m.id)`
	// owedKeyedSendsQuery reads the keyed sends the sweep opens a first attempt for, oldest first,
	// $3 at a time.
	owedKeyedSendsQuery = `select m.id::text, k.recovery ->> 'delivery' ` + owedKeyedSend + `
		order by k.created_at
		limit $3`
)

// owedMessageAttempt is what an owed message attempt is, read as d, with $1 DeliveryDuplicateWindow
// in seconds: its message's latest attempt, pending, its claim lapsed (messageClaimFreeSQL), and
// opened more than that lapse ago and less than the window ago. Both ages are judged by this
// server's lapse of a message's claim (messageClaimLapseInterval): model.DeliveryClaimLapse on
// every server the deployment builds, and a test's own where it set one.
func (s *server) owedMessageAttempt() string {
	return `d.state = 'pending' and ` + s.messageClaimFreeSQL() + `
		and d.created_at < now() - ` + s.messageClaimLapseInterval() + `
		and d.created_at > now() - make_interval(secs => $1)
		and d.attempt = (select max(attempt) from message_deliveries l where l.message_id = d.message_id)`
}

// owedDelivery is one attempt the old build's sweep resumes, bound to its number: a message's,
// or a comment mention's.
type owedDelivery struct {
	messageID string
	attempt   int
	delivery  string
	// requestedBy is who asked for the message attempt, nil for one the write opened before any
	// row recorded a requester; the attempt's own receipt names them.
	requestedBy *model.Actor
	commentID   string
	target      string
}

// resumeOwedDeliveries is one pass of the delivery sweep: it settles every owed attempt nothing
// can send and every attempt a later attempt of its mention superseded, and sends nothing. The
// attempts that can be sent are the outbox relay's: the intent its write committed, or, for one
// an older build left with no intent, the intent the relay's intent pass adopts it with
// (adoptOldBuildAttempts in internal/dispatch/outbox). Only a read fails the pass; an attempt it
// could not settle is logged and left to the next pass.
func (s *server) resumeOwedDeliveries(ctx context.Context) error {
	if s.deps.Envoy == nil {
		return nil
	}
	s.detached.start()
	defer s.detached.done()
	if err := s.settleUndeliverable(ctx); err != nil {
		return err
	}
	return s.settleSupersededMentions(ctx)
}

// resumeOwedDelivery sends one owed attempt, bound to its number and holding no claim of its
// own: the sender of the build before the delivery intents, which this build's sweep no longer
// calls (resumeOwedDeliveries) and dispatch://INFRA-7180's own pull request deletes. An attempt
// a live sender took in the meantime, or
// that settled, is left as it is, and no attempt of the sweep's own is opened. A mention attempt
// whose session must take an earlier event of the comment's owner first, or whose read of that
// rule failed (mentionHeldForOrder), is handed, under the claim the send took, to this process's
// mention sender, whose lane for that session sends it once the outbox has sent that event.
func (s *server) resumeOwedDelivery(ctx context.Context, owed owedDelivery) error {
	if owed.commentID != "" {
		comment, err := s.loadComment(ctx, s.deps.Store.Pool, owed.commentID)
		if err != nil {
			return err
		}
		created, err := s.loadCommentCreatedEvent(ctx, s.deps.Store.Pool, comment)
		if err != nil {
			return err
		}
		_, held, err := s.deliverResolvedCommentMention(ctx, comment, created,
			ResolvedMention{Target: owed.target, Delivery: owed.delivery}, comment.Author,
			attemptClaim{attempt: owed.attempt}, s.newTakeoverRetry())
		if held != nil {
			s.mentions.enqueue(ctx, held.send(created, comment.Author, s.newTakeoverRetry()))
		}
		return err
	}
	message, err := s.loadMessage(ctx, s.deps.Store.Pool, "", owed.messageID)
	if err != nil {
		return err
	}
	actor := message.Author
	if owed.requestedBy != nil {
		actor = *owed.requestedBy
	}
	if _, err := s.deliverMessageResuming(ctx, message, owed.delivery, actor, nil, owed.attempt); err != nil &&
		!errors.Is(err, errAttemptNotPending) {
		return err
	}
	return nil
}

// owedDeliveries reads what the old build's sweep resumed: the owed message attempts, the first
// attempt of every keyed send that has none, and the owed comment mention attempts, oldest
// first, less every one settleUndeliverable settles. This build's pass reads none of them - the
// relay's adoption takes the attempts that can be sent - and it stays for the build before this
// one, which dispatch://INFRA-7180's own pull request deletes with its sender.
func (s *server) owedDeliveries(ctx context.Context) ([]owedDelivery, error) {
	window := contracts.DeliveryDuplicateWindow.Seconds()
	var owed []owedDelivery
	rows, err := s.deps.Store.Pool.Query(ctx, `
		select d.message_id::text, d.attempt, d.delivery, d.requested_by
		from message_deliveries d
		where `+s.owedMessageAttempt()+`
		order by d.created_at
		limit $2
	`, window, s.sweepBatchSize())
	if err != nil {
		return nil, fmt.Errorf("read the owed message attempts: %w", err)
	}
	messages, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (owedDelivery, error) {
		var delivery owedDelivery
		var requestedBy []byte
		if err := row.Scan(&delivery.messageID, &delivery.attempt, &delivery.delivery, &requestedBy); err != nil {
			return owedDelivery{}, err
		}
		if requestedBy != nil {
			delivery.requestedBy = &model.Actor{}
			if err := json.Unmarshal(requestedBy, delivery.requestedBy); err != nil {
				return owedDelivery{}, fmt.Errorf("decode delivery requester: %w", err)
			}
		}
		return delivery, nil
	})
	if err != nil {
		return nil, fmt.Errorf("read the owed message attempts: %w", err)
	}
	owed = append(owed, messages...)

	rows, err = s.deps.Store.Pool.Query(ctx, owedKeyedSendsQuery,
		s.keyLease().Seconds(), contracts.IdempotencyKeyTTL.Seconds(), s.sweepBatchSize())
	if err != nil {
		return nil, fmt.Errorf("read the keyed sends with no attempt: %w", err)
	}
	unattempted, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (owedDelivery, error) {
		delivery := owedDelivery{attempt: 1}
		err := row.Scan(&delivery.messageID, &delivery.delivery)
		return delivery, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the keyed sends with no attempt: %w", err)
	}
	owed = append(owed, unattempted...)

	rows, err = s.deps.Store.Pool.Query(ctx, `
		select d.comment_id::text, d.target, d.attempt, d.delivery
		from comment_deliveries d
		where `+owedCommentAttempt+`
		  and not `+commentAttemptMentionGone+` and not `+commentAttemptDocumentGone+`
		order by d.created_at
		limit $1
	`, s.sweepBatchSize())
	if err != nil {
		return nil, fmt.Errorf("read the owed comment mention attempts: %w", err)
	}
	comments, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (owedDelivery, error) {
		var delivery owedDelivery
		err := row.Scan(&delivery.commentID, &delivery.target, &delivery.attempt, &delivery.delivery)
		return delivery, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the owed comment mention attempts: %w", err)
	}
	return append(owed, comments...), nil
}

// undeliverableAttempt is one owed comment mention attempt nothing can send, and the cause it is
// settled with.
type undeliverableAttempt struct {
	attempt   int
	commentID string
	target    string
	cause     string
}

// settleUndeliverable settles every owed attempt nothing can send, reading a batch (sweepBatchSize) of
// them at a time until a read comes back short, or a round settles none of what it read. An
// attempt it cannot settle is logged and left out of what the pass sends all the same.
func (s *server) settleUndeliverable(ctx context.Context) error {
	total := 0
	for {
		undeliverable, full, err := s.undeliverableDeliveries(ctx)
		if err != nil {
			return err
		}
		settled := 0
		for _, attempt := range undeliverable {
			done, err := s.settleUndeliverableMention(ctx, attempt)
			if err != nil {
				slog.Error("dispatch: settle an owed delivery nothing can send", "comment", attempt.commentID,
					"target", attempt.target, "attempt", attempt.attempt, "error", err)
				continue
			}
			if done {
				settled++
			}
		}
		total += settled
		if !full || settled == 0 {
			if total > 0 {
				slog.Info("dispatch: settled owed deliveries nothing can send", "attempts", total)
			}
			return nil
		}
	}
}

// settleSupersededMentions settles superseded every pending mention attempt a later attempt of
// its mention has already delivered the comment in the place of and no sender holds
// (supersededCommentAttempt), reading a batch (sweepBatchSize) at a time until a read comes back short
// or a round settles none of what it read. Three paths leave one: a lane that stood down from an
// attempt while a Retry was in flight that then landed, the sender of that Retry failing to
// settle it (supersedeOvertakenAttempts), and a reply that turned that Retry's failed attempt
// into a sent one (replyComment). Nothing binds to such an attempt again - only the attempts
// that stand are adopted, and a keyed repeat requeues only a mention with a single attempt - so
// without this pass it would stay pending for good. An attempt it cannot settle is logged and
// left to the next pass.
func (s *server) settleSupersededMentions(ctx context.Context) error {
	total := 0
	for {
		rows, err := s.deps.Store.Pool.Query(ctx, `
			select `+commentDeliveryColumns+`
			from comment_deliveries d
			where `+supersededCommentAttempt+`
			order by d.created_at
			limit $1
		`, s.sweepBatchSize())
		if err != nil {
			return fmt.Errorf("read the superseded comment mention attempts: %w", err)
		}
		overtaken, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.CommentDelivery, error) {
			return scanCommentDelivery(row)
		})
		if err != nil {
			return fmt.Errorf("read the superseded comment mention attempts: %w", err)
		}
		settled := 0
		for _, attempt := range overtaken {
			done, err := s.settleSupersededMention(ctx, attempt)
			if err != nil {
				slog.Error("dispatch: settle a comment mention attempt a later attempt superseded",
					"comment", attempt.CommentID, "target", attempt.Target, "attempt", attempt.Attempt, "error", err)
				continue
			}
			if done {
				settled++
			}
		}
		total += settled
		if len(overtaken) < s.sweepBatchSize() || settled == 0 {
			if total > 0 {
				slog.Info("dispatch: settled comment mention attempts a later attempt superseded", "attempts", total)
			}
			return nil
		}
	}
}

// settleSupersededMention settles one attempt superseded, through the settle every supersede goes
// through (supersedeCommentDelivery), and reports whether it is settled: one a sender claimed
// since, or that settled meanwhile, is left as it stands. The comment's author is the actor, as
// it is for every other attempt this sweep settles (settleUndeliverableMention).
func (s *server) settleSupersededMention(ctx context.Context, attempt model.CommentDelivery) (bool, error) {
	comment, err := s.loadComment(ctx, s.deps.Store.Pool, attempt.CommentID)
	if err != nil {
		return false, err
	}
	settled, err := s.supersedeCommentDelivery(
		ctx, comment, attempt, comment.Author, attemptClaim{attempt: attempt.Attempt})
	if err != nil {
		return false, err
	}
	return settled.State != "pending", nil
}

// undeliverableDeliveries reads, oldest first, up to a batch (sweepBatchSize) of the owed comment
// mention attempts nothing can send, and whether that read filled its batch.
func (s *server) undeliverableDeliveries(ctx context.Context) ([]undeliverableAttempt, bool, error) {
	rows, err := s.deps.Store.Pool.Query(ctx, `
		select d.comment_id::text, d.target, d.attempt, `+commentAttemptMentionGone+`
		from comment_deliveries d
		where `+owedCommentAttempt+`
		  and (`+commentAttemptMentionGone+` or `+commentAttemptDocumentGone+`)
		order by d.created_at
		limit $1
	`, s.sweepBatchSize())
	if err != nil {
		return nil, false, fmt.Errorf("read the undeliverable comment mention attempts: %w", err)
	}
	mentions, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (undeliverableAttempt, error) {
		var attempt undeliverableAttempt
		var gone bool
		if err := row.Scan(&attempt.commentID, &attempt.target, &attempt.attempt, &gone); err != nil {
			return undeliverableAttempt{}, err
		}
		attempt.cause = undeliverableDocumentGone
		if gone {
			attempt.cause = undeliverableMentionGone
		}
		return attempt, nil
	})
	if err != nil {
		return nil, false, fmt.Errorf("read the undeliverable comment mention attempts: %w", err)
	}
	return mentions, len(mentions) == s.sweepBatchSize(), nil
}

// settleUndeliverableMention settles one owed mention attempt nothing can send, failed with its
// cause and with its receipt appended, under the comment's owner's lock, taken first, and reports
// whether it did: one someone claimed or settled meanwhile, or whose cause no longer holds under
// that lock - a comment that holds its mention again - is left as it is.
func (s *server) settleUndeliverableMention(ctx context.Context, undeliverable undeliverableAttempt) (bool, error) {
	comment, err := s.loadComment(ctx, s.deps.Store.Pool, undeliverable.commentID)
	if err != nil {
		return false, err
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	if err := s.deps.Events.LockOwners(ctx, tx, commentDeliveryReceipt(comment, comment.Author,
		model.CommentDelivery{Target: undeliverable.target, Attempt: undeliverable.attempt})); err != nil {
		return false, err
	}
	failed, err := scanCommentDelivery(tx.QueryRow(ctx, `
		update comment_deliveries d set state = 'failed', error = $4, claimed_at = now()
		where d.comment_id = $1 and d.target = $2 and d.attempt = $3 and d.state = 'pending' and `+model.DeliveryClaimFreeSQL+`
		  and (`+commentAttemptMentionGone+` or `+commentAttemptDocumentGone+`)
		returning `+commentDeliveryColumns,
		comment.ID, undeliverable.target, undeliverable.attempt, undeliverable.cause))
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	receipt, err := s.appendEvent(ctx, tx, commentDeliveryReceipt(comment, comment.Author, failed))
	if err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	s.publish(ctx, receipt)
	return true, nil
}
