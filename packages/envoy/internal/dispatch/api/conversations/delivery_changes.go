package conversations

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/envoy/dispatchops/deliveries"
	"github.com/sjawhar/envoy/dispatchwire/posts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func (s *Server) changeDelivery(ctx context.Context, in *deliveries.ChangeInput) (*deliveries.ChangeAnswer, error) {
	if err := deliveryChangeRefusal(in.Body); err != nil {
		return nil, err
	}
	failed, find := in.Body.State == deliveries.StateFailed, s.deliveredPostOf
	if failed {
		find = s.receivedDelivery
	}
	post, err := find(ctx, in.ID)
	if failed && isMissingDelivery(err) {
		return s.failSideQuestion(ctx, in)
	}
	if err != nil {
		return nil, err
	}
	actor, err := actingWriter(in.Callers(), in.Body.Actor)
	if err != nil {
		return nil, err
	}
	if err := s.outsideConversation(ctx, post, actor, in.Body.Attempt); err != nil {
		return nil, err
	}
	var changed deliveries.ChangedDelivery
	if failed {
		err = s.failDelivery(ctx, post, actor, in.Body)
	} else {
		var taken takenComment
		taken, err = s.takeDelivery(ctx, post, actor, in)
		changed.Body, changed.AlreadyAccepted = &taken.body, taken.already
	}
	if err != nil {
		return nil, deliveryRefusal(in.ID, err)
	}
	if changed.DeliveryItem, err = s.deliveryOf(ctx, post); err != nil {
		return nil, err
	}
	return &deliveries.ChangeAnswer{Body: changed}, nil
}

func (s *Server) outsideConversation(ctx context.Context, post deliveredPost, actor model.Actor, attempt int) error {
	if !post.direct {
		return nil
	}
	in, _, err := s.SeenInDirectConversation(ctx, post.session, post.head, actor.ID, post.id, attempt)
	if err == nil && !in {
		err = core.Errorf(apicode.ActorSessionMismatch, "%s", acceptForbiddenSession)
	}
	return err
}

func deliveryChangeRefusal(change deliveries.DeliveryChange) error {
	failed := change.State == deliveries.StateFailed
	for _, member := range []struct {
		name          string
		given, belong bool
	}{
		{"error", change.Error != nil, failed},
		{"command_outcome", change.CommandOutcome != nil, failed},
		{"envoy_stored_at", change.EnvoyStoredAt != nil, !failed},
		{"plugin_receipt_to_accept_ms", change.PluginReceiptToAcceptMS != nil, !failed},
		{"first_handling", change.FirstHandling != nil, !failed},
	} {
		if member.given && !member.belong {
			return core.InputErrorf(member.name, apicode.InvalidInput, "%s is no member of the state %s", member.name, change.State)
		}
	}
	if failed && change.Error == nil {
		return core.InputErrorf("error", apicode.InvalidInput, "error is required with the state failed: say why the session could not take the comment")
	}
	return nil
}

func (s *Server) takeDelivery(ctx context.Context, post deliveredPost, actor model.Actor, in *deliveries.ChangeInput) (takenComment, error) {
	var (
		storedAt  time.Time
		elapsedMs float64
	)
	if held := in.Body.PluginReceiptToAcceptMS; held != nil {
		storedAt, elapsedMs = acceptTiming(core.Deref(in.Body.EnvoyStoredAt), *held)
	}
	return s.takeComment(ctx, commentTake{
		actor: actor, comment: post.id, target: &post.target, number: in.Body.Attempt, storedAt: storedAt, elapsedMs: elapsedMs,
		prefer: []string{in.Prefer}, repeats: true, missing: missingDelivery(in.ID),
	}, acceptReceipt{saved: in.Body.State == deliveries.StateSaved, token: core.Deref(in.Body.FirstHandling)})
}

func (s *Server) failDelivery(ctx context.Context, post deliveredPost, actor model.Actor, change deliveries.DeliveryChange) error {
	if actor.Kind != "session" {
		return core.Errorf(apicode.ActorSessionMismatch, "only the session that got an attempt reports that it failed")
	}
	reason := core.LineFeedsOf(change.Error)
	if err := replacedErrorRefusal(apicode.InvalidInput, reason); err != nil {
		return core.InputErrorf("error", apicode.InvalidInput, "%s", err)
	}
	_, err := core.UnderWriteSchema(ctx, s.Server, func(ctx context.Context) (answeredComment, error) {
		return s.answerComment(ctx, commentAnswer{comment: post.id, actor: actor, input: CommentReplyInput{
			CommentReply:   posts.CommentReply{Target: &post.target, Attempt: change.Attempt, Error: reason},
			CommandOutcome: change.CommandOutcome,
		}})
	})
	return err
}

func (s *Server) failSideQuestion(ctx context.Context, in *deliveries.ChangeInput) (*deliveries.ChangeAnswer, error) {
	asked, err := s.askedDelivery(ctx, in.ID)
	if err != nil {
		return nil, err
	}
	actor, err := actingWriter(in.Callers(), in.Body.Actor)
	if err != nil {
		return nil, err
	}
	if in.Body.Attempt != 1 || asked.target != "session:"+actor.ID {
		return nil, missingDelivery(in.ID)
	}
	if _, err := s.answerSideQuestion(ctx, asked.id, actor, nil); err != nil {
		return nil, deliveryRefusal(in.ID, err)
	}
	return &deliveries.ChangeAnswer{Body: deliveries.ChangedDelivery{DeliveryItem: displaymodel.DeliveryItem{
		ID: displaymodel.DeliveryID(asked.id, asked.target), Target: asked.target, Attempts: []displaymodel.AttemptItem{},
	}}}, nil
}

func (s *Server) askedDelivery(ctx context.Context, delivery string) (deliveredPost, error) {
	id, target, _ := strings.Cut(delivery, ":")
	viewer, err := s.RequestViewer(ctx)
	if err != nil {
		return deliveredPost{}, core.ViewerReadRefusal(err)
	}
	writer, sees, err := core.SideQuestionWriter(ctx, s.Database(), id, viewer)
	if err != nil {
		return deliveredPost{}, fmt.Errorf("read the side question of delivery %s: %w", delivery, err)
	}
	if !sees || writer == "" || target != "session:"+writer {
		return deliveredPost{}, missingDelivery(delivery)
	}
	id, _ = access.CanonicalID(id)
	return deliveredPost{id: id, target: target}, nil
}

func (s *Server) repeatedChange(ctx context.Context, request *routing.Request, kept []byte) ([]byte, error) {
	delivery := request.PathValue("id")
	post, err := s.receivedDelivery(ctx, delivery)
	if isMissingDelivery(err) {
		_, err := s.askedDelivery(ctx, delivery)
		return kept, err
	}
	if err != nil {
		return nil, err
	}
	return s.deliveryAgain(ctx, post, kept)
}

func isMissingDelivery(err error) bool {
	refused, ok := errors.AsType[*apicode.Refused](err)
	return ok && refused.Code == apicode.DeliveryNotFound
}
