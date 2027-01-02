package waysback

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

func TestOfTheReleasesMigrationsOnlyTheTwoOneWayMigrationsAskForARestore(t *testing.T) {
	t.Parallel()
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	var none, asking []string
	for _, migration := range all {
		if _, err := migrations.WayBackOf(migration); !errors.Is(err, migrations.ErrNoWayBack) {
			continue
		}
		none = append(none, migration.Name)
		if _, asks := asksForRestore(migration.SQL); asks {
			asking = append(asking, migration.Name)
		}
	}
	if len(none) == 0 {
		t.Fatal("UNKNOWN: no embedded migration carries no way back, so the test read no header")
	}
	// 0033's header has the database restored from the dump taken before the upgrade, and
	// 20261105231916's says going back needs the database restored from a backup. Each other header
	// that names a restore names one of a pod's bundle, of an ask or of a claim, or says that going
	// back needs no restore.
	if want := []string{"0033_tree_lifecycle.up.sql", "20261105231916_production_check_role_and_wake.up.sql"}; !slices.Equal(asking, want) {
		t.Fatalf("of %d migrations that carry no way back, %q ask for a restore by the runner's reading; want %q", len(none), asking, want)
	}
}

func TestAHeaderAsksForARestoreFromEachSourceItNames(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		sentence string
		asks     bool
	}{
		{"Going back needs the store restored from the nightly backup.", true},
		{"Restore it from the backups taken before it applied.", true},
		{"Restore the dump taken before the upgrade.", true},
		{"Going back means restoring the database.", true},
		{"Restore a clone taken before it applied.", true},
		{"Going back needs a point-in-time restore.", true},
		{"Going back needs no restore of the backup.", false},
		{"Take a backup before it applies.", false},
		{"Restore the claim's bundle.", false},
	} {
		header := "-- 0001_planted.up.sql\n--\n-- It carries no way back. " + tc.sentence + "\ncreate table planted (id int);\n"
		sentence, asks := asksForRestore(header)
		if asks != tc.asks || asks && sentence != tc.sentence {
			t.Errorf("asksForRestore of a header that says %q = %q, %t; want %t", tc.sentence, sentence, asks, tc.asks)
		}
	}
}

func TestTheRunnerTakesTheBeginAndCommitOffAWayBackAndKeepsEachStatement(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, block string
		want        []string
	}{
		{
			"a block of its own transaction, with a PL/pgSQL begin and end inside",
			"begin;\ndo $way_back$\ndeclare\n  refused text;\nbegin\n  if refused is not null then\n    raise exception 'refused: %', refused;\n  end if;\nend $way_back$;\ndelete from schema_version where version = 20261229143831;\ncommit;",
			[]string{
				"do $way_back$\ndeclare\n  refused text;\nbegin\n  if refused is not null then\n    raise exception 'refused: %', refused;\n  end if;\nend $way_back$;",
				"delete from schema_version where version = 20261229143831;",
			},
		},
		{
			"a block that names no transaction",
			"drop table if exists ways_back_runner;\ndelete from schema_version where version = 7;",
			[]string{"drop table if exists ways_back_runner;", "delete from schema_version where version = 7;"},
		},
		{
			"a quoted commit and a quoted concurrently are text",
			"BEGIN;\nupdate notes set body = 'commit; and create index concurrently';\nCOMMIT;",
			[]string{"update notes set body = 'commit; and create index concurrently';"},
		},
		{
			"a column named concurrently",
			"select 1 as concurrently;",
			[]string{"select 1 as concurrently;"},
		},
		{
			"a dollar quote whose tag is not ASCII",
			"DO $é$ BEGIN RAISE NOTICE 'first; second'; END $é$;",
			[]string{"DO $é$ BEGIN RAISE NOTICE 'first; second'; END $é$;"},
		},
		{
			"an identifier that holds a dollar after a letter that is not ASCII",
			"select é$x$ from notes;\nselect 2;",
			[]string{"select é$x$ from notes;", "select 2;"},
		},
		{
			"an identifier that holds two dollars in a row, and a later one that holds the same tag",
			"select a$$b$ from notes;\nselect 2;\nselect c$b$ from notes;",
			[]string{"select a$$b$ from notes;", "select 2;", "select c$b$ from notes;"},
		},
		{
			"a transaction started and ended by their other names",
			"start transaction;\r\ndelete from notes;\r\nend work;\r\n",
			[]string{"delete from notes;"},
		},
		{
			"a sequence that a column's default advances",
			"create sequence notes_mark;\nalter table notes add column mark bigint not null default nextval('notes_mark');",
			[]string{"create sequence notes_mark;", "alter table notes add column mark bigint not null default nextval('notes_mark');"},
		},
		{
			"a sequence set and drawn from, which the run takes back where it refuses",
			"select pg_catalog.\"setval\"('notes_mark', 9);\nselect setval('notes_mark', 10);\nselect nextval('notes_mark');",
			[]string{"select pg_catalog.\"setval\"('notes_mark', 9);", "select setval('notes_mark', 10);", "select nextval('notes_mark');"},
		},
		{
			"a reindex of one table and a cluster of one table",
			"reindex table notes;\ncluster notes using notes_pkey;",
			[]string{"reindex table notes;", "cluster notes using notes_pkey;"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, refusal := checkBlock(tc.block)
			if refusal != "" || !slices.Equal(got, tc.want) {
				t.Fatalf("checkBlock = %q, refusal %q; want %q and no refusal", got, refusal, tc.want)
			}
		})
	}
}

