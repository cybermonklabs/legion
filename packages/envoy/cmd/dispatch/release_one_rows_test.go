//go:build testhooks

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/readiness"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

const lastOfReleaseOne = 20270101032400

const rowsProjects = `
	insert into people (email, member_kind) values ('alice', 'full'), ('bob', 'restricted'), ('carol', 'restricted');
	insert into session_history_complete (complete_from) values ('-infinity');
	insert into projects (key, name, default_assignee, visibility, owner) values
		('MOVED', 'Moved posts', 'alice', 'public', null), ('HIDDEN', 'Hidden posts', 'alice', 'private', 'alice');
	insert into issues (key, project_key, number, title, created_by, rank) values
		('MOVED-1', 'MOVED', 1, 'Moved posts', '{"kind":"user","id":"alice"}', 'U0001'),
		('HIDDEN-1', 'HIDDEN', 1, 'Hidden posts', '{"kind":"user","id":"alice"}', 'U0001');
	insert into agent_sessions (id, project_key, placed_by_broker, person) values
		('s-moved-one', 'MOVED', true, 'bob'), ('s-moved-two', 'HIDDEN', true, 'bob'),
		('s-changes', 'HIDDEN', true, 'bob'), ('s-placed-later', null, null, 'bob');
	insert into messages (issue_key, author, body) values ('MOVED-1', '{"kind":"user","id":"alice","proven":true}', 'The first post.');`

const keysAway = `project_key = null, owner = null, parties = null, target_project_keys = null`

const rowsPostFacts = `
	writer_project = null, writer_person = null, writer_recorded = null, writer_decides = null, writer_project_known = null, writer_origin = null,
	recipient_project = null, recipient_person = null, recipient_decided = null`

const eventsOfPosts = `
	insert into events (issue_key, seq, type, actor, payload, notify, published_at, created_at)
	with post as (
		select m.*, row_number() over (order by m.created_at, m.id) as place from messages m
		where not exists (select from events e where e.type like 'message.%' and coalesce(e.payload ->> 'message_id', e.payload ->> 'id') = m.id::text)
	), written as (
		select post.issue_key, post.place, 0 as attempt, 0 as step, case when post.in_reply_to is not null and post.author ->> 'kind' = 'session' then 'message.answered' else 'message.created' end as type, post.author as actor,
			jsonb_strip_nulls(jsonb_build_object('id', post.id, 'author', post.author, 'body', post.body, 'target', post.target, 'in_reply_to', post.in_reply_to, 'broadcast_id', post.broadcast_id))
				|| jsonb_build_object('issue_key', post.issue_key, 'deliveries', '[]'::jsonb, 'created_at', post.created_at) as payload
		from post
		union all
		select post.issue_key, post.place, 0, 1, 'message.edited', post.author, jsonb_build_object('id', post.id, 'issue_key', post.issue_key, 'author', post.author, 'body', post.body)
		from post where post.edited_at is not null
		union all
		select post.issue_key, post.place, 0, 2, 'message.deleted', post.deleted_by, jsonb_build_object('id', post.id, 'issue_key', post.issue_key)
		from post where post.deleted_at is not null
		union all
		select post.issue_key, post.place, d.attempt, 0, 'message.delivery', coalesce(d.requested_by, post.author),
			jsonb_strip_nulls(jsonb_build_object('message_id', post.id, 'attempt', d.attempt, 'delivery', d.delivery, 'session_id', d.session_id,
				'target', case when post.place % 2 = 0 then post.target end, 'title', 'Words', 'state', d.state, 'error', d.error))
		from post join message_deliveries d on d.message_id = post.id where d.state <> 'pending'
		union all
		select post.issue_key, post.place, d.attempt, 1, 'message.accepted', jsonb_build_object('kind', 'session', 'id', d.session_id),
			jsonb_build_object('message_id', post.id, 'attempt', d.attempt, 'session_id', d.session_id, 'accepted_as', d.accepted_as, 'target', post.target)
		from post join message_deliveries d on d.message_id = post.id where d.accepted_at is not null
		union all
		select post.issue_key, post.place, d.attempt, 2, 'message.withdrawn', post.author,
			jsonb_build_object('message_id', post.id, 'attempt', d.attempt, 'session_id', d.session_id, 'target', post.target)
		from post join message_deliveries d on d.message_id = post.id where d.withdrawn_at is not null
	)
	select issue_key, 1000 * (select count(*) from events) + row_number() over (order by place, attempt, step), type, actor, payload, false, now(), now()
	from written order by place, attempt, step`

