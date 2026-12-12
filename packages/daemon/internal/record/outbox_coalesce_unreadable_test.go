package record

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
)

func TestUnreadableOldestCoalescingRowIsSkipped(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Now()
	for _, tc := range []struct {
		name    string
		issue   string
		payload OutboxPayload
		run     func(*Postgres, pgx.Tx) (int64, bool, error)
	}{
		{
			name: "intake-give-up", issue: "LEGION",
			payload: ControllerNotice{Kind: IntakeGaveUpNotice, Count: 1, GiveUps: []NoticeGiveUp{{ID: 1, Consumer: "consumer", Subject: "subject"}}},
			run: func(s *Postgres, tx pgx.Tx) (int64, bool, error) {
				id, err := s.countIntakeGiveUp(ctx, tx, "LEGION", NoticeGiveUp{ID: 2, Consumer: "consumer", Subject: "subject"}, now)
				return id, false, err
			},
		},
		{
			name: "hook-prompt", issue: "LEGION-208",
			payload: UndeliveredHookPrompts{Role: claim.RoleTester, Paragraphs: []string{"first"}}.Message("LEGION-208"),
			run: func(s *Postgres, tx pgx.Tx) (int64, bool, error) {
				_, opened, err := s.NameUndeliveredHookPrompt(ctx, tx, "LEGION-208", claim.RoleTester, "second", now, time.Hour)
				return 0, opened, err
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := migratedStore(t)
			s := NewStore()
			readable, err := NewOutboxRow(tc.issue, tc.payload, now.Add(time.Minute))
			if err != nil {
				t.Fatal(err)
			}
			unreadable := readable
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(unreadable.Payload, &fields); err != nil {
				t.Fatal(err)
			}
			fields["crit"] = json.RawMessage(`["probeKey"]`)
			fields["probeKey"] = json.RawMessage(`1`)
			unreadable.Payload, err = json.Marshal(fields)
			if err != nil {
				t.Fatal(err)
			}
			var oldID, goodID, updatedID int64
			var opened bool
			inTx(t, st, func(tx pgx.Tx) {
				oldID, err = s.EnqueueID(ctx, tx, unreadable)
				if err != nil {
					t.Fatal(err)
				}
				goodID, err = s.EnqueueID(ctx, tx, readable)
				if err != nil {
					t.Fatal(err)
				}
				updatedID, opened, err = tc.run(s, tx)
				if err != nil {
					t.Fatal(err)
				}
			})
			if opened || updatedID != 0 && updatedID != goodID {
				t.Fatalf("opened %v, updated %d, want existing %d", opened, updatedID, goodID)
			}
			var count int
			var unchanged bool
			if err := st.Pool().QueryRow(ctx, `select (select count(*) from outbox where issue = $1), (select payload = $3::jsonb from outbox where id = $2)`, tc.issue, oldID, string(unreadable.Payload)).Scan(&count, &unchanged); err != nil {
				t.Fatal(err)
			}
			if count != 2 || !unchanged {
				t.Fatalf("found %d rows, oldest unchanged=%v; want two and unchanged", count, unchanged)
			}
			var updated []byte
			if err := st.Pool().QueryRow(ctx, `select payload from outbox where id = $1`, goodID).Scan(&updated); err != nil {
				t.Fatal(err)
			}
			if tc.name == "intake-give-up" {
				var notice ControllerNotice
				if err := json.Unmarshal(updated, &notice); err != nil {
					t.Fatal(err)
				}
				if notice.Count != 2 || len(notice.GiveUps) != 2 || notice.GiveUps[1].ID != 2 {
					t.Fatalf("updated notice = %#v", notice)
				}
			} else {
				var message MessagePost
				if err := json.Unmarshal(updated, &message); err != nil {
					t.Fatal(err)
				}
				if message.HookPrompts == nil || len(message.HookPrompts.Paragraphs) != 2 || message.HookPrompts.Paragraphs[1] != "second" {
					t.Fatalf("updated message = %#v", message)
				}
			}
		})
	}
}
