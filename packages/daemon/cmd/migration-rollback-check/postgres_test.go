//go:build cgo

package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/testgo"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

func proofAgainstUnnamedRelease(record acceptedMigration) recordProof {
	return recordProof{Version: record.version, Migration: filepath.Base(record.path), FileSHA256: record.fileSHA256, Previous: unnamedRelease}
}

// previousReleaseDatabase creates a database at the schema of a release that the task fence migration
// is new to, with the 12 fence triggers and legion_tree_fence: each migration this commit embeds below
// 20270102020259, applied as the replay's applier applies migrations. Then it runs each of extra.
func previousReleaseDatabase(t *testing.T, extra ...string) string {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	below := slices.DeleteFunc(all, func(m migrations.Migration) bool { return m.Version >= taskFenceVersion })
	dsn := testdb.PlainDatabase(t, "rollback_check_previous")
	ctx := context.Background()
	pool, err := pg.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := pool.Migrate(ctx, below); err != nil {
		t.Fatal(err)
	}
	execAll(t, dsn, extra...)
	return dsn
}

func execAll(t *testing.T, dsn string, statements ...string) {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	for _, sql := range statements {
		if _, err := conn.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
}

func queryText(t *testing.T, dsn, sql string) string {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	var text string
	if err := conn.QueryRow(ctx, sql).Scan(&text); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return text
}

// candidateMigrations writes, as replayMigrations writes the candidate's, each migration this commit
// embeds up to version and each file of extra into a directory, with no index check and the record
// proofs.
func candidateMigrations(t *testing.T, version int, extra map[string]string, proofs ...recordProof) string {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	files := maps.Clone(extra)
	if files == nil {
		files = map[string]string{}
	}
	for _, m := range all {
		if m.Version <= version {
			files[m.Name] = m.SQL
		}
	}
	manifest, err := json.Marshal(append([]recordProof{}, proofs...))
	if err != nil {
		t.Fatal(err)
	}
	files[replayIndexManifest] = "[]"
	files[replayRecordManifest] = string(manifest)
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// TestTheReplayProvesTheShippedTaskFenceRecordOnAPreviousReleaseThatHasItsTriggers runs the replay's
// applier, as the previous release's test template calls it, on a database at the schema of a release
// that no record names and that has the 12 fence triggers and legion_tree_fence. The candidate adds the
// task fence migration and one more migration, which makes a table. The applier applies the task fence
// migration alone, finds the schema unchanged and prints that for the record and the previous release;
// then it applies both candidate migrations.
func TestTheReplayProvesTheShippedTaskFenceRecordOnAPreviousReleaseThatHasItsTriggers(t *testing.T) {
	record := shippedTaskFenceRecord(t)
	dsn := previousReleaseDatabase(t)
	dir := candidateMigrations(t, record.version, map[string]string{"20990101000000_probe_note.up.sql": "create table probe_note (note text);\n"},
		proofAgainstUnnamedRelease(record))
	t.Setenv(replayDSN, dsn)
	t.Setenv("LEGION_ROLLBACK_EXPECTED", "2")
	var out strings.Builder
	if err := applyReplayMigrations(context.Background(), &out, dir); err != nil {
		t.Fatalf("applyReplayMigrations = %v, want the record proved and both migrations applied", err)
	}
	want := regexp.MustCompile(`\Arecord 20270102020259: its migration changed nothing in the schema of previous release ` + unnamedRelease +
		` \([1-9][0-9]* objects read, [1-9][0-9]* kinds counted\)\n` + regexp.QuoteMeta(replayMarker) + `2\n\z`)
	if !want.MatchString(out.String()) {
		t.Errorf("output = %q, want a match for %q", out.String(), want)
	}
	if got := queryText(t, dsn, "select count(*)::text from schema_version where version in (20270102020259, 20990101000000)"); got != "2" {
		t.Errorf("recorded candidate versions = %s, want 2", got)
	}
}

// TestTheReplayRefusesTheShippedTaskFenceRecordOnAPreviousReleaseThatLacksATrigger runs the applier on
// a database at the schema of a previous release without one of the 12 fence triggers, as a release
// whose way back dropped it would be. The task fence migration would make that trigger again, so the
// applier refuses the record, names the previous release and that trigger alone, and applies no
// migration: the trigger is still missing and the version unrecorded.
func TestTheReplayRefusesTheShippedTaskFenceRecordOnAPreviousReleaseThatLacksATrigger(t *testing.T) {
	record := shippedTaskFenceRecord(t)
	dsn := previousReleaseDatabase(t, "drop trigger task_take_requests_tree_fence on task_take_requests")
	dir := candidateMigrations(t, record.version, nil, proofAgainstUnnamedRelease(record))
	t.Setenv(replayDSN, dsn)
	t.Setenv("LEGION_ROLLBACK_EXPECTED", "1")
	var out strings.Builder
	err := applyReplayMigrations(context.Background(), &out, dir)
	counted := func(name, count string) string {
		return queryText(t, dsn, "select format('  changed count "+name+" from %s to %s', n, n + 1) from ("+count+") c(n)")
	}
	want := "record 20270102020259 does not accept migration 20270102020259_task_fence_triggers.up.sql: it changed the schema of previous release " +
		unnamedRelease + ":\n" +
		"  added dependency trigger task_take_requests_tree_fence on table public.task_take_requests depends on function public.legion_tree_fence()\n" +
		"  added dependency trigger task_take_requests_tree_fence on table public.task_take_requests depends on table public.task_take_requests\n" +
		"  added trigger public.task_take_requests.task_take_requests_tree_fence\n" +
		counted("pg_depend deptype a", "select count(*) from pg_depend where deptype = 'a'") + "\n" +
		counted("pg_depend deptype n", "select count(*) from pg_depend where deptype = 'n'") + "\n" +
		counted("pg_trigger", "select count(*) from pg_trigger")
	if err == nil || err.Error() != want {
		t.Errorf("applyReplayMigrations = %v, want %q", err, want)
	}
	if out.Len() != 0 {
		t.Errorf("output = %q, want none: no proof and no migration", out.String())
	}
	if got := queryText(t, dsn, "select count(*)::text from pg_trigger where tgname = 'task_take_requests_tree_fence'"); got != "0" {
		t.Errorf("task_take_requests_tree_fence triggers after the refusal = %s, want 0", got)
	}
	if got := queryText(t, dsn, "select count(*)::text from schema_version where version = 20270102020259"); got != "0" {
		t.Errorf("recorded 20270102020259 after the refusal = %s, want 0", got)
	}
}

const fenceFixture = `create function legion_tree_fence() returns trigger language plpgsql as $$ begin return null; end $$;
create table probe (issue text);
create trigger probe_tree_fence after insert or update or delete on probe for each row execute function legion_tree_fence('issue', 'issue');
`

// makeMissingFence makes the fence trigger of fenceFixture where it is missing, as the task fence
// migration does for its 12 triggers.
const makeMissingFence = `do $$
begin
  if not exists (select from pg_trigger where tgrelid = 'probe'::regclass and tgname = 'probe_tree_fence') then
    create trigger probe_tree_fence after insert or update or delete on probe for each row execute function legion_tree_fence('issue', 'issue');
  end if;
end $$;
`

// TestTheRecordProofNamesEachObjectAMigrationChanges runs the replay's record proof on a database with
// a fence function and a table it fences, once for each probe migration. A DO block that makes only a
// missing trigger, where none is missing, changes nothing, and the proof says so. One that also
// replaces the fence function's body, with each trigger left as it was, or also creates an unrelated
// table or function, changes the schema: the proof refuses and names the previous release and each
// object it changed. Each proof rolls back, so the next reads the same schema.
func TestTheRecordProofNamesEachObjectAMigrationChanges(t *testing.T) {
	t.Parallel()
	dsn := testdb.PlainDatabase(t, "rollback_check_proof")
	execAll(t, dsn, fenceFixture)
	ctx := context.Background()
	pool, err := pg.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	body := func() string {
		return queryText(t, dsn, "select prosrc from pg_proc where proname = 'legion_tree_fence'")
	}
	original := body()
	for _, tc := range []struct{ name, sql, want string }{
		{"a DO block that makes only a missing trigger", makeMissingFence, ""},
		{"a DO block that also replaces the fence function's body", makeMissingFence + `do $$
begin
  execute 'create or replace function legion_tree_fence() returns trigger language plpgsql as $f$ begin raise exception ''fenced''; end $f$';
end $$;
`, "  changed function public.legion_tree_fence()"},
		{"a DO block that also creates an unrelated table", makeMissingFence + "do $$ begin create table probe_extra (note text); end $$;\n",
			"  added relation public.probe_extra"},
		{"a DO block that also creates an unrelated function", makeMissingFence + "do $$ begin create function probe_extra() returns integer language sql as 'select 1'; end $$;\n",
			"  added function public.probe_extra()"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			proof := recordProof{Version: 20990101000000, Migration: filepath.Base(recordedProbe), FileSHA256: fileSum(tc.sql), Previous: unnamedRelease}
			var out strings.Builder
			err := proveRecord(ctx, &out, pool, proof, tc.sql)
			if tc.want == "" {
				want := "record 20990101000000: its migration changed nothing in the schema of previous release " + unnamedRelease + " ("
				if err != nil || !strings.HasPrefix(out.String(), want) {
					t.Errorf("proveRecord = %v with output %q, want nil and %q", err, out.String(), want)
				}
			} else {
				prefix := "record 20990101000000 does not accept migration " + filepath.Base(recordedProbe) + ": it changed the schema of previous release " + unnamedRelease + ":\n"
				if err == nil || !strings.HasPrefix(err.Error(), prefix) || !slices.Contains(strings.Split(err.Error(), "\n"), tc.want) {
					t.Errorf("proveRecord = %v, want %q and the line %q", err, prefix, tc.want)
				}
				if err != nil && strings.Contains(err.Error(), "trigger") {
					t.Errorf("proveRecord = %v, want no trigger named: each stays as it was", err)
				}
				if out.Len() != 0 {
					t.Errorf("output = %q, want none", out.String())
				}
			}
			if got := body(); got != original {
				t.Errorf("legion_tree_fence body after the proof = %q, want %q: the proof rolls back", got, original)
			}
			if got := queryText(t, dsn, "select count(*)::text from pg_class where relname = 'probe_extra'"); got != "0" {
				t.Errorf("probe_extra relations after the proof = %s, want 0", got)
			}
			if got := queryText(t, dsn, "select count(*)::text from pg_proc where proname = 'probe_extra'"); got != "0" {
				t.Errorf("probe_extra functions after the proof = %s, want 0", got)
			}
		})
	}
}

// gapFixture is fenceFixture with a second column, a sequence, a text search configuration, an
// aggregate, a partitioned table whose index has an attached partition and another index, a
// subscription that connects to nothing, and a temporary schema that a closed session left, which the
// probes of TestTheRecordProofNamesEachChangeOutsideTheObjectsTheDatabaseMade change.
const gapFixture = fenceFixture + `alter table probe add column a integer;
create sequence probe_seq;
create text search configuration probe_cfg (copy = pg_catalog.english);
create aggregate probe_agg(integer) (sfunc = int4larger, stype = integer);
create table probe_part (a integer) partition by range (a);
create table probe_part_2 partition of probe_part for values from (10) to (20);
create index probe_part_i on only probe_part (a);
create index probe_part_other_i on only probe_part (a);
create index probe_part_2_i on probe_part_2 (a);
alter index probe_part_i attach partition probe_part_2_i;
create subscription probe_sub connection 'host=/nonexistent dbname=nonexistent' publication probe_pub with (connect = false, slot_name = none);
create temporary table probe_temp (a integer);
`

// absentOID is an OID that no object has: PostgreSQL hands out OIDs from 16384 up, and would have to hand
// out more than four billion to reach it.
const absentOID = "4294967295"

// TestTheRecordProofNamesEachChangeOutsideTheObjectsTheDatabaseMade runs the record proof on a database
// with gapFixture, once for each probe migration. Each probe changes what an earlier proof did not read.
// The independent tester's probe of 79089f80 found the first 14: an object in information_schema or
// pg_catalog, a built-in function's cost or privileges, a language's privileges, the database's
// privileges, a setting of a role in every database, a role, a sequence's owning column, a column's
// statistics target, a table's TOAST options, or the comment on a built-in schema. Its probe of d048f732
// found the next: a built-in aggregate's definition, in pg_aggregate; a mapping of a built-in or the
// database's text search configuration; an aggregate's parallel safety, a column of pg_proc; and a large
// object. Its probe of 10dbfb9e found the parent of an attached index partition, in pg_inherits; a
// security label on a subscription of the database; and a shared dependency of the database or of one
// of its subscriptions. The others are of the same kinds: a comment on such a subscription in
// pg_shdescription, the privileges of a temporary schema, and a row of pg_sequence,
// pg_partitioned_table or pg_attribute that belongs to no object, which only its count shows. Its probe
// of f6d426cd found rows of shared catalogs whose database or subscription does not exist: a shared
// dependency of such a subscription or database, a comment on such a subscription, and a setting of and
// a security label on such a database. The others are of the same kind: a subscription of a database
// that does not exist, with a comment on it; a shared dependency of a tablespace on a role that does not
// exist; and a role membership, a privilege on a parameter, and an owner of the database or of a
// tablespace, where the role does not exist. Its probe of 578cbaa7 found a shared dependency of another
// database whose object is a database, subscription, tablespace or role that does not exist (G1 to G4);
// the same row of this database (G5) and of a shared object (G6) the proof saw, and must still see. So
// sharedCells names each cell of the references that the shared catalogs' rows hold, and
// sharedCellProbes writes a row into each cell that the proof counts or reads; each must change that
// cell's count, or add the line of the read that it names. The proof named before a dependency of no
// object, in pg_depend, which it reads whole.
// PostgreSQL 18 writes pg_init_privs only at initdb, in an extension's script and in a binary upgrade;
// SECURITY LABEL needs a label provider, which the test server loads none of; and only PostgreSQL
// writes the rest; so those probes write the catalog row, as a superuser's migration can. The proof
// refuses each and names the object or the count. A row of data, a DO block that makes only a missing
// trigger, and a temporary table that the migration makes and drops change nothing, and the proof
// passes. Each proof rolls back, so each probe's change is gone after it. The probes run in gapParts
// parts at once: each part runs its probes one after another on a database of its own with gapFixture,
// so that the test fits in the minute of a small test.
func TestTheRecordProofNamesEachChangeOutsideTheObjectsTheDatabaseMade(t *testing.T) {
	t.Parallel()
	for part := range gapParts {
		t.Run(fmt.Sprintf("part %d of %d", part+1, gapParts), func(t *testing.T) {
			t.Parallel()
			proveGaps(t, part)
		})
	}
}

const gapParts = 4

func proveGaps(t *testing.T, part int) {
	dsn := testdb.PlainDatabase(t, "rollback_check_gaps")
	// PostgreSQL drops no database that has a subscription, so this runs before testdb drops it.
	t.Cleanup(func() { execAll(t, dsn, "drop subscription if exists probe_sub") })
	execAll(t, dsn, gapFixture)
	if got := queryText(t, dsn, "select rolsuper::text from pg_roles where rolname = current_user"); got != "true" {
		t.Fatalf("the test role is a superuser = %s, want true: only a superuser can make most of these changes, as the release replay's role can", got)
	}
	verb := func(count string) string {
		if queryText(t, dsn, count) == "0" {
			return "added"
		}
		return "changed"
	}
	roleSetting := verb("select count(*)::text from pg_db_role_setting where setdatabase = 0 and setrole = (select oid from pg_roles where rolname = current_user)")
	publicComment := verb("select count(*)::text from pg_description where classoid = 'pg_namespace'::regclass and objoid = 'public'::regnamespace")
	database := queryText(t, dsn, "select format('%I', current_database())")
	user := queryText(t, dsn, "select format('%I', current_user)")
	const me = "(select oid from pg_roles where rolname = current_user)"
	databaseObject := queryText(t, dsn, "select pg_describe_object('pg_database'::regclass, oid, 0) from pg_database where datname = current_database()")
	userObject := queryText(t, dsn, "select pg_describe_object('pg_authid'::regclass, oid, 0) from pg_roles where rolname = current_user")
	databaseDependency := verb("select count(*)::text from pg_shdepend where dbid = 0 and classid = 'pg_database'::regclass and objid = (select oid from pg_database where datname = current_database()) and refobjid = " + me)
	subscriptionDependency := verb("select count(*)::text from pg_shdepend where dbid = 0 and classid = 'pg_subscription'::regclass and objid = (select oid from pg_subscription where subname = 'probe_sub' and subdbid = " + thisDatabase + ") and refobjid = " + me)
	tempSchema := queryText(t, dsn, "select format('%I', min(nspname)) from pg_namespace where nspname ~ '^pg_temp_' and nspowner = 10 and nspacl is null")
	if got := queryText(t, dsn, "select count(*)::text from (select oid from pg_database union all select oid from pg_subscription union all select oid from pg_roles union all select oid from pg_tablespace union all select oid from pg_class) o where o.oid = "+absentOID); got != "0" {
		t.Fatalf("objects with OID %s = %s, want 0: the probes of objects that do not exist use that OID", absentOID, got)
	}
	count := func(name, rows string) string {
		return queryText(t, dsn, "select format('  changed count "+name+" from %s to %s', n, n + 1) from (select count(*) from "+rows+") c(n)")
	}
	orphanSubscription := subscriptionProbe(`'subdbid', ` + absentOID)
	const state = `select row((select count(*) from pg_roles where rolname = 'probe_gap_role'),
  (select count(*) from pg_proc where proname = 'probe_gap'), (select count(*) from pg_class where relname = 'probe_gap'),
  (select count(*) from pg_trigger where tgname = 'probe_gap'),
  (select procost from pg_proc where oid = 'pg_catalog.lpad(text, integer)'::regprocedure),
  (select proacl from pg_proc where oid = 'pg_catalog.pg_sleep(double precision)'::regprocedure),
  (select lanacl from pg_language where lanname = 'plpgsql'), (select datacl from pg_database where datname = current_database()),
  (select count(*) from pg_db_role_setting where setdatabase = 0), (select obj_description('public'::regnamespace, 'pg_namespace')),
  (select count(*) from pg_depend where classid = 'pg_class'::regclass and objid = 'probe_seq'::regclass and deptype = 'a'),
  (select attstattarget from pg_attribute where attrelid = 'probe'::regclass and attname = 'a'),
  (select reloptions from pg_class where oid = (select reltoastrelid from pg_class where oid = 'probe'::regclass)),
  (select aggtransfn::text from pg_aggregate where aggfnoid = 'pg_catalog.max(integer)'::regprocedure),
  (select string_agg(mapdict::regdictionary::text, ',' order by mapcfg, mapseqno) from pg_ts_config_map
    where maptokentype = 1 and mapcfg in ('pg_catalog.english'::regconfig, 'probe_cfg'::regconfig)),
  (select proparallel from pg_proc where oid = 'probe_agg(integer)'::regprocedure), (select count(*) from pg_largeobject_metadata),
  (select initprivs from pg_init_privs where classoid = 'pg_proc'::regclass and objoid = 'pg_catalog.pg_read_file(text)'::regprocedure),
  (select count(*) from pg_seclabel), (select count(*) from pg_shseclabel),
  (select inhparent::regclass::text from pg_inherits where inhrelid = 'probe_part_2_i'::regclass),
  (select count(*) from pg_shdescription), (select count(*) from pg_shdepend),
  (select string_agg(coalesce(nspacl::text, '-'), ',' order by nspname) from pg_namespace where nspname ~ '^pg_temp_'),
  (select count(*) from pg_sequence), (select count(*) from pg_partitioned_table), (select count(*) from pg_attribute where attnum < 0),
  (select count(*) from pg_depend where objid = ` + absentOID + `),
  (select count(*) from pg_shdepend where ` + absentOID + ` in (dbid, classid, objid, refclassid, refobjid)),
  (select count(*) from pg_db_role_setting where ` + absentOID + ` in (setdatabase, setrole)),
  (select count(*) from pg_subscription where oid = ` + absentOID + `), (select count(*) from pg_auth_members where oid = ` + absentOID + `),
  (select row(datdba, dattablespace) from pg_database where datname = current_database()), (select count(*) from pg_parameter_acl where oid = ` + absentOID + `),
  (select count(*) from pg_tablespace where oid = ` + absentOID + `),
  (select count(*) from probe))::text`
	original := queryText(t, dsn, state)
	ctx := context.Background()
	pool, err := pg.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	cellCount := func(cell string) string {
		return "  changed count " + strings.TrimPrefix(sharedCells[cell], "counted by ") + " from 0 to 1"
	}
	const otherDependency = "pg_shdepend (classid, objid) where dbid is another database and classid is a shared catalog"
	cases := []struct{ name, sql, want string }{
		{"a row of data", "insert into probe (issue, a) values ('LEGION-1', 1);\n", ""},
		{"a DO block that makes only a missing trigger", makeMissingFence, ""},
		{"a temporary table that the migration makes and drops", "create temporary table probe_gap (a integer);\ndrop table probe_gap;\n", ""},
		{"a trigger on an information_schema table", "create trigger probe_gap after insert on information_schema.sql_features for each row execute function public.legion_tree_fence();\n",
			"  added trigger information_schema.sql_features.probe_gap"},
		{"a function in information_schema", "create function information_schema.probe_gap() returns integer language sql as 'select 1';\n",
			"  added function information_schema.probe_gap()"},
		{"a table in information_schema", "create table information_schema.probe_gap (a integer);\n", "  added relation information_schema.probe_gap"},
		{"a function in pg_catalog", "create function pg_catalog.probe_gap() returns integer language sql as 'select 1';\n", "  added function pg_catalog.probe_gap()"},
		{"the cost of a built-in function", "alter function pg_catalog.lpad(text, integer) cost 7;\n", "  changed function pg_catalog.lpad(text, integer)"},
		{"the privileges of a built-in function", "revoke execute on function pg_catalog.pg_sleep(double precision) from public;\n",
			"  changed function pg_catalog.pg_sleep(double precision)"},
		{"the privileges of a built-in language", "revoke usage on language plpgsql from public;\n", "  changed language plpgsql"},
		{"the privileges of the database", "do $$ begin execute format('grant create on database %I to public', current_database()); end $$;\n",
			"  changed database " + database},
		{"a setting of a role in every database", "do $$ begin execute format('alter role %I set work_mem = %L', current_user, '8MB'); end $$;\n",
			"  " + roleSetting + " role setting for role " + user + " in every database"},
		{"a role", "create role probe_gap_role;\n", "  added role probe_gap_role"},
		{"the owning column of a sequence", "alter sequence probe_seq owned by probe.a;\n", "  changed relation public.probe_seq"},
		{"the statistics target of a column", "alter table probe alter column a set statistics 50;\n", "  changed column public.probe.a"},
		{"the options of a table's TOAST table", "alter table probe set (toast.autovacuum_enabled = false);\n", "  changed relation public.probe"},
		{"the comment on a built-in schema", "comment on schema public is 'probe';\n", "  " + publicComment + " comment on schema public"},
		{"the definition of a built-in aggregate", "create or replace aggregate pg_catalog.max(integer) (sfunc = pg_catalog.int4smaller, stype = integer, combinefunc = pg_catalog.int4smaller, sortop = operator(pg_catalog.<), parallel = safe);\n",
			"  changed function pg_catalog.max(integer)"},
		{"a mapping of a built-in text search configuration", "alter text search configuration pg_catalog.english alter mapping for asciiword with simple;\n",
			"  changed text search mapping english token type 1 entry 1"},
		{"a mapping of a text search configuration the database made", "alter text search configuration probe_cfg alter mapping for asciiword with simple;\n",
			"  changed text search mapping public.probe_cfg token type 1 entry 1"},
		{"the parallel safety of an aggregate the database made", "create or replace aggregate probe_agg(integer) (sfunc = int4larger, stype = integer, parallel = safe);\n",
			"  changed function public.probe_agg(integer)"},
		{"a large object", "select pg_catalog.lo_create(424242);\n", "  added large object 424242"},
		{"the initial privileges of a built-in function", "update pg_catalog.pg_init_privs set initprivs = '{}' where classoid = 'pg_proc'::regclass and objoid = 'pg_catalog.pg_read_file(text)'::regprocedure;\n",
			"  changed initial privileges on function pg_read_file(text)"},
		{"a security label", "insert into pg_catalog.pg_seclabel values ('probe'::regclass, 'pg_class'::regclass, 0, 'probe_provider', 'probe');\n",
			"  added security label on table public.probe for provider probe_provider"},
		{"a security label on the database", "insert into pg_catalog.pg_shseclabel select oid, 'pg_database'::regclass, 'probe_provider', 'probe' from pg_database where datname = current_database();\n",
			"  added security label on database " + database + " for provider probe_provider"},
		{"the parent of an attached index partition", "update pg_catalog.pg_inherits set inhparent = 'public.probe_part_other_i'::regclass where inhrelid = 'public.probe_part_2_i'::regclass;\n",
			"  changed index public.probe_part_2_i"},
		{"a security label on a subscription of the database", "insert into pg_catalog.pg_shseclabel select s.oid, 'pg_subscription'::regclass, 'probe_provider', 'probe' from pg_subscription s where s.subname = 'probe_sub' and s.subdbid = " + thisDatabase + ";\n",
			"  added security label on subscription probe_sub for provider probe_provider"},
		{"a comment in pg_shdescription on a subscription of the database", "insert into pg_catalog.pg_shdescription select s.oid, 'pg_subscription'::regclass, 'probe' from pg_subscription s where s.subname = 'probe_sub' and s.subdbid = " + thisDatabase + ";\n",
			"  added comment on subscription probe_sub"},
		{"a shared dependency of the database", "insert into pg_catalog.pg_shdepend select 0, 'pg_database'::regclass, d.oid, 0, 'pg_authid'::regclass, " + me + ", 'a' from pg_database d where d.datname = current_database();\n",
			"  " + databaseDependency + " shared dependency " + databaseObject + " depends on " + userObject},
		{"a shared dependency of a subscription of the database", "insert into pg_catalog.pg_shdepend select 0, 'pg_subscription'::regclass, s.oid, 0, 'pg_authid'::regclass, " + me + ", 'o' from pg_subscription s where s.subname = 'probe_sub' and s.subdbid = " + thisDatabase + ";\n",
			"  " + subscriptionDependency + " shared dependency subscription probe_sub depends on " + userObject},
		{"the privileges of a temporary schema", "grant usage on schema " + tempSchema + " to public;\n", "  added schema " + tempSchema},
		{"a row of pg_sequence of no sequence", `insert into pg_catalog.pg_sequence select (jsonb_populate_record(s, '{"seqrelid": 1}')).* from pg_catalog.pg_sequence s where s.seqrelid = 'probe_seq'::regclass;` + "\n",
			count("pg_sequence", "pg_sequence")},
		{"a row of pg_partitioned_table of no table", `insert into pg_catalog.pg_partitioned_table select (jsonb_populate_record(p, '{"partrelid": 1}')).* from pg_catalog.pg_partitioned_table p where p.partrelid = 'probe_part'::regclass;` + "\n",
			count("pg_partitioned_table", "pg_partitioned_table")},
		{"a system column of no relation", `insert into pg_catalog.pg_attribute select (jsonb_populate_record(a, '{"attrelid": 1}')).* from pg_catalog.pg_attribute a where a.attrelid = 'probe'::regclass and a.attnum = -1;` + "\n",
			count("pg_attribute system", "pg_attribute where attnum < 0")},
		{"a dependency of no object, which the proof reads in pg_depend", "insert into pg_catalog.pg_depend values ('pg_class'::regclass, " + absentOID + ", 0, 'pg_class'::regclass, 'public.probe'::regclass, 0, 'n');\n",
			"  added dependency 1259/" + absentOID + "/0 depends on table public.probe"},
		{"G2: a shared dependency of another database whose object is a subscription that does not exist", shdependProbe(otherDatabase, "'pg_subscription'::regclass", absentOID, "'pg_authid'::regclass", probeRole),
			cellCount(otherDependency)},
		{"G3: a shared dependency of another database whose object is a tablespace that does not exist", shdependProbe(otherDatabase, "'pg_tablespace'::regclass", absentOID, "'pg_authid'::regclass", probeRole),
			cellCount(otherDependency)},
		{"G4: a shared dependency of another database whose object is a role that does not exist", shdependProbe(otherDatabase, "'pg_authid'::regclass", absentOID, "'pg_authid'::regclass", probeRole),
			cellCount(otherDependency)},
		{"G5: the row of G1 with this database, which the proof sees", shdependProbe(thisDatabase, "'pg_database'::regclass", absentOID, "'pg_authid'::regclass", probeRole), anyChange},
		{"G6: the row of G1 of a shared object (dbid 0), which the proof sees", shdependProbe("0", "'pg_database'::regclass", absentOID, "'pg_authid'::regclass", probeRole), anyChange},
		{"a comment on a subscription of a database that does not exist", orphanSubscription + "insert into pg_catalog.pg_shdescription values (" + absentOID + ", 'pg_subscription'::regclass, 'probe');\n",
			cellCount("pg_shdescription (classoid, objoid) where classoid is a shared catalog")},
	}
	for _, cell := range slices.Sorted(maps.Keys(sharedCellProbes)) {
		probe := sharedCellProbes[cell]
		want := strings.ReplaceAll(probe.line, "{role}", userObject)
		if want == "" {
			want = cellCount(cell)
		}
		cases = append(cases, struct{ name, sql, want string }{"a row in the cell " + cell, probe.sql, want})
	}
	for i, tc := range cases {
		if i%gapParts != part {
			continue
		}
		t.Run(tc.name, func(t *testing.T) {
			proof := recordProof{Version: 20990101000000, Migration: filepath.Base(recordedProbe), FileSHA256: fileSum(tc.sql), Previous: unnamedRelease}
			var out strings.Builder
			err := proveRecord(ctx, &out, pool, proof, tc.sql)
			switch tc.want {
			case "":
				want := "record 20990101000000: its migration changed nothing in the schema of previous release " + unnamedRelease + " ("
				if err != nil || !strings.HasPrefix(out.String(), want) {
					t.Errorf("proveRecord = %v with output %q, want nil and %q", err, out.String(), want)
				}
			default:
				prefix := "record 20990101000000 does not accept migration " + filepath.Base(recordedProbe) + ": it changed the schema of previous release " + unnamedRelease + ":\n"
				if err == nil || !strings.HasPrefix(err.Error(), prefix) || tc.want != anyChange && !slices.Contains(strings.Split(err.Error(), "\n"), tc.want) {
					t.Errorf("proveRecord = %v, want %q and the line %q", err, prefix, tc.want)
				}
				if out.Len() != 0 {
					t.Errorf("output = %q, want none", out.String())
				}
			}
			if got := queryText(t, dsn, state); got != original {
				t.Errorf("state after the proof = %s, want %s: the proof rolls back", got, original)
			}
		})
	}
}

// TestTheRecordProofRefusesAChangeThatOnlyItsCountByKindShows runs the record proof with a migration that
// adds one row of pg_depend and changes no other object: ALTER FUNCTION … DEPENDS ON EXTENSION. The
// proof reads each dependency, so it names the new one. It also counts pg_depend's rows by dependency
// type, so with the dependencies taken out of both of its reads through the test seam, it still refuses,
// and the refusal's one line is that count. Not parallel: it replaces the seam.
func TestTheRecordProofRefusesAChangeThatOnlyItsCountByKindShows(t *testing.T) {
	dsn := testdb.PlainDatabase(t, "rollback_check_count")
	execAll(t, dsn, fenceFixture)
	const sql = "alter function legion_tree_fence() depends on extension plpgsql;\n"
	const dependents = "select count(*) from pg_depend where deptype = 'x'"
	line := queryText(t, dsn, "select format('  changed count pg_depend deptype x from %s to %s', n, n + 1) from ("+dependents+") c(n)")
	ctx := context.Background()
	pool, err := pg.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	proof := recordProof{Version: 20990101000000, Migration: filepath.Base(recordedProbe), FileSHA256: fileSum(sql), Previous: unnamedRelease}
	header := "record 20990101000000 does not accept migration " + filepath.Base(recordedProbe) + ": it changed the schema of previous release " + unnamedRelease + ":\n"
	const named = "  added dependency function public.legion_tree_fence() depends on extension plpgsql"
	var out strings.Builder
	if err := proveRecord(ctx, &out, pool, proof, sql); err == nil || err.Error() != header+named+"\n"+line {
		t.Errorf("proveRecord = %v, want %q", err, header+named+"\n"+line)
	}
	shipped := readSchema
	t.Cleanup(func() { readSchema = shipped })
	readSchema = func(ctx context.Context, tx *pg.MigrationTx) ([]schemaObject, error) {
		objects, err := shipped(ctx, tx)
		return slices.DeleteFunc(objects, func(object schemaObject) bool { return object.kind == "dependency" }), err
	}
	if err := proveRecord(ctx, &out, pool, proof, sql); err == nil || err.Error() != header+line {
		t.Errorf("proveRecord with no dependency read = %v, want %q", err, header+line)
	}
	if out.Len() != 0 {
		t.Errorf("output = %q, want none", out.String())
	}
	if got := queryText(t, dsn, "select format('  changed count pg_depend deptype x from %s to %s', n, n + 1) from ("+dependents+") c(n)"); got != line {
		t.Errorf("after the proof the count line would be %q, want %q: the proof rolls back", got, line)
	}
}

// catalogRead says through which relation the record proof reads the rows of a table of pg_catalog,
// the table itself where from is empty; which rows it reads, and how; and which rows it leaves out,
// and why, where it leaves out any.
type catalogRead struct{ from, how, leaves string }

// orphans is the leaves of a table whose rows the record proof reads with the objects they belong to:
// a row that belongs to no such object, which only a direct write of the catalog makes, is in no read,
// but the proof counts each table that it reads, so such a row changes a count.
func orphans(object string) string {
	return "a row of no " + object + ", which only a direct write of the catalog makes; the count of the table takes it"
}

// otherDatabases is the reason that the record proof reads no row of another database, or of its
// settings, subscriptions, comments or security labels; it reads their shared dependencies.
const otherDatabases = "the replay's other tests make, change and drop other databases on the same server while the proof runs READ COMMITTED"

// catalogReads names each table of pg_catalog whose rows the record proof reads, which rows and how,
// and which rows it leaves out and why; catalogExclusions names each table whose rows it does not read,
// and why. TestTheRecordProofReadsEachCatalogTableOrSaysWhyNot requires each table of pg_catalog on the
// test server to be in exactly one of them, the proof's query to name each table of catalogReads before
// its counts, and the query to count each such table. So a table that a later PostgreSQL adds fails the
// test until someone decides how the proof reads it.
var catalogReads = map[string]catalogRead{
	"pg_aggregate":             {"", "the row of each aggregate, with its function", orphans("function")},
	"pg_am":                    {"", "every row, by pg_describe_object's name and the row's text", ""},
	"pg_amop":                  {"", "every row, by pg_describe_object's name and the row's text", ""},
	"pg_amproc":                {"", "every row, by pg_describe_object's name and the row's text", ""},
	"pg_attrdef":               {"", "each column default, with its column", orphans("column")},
	"pg_attribute":             {"", "each column of a relation other than an index or TOAST table; each system and dropped column with its relation; each column of an index with the index, and of a TOAST table with the relation it belongs to", orphans("relation")},
	"pg_auth_members":          {"", "every row: each role membership", ""},
	"pg_authid":                {"pg_roles", "every row: each role, through pg_roles", "no row; the password, which pg_roles shows as ********"},
	"pg_cast":                  {"", "every row, by pg_describe_object's name and the row's text", ""},
	"pg_class":                 {"", "each relation other than an index or TOAST table; each index with its pg_index row; each TOAST table with the relation it belongs to", "an index with no pg_index row, or a TOAST table of no relation, which only a direct write of the catalog makes; the count of the table takes it"},
	"pg_collation":             {"", "every row, by pg_describe_object's name and the row's text", ""},
	"pg_constraint":            {"", "each table and domain constraint, with its schema", orphans("schema")},
	"pg_conversion":            {"", "every row, by pg_describe_object's name and the row's text", ""},
	"pg_database":              {"", "the row of this database", "the rows of other databases: " + otherDatabases + "; a count of sharedCells takes each row, of any database, whose owner, tablespace, or privilege's grantor or grantee does not exist"},
	"pg_db_role_setting":       {"", "each setting of this database (setdatabase its OID), and each role's setting in every database (setdatabase 0), by its role and its settings", "the settings of other databases: " + otherDatabases + "; a count of sharedCells takes each setting among these of a database or role that does not exist, which only a direct write of the catalog makes"},
	"pg_default_acl":           {"", "every row, by pg_describe_object's name and the row's text", ""},
	"pg_depend":                {"", "every row: each dependency, by the names of both objects or their IDs, with its dependency type and no other column", ""},
	"pg_description":           {"", "every row: each comment, by the name of its object or its IDs, with the comment and no other column", ""},
	"pg_enum":                  {"", "each label, with its type", orphans("type")},
	"pg_event_trigger":         {"", "every row: each event trigger", ""},
	"pg_extension":             {"", "every row: each extension", ""},
	"pg_foreign_data_wrapper":  {"", "every row, by pg_describe_object's name and the row's text", ""},
	"pg_foreign_server":        {"", "every row, by pg_describe_object's name and the row's text", ""},
	"pg_foreign_table":         {"", "the row of each foreign table, with its relation", orphans("relation")},
	"pg_index":                 {"", "each index, with its pg_class row", orphans("relation")},
	"pg_inherits":              {"", "each parent of a table or an index, with the child", orphans("relation")},
	"pg_init_privs":            {"", "every row: the initial privileges of each object, by the name of the object or its IDs, with the privilege type and the privileges and no other column", ""},
	"pg_language":              {"", "every row, by pg_describe_object's name and the row's text", ""},
	"pg_largeobject_metadata":  {"", "every row: the owner and privileges of each large object, not its data", ""},
	"pg_namespace":             {"", "each schema other than a temporary schema (pg_temp_N, pg_toast_temp_N), and each temporary schema whose owner is not the bootstrap superuser or that has privileges", "a temporary schema as PostgreSQL makes it, owned by the bootstrap superuser with no privileges: PostgreSQL makes one the first time a session makes a temporary object and keeps it after the session, so a migration that makes and drops a temporary table adds one; the objects in a temporary schema are read"},
	"pg_opclass":               {"", "every row, by pg_describe_object's name and the row's text", ""},
	"pg_operator":              {"", "every row, by pg_describe_object's name and the row's text", ""},
	"pg_opfamily":              {"", "every row, by pg_describe_object's name and the row's text", ""},
	"pg_parameter_acl":         {"", "every row: each privilege on a parameter", ""},
	"pg_partitioned_table":     {"", "the row of each partitioned table, with its relation", orphans("relation")},
	"pg_policy":                {"", "each policy, with its table", orphans("relation")},
	"pg_proc":                  {"", "each function, as the MD5 of its whole row's text, with its schema and its aggregate row", orphans("schema")},
	"pg_publication":           {"", "every row, by pg_describe_object's name and the row's text", ""},
	"pg_publication_namespace": {"", "every row, by pg_describe_object's name and the row's text", ""},
	"pg_publication_rel":       {"", "every row, by pg_describe_object's name and the row's text", ""},
	"pg_range":                 {"", "each range, with its type", orphans("type")},
	"pg_rewrite":               {"", "each rule, as the MD5 of its whole row's text, with its relation", orphans("relation")},
	"pg_seclabel":              {"", "every row: each security label, by the name of its object or its IDs and its provider, with the label and no other column", ""},
	"pg_sequence":              {"", "the row of each sequence, with its relation", orphans("relation")},
	"pg_shdepend":              {"", "every row: each shared dependency, of every database and of shared objects (dbid 0), by the names of both objects or their IDs, with the name of its database where that is another, and with its dependency type and no other column; an object in another database's catalogs by its IDs", ""},
	"pg_shdescription":         {"", "every row but the comments on databases other than this one and on subscriptions other than this database's: each comment, by the name of its object or its IDs, with the comment and no other column", "the comments on other databases and on their subscriptions: " + otherDatabases + "; a count of sharedCells takes each comment among these on a database or subscription that does not exist, or on a subscription of a database that does not exist, which only a direct write of the catalog makes"},
	"pg_shseclabel":            {"", "every row but the security labels on databases other than this one and on subscriptions other than this database's: each security label, by the name of its object or its IDs and its provider, with the label and no other column", "the security labels on other databases and on their subscriptions: " + otherDatabases + "; a count of sharedCells takes each security label among these on a database or subscription that does not exist, or on a subscription of a database that does not exist, which only a direct write of the catalog makes"},
	"pg_statistic_ext":         {"", "every row, by pg_describe_object's name and the row's text", ""},
	"pg_subscription":          {"", "each subscription of this database, without the position that its apply worker skips to and clears", "the subscriptions of other databases: " + otherDatabases + "; a count of sharedCells takes each subscription among these of a database or owner that does not exist, which only a direct write of the catalog makes"},
	"pg_tablespace":            {"", "every row: each tablespace", ""},
	"pg_transform":             {"", "every row, by pg_describe_object's name and the row's text", ""},
	"pg_trigger":               {"", "each trigger, internal or not, with its table", orphans("relation")},
	"pg_ts_config":             {"", "every row, by pg_describe_object's name and the row's text", ""},
	"pg_ts_config_map":         {"", "every row: each text search mapping, by configuration, token type and entry", ""},
	"pg_ts_dict":               {"", "every row, by pg_describe_object's name and the row's text", ""},
	"pg_ts_parser":             {"", "every row, by pg_describe_object's name and the row's text", ""},
	"pg_ts_template":           {"", "every row, by pg_describe_object's name and the row's text", ""},
	"pg_type":                  {"", "each type other than a relation's row type or an array type, with its schema; a relation's row type with its relation; an array type with its element type", "a row type of no relation or an array type of no type, which only a direct write of the catalog makes; the count of the table takes it"},
	"pg_user_mapping":          {"", "every row, by pg_describe_object's name and the row's text", ""},
}

var catalogExclusions = map[string]string{
	"pg_largeobject":        "the data of large objects, which is data like the rows of a table; pg_largeobject_metadata is read",
	"pg_replication_origin": "replication origins belong to the whole server, where the replay's other tests run at the same time",
	"pg_statistic":          "column statistics, which ANALYZE and autovacuum write",
	"pg_statistic_ext_data": "the data of statistics objects, which ANALYZE writes; the objects, in pg_statistic_ext, are read",
	"pg_subscription_rel":   "replication state: the apply worker writes the sync state and position of each table of a subscription",
}

// sharedColumn is a column of a shared catalog (relisshared) whose type can hold the OID of an object:
// oid, oid[], oidvector, aclitem[] or a reg* type. own says that it is the catalog's primary key alone,
// the row's own OID; target is the catalog that pg_get_catalog_foreign_keys says it refers to, and
// optional says that the function lets it be 0.
type sharedColumn struct {
	catalog, column, typ, target string
	optional, own                bool
}

// sharedColumnsQuery lists each sharedColumn on the server, in the order of the catalogs and columns.
const sharedColumnsQuery = `with keys as (
  select f.fktable::pg_catalog.oid as fktable, f.fkcols[1] as col, f.pktable::pg_catalog.text as target, f.is_opt
    from pg_catalog.pg_get_catalog_foreign_keys() f where pg_catalog.cardinality(f.fkcols) = 1 and not f.is_array
)
select c.relname::pg_catalog.text, a.attname::pg_catalog.text, a.atttypid::pg_catalog.regtype::pg_catalog.text,
  coalesce(k.target, ''), coalesce(k.is_opt, false),
  exists (select from pg_catalog.pg_index x where x.indrelid = c.oid and x.indisprimary and x.indnatts = 1 and x.indkey[0] = a.attnum)
  from pg_catalog.pg_class c join pg_catalog.pg_attribute a on a.attrelid = c.oid
  left join keys k on k.fktable = c.oid and k.col = a.attname::pg_catalog.text
 where c.relisshared and c.relkind = 'r' and a.attnum > 0 and not a.attisdropped
   and (a.atttypid::pg_catalog.regtype::pg_catalog.text in ('oid', 'oid[]', 'oidvector', 'aclitem[]')
        or a.atttypid::pg_catalog.regtype::pg_catalog.text ~ '^reg')
 order by c.relname, a.attnum`

func sharedColumns(ctx context.Context, t *testing.T, db catalogQuerier) []sharedColumn {
	t.Helper()
	rows, err := db.Query(ctx, sharedColumnsQuery)
	if err != nil {
		t.Fatal(err)
	}
	columns, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (sharedColumn, error) {
		var c sharedColumn
		err := row.Scan(&c.catalog, &c.column, &c.typ, &c.target, &c.optional, &c.own)
		return c, err
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(columns) == 0 {
		t.Fatal("the listing of the shared catalogs' columns that can hold an OID read no column")
	}
	return columns
}

// sharedCell is a cell of the references that the rows of the shared catalogs hold to other objects.
// name is the catalog, the reference (a column, or a class column and its object column) and, where the
// catalog has a column of a database or the reference is a class and an object, which rows: those whose
// database is 0, this database or another database that exists (a database that does not exist is the
// cell of the column of a database), and those whose class is a shared catalog, a catalog of a database
// or no catalog. count is the name of the record proof's count of the cell's rows whose reference names
// no object; own says that the cell is the catalog's own OID; a cell with neither is a column that the
// test cannot tell what it refers to.
type sharedCell struct {
	name, count string
	own         bool
}

// sharedCellsOf makes the cells of columns: one for each column of the row's own OID, each column of a
// database, and each column that the test cannot tell what it refers to; and, for each other reference,
// one for each scope of its catalog's column of a database and each kind of class. It names the problems
// it finds in columns.
func sharedCellsOf(columns []sharedColumn) ([]sharedCell, []string) {
	targets := map[string]string{"pg_authid": "role", "pg_class": "shared object", "pg_database": "database", "pg_tablespace": "tablespace"}
	databases, objects := map[string]sharedColumn{}, map[string]bool{}
	var problems []string
	for _, c := range columns {
		switch c.target {
		case "pg_database":
			if d, found := databases[c.catalog]; found {
				problems = append(problems, "pg_catalog."+c.catalog+" has two columns of a database, "+d.column+" and "+c.column)
			}
			databases[c.catalog] = c
		case "pg_class":
			objects[c.catalog+" "+strings.Replace(c.column, "class", "obj", 1)] = true
		}
	}
	var cells []sharedCell
	for _, c := range columns {
		reference, target := c.column, targets[c.target]
		switch {
		case c.own:
			cells = append(cells, sharedCell{name: c.catalog + " " + c.column, own: true})
			continue
		case c.target == "" && objects[c.catalog+" "+c.column]:
			continue
		case c.target == "pg_class":
			object := strings.Replace(c.column, "class", "obj", 1)
			if !slices.ContainsFunc(columns, func(o sharedColumn) bool {
				return o.catalog == c.catalog && o.column == object && o.target == "" && !o.own
			}) {
				problems = append(problems, "pg_catalog."+c.catalog+"."+c.column+" refers to pg_class, but the catalog has no column "+object+" of the object")
			}
			reference = "(" + c.column + ", " + object + ")"
		case c.typ == "aclitem[]":
			target = "role"
		case c.target == "":
			cells = append(cells, sharedCell{name: c.catalog + " " + c.column})
			continue
		case target == "":
			target = c.target
		}
		scopes, classes := []string{""}, []string{""}
		if d, found := databases[c.catalog]; found && d.column != c.column {
			scopes = []string{"this database", "another database"}
			if d.optional {
				scopes = append([]string{"0"}, scopes...)
			}
		}
		if c.target == "pg_class" {
			classes = []string{"a shared catalog", "a catalog of a database", "no catalog"}
		}
		for _, scope := range scopes {
			for _, class := range classes {
				var where []string
				if scope != "" {
					where = append(where, databases[c.catalog].column+" is "+scope)
				}
				if class != "" {
					where = append(where, c.column+" is "+class)
				}
				qualifier := ""
				if len(where) > 0 {
					qualifier = " where " + strings.Join(where, " and ")
				}
				cells = append(cells, sharedCell{name: c.catalog + " " + reference + qualifier, count: c.catalog + " " + reference + " of no " + target + qualifier})
			}
		}
	}
	return cells, problems
}

const (
	ownOID          = "own: the row's own OID, which refers to no other object"
	readThisObject  = "read: the proof reads every row of pg_shdepend, and names an object of this database that does not exist by its IDs"
	readOtherObject = "read: the proof reads every row of pg_shdepend, and names an object of another database by that database and the object's IDs: the object is in that database's catalogs, which the proof cannot read"
)

// sharedCells says, for each cell of the references that the rows of the shared catalogs hold, how the
// record proof takes the cell's rows whose reference names no object, which only a direct write of the
// catalog makes: "counted by" its count of them, "read:" by the read of the whole catalog, or, with the
// reason, "own:" the row's own OID or "limit:" the proof cannot.
// TestTheRecordProofReadsEachCatalogTableOrSaysWhyNot makes the cells from the test server's catalogs
// (sharedCellsOf) and requires each to be here, with the count that the test names it and that the
// proof's query makes, and each counted or read cell to have a probe in sharedCellProbes.
var sharedCells = map[string]string{
	"pg_auth_members oid":                               ownOID,
	"pg_auth_members roleid":                            "counted by pg_auth_members roleid of no role",
	"pg_auth_members member":                            "counted by pg_auth_members member of no role",
	"pg_auth_members grantor":                           "counted by pg_auth_members grantor of no role",
	"pg_authid oid":                                     ownOID,
	"pg_database oid":                                   ownOID,
	"pg_database datdba":                                "counted by pg_database datdba of no role",
	"pg_database dattablespace":                         "counted by pg_database dattablespace of no tablespace",
	"pg_database datacl":                                "counted by pg_database datacl of no role",
	"pg_db_role_setting setdatabase":                    "counted by pg_db_role_setting setdatabase of no database",
	"pg_db_role_setting setrole where setdatabase is 0": "counted by pg_db_role_setting setrole of no role where setdatabase is 0",
	"pg_db_role_setting setrole where setdatabase is this database":    "counted by pg_db_role_setting setrole of no role where setdatabase is this database",
	"pg_db_role_setting setrole where setdatabase is another database": "counted by pg_db_role_setting setrole of no role where setdatabase is another database",
	"pg_parameter_acl oid":          ownOID,
	"pg_parameter_acl paracl":       "counted by pg_parameter_acl paracl of no role",
	"pg_replication_origin roident": ownOID,
	"pg_shdepend dbid":              "counted by pg_shdepend dbid of no database",
	"pg_shdepend (classid, objid) where dbid is 0 and classid is a shared catalog":                                "counted by pg_shdepend (classid, objid) of no shared object where dbid is 0 and classid is a shared catalog",
	"pg_shdepend (classid, objid) where dbid is 0 and classid is a catalog of a database":                         "counted by pg_shdepend (classid, objid) of no shared object where dbid is 0 and classid is a catalog of a database",
	"pg_shdepend (classid, objid) where dbid is 0 and classid is no catalog":                                      "counted by pg_shdepend (classid, objid) of no shared object where dbid is 0 and classid is no catalog",
	"pg_shdepend (classid, objid) where dbid is this database and classid is a shared catalog":                    "counted by pg_shdepend (classid, objid) of no shared object where dbid is this database and classid is a shared catalog",
	"pg_shdepend (classid, objid) where dbid is this database and classid is a catalog of a database":             readThisObject,
	"pg_shdepend (classid, objid) where dbid is this database and classid is no catalog":                          "counted by pg_shdepend (classid, objid) of no shared object where dbid is this database and classid is no catalog",
	"pg_shdepend (classid, objid) where dbid is another database and classid is a shared catalog":                 "counted by pg_shdepend (classid, objid) of no shared object where dbid is another database and classid is a shared catalog",
	"pg_shdepend (classid, objid) where dbid is another database and classid is a catalog of a database":          readOtherObject,
	"pg_shdepend (classid, objid) where dbid is another database and classid is no catalog":                       "counted by pg_shdepend (classid, objid) of no shared object where dbid is another database and classid is no catalog",
	"pg_shdepend (refclassid, refobjid) where dbid is 0 and refclassid is a shared catalog":                       "counted by pg_shdepend (refclassid, refobjid) of no shared object where dbid is 0 and refclassid is a shared catalog",
	"pg_shdepend (refclassid, refobjid) where dbid is 0 and refclassid is a catalog of a database":                "counted by pg_shdepend (refclassid, refobjid) of no shared object where dbid is 0 and refclassid is a catalog of a database",
	"pg_shdepend (refclassid, refobjid) where dbid is 0 and refclassid is no catalog":                             "counted by pg_shdepend (refclassid, refobjid) of no shared object where dbid is 0 and refclassid is no catalog",
	"pg_shdepend (refclassid, refobjid) where dbid is this database and refclassid is a shared catalog":           "counted by pg_shdepend (refclassid, refobjid) of no shared object where dbid is this database and refclassid is a shared catalog",
	"pg_shdepend (refclassid, refobjid) where dbid is this database and refclassid is a catalog of a database":    "counted by pg_shdepend (refclassid, refobjid) of no shared object where dbid is this database and refclassid is a catalog of a database",
	"pg_shdepend (refclassid, refobjid) where dbid is this database and refclassid is no catalog":                 "counted by pg_shdepend (refclassid, refobjid) of no shared object where dbid is this database and refclassid is no catalog",
	"pg_shdepend (refclassid, refobjid) where dbid is another database and refclassid is a shared catalog":        "counted by pg_shdepend (refclassid, refobjid) of no shared object where dbid is another database and refclassid is a shared catalog",
	"pg_shdepend (refclassid, refobjid) where dbid is another database and refclassid is a catalog of a database": "counted by pg_shdepend (refclassid, refobjid) of no shared object where dbid is another database and refclassid is a catalog of a database",
	"pg_shdepend (refclassid, refobjid) where dbid is another database and refclassid is no catalog":              "counted by pg_shdepend (refclassid, refobjid) of no shared object where dbid is another database and refclassid is no catalog",
	"pg_shdescription (classoid, objoid) where classoid is a shared catalog":                                      "counted by pg_shdescription (classoid, objoid) of no shared object where classoid is a shared catalog",
	"pg_shdescription (classoid, objoid) where classoid is a catalog of a database":                               "counted by pg_shdescription (classoid, objoid) of no shared object where classoid is a catalog of a database",
	"pg_shdescription (classoid, objoid) where classoid is no catalog":                                            "counted by pg_shdescription (classoid, objoid) of no shared object where classoid is no catalog",
	"pg_shseclabel (classoid, objoid) where classoid is a shared catalog":                                         "counted by pg_shseclabel (classoid, objoid) of no shared object where classoid is a shared catalog",
	"pg_shseclabel (classoid, objoid) where classoid is a catalog of a database":                                  "counted by pg_shseclabel (classoid, objoid) of no shared object where classoid is a catalog of a database",
	"pg_shseclabel (classoid, objoid) where classoid is no catalog":                                               "counted by pg_shseclabel (classoid, objoid) of no shared object where classoid is no catalog",
	"pg_subscription oid":                                        ownOID,
	"pg_subscription subdbid":                                    "counted by pg_subscription subdbid of no database",
	"pg_subscription subowner where subdbid is this database":    "counted by pg_subscription subowner of no role where subdbid is this database",
	"pg_subscription subowner where subdbid is another database": "counted by pg_subscription subowner of no role where subdbid is another database",
	"pg_tablespace oid":                                          ownOID,
	"pg_tablespace spcowner":                                     "counted by pg_tablespace spcowner of no role",
	"pg_tablespace spcacl":                                       "counted by pg_tablespace spcacl of no role",
}

// cellProbe is a migration that writes one row into a cell of sharedCells, whose reference names no
// object, with absentOID where it can. line is the line of the proof's refusal that it must make, with
// {role} for the test role as pg_describe_object names it; where line is empty, it is the cell's count,
// from 0 to 1.
type cellProbe struct{ sql, line string }

const (
	probeRole     = "(select oid from pg_roles where rolname = current_user)"
	thisDatabase  = "(select oid from pg_database where datname = current_database())"
	otherDatabase = "(select oid from pg_database where datname = 'template1')"
	authid        = "'pg_authid'::regclass"
	// anyChange is the want of a gap case that the proof must refuse, whatever it names.
	anyChange = "any change"
)

func shdependProbe(database, class, object, refclass, refobject string) string {
	return "insert into pg_catalog.pg_shdepend values (" + database + ", " + class + ", " + object + ", 0, " + refclass + ", " + refobject + ", 'o');\n"
}

// subscriptionProbe inserts a copy of the subscription probe_sub that gapFixture made in this database,
// with OID absentOID and the columns in fields, the arguments of a jsonb_build_object.
func subscriptionProbe(fields string) string {
	return "insert into pg_catalog.pg_subscription select (pg_catalog.jsonb_populate_record(s, pg_catalog.jsonb_build_object('oid', " + absentOID + ", " + fields +
		"))).* from pg_catalog.pg_subscription s where s.subname = 'probe_sub' and s.subdbid = " + thisDatabase + ";\n"
}

// sharedCellProbes writes a row into each cell of sharedCells that the record proof counts or reads.
// TestTheRecordProofNamesEachChangeOutsideTheObjectsTheDatabaseMade runs the proof with each.
var sharedCellProbes = map[string]cellProbe{
	"pg_auth_members roleid":    {sql: "insert into pg_catalog.pg_auth_members values (" + absentOID + ", " + absentOID + ", " + probeRole + ", " + probeRole + ", false, true, true);\n"},
	"pg_auth_members member":    {sql: "insert into pg_catalog.pg_auth_members values (" + absentOID + ", 'pg_monitor'::regrole, " + absentOID + ", " + probeRole + ", false, true, true);\n"},
	"pg_auth_members grantor":   {sql: "insert into pg_catalog.pg_auth_members values (" + absentOID + ", 'pg_monitor'::regrole, " + probeRole + ", " + absentOID + ", false, true, true);\n"},
	"pg_database datdba":        {sql: "update pg_catalog.pg_database set datdba = " + absentOID + " where datname = current_database();\n"},
	"pg_database dattablespace": {sql: "update pg_catalog.pg_database set dattablespace = " + absentOID + " where datname = current_database();\n"},
	"pg_database datacl": {sql: "update pg_catalog.pg_database set datacl = array[pg_catalog.makeaclitem(" + absentOID + ", " + probeRole +
		", 'CONNECT', false)] where datname = current_database();\n"},
	"pg_db_role_setting setdatabase":                                   {sql: "insert into pg_catalog.pg_db_role_setting values (" + absentOID + ", 0, '{work_mem=8MB}');\n"},
	"pg_db_role_setting setrole where setdatabase is 0":                {sql: "insert into pg_catalog.pg_db_role_setting values (0, " + absentOID + ", '{work_mem=8MB}');\n"},
	"pg_db_role_setting setrole where setdatabase is this database":    {sql: "insert into pg_catalog.pg_db_role_setting values (" + thisDatabase + ", " + absentOID + ", '{work_mem=8MB}');\n"},
	"pg_db_role_setting setrole where setdatabase is another database": {sql: "insert into pg_catalog.pg_db_role_setting values (" + otherDatabase + ", " + absentOID + ", '{work_mem=8MB}');\n"},
	"pg_parameter_acl paracl": {sql: "insert into pg_catalog.pg_parameter_acl values (" + absentOID + ", 'probe.gap', array[pg_catalog.makeaclitem(" + absentOID + ", " + probeRole +
		", 'SET', false)]);\n"},
	"pg_shdepend dbid": {sql: shdependProbe(absentOID, "'pg_class'::regclass", "'public.probe'::regclass", authid, probeRole)},
	"pg_shdepend (classid, objid) where dbid is 0 and classid is a shared catalog":             {sql: shdependProbe("0", "'pg_subscription'::regclass", absentOID, authid, probeRole)},
	"pg_shdepend (classid, objid) where dbid is 0 and classid is a catalog of a database":      {sql: shdependProbe("0", "'pg_class'::regclass", "'public.probe'::regclass", authid, probeRole)},
	"pg_shdepend (classid, objid) where dbid is 0 and classid is no catalog":                   {sql: shdependProbe("0", absentOID, "1", authid, probeRole)},
	"pg_shdepend (classid, objid) where dbid is this database and classid is a shared catalog": {sql: shdependProbe(thisDatabase, "'pg_subscription'::regclass", absentOID, authid, probeRole)},
	"pg_shdepend (classid, objid) where dbid is this database and classid is a catalog of a database": {shdependProbe(thisDatabase, "'pg_class'::regclass", absentOID, authid, probeRole),
		"  added shared dependency 1259/" + absentOID + "/0 depends on {role}"},
	"pg_shdepend (classid, objid) where dbid is this database and classid is no catalog":          {sql: shdependProbe(thisDatabase, absentOID, "1", authid, probeRole)},
	"pg_shdepend (classid, objid) where dbid is another database and classid is a shared catalog": {sql: shdependProbe(otherDatabase, "'pg_database'::regclass", absentOID, authid, probeRole)},
	"pg_shdepend (classid, objid) where dbid is another database and classid is a catalog of a database": {shdependProbe(otherDatabase, "'pg_class'::regclass", absentOID, authid, probeRole),
		"  added shared dependency in database template1: 1259/" + absentOID + "/0 depends on {role}"},
	"pg_shdepend (classid, objid) where dbid is another database and classid is no catalog": {sql: shdependProbe(otherDatabase, absentOID, "1", authid, probeRole)},
	"pg_shdepend (refclassid, refobjid) where dbid is 0 and refclassid is a shared catalog": {sql: shdependProbe("0", "'pg_database'::regclass", thisDatabase, authid, absentOID)},
	"pg_shdepend (refclassid, refobjid) where dbid is 0 and refclassid is a catalog of a database": {sql: shdependProbe("0", "'pg_database'::regclass", thisDatabase,
		"'pg_class'::regclass", "'public.probe'::regclass")},
	"pg_shdepend (refclassid, refobjid) where dbid is 0 and refclassid is no catalog": {sql: shdependProbe("0", "'pg_database'::regclass", thisDatabase, absentOID, "1")},
	"pg_shdepend (refclassid, refobjid) where dbid is this database and refclassid is a shared catalog": {sql: shdependProbe(thisDatabase, "'pg_class'::regclass", "'public.probe'::regclass",
		authid, absentOID)},
	"pg_shdepend (refclassid, refobjid) where dbid is this database and refclassid is a catalog of a database": {sql: shdependProbe(thisDatabase, "'pg_class'::regclass", "'public.probe'::regclass",
		"'pg_class'::regclass", "'public.probe'::regclass")},
	"pg_shdepend (refclassid, refobjid) where dbid is this database and refclassid is no catalog": {sql: shdependProbe(thisDatabase, "'pg_class'::regclass", "'public.probe'::regclass",
		absentOID, "1")},
	"pg_shdepend (refclassid, refobjid) where dbid is another database and refclassid is a shared catalog": {sql: shdependProbe(otherDatabase, "'pg_class'::regclass", "'pg_catalog.pg_class'::regclass",
		authid, absentOID)},
	"pg_shdepend (refclassid, refobjid) where dbid is another database and refclassid is a catalog of a database": {sql: shdependProbe(otherDatabase, "'pg_class'::regclass", "'pg_catalog.pg_class'::regclass",
		"'pg_class'::regclass", "'public.probe'::regclass")},
	"pg_shdepend (refclassid, refobjid) where dbid is another database and refclassid is no catalog": {sql: shdependProbe(otherDatabase, "'pg_class'::regclass", "'pg_catalog.pg_class'::regclass",
		absentOID, "1")},
	"pg_shdescription (classoid, objoid) where classoid is a shared catalog":        {sql: "insert into pg_catalog.pg_shdescription values (" + absentOID + ", 'pg_subscription'::regclass, 'probe');\n"},
	"pg_shdescription (classoid, objoid) where classoid is a catalog of a database": {sql: "insert into pg_catalog.pg_shdescription values ('public.probe'::regclass, 'pg_class'::regclass, 'probe');\n"},
	"pg_shdescription (classoid, objoid) where classoid is no catalog":              {sql: "insert into pg_catalog.pg_shdescription values (1, " + absentOID + ", 'probe');\n"},
	"pg_shseclabel (classoid, objoid) where classoid is a shared catalog":           {sql: "insert into pg_catalog.pg_shseclabel values (" + absentOID + ", 'pg_database'::regclass, 'probe_provider', 'probe');\n"},
	"pg_shseclabel (classoid, objoid) where classoid is a catalog of a database":    {sql: "insert into pg_catalog.pg_shseclabel values ('public.probe'::regclass, 'pg_class'::regclass, 'probe_provider', 'probe');\n"},
	"pg_shseclabel (classoid, objoid) where classoid is no catalog":                 {sql: "insert into pg_catalog.pg_shseclabel values (1, " + absentOID + ", 'probe_provider', 'probe');\n"},
	"pg_subscription subdbid":                                    {sql: subscriptionProbe(`'subdbid', ` + absentOID)},
	"pg_subscription subowner where subdbid is this database":    {sql: subscriptionProbe(`'subdbid', ` + thisDatabase + `, 'subname', 'probe_sub_gap', 'subowner', ` + absentOID)},
	"pg_subscription subowner where subdbid is another database": {sql: subscriptionProbe(`'subdbid', ` + otherDatabase + `, 'subname', 'probe_sub_gap', 'subowner', ` + absentOID)},
	"pg_tablespace spcowner": {sql: `insert into pg_catalog.pg_tablespace select (jsonb_populate_record(t, '{"oid": ` + absentOID + `, "spcname": "probe_gap", "spcowner": ` + absentOID +
		`}')).* from pg_catalog.pg_tablespace t where t.spcname = 'pg_default';` + "\n"},
	"pg_tablespace spcacl": {sql: "insert into pg_catalog.pg_tablespace values (" + absentOID + ", 'probe_gap', " + probeRole + ", array[pg_catalog.makeaclitem(" + absentOID + ", " + probeRole +
		", 'CREATE', false)], null);\n"},
}

// sharedCellProblems names each cell of cells, the cells on the server, that matrix does not list; that
// it lists as counted by a count other than the cell's, or by one that is not among query's counts; as
// read, where the cell is no reference or reads says not that the proof reads every row of its catalog;
// as the row's own OID where it is not, or with no reason; or as anything else. It names each counted or
// read cell that probes writes no row into, or whose read probe names no line; and each cell that matrix
// or probes lists but cells lacks.
func sharedCellProblems(cells []sharedCell, matrix map[string]string, probes map[string]cellProbe, reads map[string]catalogRead, query string) []string {
	counts := ""
	if i := strings.Index(query, "select 'count'"); i >= 0 {
		counts = query[i:]
	}
	var problems []string
	named := map[string]bool{}
	for _, cell := range cells {
		named[cell.name] = true
		status, listed := matrix[cell.name]
		catalog, _, _ := strings.Cut(cell.name, " ")
		count, counted := strings.CutPrefix(status, "counted by ")
		read, isRead := strings.CutPrefix(status, "read: ")
		own, isOwn := strings.CutPrefix(status, "own: ")
		limit, isLimit := strings.CutPrefix(status, "limit: ")
		switch {
		case !listed:
			problems = append(problems, "the rows of "+cell.name+" are neither counted nor read by the record proof, and the test gives no reason")
		case counted && count != cell.count:
			problems = append(problems, cell.name+" is listed as counted by "+count+", but its count is "+cmp.Or(cell.count, "none")+" on this server")
		case counted && !strings.Contains(counts, "select 'count', '"+count+"', "):
			problems = append(problems, cell.name+"'s count, "+count+", is not among the record proof's counts")
		case isRead && (read == "" || cell.count == ""):
			problems = append(problems, cell.name+" is listed as read with no word on how, or it is no reference")
		case isRead && !strings.HasPrefix(reads[catalog].how, "every row"):
			problems = append(problems, cell.name+" is listed as read, but the record proof does not read every row of pg_catalog."+catalog)
		case isOwn && (own == "" || !cell.own):
			problems = append(problems, cell.name+" is listed as the row's own OID, but it is not, or the test gives no reason")
		case isLimit && limit == "":
			problems = append(problems, cell.name+" is listed as a limit with no reason")
		case !counted && !isRead && !isOwn && !isLimit:
			problems = append(problems, cell.name+" is listed as "+status+", which is neither counted by, read, own nor limit")
		}
		if probe, probed := probes[cell.name]; listed && (counted || isRead) && !probed {
			problems = append(problems, cell.name+" has no probe that writes a row into it")
		} else if isRead && probed && probe.line == "" {
			problems = append(problems, cell.name+" has a probe that names no line of the read")
		}
	}
	for listed := range matrix {
		if !named[listed] {
			problems = append(problems, listed+" is listed, but it is not a cell on this server")
		}
	}
	for probed := range probes {
		if !named[probed] {
			problems = append(problems, "the probe of "+probed+" writes into a cell that is not on this server")
		}
	}
	slices.Sort(problems)
	return problems
}

// catalogCoverageProblems names each table of tables, the tables of pg_catalog, that is in neither or
// both of reads, catalogReads in the test, and catalogExclusions; that reads lists but query names in
// no FROM or JOIN before its first count, or counts under no name that starts with the table's; or
// whose read takes not every row and says not which rows it leaves out; and each table that the two
// list but tables lacks.
func catalogCoverageProblems(reads map[string]catalogRead, tables []string, query string) []string {
	named, counts := query, ""
	if i := strings.Index(query, "select 'count'"); i >= 0 {
		named, counts = query[:i], query[i:]
	}
	var problems []string
	for _, table := range tables {
		read, isRead := reads[table]
		why, excluded := catalogExclusions[table]
		from := cmp.Or(read.from, table)
		switch {
		case !isRead && !excluded:
			problems = append(problems, "pg_catalog."+table+" is neither read row by row by the record proof nor excluded with a reason")
		case isRead && excluded:
			problems = append(problems, "pg_catalog."+table+" is both read ("+read.how+") and excluded ("+why+")")
		case excluded && why == "":
			problems = append(problems, "pg_catalog."+table+" is excluded with no reason")
		case isRead && !regexp.MustCompile(`\b(from|join) `+regexp.QuoteMeta(from)+`\b`).MatchString(named):
			problems = append(problems, "pg_catalog."+table+" is listed as read ("+read.how+"), but the record proof's query names "+from+" in no from or join before its counts")
		case isRead && !regexp.MustCompile(`select 'count', '`+regexp.QuoteMeta(table)+`[ ']`).MatchString(counts):
			problems = append(problems, "pg_catalog."+table+" is listed as read ("+read.how+"), but the record proof's query counts none of its rows, so a row that no read takes would change nothing")
		case isRead && !strings.HasPrefix(read.how, "every row") && read.leaves == "":
			problems = append(problems, "pg_catalog."+table+" is listed as read ("+read.how+"), which is not every row, with no word on the rows it leaves out")
		}
	}
	for _, listed := range slices.Concat(slices.Collect(maps.Keys(reads)), slices.Collect(maps.Keys(catalogExclusions))) {
		if !slices.Contains(tables, listed) {
			problems = append(problems, "pg_catalog."+listed+" is listed, but it is not a table of pg_catalog on this server")
		}
	}
	slices.Sort(problems)
	return problems
}

type catalogQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func pgCatalogTables(ctx context.Context, t *testing.T, db catalogQuerier) []string {
	t.Helper()
	return catalogTables(ctx, t, db, "relnamespace = 'pg_catalog'::pg_catalog.regnamespace", "pg_catalog's tables")
}

func catalogTables(ctx context.Context, t *testing.T, db catalogQuerier, where, what string) []string {
	t.Helper()
	rows, err := db.Query(ctx, "select relname from pg_catalog.pg_class where "+where+" and relkind = 'r' order by relname")
	if err != nil {
		t.Fatal(err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if len(tables) == 0 {
		t.Fatal("the listing of " + what + " read no table")
	}
	return tables
}

// TestTheRecordProofReadsEachCatalogTableOrSaysWhyNot lists each table of pg_catalog on the test server
// and requires each to be in exactly one of catalogReads and catalogExclusions, with a reason for each
// exclusion, and the record proof's query to name each table that it reads before its counts and to
// count it, and a read of not every row to say which rows it leaves out. Four controls show that the
// check fails: a table made in pg_catalog in a transaction that rolls back, as a later PostgreSQL could
// add one, a query that no longer names pg_ts_config_map, a query that no longer counts pg_attrdef, and
// a read of pg_attrdef, which is not every row, that says not which rows it leaves out. It also makes
// the cells of the references that the shared catalogs' rows hold from the test server's catalogs
// (sharedCellsOf), and requires each cell to be in sharedCells: counted, with the count that the test
// names it and that the query makes; read, where the test says that the query reads every row of the
// catalog; or with a reason. Each counted or read cell must have a probe in sharedCellProbes. For each
// cell, a control shows that the check fails without its entry, without its count in the query, and
// without its probe; others show that it fails on a read of pg_shdepend that takes not every row, and
// on a column that a later PostgreSQL adds.
func TestTheRecordProofReadsEachCatalogTableOrSaysWhyNot(t *testing.T) {
	t.Parallel()
	dsn := testdb.PlainDatabase(t, "rollback_check_catalogs")
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	tables := pgCatalogTables(ctx, t, conn)
	if problems := catalogCoverageProblems(catalogReads, tables, catalogSchema); len(problems) > 0 {
		t.Errorf("the record proof's read of the %d tables of pg_catalog:\n%s", len(tables), strings.Join(problems, "\n"))
	}
	t.Run("a table that a later PostgreSQL adds", func(t *testing.T) {
		tx, err := conn.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		for _, statement := range []string{"set local allow_system_table_mods = on", "create table pg_catalog.probe_new_catalog (a integer)"} {
			if _, err := tx.Exec(ctx, statement); err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
		}
		got := catalogCoverageProblems(catalogReads, pgCatalogTables(ctx, t, tx), catalogSchema)
		want := []string{"pg_catalog.probe_new_catalog is neither read row by row by the record proof nor excluded with a reason"}
		if !slices.Equal(got, want) {
			t.Errorf("problems = %q, want %q", got, want)
		}
	})
	t.Run("a read that the query no longer makes", func(t *testing.T) {
		got := catalogCoverageProblems(catalogReads, tables, strings.ReplaceAll(catalogSchema, "pg_ts_config_map", "pg_ts_config_map_elsewhere"))
		want := []string{"pg_catalog.pg_ts_config_map is listed as read (" + catalogReads["pg_ts_config_map"].how +
			"), but the record proof's query names pg_ts_config_map in no from or join before its counts"}
		if !slices.Equal(got, want) {
			t.Errorf("problems = %q, want %q", got, want)
		}
	})
	t.Run("a count that the query no longer makes", func(t *testing.T) {
		got := catalogCoverageProblems(catalogReads, tables, strings.ReplaceAll(catalogSchema, "select 'count', 'pg_attrdef'", "select 'count', 'pg_attrdef_elsewhere'"))
		want := []string{"pg_catalog.pg_attrdef is listed as read (" + catalogReads["pg_attrdef"].how +
			"), but the record proof's query counts none of its rows, so a row that no read takes would change nothing"}
		if !slices.Equal(got, want) {
			t.Errorf("problems = %q, want %q", got, want)
		}
	})
	t.Run("a read of not every row that says not which rows it leaves out", func(t *testing.T) {
		reads := maps.Clone(catalogReads)
		read := reads["pg_attrdef"]
		read.leaves = ""
		reads["pg_attrdef"] = read
		got := catalogCoverageProblems(reads, tables, catalogSchema)
		want := []string{"pg_catalog.pg_attrdef is listed as read (" + read.how + "), which is not every row, with no word on the rows it leaves out"}
		if !slices.Equal(got, want) {
			t.Errorf("problems = %q, want %q", got, want)
		}
	})
	t.Run("each reference that a shared catalog's rows hold is counted or read in each cell, or has a reason", func(t *testing.T) {
		columns := sharedColumns(ctx, t, conn)
		cells, problems := sharedCellsOf(columns)
		if len(problems) > 0 {
			t.Fatalf("the shared catalogs' columns on the test server:\n%s", strings.Join(problems, "\n"))
		}
		if problems := sharedCellProblems(cells, sharedCells, sharedCellProbes, catalogReads, catalogSchema); len(problems) > 0 {
			t.Errorf("the record proof's take of the %d cells of the references that the shared catalogs' rows hold:\n%s", len(cells), strings.Join(problems, "\n"))
		}
		check := func(t *testing.T, got, want []string) {
			t.Helper()
			if !slices.Equal(got, want) {
				t.Errorf("problems = %q, want %q", got, want)
			}
		}
		for _, cell := range cells {
			t.Run("a control that breaks the cell "+cell.name, func(t *testing.T) {
				matrix := maps.Clone(sharedCells)
				delete(matrix, cell.name)
				check(t, sharedCellProblems(cells, matrix, sharedCellProbes, catalogReads, catalogSchema),
					[]string{"the rows of " + cell.name + " are neither counted nor read by the record proof, and the test gives no reason"})
				if count, counted := strings.CutPrefix(sharedCells[cell.name], "counted by "); counted {
					query := strings.ReplaceAll(catalogSchema, "select 'count', '"+count+"'", "select 'count', '"+count+" elsewhere'")
					check(t, sharedCellProblems(cells, sharedCells, sharedCellProbes, catalogReads, query),
						[]string{cell.name + "'s count, " + count + ", is not among the record proof's counts"})
				}
				if _, probed := sharedCellProbes[cell.name]; probed {
					probes := maps.Clone(sharedCellProbes)
					delete(probes, cell.name)
					check(t, sharedCellProblems(cells, sharedCells, probes, catalogReads, catalogSchema), []string{cell.name + " has no probe that writes a row into it"})
				}
			})
		}
		t.Run("a read of pg_shdepend that takes not every row", func(t *testing.T) {
			reads := maps.Clone(catalogReads)
			read := reads["pg_shdepend"]
			read.how = "each row of this database"
			reads["pg_shdepend"] = read
			var want []string
			for _, cell := range cells {
				if strings.HasPrefix(sharedCells[cell.name], "read: ") {
					want = append(want, cell.name+" is listed as read, but the record proof does not read every row of pg_catalog.pg_shdepend")
				}
			}
			if len(want) == 0 {
				t.Fatal("no cell is listed as read: the control has nothing to break")
			}
			slices.Sort(want)
			check(t, sharedCellProblems(cells, sharedCells, sharedCellProbes, reads, catalogSchema), want)
		})
		t.Run("a column that a later PostgreSQL adds", func(t *testing.T) {
			for _, added := range []sharedColumn{
				{catalog: "pg_shdepend", column: "probe_ref", typ: "oid"},
				{catalog: "pg_tablespace", column: "probe_owner", typ: "regrole", target: "pg_authid"},
				{catalog: "pg_database", column: "probe_thing", typ: "oid", target: "pg_probe"},
			} {
				more, problems := sharedCellsOf(append(slices.Clone(columns), added))
				if len(problems) > 0 {
					t.Fatalf("sharedCellsOf = %q", problems)
				}
				check(t, sharedCellProblems(more, sharedCells, sharedCellProbes, catalogReads, catalogSchema),
					[]string{"the rows of " + added.catalog + " " + added.column + " are neither counted nor read by the record proof, and the test gives no reason"})
			}
		})
	})
}

// TestTheRecordProofReadsNoStateThatOtherSessionsChangeBetweenItsReads runs the record proof with a
// migration that changes nothing. Through the test seam, after the proof's first read, another session
// makes a database with a setting and a comment of its own, drops a database that has a setting and a
// comment, writes rows to the fixture's table and vacuums and analyzes it, as the replay's other tests
// and autovacuum do on the same server while a template is proved. The proof passes: it reads no other
// database, no setting or comment of another database and no statistic, and DROP DATABASE drops the
// database's settings and comments with it, so no count of rows that refer to an object that does not
// exist changes. It reads every shared dependency, of every database, and the other session records
// none: PostgreSQL records no shared dependency on the bootstrap superuser, which the test server's role
// is, as the release replay's is. The test checks that the other session did change the table's
// statistics, that the new database and its setting and comment stand, and that the dropped database is
// gone.
func TestTheRecordProofReadsNoStateThatOtherSessionsChangeBetweenItsReads(t *testing.T) {
	dsn := testdb.PlainDatabase(t, "rollback_check_busy")
	execAll(t, dsn, fenceFixture, "insert into probe select 'LEGION-' || g from generate_series(1, 100) g", "analyze probe")
	server := testdb.ServerDSN(t)
	gone, err := testdb.RandomName("rollback_check_gone")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { execAll(t, server, "drop database if exists "+gone+" with (force)") })
	execAll(t, server, "create database "+gone, "alter database "+gone+" set work_mem = '8MB'", "comment on database "+gone+" is 'probe'")
	const statistics = "select row(reltuples, relpages)::text from pg_class where oid = 'probe'::regclass"
	var before, after, other string
	reads := 0
	shipped := readSchema
	t.Cleanup(func() { readSchema = shipped })
	readSchema = func(ctx context.Context, tx *pg.MigrationTx) ([]schemaObject, error) {
		objects, err := shipped(ctx, tx)
		if reads++; reads == 1 {
			before = queryText(t, dsn, statistics)
			other = queryText(t, testdb.PlainDatabase(t, "rollback_check_other"), "select format('%I', current_database())")
			execAll(t, dsn, "alter database "+other+" set work_mem = '8MB'", "comment on database "+other+" is 'probe'",
				"insert into probe select 'LEGION-' || g from generate_series(101, 5000) g", "vacuum analyze probe")
			execAll(t, server, "drop database "+gone+" with (force)")
			after = queryText(t, dsn, statistics)
		}
		return objects, err
	}
	ctx := context.Background()
	pool, err := pg.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	proof := recordProof{Version: 20990101000000, Migration: filepath.Base(recordedProbe), FileSHA256: fileSum(makeMissingFence), Previous: unnamedRelease}
	var out strings.Builder
	err = proveRecord(ctx, &out, pool, proof, makeMissingFence)
	if reads != 2 || before == after {
		t.Fatalf("the proof read %d times and the table's statistics went from %s to %s, want 2 reads and changed statistics: the case's own premise", reads, before, after)
	}
	quoted := "'" + strings.ReplaceAll(other, "'", "''") + "'"
	if got := queryText(t, dsn, "select row((select count(*) from pg_db_role_setting s join pg_database d on d.oid = s.setdatabase where format('%I', d.datname) = "+quoted+
		"), (select count(*) from pg_shdescription c join pg_database d on c.classoid = 'pg_database'::regclass and d.oid = c.objoid where format('%I', d.datname) = "+quoted+
		"), (select count(*) from pg_database where datname = '"+gone+"'))::text"); got != "(1,1,0)" {
		t.Fatalf("the settings and comments of the other database %s, and the databases named %s, = %s, want (1,1,0): the case's own premise", other, gone, got)
	}
	want := "record 20990101000000: its migration changed nothing in the schema of previous release " + unnamedRelease + " ("
	if err != nil || !strings.HasPrefix(out.String(), want) {
		t.Errorf("proveRecord = %v with output %q, want nil and %q", err, out.String(), want)
	}
}

// TestAReplayThatCannotReadThePreviousTemplateDoesNotAcceptTheRecord runs the replay's applier where the
// record proof cannot read the previous release's template: the replay wrote no record proofs, the
// template database does not exist, or the schema read fails or holds no count, through a test seam
// in place of the catalog query. Each time the applier returns the error, prints no proof and applies
// no migration.
func TestAReplayThatCannotReadThePreviousTemplateDoesNotAcceptTheRecord(t *testing.T) {
	record := shippedTaskFenceRecord(t)
	proof := proofAgainstUnnamedRelease(record)
	server := testdb.ServerDSN(t)
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T) (dsn, dir string)
		want  string
	}{
		{"no record proofs", func(t *testing.T) (string, string) {
			dir := candidateMigrations(t, record.version, nil, proof)
			if err := os.Remove(filepath.Join(dir, replayRecordManifest)); err != nil {
				t.Fatal(err)
			}
			return testdb.PlainDatabase(t, "rollback_check_unread"), dir
		}, "read record proofs for rollback replay: "},
		{"a template database that does not exist", func(t *testing.T) (string, string) {
			name, err := testdb.RandomName("rollback_check_absent")
			if err != nil {
				t.Fatal(err)
			}
			dsn, err := testdb.DatabaseURL(server, name)
			if err != nil {
				t.Fatal(err)
			}
			return dsn, candidateMigrations(t, record.version, nil, proof)
		}, "open rollback test template: "},
		{"a schema read that fails", func(t *testing.T) (string, string) {
			shipped := readSchema
			t.Cleanup(func() { readSchema = shipped })
			readSchema = func(context.Context, *pg.MigrationTx) ([]schemaObject, error) {
				return nil, errors.New("probe: the catalog query failed")
			}
			return testdb.PlainDatabase(t, "rollback_check_unread"), candidateMigrations(t, record.version, nil, proof)
		}, "record 20270102020259 does not accept migration 20270102020259_task_fence_triggers.up.sql: the replay could not prove that it changes nothing in the schema of previous release " +
			unnamedRelease + ": read the schema before the migration: probe: the catalog query failed"},
		{"a schema read that holds no count", func(t *testing.T) (string, string) {
			shipped := readSchema
			t.Cleanup(func() { readSchema = shipped })
			readSchema = func(context.Context, *pg.MigrationTx) ([]schemaObject, error) {
				return []schemaObject{{"setting", "search_path", "public"}}, nil
			}
			return testdb.PlainDatabase(t, "rollback_check_uncounted"), candidateMigrations(t, record.version, nil, proof)
		}, "record 20270102020259 does not accept migration 20270102020259_task_fence_triggers.up.sql: the replay could not prove that it changes nothing in the schema of previous release " +
			unnamedRelease + ": the schema read before the migration holds no count"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dsn, dir := tc.setup(t)
			t.Setenv(replayDSN, dsn)
			t.Setenv("LEGION_ROLLBACK_EXPECTED", "1")
			var out strings.Builder
			err := applyReplayMigrations(context.Background(), &out, dir)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("applyReplayMigrations = %v, want %q", err, tc.want)
			}
			if out.Len() != 0 {
				t.Errorf("output = %q, want none: no proof and no migration", out.String())
			}
			if tc.name != "a template database that does not exist" {
				if got := queryText(t, dsn, "select (pg_catalog.to_regclass('schema_version') is null)::text"); got != "true" {
					t.Errorf("schema_version absent = %s, want true: the applier applied no migration", got)
				}
			}
		})
	}
}