const eventsOfIssues = `
	insert into events (issue_key, seq, type, actor, payload, notify, published_at)
	select issue.key, 500000 + n, 'issue.updated', '{"kind":"user","id":"alice"}', jsonb_build_object('key', issue.key, 'title', 'Title ' || n), false, now()
	from generate_series(1, 120) n, issues issue`

const attemptThatFailed = `
	insert into message_deliveries (message_id, attempt, delivery, session_id, state, error, error_author, requested_by)
	select id, 1, 'btw', substring(target from 9), 'failed', 'Words of an error.', $2::jsonb, author from messages where id = $1::uuid`

type rowsWriter struct {
	t        *testing.T
	database *store.Store
	request  *store.Pool
}

func (w rowsWriter) exec(statement string, args ...any) {
	w.t.Helper()
	if _, err := w.database.Pool.Exec(w.t.Context(), statement, args...); err != nil {
		w.t.Fatalf("%s: %v", statement, err)
	}
}

func (w rowsWriter) withoutTriggers(statement string, args ...any) {
	w.t.Helper()
	if err := pgx.BeginFunc(w.t.Context(), w.database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(w.t.Context(), `set local session_replication_role = replica`); err != nil {
			return err
		}
		written, err := tx.Exec(w.t.Context(), statement, args...)
		if err == nil && written.RowsAffected() == 0 {
			return errors.New("no row")
		}
		return err
	}); err != nil {
		w.t.Fatalf("%s: %v", statement, err)
	}
}

func (w rowsWriter) post(viewer store.Viewer, author, session, body string, answers, quote any) (id string) {
	w.t.Helper()
	if err := w.request.QueryRow(store.WithViewer(w.t.Context(), viewer), `
		insert into messages (author, body, target, in_reply_to, replies_to_quote)
		values ($1::jsonb, $2, 'session:' || $3::text, $4::uuid, $5) returning id::text`, author, body, session, answers, quote).Scan(&id); err != nil {
		w.t.Fatalf("post %q to %s: %v", body, session, err)
	}
	return id
}

func (w rowsWriter) postsToAgents() {
	w.t.Helper()
	const carol = `{"kind":"user","id":"carol","proven":true}`
	everything := store.Viewer{Person: "carol", Open: true, Sees: []string{"MOVED", "HIDDEN"}}
	publicAlone := store.Viewer{Person: "carol", Open: true, Sees: []string{"MOVED"}}
	onToken := store.Viewer{Person: "carol", HeldTo: "MOVED", Sees: []string{"MOVED"}}
	agent := func(id string) string { return `{"kind":"session","id":"` + id + `"}` }

	changed := w.post(everything, carol, "s-changes", "To an agent that changes its project.", nil, nil)
	w.post(store.Viewer{Session: "s-changes", HeldTo: "HIDDEN", Sees: []string{"HIDDEN"}}, agent("s-changes"), "s-changes", "Its answer.", changed, nil)
	w.exec(attemptThatFailed, changed, agent("s-changes"))
	placed := w.post(everything, carol, "s-placed-later", "To an agent that has no project yet.", nil, nil)
	w.exec(attemptThatFailed, placed, nil)

	waits := w.post(everything, carol, "s-moved-two", "Waits for its keys.", nil, nil)
	w.exec(attemptThatFailed, waits, agent("s-moved-two"))
	waiting := []string{waits,
		w.post(onToken, carol, "s-moved-two", "Waits, from a token of another project.", nil, nil),
		w.post(publicAlone, carol, "s-moved-two", "Waits, from a person who does not see the agent.", nil, nil),
		w.post(store.Viewer{Session: "s-moved-one", Sees: []string{"MOVED"}}, agent("s-moved-one"), "s-moved-two", "Waits, from an agent of a public project.", nil, nil),
		w.post(onToken, carol, "s-placed-later", "Waits, from a token to an agent without a project.", nil, nil),
		w.post(everything, carol, "s-never-seen", "Waits, to an agent that nobody knows.", nil, nil),
	}
	waiting = append(waiting, w.post(everything, carol, "s-moved-two", "Waits, and quotes a post that waits.", waits, "Waits for its keys."))
	w.exec(eventsOfPosts)
	w.keysAway(waiting)
	w.exec(eventsOfIssues)
	w.withoutTriggers(`update events set subject_project = null, owner = null, parties = null, target_project_keys = null where type = 'issue.updated' and seq % 2 = 0`)
}

