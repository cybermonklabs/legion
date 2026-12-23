package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"

	"github.com/jackc/pgx/v5"

	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/poolguard"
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
// model.OwedMessageAttemptSQL spell that, for the passes here and for the adoption's own reads.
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
// unanswered (settleLapsedSideQuestions). A side question is the one thing this sweep still
// sends: it is no delivery attempt, and no intent carries it.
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
// This build has no other sender: the request's sends, the mention sender and this sweep's sends
// of owed attempts were the build before the delivery intents', and this build deletes them. During
// a release that build runs its own binary against the same database, and each of its senders takes
// a claim-free attempt alone (model.DeliveryClaimFreeSQL), so none of them touches an attempt this
// build's relay holds; an attempt one of them left owed is the relay's adoption's.
//
// A later release that keeps direct messages as comments serves the same database through its
// rollout and after a rollback to this build. Both settle passes leave each attempt only it
// writes as they find it (model.LaterReleaseCommentAttemptSQL), so a batch of them settles none
// and holds back no attempt of this build behind it.

// deliverySweepBatch bounds how many attempts one pass settles, and how many side questions it
// sends, so a pass after a crash that stranded many is bounded too; the rest are the next pass's.
// Each settle pass reads in batches of it until none is left, and the side questions nothing sends
// any more are settled in batches of it, until a batch comes back short.
//
// It also bounds how long a pass can take, and so how long the suggestion-outcome sweep's lease
// is held while it runs. A pass sends no delivery attempt now - the outbox's relay is this
// build's one sender of those - so each attempt it settles is one short transaction. The side
// questions it sends, deliverySweepBatch of them deliverySweepWorkers (4) at a time, wait out no
// take-over, so their batch is at most 25 rounds of the listener client's five seconds, about two
// minutes, and only when every one of them meets a listener silent for the whole of that window;
// a pass with nothing owed ends in its settle reads, one update and one read.
const deliverySweepBatch = 100

// deliverySweepWorkers is how many owed side questions one pass sends at once. Each worker takes
// a tracking context of its own (poolguard.ForConcurrentRead): the pool's one-connection guard is
// per context, so workers sharing one would both trip it and race on its flag. Four keeps a pass
// short without holding more than four of the shared pool's connections for it.
const deliverySweepWorkers = 4

// sweepBatchSize is the batch one pass of the delivery sweep reads of each kind: deliverySweepBatch
// on every server the deployment builds, since register sets no sweepBatch, and whatever a test
// set otherwise.
func (s *server) sweepBatchSize() int { return cmp.Or(s.sweepBatch, deliverySweepBatch) }

// The causes an owed attempt nothing can send is settled with (settleUndeliverable).
const (
	undeliverableDocumentGone = "not sent: the document is gone"
	undeliverableMentionGone  = "not sent: the comment no longer mentions this target"
)

// What an owed attempt is, spelled once for the passes that settle it. Each reads the attempt row
// as d, and owedCommentAttempt carries its own window (model.MentionSweepWindow). A var block, not a
// const one, because each is built from the claim lease's interval at init.
var (
	// owedCommentAttempt is model.OwedMentionAttemptSQL, built from the same lease the outbox's
	// split of a pending attempt reads (model.MentionResumedSQL, which counts every attempt past
	// that lease that is not abandoned beside the attempts a relay adopts). So the outbox holds a
	// session's copy back for every attempt a send is still coming for, and waits on no attempt
	// longer than this lease; one no send is coming for while it reads so counts abandoned
	// (model.MentionAbandonedSQL) - an attempt a later attempt overtook among them, for as long as
	// the attempt that overtook it is pending - and the outbox publishes that copy rather than
	// waiting on it. Should that overtaking attempt then fail, the overtaken attempt stands again
	// and is the relay's to adopt.
	owedCommentAttempt = `d.state = 'pending' and ` + model.OwedMentionAttemptSQL("d") +
		` and not ` + model.LaterReleaseCommentAttemptSQL("d")
	// supersededCommentAttempt holds for a pending mention attempt a later attempt of the same
	// mention has delivered the comment in the place of (model.MentionAttemptDeliveredLaterSQL)
	// and no sender holds. Nothing sends it, since only the attempts that stand are adopted,
	// so this sweep settles it superseded instead (settleSupersededMentions).
	supersededCommentAttempt = `d.state = 'pending' and ` + model.DeliveryClaimFreeSQL +
		` and ` + model.MentionAttemptDeliveredLaterSQL("d") + ` and not ` + model.LaterReleaseCommentAttemptSQL("d")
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
)