func TestTheRunnerRefusesAWayBackItCannotRunInsideOneTransaction(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, block, says string
	}{
		{"a project placeholder", "begin;\nupdate outbox set payload = '{}' where project = '<PROJECT>';\ncommit;", "<PROJECT>"},
		{"an optional block", "begin;\n-- Block A: once, only where no dump was taken.\ndelete from issues;\ncommit;", "optional"},
		{"an optional block after a carriage return", "begin;\r-- Block A: once, only where no dump was taken.\rdelete from issues;\rcommit;", "optional"},
		{"an index built concurrently", "create index concurrently if not exists notes_body on notes (body);", "CONCURRENTLY"},
		{"a unique index built concurrently", "create unique index concurrently notes_body on notes (body);", "CONCURRENTLY"},
		{"an index dropped concurrently", "drop index concurrently if exists notes_body;", "CONCURRENTLY"},
		{"a partition detached concurrently", "alter table notes detach partition notes_1 concurrently;", "CONCURRENTLY"},
		{"a reindex of a schema", "reindex schema public;", "REINDEX"},
		{"a reindex of the database", "REINDEX DATABASE legion;", "REINDEX"},
		{"a reindex of the system", "reindex system;", "REINDEX"},
		{"a reindex with the concurrently option", "reindex (concurrently) table notes;", "CONCURRENTLY"},
		{"a reindex of one table concurrently", "reindex table concurrently notes;", "CONCURRENTLY"},
		{"a cluster of every table", "cluster verbose;", "CLUSTER"},
		{"a discard of everything", "discard all;", "DISCARD ALL"},
		{"a database made", "create database notes;", "CREATE DATABASE"},
		{"a database moved", "alter database legion set tablespace pg_default;", "TABLESPACE"},
		{"a tablespace dropped", "drop tablespace notes;", "TABLESPACE"},
		{"the system altered", "alter system set work_mem = '4MB';", "ALTER SYSTEM"},
		{"a subscription", "create subscription notes connection 'dbname=notes' publication notes;", "SUBSCRIPTION"},
		{"a copy", "copy notes from stdin;", "COPY"},
		{"a second transaction", "begin;\ndelete from notes;\ncommit;\nbegin;\ndelete from schema_version where version = 7;\ncommit;", "transaction"},
		{"a begin that names a mode", "begin isolation level serializable;\ndelete from notes;\ncommit;", "BEGIN"},
		{"a commit and chain", "begin;\ndelete from notes;\ncommit and chain;", "COMMIT"},
		{"a transaction's mode set", "set transaction isolation level serializable;\ndelete from notes;", "SET TRANSACTION"},
		{"a savepoint", "savepoint before_notes;\ndelete from notes;", "transaction"},
		{"a vacuum", "delete from notes;\nvacuum notes;", "VACUUM"},
		{"a commit inside a DO block", "do $$\nbegin\n  delete from notes;\n  commit;\nend $$;", "COMMIT"},
		{"a commit inside an IF of a DO block", "do $$ begin if true then commit; end if; end $$;", "COMMIT"},
		{"a rollback inside a DO block whose body is a quoted string", "do 'begin perform 1; rollback; end';", "ROLLBACK"},
		{"a commit after a comment that a carriage return ends", "insert into notes values (2); -- a comment\rCOMMIT;\rselect 2;", "COMMIT"},
		{"a commit after an identifier that holds two dollars in a row", "select a$$b$ from notes;\ncommit;\nselect c$b$ from notes;", "COMMIT"},
		{"a psql command", "\\set ON_ERROR_STOP 1\ndelete from notes;", "psql"},
		{"a psql command after a carriage return", "delete from notes;\r\\set ON_ERROR_STOP 1", "psql"},
		{"no statement", "begin;\ncommit;", "no statement"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, refusal := checkBlock(tc.block)
			if !strings.Contains(refusal, tc.says) {
				t.Fatalf("checkBlock = %q, refusal %q; want a refusal that says %q", got, refusal, tc.says)
			}
		})
	}
}