func (w rowsWriter) keysAway(posts []string) {
	w.t.Helper()
	w.withoutTriggers(`update messages set `+keysAway+` where id = any($1::uuid[])`, posts)
	w.withoutTriggers(`update message_deliveries set `+keysAway+` where message_id = any($1::uuid[])`, posts)
	w.withoutTriggers(`update events set subject_project = null, owner = null, parties = null, target_project_keys = null
		where coalesce(payload ->> 'message_id', payload ->> 'id') = any($1::text[])`, posts)
}

func keyedRows(t *testing.T, database *store.Store, table string) (rows []string) {
	t.Helper()
	read, err := database.Pool.Query(t.Context(), `
		select (select jsonb_object_agg(field.key, field.value) from jsonb_each(to_jsonb(t)) field where field.value <> 'null')::text
		from public.`+pgx.Identifier{table}.Sanitize()+` t order by 1`)
	if err != nil {
		t.Fatalf("read %s: %v", table, err)
	}
	rows, err = pgx.CollectRows(read, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read %s: %v", table, err)
	}
	return rows
}

type savedColumn struct {
	Table, Name, Type string
	Generated         bool
}

func savedColumns(t *testing.T, database *store.Store) (columns map[string][]savedColumn) {
	t.Helper()
	read, err := database.Pool.Query(t.Context(), `
		select c.relname::text, a.attname::text, format_type(a.atttypid, a.atttypmod), a.attgenerated <> '' or a.attidentity = 'a'
		from pg_class c join pg_attribute a on a.attrelid = c.oid
		where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p') and not c.relispartition and a.attnum > 0 and not a.attisdropped
		order by c.relname, a.attnum`)
	if err != nil {
		t.Fatalf("read the columns: %v", err)
	}
	all, err := pgx.CollectRows(read, pgx.RowToStructByPos[savedColumn])
	if err != nil {
		t.Fatalf("read the columns: %v", err)
	}
	columns = map[string][]savedColumn{}
	for _, column := range all {
		columns[column.Table] = append(columns[column.Table], column)
	}
	return columns
}

