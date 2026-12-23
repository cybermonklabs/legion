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
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/poolguard"
)

const deliverySweepBatch = 100

func (s *server) sweepBatchSize() int { return cmp.Or(s.sweepBatch, deliverySweepBatch) }

const (
	undeliverableDocumentGone = "not sent: the document is gone"
	undeliverableMentionGone  = "not sent: the comment no longer mentions this target"
)

var (
	owedMessageAttempt = `d.state = 'pending' and ` + model.DeliveryClaimFreeSQL + `
		and d.created_at < now() - ` + model.DeliveryClaimLapseInterval + `
		and d.created_at > now() - make_interval(secs => $1)
		and d.attempt = (select max(attempt) from message_deliveries l where l.message_id = d.message_id)`
	owedCommentAttempt       = `d.state = 'pending' and ` + model.OwedMentionAttemptSQL("d")
	supersededCommentAttempt = `d.state = 'pending' and ` + model.DeliveryClaimFreeSQL +
		` and ` + model.MentionAttemptDeliveredLaterSQL("d")
	commentAttemptMentionGone = `not exists (
		select 1 from comment_mentions cm where cm.comment_id = d.comment_id and cm.target = d.target
	)`
	commentAttemptDocumentGone = `not exists (
		select 1 from comments c
		where c.id = d.comment_id and (
			c.issue_key is not null
			or exists (select 1 from artifacts a where a.id = c.artifact_id and a.issue_key is null)
		)
	)`
	owedKeyedSend = `from request_keys k
		join messages m on m.id = (k.recovery ->> 'message_id')::uuid
		where k.recovery ? 'message_id' and k.status is null
		  and (k.leased_at is null or k.leased_at < now() - make_interval(secs => $1))
		  and k.created_at > now() - make_interval(secs => $2)
		  and m.target is not null
		  and not exists (select 1 from message_deliveries d where d.message_id = m.id)`
	owedKeyedSendsQuery = `select m.id::text, k.recovery ->> 'delivery' ` + owedKeyedSend + `
		order by k.created_at
		limit $3`
)

type owedDelivery struct {
	messageID    string
	attempt      int
	delivery     string
	requestedBy  *model.Actor
	commentID    string
	target       string
	definitionID string
}

func (s *server) resumeOwedDeliveries(ctx context.Context) error {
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
	for range min(broadcastDeliveryWorkers, len(owed)) {
		wait.Go(func() {
			for delivery := range pending {
				worker, err := poolguard.ForConcurrentRead(sending)
				if err == nil {
					err = s.resumeOwedDelivery(worker, delivery)
				}
				if err != nil {
					slog.Error("dispatch: resume an owed delivery", "message", delivery.messageID,
						"comment", delivery.commentID, "target", delivery.target, "attempt", delivery.attempt,
						"definition", delivery.definitionID, "error", err)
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

func (s *server) owedDeliveries(ctx context.Context) ([]owedDelivery, error) {
	window := contracts.DeliveryDuplicateWindow.Seconds()
	var owed []owedDelivery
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
	owed = append(owed, comments...)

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

type undeliverableAttempt struct {
	attempt   int
	commentID string
	target    string
	cause     string
}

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

const lapsedSideQuestion = `question_owed and (agent_answer is not null or created_at + $1::interval <= now())`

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
