package record

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
)

func TestEveryPayloadRewriteKeepsCritAndUnknownFields(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name    string
		issue   string
		payload OutboxPayload
		run     func(*Postgres, pgx.Tx) error
	}{
		{
			name: "countIntakeGiveUp", issue: "LEGION",
			payload: ControllerNotice{Kind: IntakeGaveUpNotice, Count: 1, GiveUps: []NoticeGiveUp{{ID: 1, Consumer: "consumer", Subject: "subject"}}},
			run: func(s *Postgres, tx pgx.Tx) error {
				_, err := s.countIntakeGiveUp(ctx, tx, "LEGION", NoticeGiveUp{ID: 2, Consumer: "consumer", Subject: "subject"}, now)
				return err
			},
		},
		{
			name: "NameUndeliveredHookPrompt", issue: "LEGION-208",
			payload: UndeliveredHookPrompts{Role: claim.RoleTester, Paragraphs: []string{"first"}}.Message("LEGION-208"),
			run: func(s *Postgres, tx pgx.Tx) error {
				_, _, err := s.NameUndeliveredHookPrompt(ctx, tx, "LEGION-208", claim.RoleTester, "second", now, time.Hour)
				return err
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := migratedStore(t)
			s := NewStore()
			row, err := NewOutboxRow(tc.issue, tc.payload, now.Add(time.Minute))
			if err != nil {
				t.Fatal(err)
			}
			row.CreatedAt = now
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(row.Payload, &fields); err != nil {
				t.Fatal(err)
			}
			fields["crit"] = json.RawMessage(`[]`)
			fields["probeKey"] = json.RawMessage(`"kept"`)
			row.Payload, err = json.Marshal(fields)
			if err != nil {
				t.Fatal(err)
			}
			var id int64
			inTx(t, st, func(tx pgx.Tx) {
				id, err = s.EnqueueID(ctx, tx, row)
				if err != nil {
					t.Fatal(err)
				}
			})
			inTx(t, st, func(tx pgx.Tx) {
				if err := tc.run(s, tx); err != nil {
					t.Fatal(err)
				}
			})
			inTx(t, st, func(tx pgx.Tx) {
				var payload []byte
				if err := tx.QueryRow(ctx, `select payload from outbox where id = $1`, id).Scan(&payload); err != nil {
					t.Fatal(err)
				}
				var got map[string]json.RawMessage
				if err := json.Unmarshal(payload, &got); err != nil {
					t.Fatal(err)
				}
				if string(got["crit"]) != `[]` || string(got["probeKey"]) != `"kept"` {
					t.Fatalf("rewrite dropped fields: %s", payload)
				}
				switch tc.name {
				case "countIntakeGiveUp":
					if string(got["count"]) != `2` {
						t.Fatalf("count = %s", got["count"])
					}
				case "NameUndeliveredHookPrompt":
					var post MessagePost
					if err := json.Unmarshal(payload, &post); err != nil {
						t.Fatal(err)
					}
					if post.HookPrompts == nil || len(post.HookPrompts.Paragraphs) != 2 || post.HookPrompts.Paragraphs[1] != "second" {
						t.Fatalf("prompts = %#v", post.HookPrompts)
					}
				}
			})
		})
	}
}
