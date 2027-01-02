package conversations

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/dispatchops/deliveries"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func (s *Server) sendDeliveryAgain(ctx context.Context, in *deliveries.SendAgainInput) (*deliveries.SendAgainAnswer, error) {
	post, err := s.projectsDelivery(ctx, in.ID)
	if err != nil {
		return nil, err
	}
	actor, err := actingWriter(in.Callers(), in.Body.Actor)
	if err != nil {
		return nil, err
	}
	if err := s.sendPostAgain(ctx, post, actor, in.Body.Delivery); err != nil {
		return nil, deliveryRefusal(in.ID, err)
	}
	delivery, err := s.deliveryOf(ctx, post)
	if err != nil {
		return nil, err
	}
	return &deliveries.SendAgainAnswer{Body: delivery}, nil
}

func (s *Server) repeatedRetry(ctx context.Context, request *routing.Request, kept []byte) ([]byte, error) {
	post, err := s.projectsDelivery(ctx, request.PathValue("id"))
	if err != nil {
		return nil, err
	}
	var first struct {
		displaymodel.DeliveryItem
		Recipients json.RawMessage `json:"write_recipients,omitempty"`
	}
	if err := json.Unmarshal(kept, &first); err != nil {
		return nil, fmt.Errorf("read the kept answer of an attempt: %w", err)
	}
	now, err := s.deliveryOf(ctx, post)
	if err != nil {
		return nil, err
	}
	now.Attempts = slices.DeleteFunc(now.Attempts, func(attempt displaymodel.AttemptItem) bool {
		return !slices.ContainsFunc(first.Attempts, func(held displaymodel.AttemptItem) bool { return held.Attempt == attempt.Attempt })
	})
	first.DeliveryItem = now
	if first.Recipients != nil {
		withheld, err := s.attemptsWithheld(ctx, post)
		if err != nil {
			return nil, err
		}
		if withheld {
			if first.Recipients, err = json.Marshal(model.WriteRecipients{Items: []model.WriteRecipient{}, EventIDs: []int64{}}); err != nil {
				return nil, err
			}
		}
	}
	return json.Marshal(first)
}

func (s *Server) projectsDelivery(ctx context.Context, delivery string) (deliveredPost, error) {
	post, err := s.deliveredPostOf(ctx, delivery)
	if err != nil {
		return deliveredPost{}, err
	}
	tie, err := core.CallerProjectIn(ctx)
	if err != nil || !tie.Tied() {
		return post, err
	}
	project, private, err := s.projectOfPost(ctx, post)
	if err != nil {
		return deliveredPost{}, fmt.Errorf("read the project of delivery %s: %w", delivery, err)
	}
	if project == "" || !access.CredentialCovers(core.ListedCredential(ctx, tie), project, private) {
		return deliveredPost{}, core.OutsideScopeRefusal(tie, false)
	}
	return post, nil
}

func missingDelivery(delivery string) error {
	return core.Errorf(apicode.DeliveryNotFound, "no delivery %s", delivery)
}

func deliveryRefusal(delivery string, err error) error {
	refused, ok := errors.AsType[*apicode.Refused](err)
	if !ok {
		return err
	}
	switch refused.Code {
	case apicode.PostDeleted:
		return core.Errorf(apicode.CommentDeleted, "the comment is deleted")
	case apicode.CommentNotFound, apicode.MessageNotFound:
		return missingDelivery(delivery)
	}
	return err
}