// TestAGroupedRollbackRunsTheCandidatesWayBackOnlyOnADatabaseThatRecordsItsMigration writes
// testrollback.Grouped's text for two projects and runs that text on PostgreSQL. The candidate's way
// back sets a local setting, writes a row in a DO block whose dollar quote is the one the overlay's own
// text uses, and deletes its schema_version row. On a database that records the candidate's migration,
// the one transaction runs that way back for each project and then the previous release's chain. On a
// database that does not, as one that a test migrated with the previous release's migrations itself, it
// runs the previous release's chain alone and commits.
func TestAGroupedRollbackRunsTheCandidatesWayBackOnlyOnADatabaseThatRecordsItsMigration(t *testing.T) {
	t.Parallel()
	source := "-- " + groupedCandidate + ": a column of outbox the previous release does not know.\n--\n-- begin;\n" +
		"-- set local lock_timeout = '5s';\n" +
		"-- insert into ran (way_back) values ('<PROJECT> ' || current_setting('lock_timeout'));\n" +
		"-- do $rollback_replay$ begin insert into ran (way_back) values ('<PROJECT> in a DO block'); end $rollback_replay$;\n" +
		"-- delete from schema_version where version = 20270101045242;\n-- commit;\n" +
		"alter table outbox add column first_reading bigint;\n"
	grouped := groupedRollbackTexts(t, source, 1)[0]
	for _, tc := range []struct {
		name     string
		recorded []string
		wantRan  string
	}{
		{"a database that records the candidate's migration", []string{"20261224031636", "20261224031758", "20270101045242"},
			"ACME 5s, ACME in a DO block, LEGION 5s, LEGION in a DO block, " + groupedPreviousChain},
		{"a database the candidate never migrated", []string{"20261224031636", "20261224031758"}, groupedPreviousChain},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dsn := runGroupedRollback(t, tc.recorded, grouped, tc.wantRan)
			if got := queryText(t, dsn, "select count(*)::text from schema_version where version = 20270101045242"); got != "0" {
				t.Errorf("schema_version rows of the candidate's migration after the grouped rollback = %s, want 0", got)
			}
		})
	}
}

