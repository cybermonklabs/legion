package main

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
)

const (
	firstName  = "maria"
	secondName = "oscar"
)

func requireNoName(t *testing.T, text string) {
	t.Helper()
	for _, name := range []string{firstName, secondName} {
		if strings.Contains(strings.ToLower(text), name) {
			t.Errorf("the check printed the stored word %q", name)
		}
	}
}

const loosen = `do $$
declare
  found record;
begin
  for found in select conrelid::regclass as t, conname from pg_constraint
    where contype in ('c', 'f') and connamespace = 'public'::regnamespace loop
    execute format('alter table %s drop constraint %I', found.t, found.conname);
  end loop;
  for found in select attrelid::regclass as t, attname from pg_attribute a
    where attnum > 0 and attnotnull and attidentity = '' and not attisdropped and attrelid in
      (select oid from pg_class where relkind = 'r' and relnamespace = 'public'::regnamespace)
      and not exists (select from pg_index i where i.indrelid = a.attrelid and i.indisprimary and a.attnum = any(i.indkey)) loop
    execute format('alter table %s alter column %I drop not null', found.t, found.attname);
  end loop;
end $$;
set session_replication_role = replica;`

func keyValue(column, kind string) string {
	switch {
	case strings.HasPrefix(kind, "timestamp"):
		return "'2026-12-20 00:00:00+00'"
	case kind == "uuid":
		return "'3b9ac9ff-0000-4000-8000-000000000001'"
	case kind == "text" && slices.Contains(issueColumns, column):
		return "'FIX-1'"
	case kind == "text":
		return "'x'"
	}
	return "1"
}

func plantName(ctx context.Context, conn *pgx.Conn, m *manifest, name string) (planted []string, err error) {
	for _, sql := range []string{oldStoreSQL, "set search_path = public", baseReadsSQL, loosen} {
		if _, err := conn.PgConn().Exec(ctx, sql).ReadAll(); err != nil {
			return nil, err
		}
	}
	tables, err := tablesOf(ctx, conn)
	if err != nil {
		return nil, err
	}
	kinds := map[string]string{}
	rows, err := conn.Query(ctx, "select table_name || '.' || column_name, data_type from information_schema.columns where table_schema = 'public'")
	if err != nil {
		return nil, err
	}
	var at, kind string
	if _, err := pgx.ForEachRow(rows, []any{&at, &kind}, func() error { kinds[at] = kind; return nil }); err != nil {
		return nil, err
	}
	for _, t := range tables {
		values := map[string]string{}
		for _, key := range t.key {
			values[key] = keyValue(key, kinds[t.label()+"."+key])
		}
		words := 0
		for _, group := range m.Tables[t.label()].Groups {
			if group.Expr == "" && kinds[t.label()+"."+group.Column] == "text" {
				values[group.Column] = "'" + name + "'"
				planted = append(planted, t.label()+"."+group.Name)
				words++
			}
		}
		if words == 0 || t.label() == "outbox" {
			continue
		}
		columns := slices.Sorted(maps.Keys(values))
		var row []string
		for _, column := range columns {
			row = append(row, values[column])
		}
		if _, err := conn.Exec(ctx, fmt.Sprintf("insert into %s (%s) values (%s)", t.from(), strings.Join(columns, ", "), strings.Join(row, ", "))); err != nil {
			return nil, fmt.Errorf("%s: %w", t.label(), err)
		}
	}
	_, err = conn.Exec(ctx, `insert into outbox (id, kind, issue, payload) overriding system value values
		(1, $1::text, 'FIX-1', jsonb_build_object('op', $1::text, 'kind', $1::text, 'wakeKind', $1::text)),
		(2, 'core_point', 'FIX-1', jsonb_build_object('point', $1::text)),
		(3, 'core_outage', 'FIX-1', jsonb_build_object('action', $1::text))`, name)
	return append(planted, "outbox.op", "outbox.notice", "outbox.wake", "outbox.point", "outbox.action"), err
}

