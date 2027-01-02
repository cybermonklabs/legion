//go:build testhooks

package testserver

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/listenerwire"
)

type keptAttempt struct {
	Post        listenerwire.DispatchPost
	SettleUnder func(ctx context.Context, outcome conversations.SendOutcomeForTest) (string, error)
	Read        func() (state string, failure, envelope *string, receipts string)
}

func (a keptAttempt) Settle(outcome conversations.SendOutcomeForTest) (string, error) {
	return a.SettleUnder(context.Background(), outcome)
}

func SeedKeptAttempt(t *testing.T, s *api.ServerForTest, database *store.Store, issue, kind, target string) keptAttempt {
	t.Helper()
	ctx := context.Background()
	actor := model.Actor{Kind: "user", ID: "alice"}
	var id string
	var claimed time.Time
	relayed := func(postKind, reason string, attemptOf func(model.DeliveryIntent) conversations.RelayedAttemptForTest) func(context.Context, conversations.SendOutcomeForTest) (string, error) {
		intent := model.DeliveryIntent{PostKind: postKind, PostID: id, Target: target, Attempt: 1}
		if err := database.Pool.QueryRow(ctx, `
			insert into delivery_intents (post_kind, post_id, target, attempt, addressee, reason, delivery, dedupe_id, claimed_at)
			values ($1, $2, $3, 1, $4, $5, 'steer', $6, $7) returning id::text
		`, postKind, id, target, target, reason, "kept-"+id, claimed).Scan(&intent.ID); err != nil {
			t.Fatalf("commit the intent of %s %s: %v", postKind, id, err)
		}
		attempt := attemptOf(intent)
		return func(ctx context.Context, outcome conversations.SendOutcomeForTest) (string, error) {
			in := *conversations.NewRelaySettleForTest(conversations.RelaySettleFieldsForTest{Claim: *conversations.NewAttemptClaimForTest(conversations.AttemptClaimFieldsForTest{Attempt: 1, ClaimedAt: claimed}), UpdateAttempt: true})
			(*conversations.RelaySettleIntentStateForTest(&in)) = conversations.IntentStateForOutcomeForTest(outcome)
			(*conversations.RelaySettleAttemptStateForTest(&in)), (*conversations.RelaySettleFailureForTest(&in)) = conversations.DeliveryOutcomeForTest(conversations.SendOutcomeFailureForTest(&outcome), conversations.SendOutcomeQueuedForTest(&outcome))
			(*conversations.RelaySettleEnvelopeIDForTest(&in)), (*conversations.RelaySettleDuplicateForTest(&in)) = conversations.SendOutcomeEnvelopeIDForTest(&outcome), conversations.SendOutcomeDuplicateForTest(&outcome)
			settled, err := api.ServerSettleRelayIntentForTest(s, ctx, intent, attempt, in, model.Fence{})
			return settled.State, err
		}
	}
	if kind == listenerwire.DispatchPostComment {
		if err := database.Pool.QueryRow(ctx, `
			insert into comments (issue_key, author, body) values ($1, '{"kind":"user","id":"alice"}', 'For the role.') returning id::text
		`, issue).Scan(&id); err != nil {
			t.Fatalf("create the comment: %v", err)
		}
		if _, err := database.Pool.Exec(ctx, `
			insert into comment_mentions (comment_id, target, delivery) values ($1, $2, 'steer')
		`, id, target); err != nil {
			t.Fatalf("mention %s in comment %s: %v", target, id, err)
		}
		if err := database.Pool.QueryRow(ctx, `
			insert into comment_deliveries (comment_id, target, attempt, delivery, state, claimed_at)
			values ($1, $2, 1, 'steer', 'pending', now()) returning claimed_at
		`, id, target).Scan(&claimed); err != nil {
			t.Fatalf("claim attempt 1 of comment %s: %v", id, err)
		}
		comment, err := api.ServerLoadCommentForTest(s, ctx, database.Pool, id)
		if err != nil {
			t.Fatalf("load comment %s: %v", id, err)
		}
		return keptAttempt{
			Post: listenerwire.DispatchPost{Kind: kind, ID: id},
			SettleUnder: relayed(model.IntentPostComment, model.IntentReasonMention, func(intent model.DeliveryIntent) conversations.RelayedAttemptForTest {
				return api.NewCommentRelayForTest(api.CommentRelayFieldsForTest{S: s, Intent: intent, Comment: comment, Actor: actor})
			}),
			Read: func() (string, *string, *string, string) {
				var state string
				var failure, envelope *string
				if err := database.Pool.QueryRow(ctx, `
					select state, error, envelope_id from comment_deliveries where comment_id = $1 and target = $2 and attempt = 1
				`, id, target).Scan(&state, &failure, &envelope); err != nil {
					t.Fatalf("read comment %s's attempt: %v", id, err)
				}
				return state, failure, envelope, apitest.CommentDeliveryReceipts(t, database, id, target, 1)
			},
		}
	}
	if err := database.Pool.QueryRow(ctx, `
		insert into messages (issue_key, author, body, target) values ($1, '{"kind":"user","id":"alice"}', 'For the role.', $2)
		returning id::text
	`, issue, target).Scan(&id); err != nil {
		t.Fatalf("create the message: %v", err)
	}
	if err := database.Pool.QueryRow(ctx, `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, claimed_at, requested_by)
		values ($1, 1, 'steer', '', 'pending', now(), '{"kind":"user","id":"alice"}') returning claimed_at
	`, id).Scan(&claimed); err != nil {
		t.Fatalf("claim attempt 1 of message %s: %v", id, err)
	}
	comment, err := api.ServerLoadCommentForTest(s, ctx, database.Pool, id)
	if err != nil {
		t.Fatalf("load the comment of message %s: %v", id, err)
	}
	return keptAttempt{
		Post: listenerwire.DispatchPost{Kind: kind, ID: id},
		SettleUnder: relayed(model.IntentPostMessage, model.IntentReasonDirect, func(intent model.DeliveryIntent) conversations.RelayedAttemptForTest {
			return api.NewCommentRelayForTest(api.CommentRelayFieldsForTest{S: s, Intent: intent, Comment: comment, Actor: actor})
		}),
		Read: func() (string, *string, *string, string) {
			var state string
			var failure, envelope *string
			if err := database.Pool.QueryRow(ctx, `
				select state, error, envelope_id from comment_deliveries where comment_id = $1 and target = $2 and attempt = 1
			`, id, target).Scan(&state, &failure, &envelope); err != nil {
				t.Fatalf("read message %s's attempt: %v", id, err)
			}
			return state, failure, envelope, apitest.CommentDeliveryReceipts(t, database, id, target, 1)
		},
	}
}