// TestEachGroupedRollbackOfATestHoldsTheCandidatesWayBackThatKeepsItsRow writes testrollback.Grouped's
// text twice in one test, for a candidate way back that keeps its schema_version row, and runs each text
// on a database of its own that records the candidate's migration. Grouped collects text and runs none
// of it, so each text must hold that way back: a later group of the test must not take it as run.
func TestEachGroupedRollbackOfATestHoldsTheCandidatesWayBackThatKeepsItsRow(t *testing.T) {
	t.Parallel()
	source := "-- " + groupedCandidate + ": a column of outbox the previous release does not know.\n--\n-- begin;\n" +
		"-- insert into ran (way_back) values ('<PROJECT> way back');\n-- commit;\n" +
		"alter table outbox add column first_reading bigint;\n"
	for i, grouped := range groupedRollbackTexts(t, source, 2) {
		t.Run(fmt.Sprintf("group %d of the test", i+1), func(t *testing.T) {
			t.Parallel()
			dsn := runGroupedRollback(t, []string{"20261224031636", "20261224031758", "20270101045242"}, grouped,
				"ACME way back, LEGION way back, "+groupedPreviousChain)
			if got := queryText(t, dsn, "select count(*)::text from schema_version where version = 20270101045242"); got != "1" {
				t.Errorf("schema_version rows of the candidate's migration after the grouped rollback = %s, want 1: its way back keeps the row", got)
			}
		})
	}
}

