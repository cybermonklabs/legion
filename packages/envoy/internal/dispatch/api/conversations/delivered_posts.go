package conversations

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type deliveredPost struct {
	id, target string
	message    bool
}

func (s *Server) deliveredPostOf(ctx context.Context, delivery string) (deliveredPost, error) {
	id, target, _ := strings.Cut(delivery, ":")
	post := deliveredPost{id: id, target: target}
	missing := missingDelivery(delivery)
	err := s.RowReadRefusal(ctx, id, missing, routing.ProjectPathComment)
	if _, refused := errors.AsType[*apicode.Refused](err); refused {
		post.message = true
		err = s.RowReadRefusal(ctx, id, missing, routing.ProjectPathMessage)
	}
	if err != nil {
		return deliveredPost{}, err
	}
	post.id, _ = access.CanonicalID(id)
	sentTo := `select exists (select from comment_mentions where comment_id = $1 and target = $2)`
	if post.message {
		sentTo = `select exists (select from messages where id = $1 and target = $2)`
	}
	var sent bool
	if err := s.Deps.Store.Pool.QueryRow(ctx, sentTo, post.id, target).Scan(&sent); err != nil {
		return deliveredPost{}, fmt.Errorf("read whether %s was sent to %s: %w", post.id, target, err)
	}
	if !sent {
		return deliveredPost{}, missing
	}
	return post, nil
}

func (s *Server) projectOfPost(ctx context.Context, post deliveredPost) (project string, private bool, err error) {
	if post.message {
		return requestkit.MessageProject(ctx, s.Deps.Store.Pool, post.id)
	}
	return CommentProject(ctx, s.Deps.Store.Pool, post.id)
}

func (s *Server) deliveryOf(ctx context.Context, post deliveredPost) (displaymodel.DeliveryItem, error) {
	var deliveries []displaymodel.DeliveryItem
	if post.message {
		attempts, err := s.LoadMessageDeliveries(ctx, s.Deps.Store.Pool, []string{post.id})
		if err != nil {
			return displaymodel.DeliveryItem{}, err
		}
		deliveries = displaymodel.MessageDeliveriesOf(post.id, post.target, attempts[post.id])
	} else {
		attempts, err := mentionAttempts(ctx, s.Deps.Store.Pool, post.id, post.target)
		if err != nil {
			return displaymodel.DeliveryItem{}, err
		}
		deliveries = displaymodel.DeliveriesOf(post.id, attempts)
	}
	if len(deliveries) == 0 {
		return displaymodel.DeliveryItem{ID: displaymodel.DeliveryID(post.id, post.target), Target: post.target, Attempts: []displaymodel.AttemptItem{}}, nil
	}
	return deliveries[0], nil
}

func mentionAttempts(ctx context.Context, q core.Queryer, comment, target string) ([]model.CommentDelivery, error) {
	rows, err := q.Query(ctx, `
		select `+inboxsql.CommentDeliveryColumns+`
		from comment_deliveries where comment_id = $1 and target = $2 order by attempt
	`, comment, target)
	if err != nil {
		return nil, fmt.Errorf("read the attempts to deliver %s to %s: %w", comment, target, err)
	}
	attempts, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.CommentDelivery, error) {
		return conversationkit.ScanCommentDelivery(row)
	})
	if err != nil {
		return nil, fmt.Errorf("read the attempts to deliver %s to %s: %w", comment, target, err)
	}
	return attempts, conversationkit.LoadCommentAttemptTimes(ctx, q, conversationkit.AppendFailedCommentAttempts(nil, attempts))
}

func (s *Server) sendPostAgain(ctx context.Context, post deliveredPost, actor model.Actor, mode string) error {
	var err error
	if post.message {
		_, err = s.sendMessageAgain(ctx, post.id, actor, mode)
	} else {
		_, err = s.sendMentionAgain(ctx, post.id, actor, createCommentDeliveryInput{Target: &post.target, Delivery: mode})
	}
	return err
}

func (s *Server) attemptsWithheld(ctx context.Context, post deliveredPost) (bool, error) {
	if !post.message {
		return false, nil
	}
	return core.AttemptsWithheld(ctx, s.Deps.Store.Pool, post.id)
}
