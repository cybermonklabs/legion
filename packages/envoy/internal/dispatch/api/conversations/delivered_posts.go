package conversations

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type deliveredPost struct {
	id, target    string
	direct        bool
	session, head string
}

func (s *Server) deliveredPostOf(ctx context.Context, delivery string) (deliveredPost, error) {
	id, target, _ := strings.Cut(delivery, ":")
	missing := missingDelivery(delivery)
	if err := s.RowReadRefusal(ctx, id, missing, routing.ProjectPathComment); err != nil {
		return deliveredPost{}, err
	}
	id, _ = access.CanonicalID(id)
	post := deliveredPost{id: id, target: target}
	err := s.Deps.Store.Pool.QueryRow(ctx, `
		select c.issue_key is null and c.artifact_id is null, coalesce(c.direct_session_id, ''), coalesce(c.reply_to, c.id)::text
		from comments c join comment_mentions m on m.comment_id = c.id
		where c.id = $1 and m.target = $2`, id, target).Scan(&post.direct, &post.session, &post.head)
	if errors.Is(err, pgx.ErrNoRows) {
		return deliveredPost{}, missing
	}
	if err != nil {
		return deliveredPost{}, fmt.Errorf("read whether %s was sent to %s: %w", id, target, err)
	}
	return post, nil
}

func (s *Server) projectOfPost(ctx context.Context, post deliveredPost) (project string, private bool, err error) {
	return CommentProject(ctx, s.Deps.Store.Pool, post.id)
}

func (s *Server) deliveryOf(ctx context.Context, post deliveredPost) (displaymodel.DeliveryItem, error) {
	comment, err := conversationkit.Of(s.Server).LoadComment(ctx, s.Deps.Store.Pool, post.id)
	if err != nil {
		return displaymodel.DeliveryItem{}, err
	}
	comments := []model.Comment{comment}
	if _, err := conversationkit.HydrateCommentSides(ctx, s.Deps.Store.Pool, nil, comments); err != nil {
		return displaymodel.DeliveryItem{}, err
	}
	for _, delivery := range displaymodel.DeliveriesOf(post.id, comments[0].Deliveries) {
		if delivery.Target == post.target {
			return delivery, nil
		}
	}
	return displaymodel.DeliveryItem{
		ID: displaymodel.DeliveryID(post.id, post.target), Target: post.target, Attempts: []displaymodel.AttemptItem{},
	}, nil
}

func (s *Server) sendPostAgain(ctx context.Context, post deliveredPost, actor model.Actor, mode string) error {
	_, err := s.sendCommentAgain(ctx, post.id, actor, createCommentDeliveryInput{Target: &post.target, Delivery: mode})
	return err
}

func (s *Server) attemptsWithheld(ctx context.Context, post deliveredPost) (bool, error) {
	return core.AttemptsWithheld(ctx, s.Deps.Store.Pool, post.id)
}
