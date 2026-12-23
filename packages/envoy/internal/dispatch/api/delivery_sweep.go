package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"sync"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
// attempt of their mention superseded. They run in the delivery resume loop (RunDeliveryResume),
// once an interval across the processes, under a lease of its own.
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

// deliverySweepBatch bounds how many attempts one pass settles, and how many side questions it
// sends, so a pass after a crash that stranded many is bounded too; the rest are the next pass's.
// Each settle pass reads in batches of it, and the side questions nothing sends any more are
// settled in batches of it, until a batch comes back short or the pass reaches its cutoff.
//
// The cutoff, one interval after the pass begins (withSweepCutoff), bounds how long the pass
// starts work, and so how long it holds the delivery resume's lease (DeliveryResumeLease). A pass
// sends no delivery attempt - the outbox's relay is this build's one sender of those - so each
// attempt it settles is one short transaction, bounded by the time left to the cutoff
// (beginDeliverySettlement). Past the cutoff it waits only for the side question sends it started,
// each within the listener client's five seconds, since a side question's send waits out no
// take-over, and for each one's record of how it ended.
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
)

// settleOwedDeliveries is one pass of the delivery sweep. It sends no delivery attempt: the
// attempts that can be sent are the outbox relay's, the intent its write committed or, for one an
// older build left with no intent, the intent the relay's intent pass adopts it with
// (adoptOldBuildAttempts in internal/dispatch/outbox). It first clears every owed side question
// nothing sends any more (settleLapsedSideQuestions), then reads the side questions still owed
// (owedSideQuestions) and hands them to its send workers (sendOwedSideQuestions), and, while those
// sends run, settles every owed attempt nothing can send and every attempt a later attempt of its
// mention superseded, until the cutoff. The side questions go first because each lapses at the
// end of its wait (sideQuestionWait) and a lapsed one reads unanswered until it is cleared, while
// the mention rounds can last up to the cutoff. The pass returns once every send it started has
// settled. Only a read, or the update that settles side questions, fails the pass; a send the
// listener refuses clears its side question, an attempt it could not settle is logged and left to
// the next pass, and a settlement the cutoff interrupts rolls back and leaves its attempt to a
// later pass.
func (s *server) settleOwedDeliveries(ctx context.Context) error {
	if s.deps.Envoy == nil || sweepStopped(ctx) {
		return nil
	}
	s.detached.Begin(1)
	defer s.detached.Done()
	if err := s.settleLapsedSideQuestions(ctx); err != nil {
		return sweepPassError(ctx, err)
	}
	owed, err := s.owedSideQuestions(ctx)
	if err != nil {
		return sweepPassError(ctx, err)
	}
	sent := s.sendOwedSideQuestions(ctx, owed)
	err = s.settleUnsendableMentions(ctx)
	sent()
	return err
}

// settleUnsendableMentions runs the pass's two mention settle passes in order, each until the
// cutoff: the owed attempts nothing can send, then the attempts a later attempt of their mention
// superseded.
func (s *server) settleUnsendableMentions(ctx context.Context) error {
	if err := s.settleUndeliverable(ctx); err != nil {
		return sweepPassError(ctx, err)
	}
	return sweepPassError(ctx, s.settleSupersededMentions(ctx))
}

// sendOwedSideQuestions starts the sends of the owed side questions (resumeSideQuestion),
// deliverySweepWorkers at a time, and returns a wait for every one it started. It returns at once:
// a goroutine of its own hands the side questions to the workers as each frees, so the pass never
// waits for a worker before its mention rounds. It hands out no send once the pass reaches its
// cutoff, and a worker starts none it was handed after the cutoff, so the side questions left are
// the next pass's. A send that started runs on a context the
// pass's own cancellation and cutoff do not reach, and its record of how the send ended runs on
// the server's lifetime (settleSideQuestion, recordSideQuestionNotSent), so a pass that stops lets
// the sends it started finish.
func (s *server) sendOwedSideQuestions(ctx context.Context, owed []string) (wait func()) {
	if len(owed) == 0 || sweepStopped(ctx) {
		return func() {}
	}
	slog.Info("dispatch: resume side questions a process left owed", "questions", len(owed))
	sending := context.WithoutCancel(ctx)
	if sweepCutoffFrom(ctx).clock != nil {
		// WithoutCancel takes off the deadline but keeps the pass's values. A started send must
		// not pass the cutoff on to its own statements.
		sending = context.WithValue(sending, sweepCutoffKey{}, sweepCutoff{})
	}
	workers := min(deliverySweepWorkers, len(owed))
	pending := make(chan string, workers)
	ready := make(chan struct{}, workers)
	var sends sync.WaitGroup
	for range workers {
		ready <- struct{}{}
		sends.Go(func() {
			for definitionID := range pending {
				if !sweepStopped(ctx) {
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
				ready <- struct{}{}
			}
		})
	}
	sends.Go(func() {
		defer close(pending)
		for _, definitionID := range owed {
			if sweepStopped(ctx) {
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-ready:
			}
			// A worker may free its slot while the cutoff fires. Check again before handing it
			// work. The slot reserves space in pending, so the handoff itself never blocks.
			if sweepStopped(ctx) {
				return
			}
			pending <- definitionID
		}
	})
	return sends.Wait
}

// owedSideQuestions reads the side questions owed still with no answer that are older than their
// send's window and still in their wait, oldest first, deliverySweepBatch at most: what the sweep
// sends (settleOwedDeliveries), each by its definition's id. A Define sends its side question right
// after its commit, within the listener client's window (dispatchenvoy.CallWindow), so a younger
// one may still be its own process's to send.
func (s *server) owedSideQuestions(ctx context.Context) ([]string, error) {
	if sweepStopped(ctx) {
		return nil, nil
	}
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
// or a round settles none of what it read. Two paths leave one: an attempt a later attempt's send
// overtook that no relay settled superseded (commentRelay.inspectAndClaim settles one its intent's
// relay reaches), and a reply that turned a Retry's failed attempt into a sent one
// (replyComment). Nothing binds to such an attempt again - only the attempts
// that stand are adopted, and a keyed repeat requeues only a mention with a single attempt - so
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
// (owedSideQuestions) takes only a side question whose wait is open, and its send reads the wait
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