// settleOwedDeliveries is one pass of the delivery sweep: it settles every owed attempt nothing
// can send, every attempt a later attempt of its mention superseded and every owed side question
// nothing sends any more (settleLapsedSideQuestions), and sends no delivery attempt. The attempts
// that can be sent are the outbox relay's: the intent its write committed, or, for one an older
// build left with no intent, the intent the relay's intent pass adopts it with
// (adoptOldBuildAttempts in internal/dispatch/outbox). Then it reads the side questions still owed
// (owedSideQuestions) and sends each (resumeSideQuestion), deliverySweepWorkers at a time,
// returning once every one has settled. Those sends run on a context the pass's own cancellation
// does not reach and are counted in the server's background wait, so a shutdown that cuts the pass
// short lets the sends it started finish. Only a read, or the update that settles side questions,
// fails the pass; a send the listener refuses clears its side question, and an attempt it could not
// settle is logged and left to the next pass.
func (s *server) settleOwedDeliveries(ctx context.Context) error {
	if s.deps.Envoy == nil {
		return nil
	}
	s.detached.Begin(1)
	defer s.detached.Done()
	if err := s.settleUndeliverable(ctx); err != nil {
		return err
	}
	if err := s.settleSupersededMentions(ctx); err != nil {
		return err
	}
	if err := s.settleLapsedSideQuestions(ctx); err != nil {
		return err
	}
	owed, err := s.owedSideQuestions(ctx)
	if err != nil {
		return err
	}
	if len(owed) == 0 {
		return nil
	}
	slog.Info("dispatch: resume side questions a process left owed", "questions", len(owed))
	sending := context.WithoutCancel(ctx)
	pending := make(chan string)
	var wait sync.WaitGroup
	for range min(deliverySweepWorkers, len(owed)) {
		wait.Go(func() {
			for definitionID := range pending {
				// A mark of this worker's own: workers sharing one would refuse each other a
				// connection (poolguard.ErrNestedAcquire).
				worker, err := poolguard.ForConcurrentRead(sending)
				if err == nil {
					err = s.resumeSideQuestion(worker, definitionID)
				}
				if err != nil {
					slog.Error("dispatch: resume an owed side question", "definition", definitionID, "error", err)
				}
			}
		})
	}
	for _, definitionID := range owed {
		pending <- definitionID
	}
	close(pending)
	wait.Wait()
	return nil
}

// owedSideQuestions reads the side questions owed still with no answer that are older than their
// send's window and still in their wait, oldest first, deliverySweepBatch at most: what the sweep
// sends (settleOwedDeliveries), each by its definition's id. A Define sends its side question right
// after its commit, within the listener client's window (dispatchenvoy.CallWindow), so a younger
// one may still be its own process's to send.
func (s *server) owedSideQuestions(ctx context.Context) ([]string, error) {
	rows, err := s.deps.Store.Pool.Query(ctx, `
		select id::text from definitions
		where question_owed and agent_answer is null
		  and created_at < now() - $1::interval and created_at + $2::interval > now()
		order by created_at
		limit $3
	`, intervalOf(dispatchenvoy.CallWindow), intervalOf(sideQuestionWait), s.sweepBatchSize())
	if err != nil {
		return nil, fmt.Errorf("read the owed side questions: %w", err)
	}
	questions, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the owed side questions: %w", err)
	}
	return questions, nil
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
// or a round settles none of what it read. Two paths leave one: an attempt a later attempt's send
// overtook that no relay settled superseded (commentRelay.inspectAndClaim settles one its intent's
// relay reaches), and a reply that turned a Retry's failed attempt into a sent one
// (replyComment). Nothing binds to such an attempt again - only the attempts
// that stand are adopted, and a keyed repeat requeues only a mention with a single attempt - so
// without this pass it would stay pending for good. An attempt it cannot settle is logged and
// left to the next pass.
func (s *server) settleSupersededMentions(ctx context.Context) error {
	total := 0
	for {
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

// lapsedSideQuestion holds for an owed side question an answer reached or whose wait ended;
// $1 is sideQuestionWait as an interval.
const lapsedSideQuestion = `question_owed and (agent_answer is not null or created_at + $1::interval <= now())`

// settleLapsedSideQuestions settles every side question owed still (question_owed) that nothing
// sends any more: one an answer reached, which keeps its writer and its question (an answer the
// release before this one took leaves the mark), and one whose wait (sideQuestionWait) ended
// unsent, whose writer and question it clears. The second is one nothing can send: no answer to
// it would be taken (DEFINITION_ANSWER_LATE, answerDefinitionFrame), so the definition reads none
// rather than waiting and then unanswered. Each round is one statement that settles a batch
// (sweepBatchSize), oldest first, and the rounds go on while one settles a full batch. A row a
// pass leaves, one whose wait ends after its last round, is the next pass's, and no send takes it
// meanwhile: the send read (owedSideQuestions) takes only a side question whose wait is open, and
// its send reads the wait again when its turn comes (resumeSideQuestion).
// The update reads its subselect once. If it waits on a row's lock, only its own where is read
// again against the row that committed, so it repeats lapsedSideQuestion there. A send that
// settled the row meanwhile (settleSideQuestion) leaves question_owed false and is left as it
// settled it.
func (s *server) settleLapsedSideQuestions(ctx context.Context) error {
	var total int64
	for {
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
			if total > 0 {
				slog.Info("dispatch: settled side questions whose wait ended or that an answer reached", "definitions", total)
			}
			return nil
		}
	}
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
		  and not `+model.LaterReleaseCommentAttemptSQL("d")+`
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
