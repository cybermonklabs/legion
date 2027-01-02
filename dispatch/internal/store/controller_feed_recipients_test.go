package store

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/internal/contracts"
)

func TestAControllerFeedIsRecordedExactlyWhereItsCauseIsMarked(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := t.Context()
	execFixture(t, ctx, database, "seed a project with a published controller, and give the request role no write of the recorded recipients", `
		insert into projects (key, name, default_assignee) values ('A1B', 'Published controller', 'alice'), ('SRC', 'No published controller', 'alice');
		insert into project_controllers (project_key, written_at, publication_revision) values ('A1B', now(), 1);
		insert into issues (key, project_key, number, title, parent_key, created_by, rank) values
			('SRC-1', 'SRC', 1, 'Parent in another project', null, '{"kind":"user","id":"alice"}', 'a'),
			('A1B-1', 'A1B', 1, 'Issue', 'SRC-1', '{"kind":"user","id":"alice"}', 'b');
		revoke insert, update, delete on event_recipients, event_recipients_written from dispatch_app;
		alter table event_recipients enable row level security;
		alter table event_recipients_written enable row level security`)
	role := contracts.ControllerRoleToken(strings.ToLower("A1B"))

	for _, cause := range []struct {
		name, issue, kind, changed string
		marked                     bool
	}{
		{"a marked create", "A1B-1", "issue.created", `[]`, true},
		{"an unmarked create", "A1B-1", "issue.created", `[]`, false},
		{"a marked change in another project", "SRC-1", "issue.updated", `["priority","resolved_priority"]`, true},
		{"an unmarked change in another project", "SRC-1", "issue.updated", `["priority","resolved_priority"]`, false},
	} {
		t.Run(cause.name, func(t *testing.T) {
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
			run := func(statement string, args ...any) {
				t.Helper()
				if _, err := tx.Exec(ctx, statement, args...); err != nil {
					t.Fatalf("%s: %v", statement, err)
				}
			}
			run(`select set_config('dispatch.viewer_sees', 'A1B,SRC', true), set_config('dispatch.viewer_open', 'true', true)`)
			run(`set local role ` + RequestRole)
			var id int64
			if err := tx.QueryRow(ctx, `
				insert into events (issue_key, seq, type, actor, payload, notify)
				select key, 1, $2::text, created_by,
					jsonb_build_object('project', project_key, 'title', title, 'changed', $3::jsonb, 'priority', 2, 'resolved_priority', 2), false
				from issues where key = $1
				returning id`, cause.issue, cause.kind, cause.changed).Scan(&id); err != nil {
				t.Fatalf("write the cause as %s: %v", RequestRole, err)
			}
			run(`reset role`)
			if cause.marked {
				run(`insert into event_recipients_written (event_id) values ($1)`, id)
			}
			run(`set constraints events_controller_feed immediate`)
			var feeds, marks int
			var rows []string
			if err := tx.QueryRow(ctx, `
				select count(distinct feed.id), count(distinct w.event_id),
					coalesce(array_agg(concat_ws(' ', r.addressee_kind, r.addressee, r.reason, r.place, r.person_words, r.at_commit, r.follows_thread, r.event_at = feed.created_at, r.first_try_unknown))
						filter (where r.event_id is not null), '{}')
				from events feed
				left join event_recipients_written w on w.event_id = feed.id
				left join event_recipients r on r.event_id = feed.id
				where feed.type = 'controller.feed' and feed.project_key = 'A1B'`).Scan(&feeds, &marks, &rows); err != nil {
				t.Fatal(err)
			}
			wantMarks, wantRows := 0, []string{}
			if cause.marked {
				wantMarks, wantRows = 1, []string{"role " + role + " controller 1 f t f t f"}
			}
			if feeds != 1 || marks != wantMarks || !slices.Equal(rows, wantRows) {
				t.Errorf("the write left %d feeds with %d marks and the rows %q, want one feed with %d marks and %q", feeds, marks, rows, wantMarks, wantRows)
			}
		})
	}
}

func TestOnlyTheControllerFeedsFunctionInsertsAnEventInTheDatabase(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	var inserting []string
	if err := database.Pool.QueryRow(t.Context(), `
		select coalesce(array_agg(p.proname::text order by p.proname), '{}')
		from pg_catalog.pg_proc p
		where p.pronamespace = 'public'::regnamespace
			and p.prosrc ~* '\m(insert|merge)\s+into\s+(only\s+)?("?public"?\s*\.\s*)?"?events"?(?![\w.])'`).Scan(&inserting); err != nil {
		t.Fatal(err)
	}
	if want := []string{"append_controller_feed"}; !slices.Equal(inserting, want) {
		t.Errorf("the functions that insert an event are %v, want %v: a function that inserts one also writes its mark (event_recipients_written) and its rows (event_recipients) where the event that caused it is marked, since the outbox finds the recipients of a marked event in its rows alone", inserting, want)
	}
}
