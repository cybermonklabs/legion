package main

import (
	"bytes"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const fixturePlacementBuild = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
const oldPlacementBuild = "854c264ee3aa8477c7c4077acd9e76796c06094d"

func TestPlacementActivationRefusesUnsafeDatabaseThenRetries(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	ctx := t.Context()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	register := func(build string) *processes.Registration {
		t.Helper()
		r, err := processes.Register(ctx, db.Pool, processes.Instance{Commit: build, SigningKeys: []string{"test"}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	activate := func() (int, string) {
		t.Helper()
		var out, errs bytes.Buffer
		code := runSubcommand(ctx, []string{"placement", "activate", "--compatible-commit", fixturePlacementBuild,
			"--lock-timeout", "250ms", "--transaction-timeout", "30s"},
			envGetter(map[string]string{"DATABASE_URL": db.Pool.Config().ConnString()}), &out, &errs)
		return code, out.String() + errs.String()
	}
	dark := func() {
		t.Helper()
		var triggers, receipts int
		err := db.Pool.QueryRow(ctx, `select
			(select count(*) from pg_trigger where tgrelid = 'public.agent_sessions'::regclass
			  and tgname in ('agent_sessions_rekey_messages_placed', 'agent_sessions_rekey_messages_moved',
			  'agent_sessions_reread_message_document_targets_placed', 'agent_sessions_reread_message_document_targets_moved')),
			(select count(*) from public.session_placement_activation)`).Scan(&triggers, &receipts)
		if err != nil || triggers != 0 || receipts != 0 {
			t.Fatalf("dark database: triggers=%d receipts=%d error=%v", triggers, receipts, err)
		}
	}
	refuse := func(reason string) {
		t.Helper()
		if code, out := activate(); code != 1 || !strings.Contains(out, reason) {
			t.Fatalf("activate: status=%d output=%q; want refusal containing %q", code, out, reason)
		}
		dark()
	}
	if err := store.FillKeys(ctx, db, slog.Default()); err != nil {
		t.Fatal(err)
	}
	refuse("no registered processes")
	good := register(fixturePlacementBuild)
	defer good.Deregister(ctx)
	old := register(oldPlacementBuild)
	defer func() {
		if old != nil {
			_ = old.Deregister(ctx)
		}
	}()
	exec(`update server_processes set heartbeat_at = now() - interval '1 day' where instance = $1`, old.ID)
	refuse(oldPlacementBuild)
	if err := old.Deregister(ctx); err != nil {
		t.Fatal(err)
	}
	old = nil
	exec(`update key_fills set done_at = null where table_name = 'messages'`)
	refuse("messages: fill is not done")
	if err := store.FillKeys(ctx, db, slog.Default()); err != nil {
		t.Fatal(err)
	}

	// A stale unrelated row is beyond placement's repair scope. Activation must
	// roll back a separate repair it made before the unchanged census refused.
	exec(`insert into projects (key, name, default_assignee) values ('PRIV', 'Private', 'alice'), ('OTHER', 'Other', 'alice');
		insert into issues (key, project_key, number, title, status, created_by, rank)
		values ('PRIV-1', 'PRIV', 1, 'Control', 'todo', '{"kind":"user","id":"alice"}', 'U');
		insert into issue_sessions (issue_key, session_id, first_at) values ('PRIV-1', 'session', now());
		insert into agent_sessions (id, project_key) values ('session', 'PRIV');
		insert into messages (id, author, body, target) values
		('61680000-0000-4000-8000-000000000606', '{"kind":"user","id":"alice"}', 'Control', 'session:session');
		update messages set project_key = 'OTHER' where id = '61680000-0000-4000-8000-000000000606';
		update issue_sessions set project_key = 'OTHER' where issue_key = 'PRIV-1'`)
	refuse("issue_sessions: 1 mismatched")
	var key string
	if err := db.Pool.QueryRow(ctx, `select project_key from messages where id = '61680000-0000-4000-8000-000000000606'`).Scan(&key); err != nil || key != "OTHER" {
		t.Fatalf("failed activation persisted the repair: key=%q err=%v", key, err)
	}
	exec(`update issue_sessions set project_key = 'PRIV' where issue_key = 'PRIV-1'`)
	// Make the receipt write fail after all four CREATE TRIGGER statements.
	exec(`alter table session_placement_activation add constraint activation_fixture_abort check (not singleton)`)
	refuse("activation_fixture_abort")
	exec(`alter table session_placement_activation drop constraint activation_fixture_abort`)
	if code, out := activate(); code != 0 || !strings.Contains(out, "activated") {
		t.Fatalf("retry: status=%d output=%q", code, out)
	}
	var inheritedDML bool
	if err := db.Pool.QueryRow(ctx, `select
		has_table_privilege('dispatch_app', 'public.session_placement_activation', 'INSERT')
		and has_table_privilege('dispatch_app', 'public.session_placement_activation', 'UPDATE')
		and has_table_privilege('dispatch_app', 'public.session_placement_activation', 'DELETE')`).Scan(&inheritedDML); err != nil || !inheritedDML {
		t.Fatalf("request role default grants are not present: %v", err)
	}
	for _, write := range []struct {
		sql    string
		denied bool
	}{
		{`insert into public.session_placement_activation (registered_commits)
			values (array['a fake receipt']) on conflict do nothing`, true},
		{`update public.session_placement_activation set activated_at = '-infinity'`, false},
		{`delete from public.session_placement_activation`, false},
	} {
		tx, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `set local role dispatch_app`); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatal(err)
		}
		tag, err := tx.Exec(ctx, write.sql)
		_ = tx.Rollback(ctx)
		var pgErr *pgconn.PgError
		if write.denied {
			if !errors.As(err, &pgErr) || pgErr.Code != "42501" {
				t.Fatalf("request-role insert receipt: %v; want row-security refusal", err)
			}
		} else if err != nil || tag.RowsAffected() != 0 {
			t.Fatalf("request-role receipt write %q: %d affected, err=%v", write.sql, tag.RowsAffected(), err)
		}
	}
	var receipt bool
	if err := db.Pool.QueryRow(ctx, `select registered_commits = array[$1::text] and isfinite(activated_at)
		from public.session_placement_activation`, fixturePlacementBuild).Scan(&receipt); err != nil || !receipt {
		t.Fatalf("migration owner did not read the intact activation receipt: %v", err)
	}
	if code, out := activate(); code != 0 || !strings.Contains(out, "already active") {
		t.Fatalf("post-commit retry: status=%d output=%q", code, out)
	}
	exec(`alter table agent_sessions disable trigger agent_sessions_rekey_messages_moved`)
	if code, out := activate(); code != 1 || !strings.Contains(out, "agent_sessions_rekey_messages_moved") {
		t.Fatalf("retry with a disabled trigger: status=%d output=%q", code, out)
	}
	exec(`drop trigger agent_sessions_rekey_messages_moved on agent_sessions;
		create trigger agent_sessions_rekey_messages_moved after update of project_key on agent_sessions
		for each row when (new.project_key is not null) execute function dispatch_rekey_session_messages()`)
	if code, out := activate(); code != 1 || !strings.Contains(out, "agent_sessions_rekey_messages_moved") {
		t.Fatalf("retry with a same-name trigger and wrong predicate: status=%d output=%q", code, out)
	}
}