func TestTheRunnerPutsTheProjectIntoEachStatementOfAProcedure(t *testing.T) {
	t.Parallel()
	text := "-- Replace <PROJECT> with the project key, with its daemon stopped.\nbegin;\n\ndelete from outbox where kind = 'attestation_record' and project = '<PROJECT>';\nupdate outbox set payload = payload - 'attesters' where project = '<PROJECT>'; -- the plan's attesters\n\ncommit;\n"
	got, refusal := checkProcedure(text, "LEGION")
	want := []string{
		"delete from outbox where kind = 'attestation_record' and project = 'LEGION';",
		"update outbox set payload = payload - 'attesters' where project = 'LEGION';",
	}
	if refusal != "" || !slices.Equal(got, want) {
		t.Fatalf("checkProcedure = %q, refusal %q; want %q", got, refusal, want)
	}
}

// Every way back of the release, and every procedure of the store, reads as the runner reads it: a
// refusal names a placeholder or an optional part, and never the lexer.
func TestTheRunnerReadsEveryWayBackAndProcedureOfTheRelease(t *testing.T) {
	t.Parallel()
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	read := 0
	for _, migration := range all {
		block, err := migrations.WayBackOf(migration)
		if err != nil {
			continue
		}
		read++
		statements, refusal := checkBlock(block)
		switch {
		case strings.Contains(refusal, "<PROJECT>"), strings.Contains(refusal, "optional part"):
		case refusal != "":
			t.Errorf("the way back of %s is refused: %s", migration.Name, refusal)
		case len(statements) == 0:
			t.Errorf("the way back of %s reads as no statement", migration.Name)
		}
	}
	if read == 0 {
		t.Fatal("UNKNOWN: no embedded migration carries a way back, so the test read none")
	}
	procedures := 0
	for name, text := range store.SQLFiles() {
		if !strings.HasSuffix(name, "_way_back.sql") {
			continue
		}
		procedures++
		if statements, refusal := checkProcedure(text, "LEGION"); refusal != "" || len(statements) == 0 {
			t.Errorf("the procedure %s reads as %d statements, refused: %q", name, len(statements), refusal)
		}
	}
	if procedures == 0 {
		t.Fatal("UNKNOWN: store.SQLFiles holds no procedure, so the test read none")
	}
}