const (
	groupedCandidate     = "20270101045242_outbox_first_reading.up.sql"
	groupedPreviousChain = "previous 20261224031758, previous 20261224031636"
)

// groupedRollbackTexts builds internal/testrollback as this tree has it, with the replay's overlay,
// beside groupedChainFixture and the candidate migration groupedCandidate with source, and returns the
// texts of n calls of testrollback.Grouped in one test, for the projects ACME and LEGION.
func groupedRollbackTexts(t *testing.T, source string, n int) [][]byte {
	t.Helper()
	base, previous := t.TempDir(), t.TempDir()
	tree := filepath.Join(previous, daemon)
	files := replayOverlayFixture(t)
	files["go.mod"] = "module github.com/sjawhar/legion/daemon\n\ngo 1.24\n"
	files["internal/testrollback/grouped_test.go"] = groupedChainFixture
	files["internal/store/migrations/migrations.go"] = groupedMigrationsFixture
	files["internal/store/migrations/20261224031636_daemon_task_writes_removed.up.sql"] = "select 1;\n"
	files["internal/store/migrations/20261224031758_task_preparation_removed.up.sql"] = "select 1;\n"
	writeTree(t, tree, files)
	overlay, err := prepareReplayOverlay(base, previous)
	if err != nil {
		t.Fatal(err)
	}
	candidate := t.TempDir()
	if err := os.WriteFile(filepath.Join(candidate, groupedCandidate), []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeReplayWaysBack(candidate, filepath.Join(tree, "internal/store/migrations")); err != nil {
		t.Fatal(err)
	}
	var environment []string
	for _, variable := range os.Environ() {
		if !strings.HasPrefix(variable, "LEGION_ROLLBACK_MIGRATIONS=") && !strings.HasPrefix(variable, "FIXTURE_") {
			environment = append(environment, variable)
		}
	}
	dir := t.TempDir()
	paths := make([]string, n)
	for i := range paths {
		paths[i] = filepath.Join(dir, fmt.Sprintf("grouped-%d.sql", i+1))
	}
	test := exec.Command("go", "test", "-overlay", overlay, "-vet=off", "-count=1", "-run", "^TestGrouped$", "./internal/testrollback")
	test.Dir, test.Env = tree, append(environment, "GOWORK=off", "CGO_ENABLED=0", "LEGION_ROLLBACK_MIGRATIONS="+candidate,
		"FIXTURE_BELOW=20261224031635", "FIXTURE_PROJECTS=ACME,LEGION", "FIXTURE_GROUPED="+strings.Join(paths, ","))
	if output, err := testgo.Output(test); err != nil {
		t.Fatalf("the fixture that writes the grouped text: %v\n%s", err, output)
	}
	texts := make([][]byte, n)
	for i, path := range paths {
		if texts[i], err = os.ReadFile(path); err != nil {
			t.Fatal(err)
		}
	}
	return texts
}

// runGroupedRollback runs grouped in one transaction on a new database whose schema_version records
// recorded, requires it to commit with the ways back in ran, in order, equal to wantRan, and returns the
// database's DSN.
func runGroupedRollback(t *testing.T, recorded []string, grouped []byte, wantRan string) string {
	t.Helper()
	dsn := testdb.PlainDatabase(t, "rollback_check_grouped")
	execAll(t, dsn, "create table schema_version (version bigint primary key)", "create table ran (id serial primary key, way_back text not null)",
		"insert into schema_version values ("+strings.Join(recorded, "), (")+")")
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, string(grouped)); err != nil {
		t.Fatalf("the grouped rollback = %v, want it to commit:\n%s", err, grouped)
	}
	if got := queryText(t, dsn, "select coalesce(string_agg(way_back, ', ' order by id), '') from ran"); got != wantRan {
		t.Errorf("the grouped rollback ran %q, want %q:\n%s", got, wantRan, grouped)
	}
	return dsn
}

