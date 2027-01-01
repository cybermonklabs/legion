package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/frameprojects"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/internal/visible"
)

func TestKeptRoleForwardsExposeOnlyTheReadersMentionKey(t *testing.T) {
	t.Parallel()
	for _, immediate := range []bool{false, true} {
		t.Run(fmt.Sprintf("immediate=%t", immediate), func(t *testing.T) {
			t.Parallel()
			harness := newListenerDeliveryHarness(t)
			enableRoleFixtureAtomicPublishing(t, harness.client)
			harness.config.controllerDeliveryGate = true
			const role, reader, other, key = "recipient-metadata", "ses_recipient_metadata_reader", "ses_recipient_metadata_other", "TT-1"
			lane := newKeptLaneUnderClaim(t, harness, func(int, string, contracts.Envelope) error { return nil })
			frames := takenForwards(t, harness, reader)
			database, broker := migratedDispatchDatabase(t), events.NewBroker()
			keptRoleAdmission(t, harness.client, database, reader)
			gateOn := func(deps *outbox.Deps) { deps.ControllerDeliveryGate = true }
			outboxRoleIssue(t, database, key, role)
			var commentID string
			if err := database.Pool.QueryRow(t.Context(), `insert into comments (issue_key, author, body)
				values ($1, '{"kind":"user","id":"alice"}', '@reviewer @tester') returning id::text`, key).Scan(&commentID); err != nil {
				t.Fatal(err)
			}
			var mentions []model.Mention
			for _, mention := range []struct{ target, session string }{{"role:reviewer", reader}, {"role:tester", other}} {
				if _, err := database.Pool.Exec(t.Context(), `insert into comment_mentions (comment_id, target, delivery) values ($1, $2, 'steer')`, commentID, mention.target); err != nil {
					t.Fatal(err)
				}
				if _, err := database.Pool.Exec(t.Context(), `insert into comment_deliveries
					(comment_id, target, attempt, delivery, session_id, state, error, created_at)
					values ($1, $2, 1, 'steer', $3, 'failed', 'delivery failed', now() - interval '2 minutes')`, commentID, mention.target, mention.session); err != nil {
					t.Fatal(err)
				}
				mentions = append(mentions, model.Mention{Target: mention.target, Delivery: "steer", SessionID: new(mention.session)})
			}
			event := outboxEvent(t, database, broker, model.Event{
				IssueKey: new(key), Type: "comment.created", Actor: model.Actor{Kind: "user", ID: "alice"},
				Payload: model.CommentEventPayload{Comment: model.Comment{
					ID: commentID, IssueKey: new(key), Body: "@reviewer @tester", Mentions: mentions,
				}, SuppressRoute: true, SuppressedRoute: "role:" + role, SuppressedRouteSessionID: new(reader)},
			})
			if _, err := database.Pool.Exec(t.Context(), `insert into delivery_intents
				(post_kind, post_id, target, attempt, event_id, event_owner, event_seq, addressee, reason, delivery, dedupe_id, state, settled_at)
				select 'comment', comment_id, target, attempt, $2, 'issue:' || $3::text, $4, session_id, 'mention', delivery,
				       comment_id::text || ':' || target || ':' || delivery, state, now()
				from comment_deliveries where comment_id = $1`, commentID, event.ID, key, event.Seq); err != nil {
				t.Fatal(err)
			}
			if immediate {
				publisher := &keptUnderAClaim{Client: harness.client, nth: 1, claim: func() {
					lane.register(t, reader)
					if _, _, err := harness.registry.SetRole(reader, "test-machine", role, false); err != nil {
						t.Error(err)
					}
				}}
				runOutboxWithRoleWake(t, harness, database, broker, publisher, nil, true, gateOn)
			} else {
				runOutboxWithRoleWake(t, harness, database, broker, harness.client, nil, true, gateOn)
				waitForKeptRoleMessage(t, harness.client, role, fmt.Sprintf("dispatch-%d", event.ID))
				lane.register(t, reader)
				lane.claim(t, reader, role)
			}
			forwarded := testwait.Receive(t, "the producer's kept role copy to reach its holder", frames)
			wantKey := contracts.AgentSendDedupeKey(reader, model.CommentMentionIdempotencyKey(commentID, "role:reviewer", "steer", 1))
			if forwarded.DedupeKey != wantKey || len(forwarded.MentionDedupeKeys) != 2 {
				t.Fatalf("the actual forward did not select the holder's key from both mentions: %+v", forwarded)
			}
			for _, payloadUnchanged := range []bool{false, true} {
				item := forwarded
				if payloadUnchanged {
					item.Payload = `{"id":41,"issue_key":"TT-1","project":"TT","seq":1,"type":"issue.updated","actor":{"kind":"user","id":"alice"},"payload":{"title":"unchanged"}}`
				}
				original := marshalListenerEnvelope(t, item)
				shown := original
				for range 2 {
					var err error
					shown, err = frameprojects.Read(shown).Cut(frameprojects.Reader{Session: reader, Sees: func(project string) bool { return project == "TT" }})
					if err != nil {
						t.Fatal(err)
					}
				}
				var received contracts.Envelope
				if err := json.Unmarshal(shown, &received); err != nil {
					t.Fatal(err)
				}
				if bytes.Contains(shown, []byte(other)) || received.DedupeKey != wantKey || len(received.MentionDedupeKeys) != 1 || received.MentionDedupeKeys[reader] != wantKey {
					t.Fatalf("forwarder's chosen key or recipient privacy lost: %s", shown)
				}
				public := privateFrameVerdict(mailAccess{known: true, receives: []string{"TT"}}, visible.PrivateList{State: visible.ListWhole}, storedScope(reader, contracts.LegacyAgentSubject(reader), original))
				if public.action != framePass || !bytes.Equal(public.data(original), original) {
					t.Fatalf("the all-public producer frame changed: %s", public.data(original))
				}
			}
		})
	}
}
