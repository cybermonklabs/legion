package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The delivery sweep (INFRA-258). A write that delivers to sessions - a send to one session, the
// live view's model and thinking switch, a broadcast's recipients, an issue message to a session,
// a comment's and a document comment's mentions, and a retry from an agent card - claims each
// attempt before its send and settles it after. A process that dies between the two leaves the
// attempt pending under a claim no process holds; once that claim lapses
// (model.DeliveryClaimFreeSQL, a minute) the attempt is owed. Nobody has to ask again for it:
// every pass of the maintenance loop (RunMaintenanceSweep, once a minute across the processes)
// sends each owed attempt, once, under the idempotency key its write gives it (one key for every
// attempt of a comment mention, model.CommentMentionIdempotencyKey), as a repeat under the write's
// key does, so the listener drops a frame that did land (DELIVERY_DUPLICATE_WINDOW_MS in
// packages/contracts).
//
// An attempt is owed when it is its message's latest attempt, or its mention's to send still -
// no later attempt of that mention stands in its place, every later one having failed
// (model.MentionAttemptStandsSQL) - and it is pending, its claim lapsed, and opened over a lease
// ago: an unclaimed attempt the write itself opened (a broadcast recipient's) is its live
// sender's for the first minute, and a comment mention's attempt is claimed from the moment its
// comment commits and stays claimed while its send waits on its recipient's lane (mentionSender),
// so a live process's queue is never swept out of order. A pending attempt a later retry
// delivered the write in the place of is that retry's to answer, and the sweep sends the attempt
// it found owed and no other (deliverMessageResuming and claimCommentDeliveryAttempt, bound to
// its number). A keyed send whose process died between its message's commit and its first attempt
// has no attempt at all; its key's recovery point names the message, and its first attempt is
// owed once the key's holder is gone. Only an earlier release leaves such a row: this release's
// createStoredMessage writes attempt 1 in the transaction that stores the message.
//
// An owed attempt nothing can send is settled instead of sent: a comment mention attempt whose
// comment no longer holds its mention, and one whose document is no longer a project's, which the
// comment's owner check refuses for good (ownerStatus). A closed issue is not one of them: a
// message and a comment on a closed issue are delivered like any other (lockIssue,
// lockedCommentAllowingClosed), so an attempt stranded on an issue that closed under it is sent,
// not settled. A settle fails the attempt with its cause and appends the receipt its row owes, in
// a transaction of its own that takes the owner's lock first and judges the cause again under it,
// so a comment that holds its mention again keeps its attempt owed. A document-gone attempt has no
// owner left to take that lock or that receipt, so its settle fails and the pass logs it. A pass
// settles every such attempt before it sends anything, and its reads of what to send leave every
// one of them out, settled or not, so however many accumulate - a deploy can strand a delivery in
// flight - they never crowd what can be sent out of a pass's batch.
//
// A pending mention attempt a later attempt of its mention has already delivered the comment in
// the place of is settled too, superseded rather than sent: the lane that stood down from it gave
// its claim back and binds to it no more, and this sweep sends only the attempts that stand, so
// without this pass it would stay pending for good (settleSupersededMentions).
//
// Of two senders that both find an attempt owed - this sweep and a repeat under the write's key, or
// the sweeps of two processes - the one that claims it sends and the other finds it taken and
// sends nothing (deliverMessageResuming, claimCommentDeliveryAttempt).

// deliverySweepBatch bounds how many attempts of each kind one pass resumes, so a pass after a
// crash that stranded many is bounded too; the rest are the next pass's. The attempts nothing can
// send are read in batches of it too, until none is left.
//
// It also bounds how long a pass can take, and so how long the suggestion-outcome sweep's lease
// is held while it runs: a send may now wait a listener take-over out, listenerTakeoverWindow
// (12 s) from its first try, and the try that starts just inside that window is bounded by the
// listener client's own five seconds, so one attempt is about 17 seconds at worst. A pass reads
// three kinds - the owed message attempts, the keyed sends with no attempt and the owed mention
// attempts - deliverySweepBatch of each, so 300 attempts, and sends them resumeWorkers (3) at a
// time: 100 rounds of about 17 seconds, some 28 minutes, is the worst case, and no other process
// runs a pass of that loop for the whole of it. It needs every one of those 300 attempts to meet a
// take-over; a pass with nothing owed ends in five reads.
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
	// this sweep sends every attempt past that lease that is not abandoned - one queued behind a
	// held lane, whose sender writes its claim again, and one a later attempt overtook while its
	// sender holds it, which that sender sends or settles when its lane reaches it). So the
	// outbox holds a session's copy back for every attempt a send is still coming for, this
	// sweep's and a live sender's alike, and waits on no attempt longer than this sweep does;
	// one no send is coming for while it reads so counts abandoned (model.MentionAbandonedSQL) -
	// the attempt a lane stood down from among them, for as long as the attempt that overtook it
	// is pending - and the outbox publishes that copy rather than waiting on it. Should that
	// overtaking attempt then fail, the stood-down attempt stands again and is this sweep's.
	owedCommentAttempt = `d.state = 'pending' and ` + model.OwedMentionAttemptSQL("d")
	// supersededCommentAttempt holds for a pending mention attempt a later attempt of the same
	// mention has delivered the comment in the place of (model.MentionAttemptDeliveredLaterSQL)
	// and no sender holds. Nothing sends it, since this sweep sends only the attempts that stand,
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

// owedDelivery is one attempt the sweep resumes, bound to its number: a message's, or a comment
// mention's.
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

