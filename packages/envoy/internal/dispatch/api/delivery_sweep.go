package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"sync"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

// The delivery sweep (INFRA-258). A write that delivers to sessions - a send to one session, the
// live view's model and thinking switch, a broadcast's recipients, an issue message to a session,
// a comment's and a document comment's mentions, and a retry from an agent card - claims each
// attempt before its send and settles it after. A process that dies between the two leaves the
// attempt pending under a claim no process holds; once that claim lapses
// (model.DeliveryClaimFreeSQL, a minute) the attempt is owed. Nobody has to ask again for it:
// each pass of the delivery resume loop (RunDeliveryResume) sends owed attempts, once, under
// the idempotency key its write gives it (one key for every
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
// A Define's side question (createDefinition) is a frame with no message row, and so no attempt:
// its definition row holds question_owed from the transaction that commits it until the side
// question is known sent, answered or cleared, so a process that stops between that commit and
// the send leaves it owed. The sweep sends a side question still in its wait (sideQuestionWait)
// once it is older than the send's window (dispatchenvoy.CallWindow), within which its own
// request may still be sending it: one send, under the definition's key (sideQuestionFrame), so
// the listener drops a frame that did land. It takes no claim: where the request's send, or the
// settle after it, has not ended when the sweep reads the row, both send under that key, and the
// listener drops the second. Whichever of the two ends first, a send that succeeded keeps the side
// question with the writer and the question it sent, and the other's failure clears it only while
// no success and no answer has settled it (settleSideQuestion, recordSideQuestionNotSent). A side
// question whose wait ended still owed is one nothing can send, since no answer to it would be
// taken, and the sweep settles it by clearing it, so its definition reads none rather than
// unanswered (settleLapsedSideQuestions).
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
// considers such attempts before sending. Its reads of what to send leave every one of them
// out, settled or not, so they never fill the batch of attempts that can be sent.
//
// A pending mention attempt a later attempt of its mention has already delivered the comment in
// the place of is settled too, superseded rather than sent: the lane that stood down from it gave
// its claim back and binds to it no more, and this sweep sends only the attempts that stand, so
// without this pass it would stay pending for good (settleSupersededMentions).
//
// Of two senders that both find an attempt owed - this sweep and a repeat under the write's key, or
// the sweeps of two processes - the one that claims it sends and the other finds it taken and
// sends nothing (deliverMessageResuming, claimCommentDeliveryAttempt).

