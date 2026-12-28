package access

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestNoProjectTurnsPrivateUntilEveryKeyIsHeld(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	seed := func(statement string) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := database.FillKeysInBackground(ctx, slog.New(slog.DiscardHandler), clock.Real(), func(time.Duration, int64) time.Duration { return 0 }); err != nil {
		t.Fatal(err)
	}
	seed(`insert into people (email) values ('owner@example.com'), ('member@example.com')`)
	seed(`insert into projects (key, name, default_assignee, owner) values ('HELD', 'Held', 'owner@example.com', 'owner@example.com')`)
	unrestricted := func(context.Context, pgx.Tx) error { return nil }
	switches := map[string]func(pgx.Tx) error{
		"a private project": func(tx pgx.Tx) error {
			_, _, err := SetVisibility(ctx, tx, events.NewBroker(), "HELD", model.ProjectPrivate, model.Actor{Kind: "user", ID: "owner@example.com"}, unrestricted)
			return err
		},
		"a limited member": func(tx pgx.Tx) error {
			_, err := SetMemberKind(ctx, tx, "member@example.com", model.MemberRestricted, unrestricted)
			return err
		},
	}
	for _, held := range []struct {
		name, state string
		refused     bool
	}{
		{name: "every key is held"},
		{name: "a message waits for its repair", state: `insert into live_undelivered_marks_owed (message_id) values (gen_random_uuid())`},
		{name: "the links of an agent wait for their repair", state: `insert into session_tuple_marks (session_id) values ('moved-agent')`},
		{name: "the issues of a pull request are being worked out", state: `insert into pull_request_item_claim_marks (repo, number) values ('acme/widgets', 1)`},
		{name: "the words of a pull request are unread", state: `insert into pull_request_items (repo, number, item_claims_unread) values ('acme/widgets', 1, true)`},
		{"a fill has not ended", `update key_fills set done_at = null where table_name = 'comments'`, true},
		{"a fill never started", `delete from key_fills where table_name = 'comments'`, true},
		{"a key check is gone", `alter table comments drop constraint comments_row_security_key_check`, true},
		{"a key check is not validated", `alter table comments drop constraint comments_row_security_key_check;
			alter table comments add constraint comments_row_security_key_check check (project_key is not null) not valid`, true},
		{"the key of an issue's comment may differ from the issue's", `alter table comments drop constraint comments_issue_key_row_security_fkey`, true},
		{"a table has no policy", `drop policy dispatch_row_security on comments`, true},
		{"a table has no row security", `alter table comments disable row level security`, true},
		{"a partition made at run time has no row security", `create table text_trees_v2000001 partition of text_trees for values from (2000001) to (2000002)`, true},
	} {
		for name, change := range switches {
			t.Run(name+", "+held.name, func(t *testing.T) {
				tx, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
				if _, err := tx.Exec(ctx, held.state); err != nil {
					t.Fatal(err)
				}
				err = change(tx)
				if !held.refused && err != nil {
					t.Fatalf("the change is refused: %v", err)
				}
				if held.refused && !errors.Is(err, store.ErrKeysNotHeld) {
					t.Fatalf("the change answered %v, want ErrKeysNotHeld", err)
				}
			})
		}
	}
}