func savedRows(t *testing.T, database, fresh *store.Store) string {
	t.Helper()
	var file strings.Builder
	file.WriteString("begin;\nset local session_replication_role = replica;\n")
	columns := savedColumns(t, database)
	for _, table := range slices.Sorted(maps.Keys(columns)) {
		if table == "schema_migrations" || keptByTheDatabase(table) {
			continue
		}
		rows, unchanged := keyedRows(t, database, table), keyedRows(t, fresh, table)
		if slices.Equal(rows, unchanged) || onlyTimesDiffer(t, columns[table], rows, unchanged) {
			continue
		}
		fmt.Fprintf(&file, "\ndelete from public.%q;\n", table)
		if len(rows) == 0 {
			continue
		}
		var names []string
		for _, column := range columns[table] {
			if !column.Generated {
				names = append(names, fmt.Sprintf("%q", column.Name))
			}
		}
		list := strings.Join(names, ", ")
		fmt.Fprintf(&file, "insert into public.%[1]q (%[2]s)\nselect %[2]s from jsonb_populate_recordset(null::public.%[1]q, $rows$[\n%[3]s\n]$rows$);\n", table, list, strings.Join(rows, ",\n"))
	}
	read, err := database.Pool.Query(t.Context(), `select format('select setval(%L, %s);', 'public.' || quote_ident(sequencename), last_value) from pg_sequences where schemaname = 'public' and last_value is not null order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	sequences, err := pgx.CollectRows(read, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(&file, "\n%s\ncommit;\n", strings.Join(sequences, "\n"))
	return file.String()
}

// keptByTheDatabase says that triggers write the table also while session_replication_role is replica.
func keptByTheDatabase(table string) bool {
	return strings.HasPrefix(table, "backlink_") || strings.HasPrefix(table, "comment_list_mark") || strings.HasPrefix(table, "comment_watermark")
}

func onlyTimesDiffer(t *testing.T, columns []savedColumn, rows, unchanged []string) bool {
	t.Helper()
	timeless := func(rows []string) (stripped []string) {
		for _, row := range rows {
			fields := map[string]json.RawMessage{}
			if err := json.Unmarshal([]byte(row), &fields); err != nil {
				t.Fatal(err)
			}
			for _, column := range columns {
				if column.Type == "timestamp with time zone" {
					delete(fields, column.Name)
				}
			}
			text, err := json.Marshal(fields)
			if err != nil {
				t.Fatal(err)
			}
			stripped = append(stripped, string(text))
		}
		slices.Sort(stripped)
		return stripped
	}
	return slices.Equal(timeless(rows), timeless(unchanged))
}

func TestWriteTheRowsOfReleaseOne(t *testing.T) {
	t.Parallel()
	folder := os.Getenv("MESSAGEDROP_ROWS")
	if folder == "" {
		t.Skip("MESSAGEDROP_ROWS names no folder to write to")
	}
	ctx := t.Context()
	database := storetest.OpenFrom(t, "the base of the saved rows", func(databaseURL string) error {
		opened, err := store.Open(context.Background(), databaseURL)
		if err != nil {
			return err
		}
		defer opened.Pool.Close()
		return storetest.MigrateThrough(context.Background(), opened, storetest.MovedPostsBaseMigration)
	})
	request, err := store.OpenRequestPool(ctx, database.Pool, 2)
	if err != nil {
		t.Fatal(err)
	}
	w := rowsWriter{t: t, database: database, request: request}
	w.exec(`update row_security_switch set turned_on_at = clock_timestamp(), seen_at = null`)
	w.exec(`update row_security_switch set seen_at = clock_timestamp()`)
	if err := storetest.RunScript(ctx, database.Pool, rowsProjects); err != nil {
		t.Fatal(err)
	}
	storetest.SeedMessageShapes(t, database, storetest.MessageShapesOn{
		IssueKey: "MOVED-1", Login: "alice", Sessions: [3]string{"s-moved-one", "s-moved-two", "s-moved-gone"}, Role: "moved-role",
	})
	if err := facts.Follow(ctx, database.Pool); err != nil {
		t.Fatal(err)
	}
	w.exec(`update ask_rewrites set started_at = (select created_at - interval '1 second' from messages where id = question_message)`)
	w.exec(eventsOfPosts)
	w.keysAway(migrateRead[[]string](t, database, `select array_agg(id::text) from messages`))
	w.withoutTriggers(`update messages set ` + rowsPostFacts + ` where target is null or target = 'session:s-moved-one'`)
	w.postsToAgents()
	w.exec(`update agent_sessions set project_key = 'MOVED' where id in ('s-changes', 's-placed-later')`)
	w.exec(`update agent_sessions set placed_by_broker = true where id = 's-placed-later'`)

	if err := storetest.MigrateThrough(ctx, database, lastOfReleaseOne); err != nil {
		t.Fatal(err)
	}
	if err := copyMovedPosts(ctx, database); err != nil {
		t.Fatal(err)
	}
	if err := database.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if done, err := store.CopyMovedPostWriters(ctx, database.Pool); err != nil || !done.Whole {
		t.Fatalf("the pass over the facts: %+v, %v", done, err)
	}
	if err := readiness.RecordPassReceipt(ctx, database.Pool, readiness.PassMovedPostWritersCopy, strings.Repeat("a", 40)); err != nil {
		t.Fatal(err)
	}

	fresh := storetest.Open(t)
	save := func(name string, from *store.Store) string {
		script := savedRows(t, from, fresh)
		if err := os.WriteFile(filepath.Join(folder, name), []byte(script), 0o644); err != nil {
			t.Fatal(err)
		}
		loaded := storetest.Open(t)
		if err := storetest.RunScript(ctx, loaded.Pool, script); err != nil {
			t.Errorf("%s does not load: %v", name, err)
		} else if again := savedRows(t, loaded, fresh); again != script {
			_ = os.WriteFile(filepath.Join(folder, name+".again"), []byte(again), 0o644)
			t.Errorf("%s loads into other rows than it was made from: %s.again", name, name)
		}
		return script
	}
	start := save("release_one_rows.sql", database)
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	open := func() *store.Store {
		loaded := storetest.Open(t)
		if err := storetest.RunScript(ctx, loaded.Pool, start); err != nil {
			t.Fatal(err)
		}
		return loaded
	}

	stopped := open()
	const withoutKeys = `from events where subject_project is null and owner is null and target_project_keys is null`
	before := migrateRead[int](t, stopped, `select count(*)::int `+withoutKeys)
	stop := `create function rows_hold_an_event() returns trigger language plpgsql as $$ begin raise exception 'held' using errcode = 'lock_not_available'; end $$;
		create trigger rows_hold_an_event after update on events for each row when (new.id = ` +
		migrateRead[string](t, stopped, `select id::text `+withoutKeys+` order by ctid offset `+strconv.Itoa(before/2)+` limit 1`) + `) execute function rows_hold_an_event()`
	if err := storetest.RunScript(ctx, stopped.Pool, stop); err != nil {
		t.Fatal(err)
	}
	running, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	t.Logf("the stopped fill answers %v", stopped.FillKeys(running, log))
	if err := storetest.RunScript(ctx, stopped.Pool, `drop trigger rows_hold_an_event on events; drop function rows_hold_an_event()`); err != nil {
		t.Fatal(err)
	}
	left := migrateRead[int](t, stopped, `select count(*)::int `+withoutKeys)
	step := migrateRead[string](t, stopped, `select step::text from key_fills step where table_name = 'events'`)
	t.Logf("%d of %d events without keys have none yet, and the step stands at %s", left, before, step)
	if left == 0 || left == before || migrateRead[bool](t, stopped, `select done_at is not null or started_at is null from key_fills where table_name = 'events'`) {
		t.Fatalf("the fill does not stand inside the events: %s", migrateRead[string](t, stopped, `select string_agg(step::text, E'\n' order by started_at) from key_fills step where started_at is not null`))
	}
	save("fill_in_events.sql", stopped)

	filled := open()
	if err := filled.FillKeys(ctx, log); err != nil {
		t.Fatal(err)
	}
	save("fill_ended.sql", filled)
	askTheFill(t, filled, filepath.Join(folder, "release_one_rows.sql"), filepath.Join(folder, "fill_in_events.sql"))
}

func askTheFill(t *testing.T, want *store.Store, files ...string) {
	t.Helper()
	for _, file := range files {
		name := filepath.Base(file)
		script, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		database := storetest.Open(t)
		if err := storetest.RunScript(t.Context(), database.Pool, string(script)); err != nil {
			t.Fatal(err)
		}
		for _, edit := range []struct{ function, from, to string }{
			{"public.comments_direct_row_security_stamp()", "from public.messages held where held.id = new.id", "from public.messages held where false"},
			{"public.comment_deliveries_row_security_stamp()", "join public.messages sent on sent.id = held.message_id and sent.target = new.target", "join public.messages sent on false"},
			{"public.events_row_security_stamp()", "public.messages p", "public.comments p"},
			{"public.events_row_security_stamp()", "public.message_deliveries p", "public.comment_deliveries p"},
			{"public.events_row_security_stamp()", "p.message_id", "p.comment_id"},
		} {
			definition := migrateRead[string](t, database, `select pg_get_functiondef($1::text::regprocedure)`, edit.function)
			if !strings.Contains(definition, edit.from) {
				t.Fatalf("%s has no %q", edit.function, edit.from)
			}
			if err := storetest.RunScript(t.Context(), database.Pool, strings.ReplaceAll(definition, edit.from, edit.to)); err != nil {
				t.Fatal(err)
			}
		}
		if err := database.FillKeys(t.Context(), slog.New(slog.NewTextHandler(os.Stderr, nil))); err != nil {
			t.Errorf("%s: the fill without messages: %v", name, err)
			continue
		}
		equal := 0
		for _, table := range slices.Sorted(maps.Keys(savedColumns(t, database))) {
			if table == "key_fills" {
				continue
			}
			got, right := keyedRows(t, database, table), keyedRows(t, want, table)
			if slices.Equal(got, right) {
				equal += len(got)
				continue
			}
			for _, row := range got {
				if !slices.Contains(right, row) {
					t.Errorf("%s: %s holds\n  %s", name, table, row)
				}
			}
			for _, row := range right {
				if !slices.Contains(got, row) {
					t.Errorf("%s: %s should hold\n  %s", name, table, row)
				}
			}
		}
		t.Logf("%s: %d rows are equal", name, equal)
	}
}