// deliverySweepBatch limits each of the four reads of owed deliveries (the message attempts, the
// keyed sends with no attempt, the mention attempts and the side questions) and each round of a
// settlement, a read of attempts or the update that settles side questions. The cutoff, one
// interval after the pass begins, limits how long the pass starts work. It then waits only for
// sends already handed to workers, keeping the delivery resume lease for at most one interval plus
// a send's bound (about 17 seconds).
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
// Each reads the attempt row as d; $1 is DeliveryDuplicateWindow, in seconds, for the message
// predicates, while owedCommentAttempt carries its own window (model.MentionSweepWindow). A var
// block, not a const one, because each is built from the claim lease's interval at init.
var (
	owedMessageAttempt = `d.state = 'pending' and ` + model.DeliveryClaimFreeSQL + `
		and d.created_at < now() - ` + model.DeliveryClaimLapseInterval + `
		and d.created_at > now() - make_interval(secs => $1)
		and d.attempt = (select max(attempt) from message_deliveries l where l.message_id = d.message_id)`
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

// owedDelivery is one delivery the sweep resumes: a message's attempt or a comment mention's,
// bound to its number, or a definition's side question, which has no attempt.
type owedDelivery struct {
	messageID string
	attempt   int
	delivery  string
	// requestedBy is who asked for the message attempt, nil for one the write opened before any
	// row recorded a requester; the attempt's own receipt names them.
	requestedBy *model.Actor
	commentID   string
	target      string
	// definitionID is the definition whose side question is owed (resumeSideQuestion).
	definitionID string
}

// resumeOwedDeliveries settles unsendable and superseded attempts and the side questions nothing
// sends any more (settleLapsedSideQuestions), then reads and sends owed deliveries and side
// questions, broadcastDeliveryWorkers at a time, until the cutoff. Sends already handed out keep
// running on their own bounds, and the pass and the server's detached-work wait both wait for
// them. A refusal is recorded on the attempt, or clears its side question. A settlement
// interrupted by the cutoff rolls back and leaves the attempt to a later pass.
func (s *server) resumeOwedDeliveries(ctx context.Context) error {
	if s.deps.Envoy == nil || sweepStopped(ctx) {
		return nil
	}
	s.detached.Begin(1)
	defer s.detached.Done()
	if err := s.settleUndeliverable(ctx); err != nil {
		return sweepPassError(ctx, err)
	}
	if err := s.settleSupersededMentions(ctx); err != nil {
		return sweepPassError(ctx, err)
	}
	if err := s.settleLapsedSideQuestions(ctx); err != nil {
		return sweepPassError(ctx, err)
	}
	owed, err := s.owedDeliveries(ctx)
	if err != nil {
		return sweepPassError(ctx, err)
	}
	if len(owed) == 0 || sweepStopped(ctx) {
		return nil
	}
	slog.Info("dispatch: resume deliveries a process left owed", "attempts", len(owed))
	sending := context.WithoutCancel(ctx)
	if sweepCutoffFrom(ctx).clock != nil {
		// WithoutCancel takes off the deadline but keeps the pass's values. A handed-out send
		// must not pass the cutoff on to its own settlement transaction.
		sending = context.WithValue(sending, sweepCutoffKey{}, sweepCutoff{})
	}
	workers := min(broadcastDeliveryWorkers, len(owed))
	pending := make(chan owedDelivery, workers)
	ready := make(chan struct{}, workers)
	var wait sync.WaitGroup
	for range workers {
		ready <- struct{}{}
		wait.Go(func() {
			for delivery := range pending {
				// A mark of this worker's own: workers sharing one would refuse each other a
				// connection (poolguard.ErrNestedAcquire).
				worker, err := poolguard.ForConcurrentRead(sending)
				if err == nil {
					err = s.resumeOwedDelivery(worker, delivery)
				}
				if err != nil {
					slog.Error("dispatch: resume an owed delivery", "message", delivery.messageID,
						"comment", delivery.commentID, "target", delivery.target, "attempt", delivery.attempt,
						"definition", delivery.definitionID, "error", err)
				}
				ready <- struct{}{}
			}
		})
	}
feed:
	for _, delivery := range owed {
		if sweepStopped(ctx) {
			break
		}
		select {
		case <-ctx.Done():
			break feed
		case <-ready:
		}
		// A worker may free its slot while the cutoff fires. Check again before handing it
		// work. The slot reserves space in pending, so the handoff itself never blocks.
		if sweepStopped(ctx) {
			break
		}
		pending <- delivery
	}
	close(pending)
	wait.Wait()
	return nil
}

// resumeOwedDelivery sends one owed attempt, as a repeat under its write's key sends it, bound to
// its number and holding no claim of its own: an attempt a live sender took in the meantime, or
// that settled, is left as it is, and no attempt of the sweep's own is opened. A mention attempt
// whose recipient - a session, or a role it is published for - must take an earlier event of
// the comment's owner first, or whose read of that rule failed (mentionHeldForOrder), is handed,
// under the claim the send took, to this process's mention sender, whose lane for the mention
// sends it once the outbox has sent that event. A definition's side question has no attempt and
// takes no claim: it is sent as its Define sends it, under the definition's key
// (resumeSideQuestion).
func (s *server) resumeOwedDelivery(ctx context.Context, owed owedDelivery) error {
	if owed.definitionID != "" {
		return s.resumeSideQuestion(ctx, owed.definitionID)
	}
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
			s.mentions.enqueue(ctx, held.send(created, comment.Author, s.newTakeoverRetry(), s.mentions.sendClock().Now()))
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

// owedDeliveries reads what the sweep resumes: the owed message attempts, the first attempt of
// every keyed send that has none, the owed comment mention attempts, less every one
// settleUndeliverable settles, and the side questions owed still with no answer that are older
// than their send's window and still in their wait, each kind oldest first.
func (s *server) owedDeliveries(ctx context.Context) ([]owedDelivery, error) {
	window := contracts.DeliveryDuplicateWindow.Seconds()
	var owed []owedDelivery
	if sweepStopped(ctx) {
		return nil, nil
	}
	rows, err := s.deps.Store.Pool.Query(ctx, `
		select d.message_id::text, d.attempt, d.delivery, d.requested_by
		from message_deliveries d
		where `+owedMessageAttempt+`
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

	if sweepStopped(ctx) {
		return nil, nil
	}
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

	if sweepStopped(ctx) {
		return nil, nil
	}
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
	owed = append(owed, comments...)

	if sweepStopped(ctx) {
		return nil, nil
	}
	// A Define sends its side question right after its commit, within the listener client's
	// window (dispatchenvoy.CallWindow), so a younger one may still be its own process's to send.
	rows, err = s.deps.Store.Pool.Query(ctx, `
		select id::text from definitions
		where question_owed and agent_answer is null
		  and created_at < now() - $1::interval and created_at + $2::interval > now()
		order by created_at
		limit $3
	`, intervalOf(dispatchenvoy.CallWindow), intervalOf(sideQuestionWait), s.sweepBatchSize())
	if err != nil {
		return nil, fmt.Errorf("read the owed side questions: %w", err)
	}
	questions, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (owedDelivery, error) {
		var delivery owedDelivery
		err := row.Scan(&delivery.definitionID)
		return delivery, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the owed side questions: %w", err)
	}
	return append(owed, questions...), nil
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
	defer func() {
		if total > 0 {
			slog.Info("dispatch: settled owed deliveries nothing can send", "attempts", total)
		}
	}()
	for !sweepStopped(ctx) {
		undeliverable, full, err := s.undeliverableDeliveries(ctx)
		if err != nil {
			return err
		}
		settled := 0
		for _, attempt := range undeliverable {
			if sweepStopped(ctx) {
				break
			}
			done, err := s.settleUndeliverableMention(ctx, attempt)
			if err != nil {
				if settlementBoundHit(ctx, err) {
					total += settled
					return errSweepCutoff
				}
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
			break
		}
	}
	return nil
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
	defer func() {
		if total > 0 {
			slog.Info("dispatch: settled comment mention attempts a later attempt superseded", "attempts", total)
		}
	}()
	for !sweepStopped(ctx) {
		rows, err := s.deps.Store.Pool.Query(ctx, `
			select `+inboxsql.CommentDeliveryColumns+`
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
			if sweepStopped(ctx) {
				break
			}
			done, err := s.settleSupersededMention(ctx, attempt)
			if err != nil {
				if settlementBoundHit(ctx, err) {
					total += settled
					return errSweepCutoff
				}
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
			break
		}
	}
	return nil
}

// settleSupersededMention settles one attempt superseded, through the settle every supersede goes
// through (supersedeCommentDelivery), and reports whether it is settled: one a sender claimed
// since, or that settled meanwhile, is left as it stands. The comment's author is the actor, as
// it is for every other attempt this sweep settles (settleUndeliverableMention).
func (s *server) settleSupersededMention(ctx context.Context, attempt model.CommentDelivery) (bool, error) {
	if sweepStopped(ctx) {
		return false, errSweepCutoff
	}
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

// lapsedSideQuestion holds for an owed side question an answer reached or whose wait ended;
// $1 is sideQuestionWait as an interval.
const lapsedSideQuestion = `question_owed and (agent_answer is not null or created_at + $1::interval <= now())`

// settleLapsedSideQuestions settles every side question owed still (question_owed) that nothing
// sends any more: one an answer reached, which keeps its writer and its question (an answer the
// release before this one took leaves the mark), and one whose wait (sideQuestionWait) ended
// unsent, whose writer and question it clears. The second is one nothing can send: no answer to
// it would be taken (DEFINITION_ANSWER_LATE, answerDefinitionFrame), so the definition reads none
// rather than waiting and then unanswered. Each round is one statement that settles a batch
// (sweepBatchSize), oldest first, and commits on its own, and the rounds go on while one settles a
// full batch and the pass has not reached its cutoff. A row a pass leaves, one whose wait ends
// after its last round, is the next pass's, and no send takes it meanwhile: the send read
// (owedDeliveries) takes only a side question whose wait is open, and its send reads the wait
// again when its turn comes (resumeSideQuestion).
// The update reads its subselect once. If it waits on a row's lock, only its own where is read
// again against the row that committed, so it repeats lapsedSideQuestion there. A send that
// settled the row meanwhile (settleSideQuestion) leaves question_owed false and is left as it
// settled it.
func (s *server) settleLapsedSideQuestions(ctx context.Context) error {
	var total int64
	defer func() {
		if total > 0 {
			slog.Info("dispatch: settled side questions whose wait ended or that an answer reached", "definitions", total)
		}
	}()
	for !sweepStopped(ctx) {
		settled, err := s.deps.Store.Pool.Exec(ctx, `
			update definitions set `+settleUnsentSideQuestionSet+`
			where `+lapsedSideQuestion+` and id in (
				select id from definitions
				where `+lapsedSideQuestion+`
				order by created_at
				limit $2
			)`, intervalOf(sideQuestionWait), s.sweepBatchSize())
		if err != nil {
			return fmt.Errorf("settle the side questions nothing sends any more: %w", err)
		}
		total += settled.RowsAffected()
		if settled.RowsAffected() < int64(s.sweepBatchSize()) {
			break
		}
	}
	return nil
}

// undeliverableDeliveries reads, oldest first, up to a batch (sweepBatchSize) of the owed comment
// mention attempts nothing can send, and whether that read filled its batch.
func (s *server) undeliverableDeliveries(ctx context.Context) ([]undeliverableAttempt, bool, error) {
	if sweepStopped(ctx) {
		return nil, false, nil
	}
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
	if sweepStopped(ctx) {
		return false, errSweepCutoff
	}
	comment, err := s.loadComment(ctx, s.deps.Store.Pool, undeliverable.commentID)
	if err != nil {
		return false, err
	}
	tx, err := s.beginDeliverySettlement(ctx)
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
		returning `+inboxsql.CommentDeliveryColumns,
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

// beginDeliverySettlement leaves live senders' transactions alone. A resume settlement may
// reach several statements inside an owner lock or receipt append, so its transaction checks
// and sets the remaining budget at those statements, not just at the caller's first lock.
func (s *server) beginDeliverySettlement(ctx context.Context) (pgx.Tx, error) {
	cutoff := sweepCutoffFrom(ctx)
	if cutoff.clock == nil {
		return s.begin(ctx)
	}
	if sweepStopped(ctx) {
		return nil, errSweepCutoff
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return nil, err
	}
	return &settlementTx{Tx: tx, cutoff: cutoff}, nil
}

func settlementBoundHit(ctx context.Context, err error) bool {
	if sweepCutoffFrom(ctx).clock == nil {
		return false
	}
	if sweepPassError(ctx, err) == nil {
		return true
	}
	var pgErr *pgconn.PgError
	// lock_not_available or query_canceled from the bounds settlementTx sets to the time left, which
	// fire only once the cutoff is reached. The same codes while time is left come from another
	// bound, such as the role's default statement_timeout on a read outside the settlement, and are
	// failures for the pass to log.
	return errors.As(err, &pgErr) && (pgErr.Code == "55P03" || pgErr.Code == "57014") && sweepStopped(ctx)
}

type settlementTx struct {
	pgx.Tx
	cutoff sweepCutoff
}

func (t *settlementTx) before(ctx context.Context) error {
	left := t.cutoff.at.Sub(t.cutoff.clock.Now())
	if left <= 0 || ctx.Err() != nil {
		return errSweepCutoff
	}
	// Rounded up, so each bound fires at or after the cutoff, where settlementBoundHit reads it as
	// the cutoff (sweepStopped).
	ms := strconv.FormatInt(store.AtLeastMilliseconds(left), 10)
	// set_config(..., true) is SET LOCAL: these settings disappear at commit or rollback.
	if _, err := t.Tx.Exec(ctx, `select set_config('lock_timeout', $1, true), set_config('statement_timeout', $1, true)`, ms); err != nil {
		return err
	}
	if !t.cutoff.clock.Now().Before(t.cutoff.at) || ctx.Err() != nil {
		return errSweepCutoff
	}
	return nil
}

func (t *settlementTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if err := t.before(ctx); err != nil {
		return pgconn.CommandTag{}, err
	}
	return t.Tx.Exec(ctx, sql, args...)
}

func (t *settlementTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if err := t.before(ctx); err != nil {
		return nil, err
	}
	return t.Tx.Query(ctx, sql, args...)
}

func (t *settlementTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if err := t.before(ctx); err != nil {
		return refusedRow{err: err}
	}
	return t.Tx.QueryRow(ctx, sql, args...)
}

func (t *settlementTx) Commit(ctx context.Context) error {
	if err := t.before(ctx); err != nil {
		return err
	}
	return t.Tx.Commit(ctx)
}

func (t *settlementTx) Rollback(context.Context) error {
	// Use a separate bound so neither the expired pass nor a half-open link strands cleanup.
	ctx, cancel := duty.LeaseCall()
	defer cancel()
	return t.Tx.Rollback(ctx)
}

func (t *settlementTx) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	return &settlementBatch{tx: t, ctx: ctx, pending: batch.QueuedQueries}
}

// settlementBatch sends each queued statement separately so an earlier statement's time is
// never given to a later one. The underlying single-statement batches still run pgx's callbacks
// and close their results the usual way. This batch runs inside a transaction; it opens none.
type settlementBatch struct {
	tx      *settlementTx
	ctx     context.Context
	pending []*pgx.QueuedQuery
	current pgx.BatchResults
	err     error
}

func (b *settlementBatch) finishCurrent() {
	if b.current != nil {
		b.err = b.current.Close()
		b.current = nil
	}
}

func (b *settlementBatch) next() (pgx.BatchResults, error) {
	b.finishCurrent()
	if b.err != nil {
		return nil, b.err
	}
	if len(b.pending) == 0 {
		return nil, pgx.ErrNoRows
	}
	if err := b.tx.before(b.ctx); err != nil {
		b.err = err
		return nil, err
	}
	b.current = b.tx.Tx.SendBatch(b.ctx, &pgx.Batch{QueuedQueries: b.pending[:1:1]})
	b.pending = b.pending[1:]
	return b.current, nil
}

func (b *settlementBatch) Exec() (pgconn.CommandTag, error) {
	part, err := b.next()
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return part.Exec()
}

func (b *settlementBatch) Query() (pgx.Rows, error) {
	part, err := b.next()
	if err != nil {
		return nil, err
	}
	return part.Query()
}

func (b *settlementBatch) QueryRow() pgx.Row {
	part, err := b.next()
	if err != nil {
		return refusedRow{err: err}
	}
	return part.QueryRow()
}

func (b *settlementBatch) Close() error {
	b.finishCurrent()
	for b.err == nil && len(b.pending) != 0 {
		if _, err := b.next(); err != nil {
			return err
		}
		b.finishCurrent()
	}
	return b.err
}

func (*settlementBatch) Tx() pgx.Tx { return nil }
