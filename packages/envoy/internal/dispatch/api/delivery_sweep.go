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

const deliverySweepBatch = 100

const deliverySweepWorkers = 4

func (s *server) sweepBatchSize() int { return cmp.Or(s.sweepBatch, deliverySweepBatch) }

const (
	undeliverableDocumentGone = "not sent: the document is gone"
	undeliverableMentionGone  = "not sent: the comment no longer mentions this target"
)

const (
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
)

func owedCommentAttempt(w model.AttemptWitness) string {
	return `d.state = 'pending' and ` + model.OwedMentionAttemptSQL("d") + ` and not ` + model.CommentAttemptLeftSQL(w, "d")
}

func supersededCommentAttempt(w model.AttemptWitness) string {
	return `d.state = 'pending' and ` + model.DeliveryClaimFreeSQL +
		` and ` + model.MentionAttemptDeliveredLaterSQL("d") + ` and not ` + model.CommentAttemptLeftSQL(w, "d")
}

func (s *server) settleOwedDeliveries(ctx context.Context) error {
	if err := s.resumeStoppedDefinitions(ctx); err != nil {
		return err
	}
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

func (s *server) owedSideQuestions(ctx context.Context) ([]string, error) {
	rows, err := s.deps.Store.Pool.Query(ctx, `
		select id::text from definitions
		where agent_answer is null and `+sideQuestionClaimable+`
		  and created_at < now() - $1::interval and created_at + $2::interval > now()
		order by created_at
		limit $4
	`, intervalOf(dispatchenvoy.CallWindow), intervalOf(sideQuestionWait), intervalOf(sideQuestionClaimBound), s.sweepBatchSize())
	if err != nil {
		return nil, fmt.Errorf("read the owed side questions: %w", err)
	}
	questions, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the owed side questions: %w", err)
	}
	return questions, nil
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
	schema, err := s.readSendSchema(ctx, s.deps.Store.Pool)
	if err != nil {
		return err
	}
	total := 0
	for {
		rows, err := s.deps.Store.Pool.Query(ctx, `
			select `+inboxsql.CommentDeliveryColumns+`
			from comment_deliveries d
			where `+supersededCommentAttempt(schema.witness)+`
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

const lapsedSideQuestion = sideQuestionClaimable + ` and (agent_answer is not null or created_at + $1::interval <= now())`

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
			)`, intervalOf(sideQuestionWait), s.sweepBatchSize(), intervalOf(sideQuestionClaimBound))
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
	schema, err := s.readSendSchema(ctx, s.deps.Store.Pool)
	if err != nil {
		return nil, false, err
	}
	rows, err := s.deps.Store.Pool.Query(ctx, `
		select d.comment_id::text, d.target, d.attempt, `+commentAttemptMentionGone+`
		from comment_deliveries d
		where `+owedCommentAttempt(schema.witness)+`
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
	_, schema, err := s.enterAttemptWrite(ctx, tx)
	if err != nil {
		return false, err
	}
	failed, err := scanCommentDelivery(tx.QueryRow(ctx, `
		update comment_deliveries d set state = 'failed', error = $4, claimed_at = now()
		where d.comment_id = $1 and d.target = $2 and d.attempt = $3 and d.state = 'pending' and `+model.DeliveryClaimFreeSQL+`
		  and not `+model.CommentAttemptLeftSQL(schema.witness, "d")+`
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