const groupedChainFixture = `package testrollback

import (
	"os"
	"strconv"
	"strings"
	"testing"
)

func TestGrouped(t *testing.T) {
	below, _ := strconv.Atoi(os.Getenv("FIXTURE_BELOW"))
	for _, path := range strings.Split(os.Getenv("FIXTURE_GROUPED"), ",") {
		text := Grouped(t, below, 0, strings.Split(os.Getenv("FIXTURE_PROJECTS"), ","))
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}
`

const groupedMigrationsFixture = `package migrations

type Migration struct {
	Version int
	Name    string
	SQL     string
}

type MigrationWayBack struct {
	Migration
	Block string
}

func WaysBackAbove(version int) ([]MigrationWayBack, error) {
	var chain []MigrationWayBack
	for _, wayBack := range []MigrationWayBack{
		{Migration{Version: 20261224031758, Name: "20261224031758_task_preparation_removed.up.sql"}, "begin;\ninsert into ran (way_back) values ('previous 20261224031758');\ncommit;"},
		{Migration{Version: 20261224031636, Name: "20261224031636_daemon_task_writes_removed.up.sql"}, "begin;\ninsert into ran (way_back) values ('previous 20261224031636');\ncommit;"},
	} {
		if wayBack.Version > version {
			chain = append(chain, wayBack)
		}
	}
	return chain, nil
}
`
