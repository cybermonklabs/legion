package api

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func aliasRelayState(t *testing.T, rig *intentRig, post string) string {
	t.Helper()
	var state string
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select jsonb_agg(to_jsonb(d) order by target, attempt)::text
		from comment_deliveries d where comment_id = $1`, post).Scan(&state); err != nil {
		t.Fatal(err)
	}
	return state
}

func seedAliasRelayIntent(t *testing.T, rig *intentRig, kind, target string, number int, direct bool) model.DeliveryIntent {
	t.Helper()
	post := uuid.NewString()
	tx, err := rig.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(t.Context(), sql, args...); err != nil {
			t.Fatalf("seed mapped relay rows: %v", err)
		}
	}
	exec(`set local session_replication_role = replica`)
	if direct {
		exec(`insert into comments (id, direct_session_id, author, body, send_key_form)
			values ($1, 's-alias', '{"kind":"user","id":"alice"}', 'An aliased direct post.', 'message')`, post)
	} else {
		exec(`insert into comments (id, issue_key, author, body)
			values ($1, $2, '{"kind":"user","id":"alice"}', 'An aliased issue post.')`, post, rig.issue)
	}
	exec(`insert into comment_mentions (comment_id, target, delivery) values ($1, $2, 'steer')`, post, target)
	exec(`insert into comment_deliveries (comment_id, target, attempt, post_attempt, delivery, state, claimed_at)
		values ($1, $2, 1, 7, 'steer', 'pending', now()),
		       ($1, $2, 7, 19, 'steer', 'failed', now() - interval '5 minutes')`, post, target)
	var id string
	if err := tx.QueryRow(t.Context(), `
		insert into delivery_intents (`+model.DeliveryIntentInsertColumns+`)
		select $2, $1::uuid, $3, $4, null, null, null, 's-alias', 'direct', 'steer', false, $1::uuid::text || ':alias', claimed_at
		from comment_deliveries where comment_id = $1::uuid and target = $3 and attempt = 1 returning id::text`,
		post, kind, target, number).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	intents := intentsOf(t, rig.database, post)
	if len(intents) != 1 || intents[0].ID != id {
		t.Fatalf("seeded intents: %+v", intents)
	}
	return intents[0]
}

func TestLegacyIntentFrameAndReceiptKeepCanonicalAttempt(t *testing.T) {
	t.Parallel()
	listener := newReadAsBeforeListener(t, map[string]readAsBeforeSession{
		"s-alias": {title: "alias recipient", capabilities: []string{"steer"}},
	}, map[string]string{"alias-reviewer": "s-alias"})
	rig := newIntentRig(t, "ALFR", listener, nil, testServerOptions{})
	for _, row := range []struct {
		name, kind, target string
		direct             bool
	}{
		{"message direct frame", model.IntentPostMessage, "session:s-alias", true},
		{"broadcast role receipt", model.IntentPostBroadcast, "role:alias-reviewer", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			intent := seedAliasRelayIntent(t, rig, row.kind, row.target, 7, row.direct)
			mark := rig.listened.mark()
			outcome, err := rig.served.background().RelayIntent(t.Context(), intent, nil, model.Fence{})
			if err != nil || !outcome.Settled || outcome.State != model.IntentSent {
				t.Fatalf("relay legacy alias 7: %+v, %v", outcome, err)
			}
			var sends []listenerRequest
			for _, request := range rig.listened.since(mark) {
				if request.method == http.MethodPost && request.path == "/v1/messages/send" {
					sends = append(sends, request)
				}
			}
			if len(sends) != 1 || sends[0].session != "s-alias" || sends[0].idempotencyKey != intent.DedupeID {
				t.Fatalf("listener sends: %+v", sends)
			}
			var frame struct {
				Event struct {
					Type    string `json:"type"`
					Payload struct {
						Deliveries []map[string]json.RawMessage `json:"deliveries"`
					} `json:"payload"`
				} `json:"event"`
				Delivery struct {
					Target  string `json:"target"`
					Attempt int    `json:"attempt"`
				} `json:"delivery"`
			}
			if err := json.Unmarshal([]byte(sends[0].payload), &frame); err != nil {
				t.Fatal(err)
			}
			if frame.Event.Type != "comment.created" || frame.Delivery.Target != row.target || frame.Delivery.Attempt != 1 {
				t.Errorf("frame: %+v, want a comment frame of %s local attempt 1", frame, row.target)
			}
			if row.direct {
				if len(frame.Event.Payload.Deliveries) != 2 {
					t.Fatalf("nested deliveries: %+v", frame.Event.Payload.Deliveries)
				}
				for index, delivery := range frame.Event.Payload.Deliveries {
					var number int
					if err := json.Unmarshal(delivery["attempt"], &number); err != nil {
						t.Fatal(err)
					}
					if want := []int{1, 7}[index]; number != want || delivery["post_attempt"] != nil {
						t.Errorf("nested delivery: %+v, want local attempt %d and no alias member", delivery, want)
					}
				}
			}
			if got := commentDeliveryReceipts(t, rig.database, intent.PostID, row.target, 1); got != "sent///s-alias" {
				t.Errorf("canonical receipt: %q", got)
			}
			if got := commentDeliveryReceipts(t, rig.database, intent.PostID, row.target, 7); got != "" {
				t.Errorf("decoy has a receipt: %q", got)
			}
		})
	}
}

func TestLegacyIntentMissingOrWrongAliasLeavesDecoyUntouched(t *testing.T) {
	t.Parallel()
	listener := newReadAsBeforeListener(t, map[string]readAsBeforeSession{
		"s-alias": {title: "alias recipient", capabilities: []string{"steer"}},
	}, nil)
	rig := newIntentRig(t, "ALNO", listener, nil, testServerOptions{})
	for _, row := range []struct {
		name   string
		number int
		wrong  bool
	}{
		{"missing alias equals local number", 1, false},
		{"wrong witness target", 7, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			intent := seedAliasRelayIntent(t, rig, model.IntentPostMessage, "session:s-alias", row.number, false)
			if row.wrong {
				if _, err := rig.database.Pool.Exec(t.Context(), `update delivery_intents set target = 'role:wrong' where id = $1`, intent.ID); err != nil {
					t.Fatal(err)
				}
				intent.Target = "role:wrong"
			}
			unchanged := aliasRelayState(t, rig, intent.PostID)
			mark := rig.listened.mark()
			outcome, err := rig.served.background().RelayIntent(t.Context(), intent, nil, model.Fence{})
			if err != nil || !outcome.Settled || outcome.State != model.IntentRefused {
				t.Fatalf("invalid legacy address outcome: %+v, %v", outcome, err)
			}
			if after := aliasRelayState(t, rig, intent.PostID); after != unchanged {
				t.Errorf("invalid legacy address mutated a stored attempt:\nbefore %s\nafter %s", unchanged, after)
			}
			for _, request := range rig.listened.since(mark) {
				if request.method == http.MethodPost {
					t.Errorf("invalid legacy address sent %+v", request)
				}
			}
		})
	}
}

func TestLegacyIntentRenewsAndUndoesOnlyCanonicalAttempt(t *testing.T) {
	t.Parallel()
	listener := newReadAsBeforeListener(t, map[string]readAsBeforeSession{
		"s-alias": {title: "alias recipient", capabilities: []string{"steer"}},
	}, nil)
	rig := newIntentRig(t, "ALRU", listener, nil, testServerOptions{})
	intent := seedAliasRelayIntent(t, rig, model.IntentPostMessage, "session:s-alias", 7, true)
	c := &commentRelay{s: rig.served, intent: intent}
	if found, err := c.load(t.Context()); err != nil || !found {
		t.Fatalf("load relay: found=%v err=%v", found, err)
	}
	state, err := c.inspectAndClaim(t.Context())
	if err != nil || state.done || state.heldByOther || state.claim.attempt != 1 {
		t.Fatalf("claim mapped row: %+v, %v", state, err)
	}
	if _, instead, err := c.prepare(t.Context(), state.claim); err != nil || instead != nil {
		t.Fatalf("prepare mapped row: %+v, %v", instead, err)
	}
	if c.send.directSend == nil || c.send.directSend.MessageID != intent.PostID || c.send.directSend.Attempt != 1 {
		t.Errorf("direct-send callback address: %+v, want the post and local attempt 1", c.send.directSend)
	}
	renewed, held, err := rig.served.renewCommentIntentClaim(t.Context(), intent, c.renewed)
	if err != nil || !held || renewed.attempt != 1 {
		t.Fatalf("renew mapped row: %+v held=%v err=%v", renewed, held, err)
	}
	if err := c.undoStopped(t.Context()); err != nil {
		t.Fatal(err)
	}
	var canonicalState, decoyState string
	var session *string
	var canonicalClaim, decoyClaim time.Time
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select d.state, d.session_id, d.claimed_at, decoy.state, decoy.claimed_at
		from comment_deliveries d join comment_deliveries decoy on decoy.comment_id = d.comment_id
		where d.comment_id = $1 and d.target = $2 and d.attempt = 1 and decoy.target = d.target and decoy.attempt = 7`,
		intent.PostID, intent.Target).Scan(&canonicalState, &session, &canonicalClaim, &decoyState, &decoyClaim); err != nil {
		t.Fatal(err)
	}
	if canonicalState != "pending" || session != nil || !canonicalClaim.Equal(renewed.claimedAt) || decoyState != "failed" || !decoyClaim.Before(canonicalClaim) {
		t.Errorf("after undo: canonical=%s session=%v claim=%s decoy=%s claim=%s", canonicalState, session, canonicalClaim, decoyState, decoyClaim)
	}
	wrongClaim := renewed
	wrongClaim.attempt = 7
	if _, held, err := rig.served.renewCommentIntentClaim(t.Context(), intent, wrongClaim); err != nil || held {
		t.Errorf("renew decoy through legacy alias: held=%v err=%v", held, err)
	}
}