// resumeOwedDeliveries is one pass of the delivery sweep: it settles every owed attempt nothing can
// send and every attempt a later attempt of its mention superseded, then reads every other owed
// attempt and sends each, resumeWorkers at a time, returning once every one has settled. The sends
// run on a context the pass's own cancellation does not reach and are counted in the server's
// background wait, so a shutdown that cuts the pass short lets the sends it started finish. Only a
// read of what is owed fails it; a send the listener refuses is recorded on its attempt, and an
// attempt it could not settle is logged and left to the next pass.
//
// The pass is background work - the maintenance loop runs it (RunMaintenanceSweep), and no client
// waits on it - so every statement of it runs on the background pool, named here at its entry
// (onBackgroundPool) for the whole send path below: the reads, the claims, the settles and the
// display trees of the receipts it publishes. This server answers the requests too, so its own
// store stays the request pool's. A pass that cannot open the background pool sends nothing and
// fails, rather than reading on through the request pool.
func (s *server) resumeOwedDeliveries(ctx context.Context) error {
	if s.deps.Envoy == nil {
		return nil
	}
	ctx, background, err := s.onBackgroundPool(ctx)
	if err != nil {
		return fmt.Errorf("resume owed deliveries: %w", err)
	}
	s.detached.start()
	defer s.detached.done()
	if err := s.settleUndeliverable(ctx); err != nil {
		return err
	}
	if err := s.settleSupersededMentions(ctx); err != nil {
		return err
	}
	owed, err := s.owedDeliveries(ctx)
	if err != nil {
		return err
	}
	if len(owed) == 0 {
		return nil
	}
	slog.Info("dispatch: resume deliveries a process left owed", "attempts", len(owed))
	sending := context.WithoutCancel(ctx)
	pending := make(chan owedDelivery)
	var wait sync.WaitGroup
	for range min(resumeWorkers(background), len(owed)) {
		wait.Go(func() {
			for delivery := range pending {
				// A mark of this worker's own: workers sharing one would refuse each other a
				// connection (store.ErrNestedAcquire).
				worker, err := store.ForConcurrentRead(sending)
				if err == nil {
					err = s.resumeOwedDelivery(worker, delivery)
				}
				if err != nil {
					slog.Error("dispatch: resume an owed delivery", "message", delivery.messageID,
						"comment", delivery.commentID, "target", delivery.target, "attempt", delivery.attempt, "error", err)
				}
			}
		})
	}
	for _, delivery := range owed {
		pending <- delivery
	}
	close(pending)
	wait.Wait()
	return nil
}

// resumeWorkers is how many owed attempts a pass sends at once: half the background pool's
// connections (halfThePool), three of its six, and never more than a broadcast's workers. Each
// worker holds one connection at a time (its own mark, store.ForConcurrentRead) and none across a
// listener call, so the pass holds at most half the pool. The cap is the pass's own and keeps no
// share for anyone else: the display-tree stores take up to half the pool too (treeStores), the
// record retries up to relatedRecordRetryLimit (retryRecord), and with the background loops they
// can want more connections than the pool has. A worker that finds the pool busy waits for a
// connection, as every caller of the pool does: no pool bounds that wait yet.
func resumeWorkers(background *store.Pool) int {
	return min(broadcastDeliveryWorkers, halfThePool(background))
}

// halfThePool is half of pool's connections, and one for a pool of fewer than two: the most of
// the background pool that one kind of work beside the rest takes at once (resumeWorkers,
// treeStores).
func halfThePool(pool *store.Pool) int {
	return max(1, int(pool.Stat().MaxConns())/2)
}

// resumeOwedDelivery sends one owed attempt, as a repeat under its write's key sends it, bound to
// its number and holding no claim of its own: an attempt a live sender took in the meantime, or
// that settled, is left as it is, and no attempt of the sweep's own is opened. A mention attempt
// whose session must take an earlier event of the comment's owner first, or whose read of that
// rule failed (mentionHeldForOrder), is handed, under the claim the send took, to this process's
// mention sender, whose lane for that session sends it once the outbox has sent that event.
func (s *server) resumeOwedDelivery(ctx context.Context, owed owedDelivery) error {
	if owed.commentID != "" {
		comment, err := s.loadComment(ctx, s.workStore(ctx).Pool, owed.commentID)
		if err != nil {
			return err
		}
		created, err := s.loadCommentCreatedEvent(ctx, s.workStore(ctx).Pool, comment)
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
	message, err := s.loadMessage(ctx, s.workStore(ctx).Pool, "", owed.messageID)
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

// owedDeliveries reads what the sweep resumes: the owed message attempts, the first attempt of
// every keyed send that has none, and the owed comment mention attempts, oldest first, less every
// one settleUndeliverable settles.
func (s *server) owedDeliveries(ctx context.Context) ([]owedDelivery, error) {
	window := contracts.DeliveryDuplicateWindow.Seconds()
	var owed []owedDelivery
	rows, err := s.workStore(ctx).Pool.Query(ctx, `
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

	rows, err = s.workStore(ctx).Pool.Query(ctx, owedKeyedSendsQuery,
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

	rows, err = s.workStore(ctx).Pool.Query(ctx, `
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
// into a sent one (replyComment). Nothing binds to such an attempt again - this sweep sends only
// the attempts that stand, and a keyed repeat requeues only a mention with a single attempt - so
// without this pass it would stay pending for good. An attempt it cannot settle is logged and
// left to the next pass.
func (s *server) settleSupersededMentions(ctx context.Context) error {
	total := 0
	for {
		rows, err := s.workStore(ctx).Pool.Query(ctx, `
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
	comment, err := s.loadComment(ctx, s.workStore(ctx).Pool, attempt.CommentID)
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
	rows, err := s.workStore(ctx).Pool.Query(ctx, `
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
	comment, err := s.loadComment(ctx, s.workStore(ctx).Pool, undeliverable.commentID)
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
