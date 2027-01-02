package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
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
				planted = append(planted, t.label()+"."+string(group.Name))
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
		config := c.copies.admin.Copy()
		config.Database = c.copies.database(role)
		conn, err := pgx.ConnectConfig(ctx, config)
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
		if _, err := conn.Exec(ctx, "grant select on all tables in schema public to "+c.copies.worker.User); err != nil {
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
			found = found || string(g.Table) == table && strings.HasPrefix(string(g.Values[word(name)]), "(unlisted word ")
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
	o := rehearse(t, seeded, options{}, "read")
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

func TestAStoredNameThatTheServerPutsInItsErrorIsNotPrinted(t *testing.T) {
	t.Parallel()
	seeded := seededStore(t)
	alter(t, seeded, `update issues set title = '`+firstName+`'`)
	o := checkStore(t, seeded, losing("alter table issues add constraint issues_title_key unique (title);"))
	requireNoName(t, o.everything())
	requireRefused(t, o, "migrate", "the new daemon does not migrate this store", "SQLSTATE 23505")
}

func TestTheListNamesEveryQueuedKindOfTheBuild(t *testing.T) {
	t.Parallel()
	var l names
	for _, lane := range record.OutboxLanes() {
		for _, kind := range record.LaneKinds(lane) {
			if name := l.value(valuesOf("outbox", "kind", "kind"), "read", string(kind), 1); string(name) != string(kind) {
				t.Errorf("the queued kind %s would be printed as %s: add it to the words of reviewed.json", kind, name)
			}
		}
	}
	for _, row := range rowsOfOldBuilds {
		if name := l.value(valuesOf("outbox", "kind", "kind"), "read", row.kind, 1); string(name) != row.kind {
			t.Errorf("the queued kind %s of an earlier build would be printed as %s: add it to the words of reviewed.json", row.kind, name)
		}
	}
	for _, name := range []string{firstName, secondName, "anna", "grace", "james", "mark", "rose", "will"} {
		if printed := l.value(valuesOf("claims", "state", "state"), "read", name, 1); string(printed) == name {
			t.Errorf("the first name %s is on the list of words that are printed", name)
		}
	}
}

func marker(kind string) string { return "zz" + kind + "marker" }

func requireNoMarker(t *testing.T, o outcome) {
	t.Helper()
	if strings.Contains(o.everything(), "marker") {
		t.Error("the check printed a name that the build does not know")
	}
}

func TestACommentAndAUserOfTheLiveServerAreNotPrinted(t *testing.T) {
	t.Parallel()
	role := databaseName(t, marker("role"))
	store := seededStore(t)
	alter(t, store, "create role "+role+"; grant select on issues to "+role+"; comment on table issues is '"+marker("comment")+"'")
	t.Cleanup(func() { alter(t, store, "drop owned by "+role+"; drop role "+role) })
	o := checkStore(t, store, options{})
	requireOK(t, o)
	requireNoMarker(t, o)
}

func TestATableThatTheRecordNamesIsNotPrinted(t *testing.T) {
	t.Parallel()
	o := checkStore(t, seededStore(t), options{record: func(record map[string]any) {
		record["rows"].(map[string]int64)[marker("schema")+"."+marker("table")] = 1
		record["rows"].(map[string]int64)["public."+marker("table")] = 1
	}})
	requireRefused(t, o, "versions", "the record names (unlisted word 1), which the restored store does not hold")
	requireNoMarker(t, o)
}

func TestAConstraintThatAnErrorNamesIsNotPrinted(t *testing.T) {
	t.Parallel()
	store := seededStore(t)
	alter(t, store, `update outbox set payload = payload || '{"body":"`+marker("value")+`"}' where id = 1001`)
	o := checkStore(t, store, losing(`do $$ declare said text; begin select payload->>'body' into said from outbox where id = 1001;
		raise exception 'stopped %', said using constraint = said, detail = said, errcode = 'ZZZZZ'; end $$;`))
	requireRefused(t, o, "migrate", `the migration open_check_claims_over stops with "an SQLSTATE that is not listed, constraint (unlisted word 1)"`)
	requireNoMarker(t, o)
	if strings.Contains(o.everything(), "ZZZZZ") {
		t.Error("the check printed the code of the server's error")
	}
}

func TestNoErrorTextReachesTheLogOfTheScratchServer(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		o          options
		step, says string
	}{
		"a value in a condition": {options{}, "diff", "hold (outbox.check_look)"},
		"a value in a migration": {losing(`select (payload->>'body')::integer from outbox where id = 1001;`), "migrate", "SQLSTATE 22P02"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := scratchServer(t)
			store := seededStore(t)
			alter(t, store, openCheck)
			alter(t, store, queueRow, "check_look", `{"look":1,"openedAt":"`+planted+`"}`)
			alter(t, store, `update outbox set payload = payload || '{"body":"`+planted+`"}' where id = 1001`)
			c.o.dsn = s.dsn
			requireRefused(t, checkStore(t, store, c.o), c.step, c.says)
			if log, err := os.ReadFile(s.log); err != nil || strings.Contains(string(log), "PLANTED") {
				t.Errorf("the scratch server logged a stored value (error %v)", err)
			}
		})
	}
}

func TestAStoreWithoutItsProjectsEndsWithAReport(t *testing.T) {
	t.Parallel()
	o := checkStore(t, emptyStore(t), options{noRecord: true})
	requireUnknown(t, o)
	if o.stderr != "" || !strings.Contains(o.markdown, "the store names no project, so no daemon can boot on it") {
		t.Errorf("stderr %q; want a report that says why the check could not run", o.stderr)
	}
}

func TestALostConnectionIsNotBlamedOnAValue(t *testing.T) {
	t.Parallel()
	for name, lost := range map[string]error{
		"the server ends it": io.ErrUnexpectedEOF, "it is reset": syscall.ECONNRESET, "it is closed already": errors.New("conn closed"),
	} {
		if said := new(names).cause(fmt.Errorf("read a table: %w", lost)); said != "no connection to the scratch server" {
			t.Errorf("%s: the check says %q", name, said)
		}
	}
}
