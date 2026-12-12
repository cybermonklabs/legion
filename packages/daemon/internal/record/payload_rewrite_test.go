package record

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/testoutbox"
)

func TestEveryPayloadRewriteKeepsCritAndUnknownFields(t *testing.T) {
	t.Parallel()
	// Each case names the payload-writing statement it tests; the source inventory then requires
	// a passing case for every such statement of this package (testoutbox.RequireRewriteCases).
	var ran []string
	rewrite := func(site, name string, test func(t *testing.T)) {
		t.Helper()
		if t.Run(name, test) {
			ran = append(ran, site)
		}
	}
	ctx := context.Background()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		site    string
		name    string
		issue   string
		payload OutboxPayload
		run     func(*Postgres, pgx.Tx) error
	}{
		{
			site: "internal/record/intake_failures.go:countIntakeGiveUp", name: "countIntakeGiveUp", issue: "LEGION",
			payload: ControllerNotice{Kind: IntakeGaveUpNotice, Count: 1, GiveUps: []NoticeGiveUp{{ID: 1, Consumer: "consumer", Subject: "subject"}}},
			run: func(s *Postgres, tx pgx.Tx) error {
				_, err := s.countIntakeGiveUp(ctx, tx, "LEGION", NoticeGiveUp{ID: 2, Consumer: "consumer", Subject: "subject"}, now)
				return err
			},
		},
		{
			site: "internal/record/store.go:NameUndeliveredHookPrompt", name: "NameUndeliveredHookPrompt", issue: "LEGION-208",
			payload: UndeliveredHookPrompts{Role: claim.RoleTester, Paragraphs: []string{"first"}}.Message("LEGION-208"),
			run: func(s *Postgres, tx pgx.Tx) error {
				_, _, err := s.NameUndeliveredHookPrompt(ctx, tx, "LEGION-208", claim.RoleTester, "second", now, time.Hour)
				return err
			},
		},
	} {
		rewrite(tc.site, tc.name, func(t *testing.T) {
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
			switch tc.name {
			case "countIntakeGiveUp":
				var giveUps []map[string]json.RawMessage
				if err := json.Unmarshal(fields["giveUps"], &giveUps); err != nil || len(giveUps) != 1 {
					t.Fatalf("initial give-ups = %v, %v", giveUps, err)
				}
				giveUps[0]["probeNested"] = json.RawMessage(`"kept"`)
				fields["giveUps"], err = json.Marshal(giveUps)
			case "NameUndeliveredHookPrompt":
				var prompts map[string]json.RawMessage
				if err := json.Unmarshal(fields["hook_prompts"], &prompts); err != nil {
					t.Fatal(err)
				}
				prompts["probeNested"] = json.RawMessage(`"kept"`)
				fields["hook_prompts"], err = json.Marshal(prompts)
			}
			if err != nil {
				t.Fatal(err)
			}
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
					var giveUps []map[string]json.RawMessage
					if err := json.Unmarshal(got["giveUps"], &giveUps); err != nil || len(giveUps) != 2 {
						t.Fatalf("updated give-ups = %v, %v", giveUps, err)
					}
					if string(giveUps[0]["probeNested"]) != `"kept"` {
						t.Fatalf("rewrite dropped nested give-up key: %s", payload)
					}
				case "NameUndeliveredHookPrompt":
					var post MessagePost
					if err := json.Unmarshal(payload, &post); err != nil {
						t.Fatal(err)
					}
					if post.HookPrompts == nil || len(post.HookPrompts.Paragraphs) != 2 || post.HookPrompts.Paragraphs[1] != "second" {
						t.Fatalf("prompts = %#v", post.HookPrompts)
					}
					var prompts map[string]json.RawMessage
					if err := json.Unmarshal(got["hook_prompts"], &prompts); err != nil {
						t.Fatal(err)
					}
					if string(prompts["probeNested"]) != `"kept"` {
						t.Fatalf("rewrite dropped nested hook prompt key: %s", payload)
					}
				}
			})
		})
	}
	rewrite("internal/record/store.go:ReleaseHeldCatchUp", "ReleaseHeldCatchUp", func(t *testing.T) {
		st := migratedStore(t)
		var id int64
		err := st.Pool().QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ('notice', 'LEGION-208', '{"kind":"catch-up","crit":[],"probeKey":"kept"}', 0, $1, '') returning id`, CatchUpHeldAt).Scan(&id)
		if err != nil {
			t.Fatal(err)
		}
		inTx(t, st, func(tx pgx.Tx) {
			changed, err := ReleaseHeldCatchUp(ctx, tx, id, CatchUpLetOut{At: now, Turns: 3})
			if err != nil || !changed {
				t.Fatalf("release held catch-up: changed=%v err=%v", changed, err)
			}
		})
		var payload []byte
		if err := st.Pool().QueryRow(ctx, `select payload from outbox where id = $1`, id).Scan(&payload); err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(payload, &fields); err != nil {
			t.Fatal(err)
		}
		if string(fields["crit"]) != `[]` || string(fields["probeKey"]) != `"kept"` || string(fields["paced_turns"]) != `3` {
			t.Fatalf("release lost or miswrote data: %s", payload)
		}
	})
	rewrite("internal/record/rename.go:RenameIssueRepository", "RenameIssueRepository", func(t *testing.T) {
		st := migratedStore(t)
		var id int64
		err := st.Pool().QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ('merge_queue_read', 'LEGION-208', '{"repo":"acme/old","number":42,"head":"c0de","crit":[],"probeKey":"kept"}', 0, now(), '') returning id`).Scan(&id)
		if err != nil {
			t.Fatal(err)
		}
		inTx(t, st, func(tx pgx.Tx) {
			written, err := RenameIssueRepository(ctx, tx, "LEGION-208", "acme/old", "acme/new")
			if err != nil {
				t.Fatal(err)
			}
			if written.Rows[RenameTableOutbox] != 1 {
				t.Fatalf("renamed %d outbox rows", written.Rows[RenameTableOutbox])
			}
		})
		var payload []byte
		if err := st.Pool().QueryRow(ctx, `select payload from outbox where id = $1`, id).Scan(&payload); err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(payload, &fields); err != nil {
			t.Fatal(err)
		}
		if string(fields["crit"]) != `[]` || string(fields["probeKey"]) != `"kept"` || string(fields["repo"]) != `"acme/new"` {
			t.Fatalf("rename lost or miswrote data: %s", payload)
		}
	})
	rewrite("internal/record/slot_binding.go:clearSlotBindings", "clearSlotBindings", func(t *testing.T) {
		st := migratedStore(t)
		s := NewStore()
		inTx(t, st, func(tx pgx.Tx) {
			_, err := tx.Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
				values ('LEGION-208', 'LEGION-208', 'LEGION', 'issue', 'accepting', 1, 'in_progress', 'A', 1)`)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.BindSlot(ctx, tx, "LEGION-208", SlotBinding{Tree: "LEGION-208", Generation: 1, Task: "task", PullRequest: 42, ReviewEntry: 1, Head: "c0de", ApprovedAt: now}); err != nil {
				t.Fatal(err)
			}
		})
		var id int64
		err := st.Pool().QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ('supervise', 'LEGION-208', '{"op":"start","tree":"LEGION-208","role":"architect","phase":"accepting","task":"task","needsSlot":true,"crit":[],"probeKey":"kept"}', 0, now(), '') returning id`).Scan(&id)
		if err != nil {
			t.Fatal(err)
		}
		inTx(t, st, func(tx pgx.Tx) {
			if err := s.ClearSlotBinding(ctx, tx, "LEGION-208"); err != nil {
				t.Fatal(err)
			}
		})
		var payload []byte
		if err := st.Pool().QueryRow(ctx, `select payload from outbox where id = $1`, id).Scan(&payload); err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(payload, &fields); err != nil {
			t.Fatal(err)
		}
		_, marked := fields["needsSlot"]
		if string(fields["crit"]) != `[]` || string(fields["probeKey"]) != `"kept"` || marked {
			t.Fatalf("clear lost or miswrote data: %s", payload)
		}
	})
	t.Run("source-inventory", func(t *testing.T) {
		testoutbox.RequireRewriteCases(t, "internal/record/", ran, []string{
			"internal/record/store.go:EnqueueGatedSteps",
			"internal/record/store.go:EnqueueDesignGates",
		})
	})
}
