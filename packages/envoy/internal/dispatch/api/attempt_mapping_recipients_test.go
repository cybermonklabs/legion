package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestRecordedAudienceTranslatesLegacyAttemptAliases(t *testing.T) {
	f := newRecipientIssueFixture(t)
	path := "/api/v1/issues/" + f.issue + "/comments"
	key := uuid.NewString()
	body := map[string]any{"body": "A recorded legacy delivery."}
	first := f.request(t, http.MethodPost, path, body, false, key, true)
	if first.Code != http.StatusCreated {
		t.Fatalf("create the keyed post: %d %s", first.Code, first.Body.String())
	}
	var stored map[string]json.RawMessage
	if err := json.Unmarshal(first.Body.Bytes(), &stored); err != nil {
		t.Fatal(err)
	}
	var post string
	if err := json.Unmarshal(stored["id"], &post); err != nil || post == "" {
		t.Fatalf("read the keyed post id: %q, %v", post, err)
	}
	tx, err := f.db.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	seed := func(statement string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(t.Context(), statement, args...); err != nil {
			t.Fatalf("seed the recorded audience: %v", err)
		}
	}
	seed(`select set_config('dispatch.mirroring', 'on', true)`)
	seed(`insert into comment_mentions (comment_id, target, delivery)
		values ($1, 'session:current', 'steer')`, post)
	if err := storetest.AttemptHistoryIn(t.Context(), tx, func(pgx.Tx) error {
		seed(`insert into comment_deliveries
			(comment_id, target, attempt, post_attempt, delivery, session_id, state) values
			($1, 'session:decoy', 1, 1, 'steer', null, 'queued'),
			($1, 'role:reviewer', 1, 2, 'steer', null, 'queued'),
			($1, 'session:decoy', 2, 3, 'steer', null, 'queued')`, post)
		return nil
	}); err != nil {
		t.Fatalf("seed the recorded audience: %v", err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}

	holder := "shared-holder"
	for _, phase := range []struct {
		name    string
		session *string
		state   string
		kept    bool
	}{
		{"initially empty sessions", nil, "queued", true},
		{"later equal sessions", &holder, "queued", true},
		{"later sent attempts", &holder, "sent", false},
	} {
		t.Run(phase.name, func(t *testing.T) {
			pinned, err := f.db.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = pinned.Rollback(context.Background()) }()
			if _, err := pinned.Exec(t.Context(), `select set_config('dispatch.mirroring', 'on', true)`); err != nil {
				t.Fatal(err)
			}
			if _, err := pinned.Exec(t.Context(), `update comment_deliveries set session_id = $2, state = $3 where comment_id = $1`,
				post, phase.session, phase.state); err != nil {
				t.Fatal(err)
			}
			if _, err := pinned.Exec(t.Context(), `update comment_mentions set resolved_session_id = $2 where comment_id = $1`,
				post, phase.session); err != nil {
				t.Fatal(err)
			}
			if err := pinned.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			wantRole := model.WriteRecipient{Kind: "role", ID: "reviewer", SessionID: phase.session, State: "attempted", Attempts: []model.WriteRecipientAttempt{{
				ItemID: post, Target: "role:reviewer", SessionID: phase.session, State: phase.state, Kept: phase.kept, Attempt: 1, Delivery: "steer",
			}}}
			wantDecoy := model.WriteRecipient{Kind: "session", ID: "decoy", State: "attempted", Attempts: []model.WriteRecipientAttempt{{
				ItemID: post, Target: "session:decoy", SessionID: phase.session, State: phase.state, Kept: phase.kept, Attempt: 2, Delivery: "steer",
			}}}
			wantSeries := model.WriteRecipient{Kind: "session", ID: "decoy", State: "attempted", Attempts: []model.WriteRecipientAttempt{
				{ItemID: post, Target: "session:decoy", SessionID: phase.session, State: phase.state, Kept: phase.kept, Attempt: 1, Delivery: "steer"},
				{ItemID: post, Target: "session:decoy", SessionID: phase.session, State: phase.state, Kept: phase.kept, Attempt: 2, Delivery: "steer"},
			}}
			for _, row := range []struct {
				name, kind string
				target     *string
				attempt    int
				want       []model.WriteRecipient
			}{
				{name: "legacy alias without a target", kind: "message.delivery", attempt: 2, want: []model.WriteRecipient{wantRole}},
				{name: "legacy alias with an empty target", kind: "message.delivery", attempt: 2, target: new(""), want: []model.WriteRecipient{wantRole}},
				{name: "legacy alias with its stored role target", kind: "message.delivery", attempt: 2, target: new("role:reviewer"), want: []model.WriteRecipient{wantRole}},
				{name: "another target cannot redirect the alias", kind: "message.delivery", attempt: 2, target: new("session:decoy"), want: []model.WriteRecipient{}},
				{name: "a reached session cannot replace the target", kind: "message.delivery", attempt: 2, target: new("session:shared-holder"), want: []model.WriteRecipient{}},
				{name: "missing alias cannot select another attempt", kind: "message.delivery", attempt: 4, want: []model.WriteRecipient{}},
				{name: "comment receipt keeps its local address", kind: "comment.delivery", attempt: 2, target: new("session:decoy"), want: []model.WriteRecipient{wantDecoy}},
				{name: "comment creation keeps every attempt", kind: "comment.created", want: []model.WriteRecipient{wantRole, wantSeries}},
				{name: "legacy creation keeps every attempt", kind: "message.created", want: []model.WriteRecipient{wantRole, wantSeries}},
			} {
				t.Run(row.name, func(t *testing.T) {
					payload := map[string]any{"attempt": row.attempt, "session_id": "obsolete-holder", "state": "failed", "delivery": "btw"}
					switch row.kind {
					case "message.delivery":
						payload["message_id"] = post
					case "comment.delivery":
						payload["comment_id"] = post
					default:
						payload["id"] = post
					}
					if row.target != nil {
						payload["target"] = *row.target
					}
					encoded, err := json.Marshal(payload)
					if err != nil {
						t.Fatal(err)
					}
					var eventID int64
					if err := f.db.Pool.QueryRow(t.Context(), `insert into events (seq, type, actor, payload, notify, published_at)
						values (0, $1, '{"kind":"user","id":"alice"}', $2, false, now()) returning id`, row.kind, encoded).Scan(&eventID); err != nil {
						t.Fatalf("seed the stored %s event: %v", row.kind, err)
					}
					stored["write_recipients"], err = json.Marshal(model.WriteRecipients{Known: true, Items: []model.WriteRecipient{}, EventIDs: []int64{eventID}})
					if err != nil {
						t.Fatal(err)
					}
					answer, err := json.Marshal(stored)
					if err != nil {
						t.Fatal(err)
					}
					tag, err := f.db.Pool.Exec(t.Context(), `update request_keys set response = $2
						where idempotency_key = $1 and status = 201`, key, answer)
					if err != nil || tag.RowsAffected() != 1 {
						t.Fatalf("keep the legacy event's keyed answer: rows=%d err=%v", tag.RowsAffected(), err)
					}
					response := f.request(t, http.MethodPost, path, body, false, key, true)
					got := audienceOf(t, response)
					if response.Header().Get(contracts.IdempotencyReplayedHeader) != "?1" || !got.Known || !slices.Equal(got.EventIDs, []int64{eventID}) {
						t.Fatalf("replay did not read the stored event audience: headers=%v audience=%#v", response.Header(), got)
					}
					if !reflect.DeepEqual(got.Items, row.want) {
						t.Fatalf("recorded audience = %#v, want %#v; response=%s", got.Items, row.want, response.Body.String())
					}
				})
			}
		})
	}
}
