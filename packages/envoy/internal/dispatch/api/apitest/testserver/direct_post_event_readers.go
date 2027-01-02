//go:build testhooks

package testserver

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (rig *DirectPostRig) AppendMessageEvents(t *testing.T, message, text, answer, answerText string) {
	t.Helper()
	ctx := context.Background()
	alice, session, target := model.Actor{Kind: "user", ID: "alice"}, model.Actor{Kind: "session", ID: apitest.DirectSession}, "session:"+apitest.DirectSession
	if err := pgx.BeginFunc(ctx, rig.Database.Pool, func(tx pgx.Tx) error {
		for _, event := range []model.Event{
			{Type: "message.created", Actor: alice, Payload: model.MessageEventPayload{
				Message: model.Message{ID: message, Author: alice, Body: text, Target: &target},
			}},
			{Type: "message.delivery", Actor: alice, Payload: model.MessageDeliveryEventPayload{
				MessageID: message, Attempt: 1, Delivery: "steer", SessionID: apitest.DirectSession, Target: target, State: model.DeliveryStateSent,
			}},
			{Type: "message.accepted", Actor: session, Payload: model.MessageAcceptedEventPayload{
				MessageID: message, Attempt: 1, SessionID: apitest.DirectSession, AcceptedAs: "user_turn", Target: target,
			}},
			{Type: "message.answered", Actor: session, Payload: model.MessageEventPayload{
				Message: model.Message{ID: answer, Author: session, Body: answerText, Target: &target, InReplyTo: &message,
					ReplyBlock: &model.ReplyBlock{Node: "message/" + message + "#b1", BlockID: "b1", Text: text}},
			}},
		} {
			if _, err := api.ServerDepsForTest(rig.Served).Events.Append(ctx, tx, event); err != nil {
				return fmt.Errorf("%s: %w", event.Type, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("append main's events of the message %s: %v", message, err)
	}
}