func TestNoTablePrintsAStoredNameAsAWord(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	m, err := loadManifest(reviewedJSON)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	dir := t.TempDir()
	c := &check{manifest: m, report: &report{out: &out}}
	if c.copies, err = openCopies(ctx, scratchServer(t).dsn, c.report); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.copies.dropAll(context.Background()) })
	var planted []string
	for role, name := range map[string]string{"none": "", "first": firstName, "second": secondName} {
		if err := c.copies.create(ctx, role, ""); err != nil {
			t.Fatal(err)
		}
		conn, err := c.copies.connect(ctx, role)
		if err != nil {
			t.Fatal(err)
		}
		if name == "" {
			_, err = conn.PgConn().Exec(ctx, oldStoreSQL+"set search_path = public;"+baseReadsSQL).ReadAll()
		} else {
			planted, err = plantName(ctx, conn, m, name)
		}
		if err != nil {
			t.Fatal(err)
		}
		if err := conn.Close(ctx); err != nil {
			t.Fatal(err)
		}
	}
	every := func(string) bool { return true }
	for _, sides := range [][2]string{{"first", "none"}, {"none", "first"}, {"first", "second"}} {
		if _, err := c.compare(ctx, "migration", sides[0], sides[1], false, every); err != nil {
			t.Fatal(err)
		}
	}
	if code := c.report.end(dir, nil); code != exitRefused {
		t.Errorf("exit %d, want %d: work with an unlisted word is lost", code, exitRefused)
	}
	printed := out.String()
	for _, name := range []string{"report.md", "report.json"} {
		content, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		printed += string(content)
	}
	requireNoName(t, printed)
	for _, at := range planted {
		table, name, _ := strings.Cut(at, ".")
		found := false
		for _, g := range c.report.Groups {
			found = found || g.Table == table && strings.HasPrefix(g.Values[name], "(unlisted word ")
		}
		if !found {
			t.Errorf("no group of %s says that %s holds an unlisted word", table, name)
		}
	}
}

func TestTwoUnknownKindsAreTwoFindingsAndTheReportSaysHowToReadThem(t *testing.T) {
	t.Parallel()
	seeded := seededStore(t)
	alter(t, seeded, `insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
		('`+firstName+`', 'FIX-1', '{}', 0, now(), ''), ('`+firstName+`', 'FIX-2', '{}', 0, now(), ''),
		('`+secondName+`', 'FIX-3', '{}', 0, now(), ''),
		('notice', 'FIX-1', '{"kind":"`+firstName+`","role":"architect","reason":"r"}', 0, now(), '')`)
	o := checkStore(t, seeded, options{})
	requireNoName(t, o.everything())
	requireRefused(t, o, "read", "a queued row of the kind (unlisted word 1): a kind that the build does not know", "FIX-1 FIX-2")
	requireRefused(t, o, "read", "a queued row of the kind (unlisted word 2): a kind that the build does not know", "FIX-3")
	requireRefused(t, o, "read", "a queued row of the kind notice (unlisted word 1)", "FIX-1")
	for _, want := range []string{
		"unlisted word 1: outbox.kind, 2 row(s). Neither the migrations nor the review list name this word, so it is not printed. " +
			"To read it, run on a copy of the store: select kind, count(*) from outbox group by 1",
		"unlisted word 1: outbox.payload, 1 row(s). Neither the migrations nor the review list name this word, so it is not printed. " +
			"To read it, run on a copy of the store: select payload->>'kind', count(*) from outbox group by 1",
		"unlisted word 2: outbox.kind, 1 row(s).",
	} {
		if !strings.Contains(o.stdout, want) || !strings.Contains(o.markdown, want) {
			t.Errorf("the output and report.md do not both say %q", want)
		}
	}
}

func TestAStoredNameAsAStateIsInNoError(t *testing.T) {
	t.Parallel()
	seeded := seededStore(t)
	alter(t, seeded, `alter table claims drop constraint claims_state_check;
update claims set state = '`+firstName+`' where token = 'legion-fix-fix-1-implementer'`)
	o := checkStore(t, seeded, options{})
	requireNoName(t, o.everything())
	requireRefused(t, o, "migrate", "the new daemon does not migrate this store")
}

func TestTheListNamesEveryQueuedKindOfTheBuild(t *testing.T) {
	t.Parallel()
	var l wordList
	for _, lane := range record.OutboxLanes() {
		for _, kind := range record.LaneKinds(lane) {
			if name := l.name(place{"outbox", "kind", "kind"}, "read", string(kind), 1); name != string(kind) {
				t.Errorf("the queued kind %s would be printed as %s: add it to the words of reviewed.json", kind, name)
			}
		}
	}
	for _, row := range rowsOfOldBuilds {
		if name := l.name(place{"outbox", "kind", "kind"}, "read", row.kind, 1); name != row.kind {
			t.Errorf("the queued kind %s of an earlier build would be printed as %s: add it to the words of reviewed.json", row.kind, name)
		}
	}
	for _, name := range []string{firstName, secondName, "anna", "grace", "james", "mark", "rose", "will"} {
		if printed := l.name(place{"claims", "state", "state"}, "read", name, 1); printed == name {
			t.Errorf("the first name %s is on the list of words that are printed", name)
		}
	}
}
