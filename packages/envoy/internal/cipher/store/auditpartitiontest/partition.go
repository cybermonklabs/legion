// Package auditpartitiontest holds the complete partition catalog and data oracles shared by store and real-process tests.
package auditpartitiontest

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// conversionFile is the future conversion of audit to monthly partitions; its header says what it
// does and how it is applied. No migration applies it.
const conversionFile = "testdata/audit_partition_by_month.sql"

// conversionTimeZone is the TimeZone of every session that applies the conversion: fourteen hours
// ahead of UTC, so a month bound computed in the session's zone would not be a UTC month start.
const conversionTimeZone = "Pacific/Kiritimati"

// The lines of the conversion its mutants change. conversionMutant finds each exactly once, so a
// mutant can never be the unchanged file.
const (
	parentCreateLine    = "  execute format('create table %1$I.audit (like %1$I.audit_history including all) partition by range (at)', schema_name);\n"
	sequenceOwnerLine   = "  execute format('alter sequence %s owned by %I.audit.id', id_sequence, schema_name);\n"
	defaultProtectLine  = "  perform protect_audit_relation(format('%I.audit_default', schema_name)::regclass);\n"
	privilegeRevokeLine = "    execute format('revoke all on %s from %s cascade', target, grantee_name);\n"
)

// The two seeded fixture controls of c-keep-rows (plan S6, assertion-fail seeds). Each completes
// the conversion and leaves out what one catalog assertion checks. The store test's controls and
// the runtime driver's seeds apply the same text through SeededSQL, so neither keeps a copy.
const (
	SeedMissingParentKey      = "partition-missing-parent-key"
	SeedMissingSecondaryIndex = "partition-missing-secondary-index"
)

// seededAfterParentCreate is the statement each seed inserts right after the parent's create.
var seededAfterParentCreate = map[string]string{
	SeedMissingParentKey:      "  execute (select format('alter table %s drop constraint %I', conrelid::regclass, conname) from pg_constraint where conrelid = format('%I.audit', schema_name)::regclass and contype = 'p');\n",
	SeedMissingSecondaryIndex: "  execute (select format('drop index %s', indexrelid::regclass) from pg_index where indrelid = format('%I.audit', schema_name)::regclass and indnatts = 1 and pg_get_indexdef(indexrelid, 1, true) = 'request_id');\n",
}

// SeededSQL is sql with seed's statement inserted after the parent's create, which must appear
// exactly once (conversionMutant): a changed fixture refuses the seed rather than run unmutated.
func SeededSQL(t *testing.T, sql, seed string) string {
	t.Helper()
	statement, ok := seededAfterParentCreate[seed]
	if !ok {
		t.Fatalf("no partition fixture seed is named %q", seed)
	}
	return conversionMutant(t, sql, parentCreateLine, parentCreateLine+statement)
}

// The meanings (indexMeaning) of the secondary indexes the plan names: the grant-log reader's
// request lookup (0001's audit_request), the standalone id lookup the conversion builds, and the
// live expansion's non-unique (at, id) index, which the composite primary key makes a duplicate.
const (
	requestIndex  = "INDEX USING btree (request_id)"
	idLookupIndex = "INDEX USING btree (id)"
	duplicateAtID = "INDEX USING btree (at, id)"
)

// expandedURL is a database of the test's own (storetest.URL), a copy of a template built with
// every embedded migration applied, the expansion's concurrent indexes included
// (store.Store.MigrateAll), so the conversion meets the audit table the expansion leaves: its
// facts and xid columns, its xid, clock and generation defaults, the non-unique (at, id) index and
// the keyset and partial export indexes.
func expandedURL(t *testing.T) string {
	t.Helper()
	return storetest.URL(t)
}

// shapeTheExpansionLacks adds to the expanded audit table a CHECK constraint and a table
// privilege, which no migration gives it, so the conversion is shown to carry what it does not
// name.
var shapeTheExpansionLacks = []string{
	`alter table audit add constraint audit_kind_named check (kind <> '')`,
	`grant select, insert on audit to public`,
}

// auditQuerier is what the reads below take: a pool or a transaction.
type auditQuerier interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// conversionSQL is the conversion file's text.
func conversionSQL(t *testing.T) string {
	t.Helper()
	text, err := os.ReadFile(conversionFile)
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}

// scenarioRole creates a NOLOGIN role of the test's own, prefix and random hex, on the
// DatabaseURLEnv server, and drops it when t ends. A role is the server's, so a test calls this
// before storetest.URL: cleanups run last first, so the test's database, whose tables, privileges
// and default privileges name the role, is dropped before the role is. A server login
// without CREATEROLE skips only outside CI, as the isolated serving-rights fixture does.
func scenarioRole(t *testing.T, prefix string) string {
	t.Helper()
	server := os.Getenv(storetest.DatabaseURLEnv)
	if server == "" {
		t.Skip(storetest.DatabaseURLEnv + " must be set to run Postgres-backed broker tests")
	}
	name, err := testdb.NewDatabaseName(prefix)
	if err != nil {
		t.Fatal(err)
	}
	role := pgx.Identifier{name}.Sanitize()
	run := func(statement string) {
		t.Helper()
		ctx := context.Background()
		conn, err := pgx.Connect(ctx, testdb.WithConnectDeadline(t, server))
		if err != nil {
			t.Fatalf("connect to the test server: %v", err)
		}
		defer conn.Close(ctx)
		if _, err := conn.Exec(ctx, statement); err != nil {
			var pgErr *pgconn.PgError
			if strings.HasPrefix(statement, "create role ") && errors.As(err, &pgErr) && pgErr.Code == "42501" {
				testdb.SkipOutsideCI(t, "this server's login cannot make an isolated partition role (%s): %v", statement, err)
			}
			t.Fatalf("%s: %v", statement, err)
		}
	}
	run("create role " + role + " nologin")
	t.Cleanup(func() { run("drop role if exists " + role) })
	return name
}

// conversionMutant is sql with its one occurrence of line replaced by with, failing t where line
// is not there exactly once.
func conversionMutant(t *testing.T, sql, line, with string) string {
	t.Helper()
	if n := strings.Count(sql, line); n != 1 {
		t.Fatalf("the conversion holds the line %q %d times, want once: the mutant would not be the one its control names", line, n)
	}
	return strings.Replace(sql, line, with, 1)
}

// timeZoneGuard runs in the conversion's session before the file and fails it unless the session
// runs in conversionTimeZone, so a conversion that reads UTC month starts did not do so only
// because its session was in UTC already. It is the premise's check, not the conversion's.
const timeZoneGuard = `do $$ begin if current_setting('TimeZone') <> '` + conversionTimeZone + `' then
	raise exception 'the conversion''s session runs in %, not ` + conversionTimeZone + `', current_setting('TimeZone'); end if; end $$`

// applyConversion runs sql in psql under ON_ERROR_STOP, as the harness applies the file, on
// databaseURL's database in a session of conversionTimeZone (timeZoneGuard), each of vars a psql
// variable (name=value), and answers psql's exit status and what it printed. The status is the
// verdict; the output only goes into failure messages. Without psql the test is skipped, except on
// GitHub Actions, where it fails, so CI cannot pass without running the conversion.
func applyConversion(t *testing.T, databaseURL, sql string, vars ...string) (int, string) {
	t.Helper()
	psql, err := exec.LookPath("psql")
	if err != nil {
		testdb.SkipOutsideCI(t, "psql is not on PATH (%v): the conversion is applied only as the harness applies it", err)
	}
	args := []string{"-X", "-q", "-v", "ON_ERROR_STOP=1"}
	for _, v := range vars {
		args = append(args, "-v", v)
	}
	cmd := exec.CommandContext(t.Context(), psql, append(args, "-c", timeZoneGuard, "-f", "-")...)
	cmd.Env = psqlEnvironment(t, databaseURL)
	cmd.Stdin = strings.NewReader(sql)
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return 0, string(out)
	case errors.As(err, &exit):
		return exit.ExitCode(), string(out)
	}
	t.Fatalf("run psql: %v\n%s", err, out)
	return 0, ""
}

// mustConvert applies sql and fails t unless psql exits 0.
func mustConvert(t *testing.T, databaseURL, sql string, vars ...string) {
	t.Helper()
	if code, out := applyConversion(t, databaseURL, sql, vars...); code != 0 {
		t.Fatalf("the conversion exited %d, want 0:\n%s", code, out)
	}
}

// ConvertedURL is a database of the test's own on the month-partitioned form: expandedURL's
// database after the conversion file, applied with mustConvert. A store test that runs the
// broker's code on that form takes it from here, so it applies the conversion as the conversion's
// own tests do.
func ConvertedURL(t *testing.T) string {
	t.Helper()
	databaseURL := expandedURL(t)
	mustConvert(t, databaseURL, conversionSQL(t))
	return databaseURL
}

// psqlEnvironment is the environment psql reaches databaseURL's database with: libpq's variables,
// read from the URL as pgx reads it, so the password reaches psql through its environment and on
// no command line, and the URL's search_path, which libpq takes in no URL, as an option beside
// conversionTimeZone. The test's own PG variables are left out.
func psqlEnvironment(t *testing.T, databaseURL string) []string {
	t.Helper()
	config, err := pgx.ParseConfig(databaseURL)
	if err != nil {
		t.Fatal("the test database's URL does not parse")
	}
	parsed, err := url.Parse(databaseURL)
	if err != nil {
		t.Fatal("the test database's URL does not parse")
	}
	query := parsed.Query()
	var env []string
	for _, pair := range os.Environ() {
		if !strings.HasPrefix(pair, "PG") {
			env = append(env, pair)
		}
	}
	options := "-c TimeZone=" + conversionTimeZone
	if path := config.RuntimeParams["search_path"]; path != "" {
		options += " -c search_path=" + strings.ReplaceAll(path, " ", `\ `)
	}
	sslmode := query.Get("sslmode")
	if sslmode == "" {
		sslmode = "prefer"
	}
	env = append(env, "PGHOST="+config.Host, "PGPORT="+strconv.Itoa(int(config.Port)), "PGUSER="+config.User,
		"PGDATABASE="+config.Database, "PGSSLMODE="+sslmode, "PGOPTIONS="+options, "PGAPPNAME=audit-partition-conversion")
	if config.Password != "" {
		env = append(env, "PGPASSWORD="+config.Password)
	}
	if config.ConnectTimeout > 0 {
		env = append(env, "PGCONNECT_TIMEOUT="+strconv.Itoa(max(1, int(config.ConnectTimeout/time.Second))))
	}
	for key, name := range map[string]string{"sslrootcert": "PGSSLROOTCERT", "sslcert": "PGSSLCERT", "sslkey": "PGSSLKEY"} {
		if value := query.Get(key); value != "" {
			env = append(env, name+"="+value)
		}
	}
	return env
}

// openAuditStore is store.Open on databaseURL with each of params added to its query, closed
// when t ends.
func openAuditStore(t *testing.T, databaseURL string, params ...string) *store.Store {
	t.Helper()
	parsed, err := url.Parse(databaseURL)
	if err != nil {
		t.Fatal("the test database's URL does not parse")
	}
	for _, param := range params {
		parsed.RawQuery += "&" + param
	}
	st, err := store.Open(context.Background(), parsed.String())
	if err != nil {
		t.Fatalf("open a store: %v", err)
	}
	t.Cleanup(st.Close)
	return st
}

// execAll runs each statement on q, failing t on the first error.
func execAll(t *testing.T, ctx context.Context, q auditQuerier, statements ...string) {
	t.Helper()
	for _, statement := range statements {
		if _, err := q.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}

// insertAuditAt writes one audit row stamped at, directly: a fixture's row of a past, current or
// future month, which AppendAudit, whose rows take the clock's time, cannot write. The timestamp
// is set as the row is inserted, as every audit row's is, and no row is changed afterward.
// An explicitID seeds a repeated numeric ID only on the isolated partitioned form.
func insertAuditAt(t *testing.T, ctx context.Context, q auditQuerier, at time.Time, actor string, explicitID ...int64) int64 {
	t.Helper()
	// audit.Facts: a row naming neither enrollment nor request freezes the empty object.
	return insertAuditAtWithFacts(t, ctx, q, at, actor, "{}", explicitID...)
}

// insertLegacyAuditAt keeps SQL NULL facts for fixtures that exercise the backfill producer.
func insertLegacyAuditAt(t *testing.T, ctx context.Context, q auditQuerier, at time.Time, actor string) int64 {
	t.Helper()
	return insertAuditAtWithFacts(t, ctx, q, at, actor, nil)
}

func insertAuditAtWithFacts(t *testing.T, ctx context.Context, q auditQuerier, at time.Time, actor string, facts any, explicitID ...int64) int64 {
	t.Helper()
	idValue := "default"
	if len(explicitID) > 0 {
		idValue = strconv.FormatInt(explicitID[0], 10)
	}
	var id int64
	if err := q.QueryRow(ctx, `insert into audit (id, at, kind, actor, detail, facts) values (`+idValue+`, $1, $2, $3, '{"host":"devbox"}', $4::jsonb) returning id`,
		at, string(audit.KindCredentialTokenLogin), actor, facts).Scan(&id); err != nil {
		t.Fatalf("insert an audit row at %s: %v", at, err)
	}
	return id
}

// writtenRow is an audit row as the test reads it back: its id, its time and the relation that
// holds it.
type writtenRow struct {
	id       int64
	at       time.Time
	relation uint32
}

// appendTokenLogin writes one launcher_credential.token_login row through AppendAudit, the
// broker's writer, in a transaction of st's pool, and reads the row back in that transaction.
func appendTokenLogin(t *testing.T, ctx context.Context, st *store.Store) writtenRow {
	t.Helper()
	credential := uuid.NewString()
	tx, err := st.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	now := time.Now()
	if err := store.AppendAudit(ctx, tx, nil, audit.TokenLogin{
		Actor: "launcher:" + credential, CredentialID: credential, Service: "example-service",
		Subject: "system:serviceaccount:demo:runner", KeyThumbprint: "tp-" + credential,
		Expires: now.Add(time.Hour), TokenExpires: now.Add(10 * time.Minute),
	}); err != nil {
		t.Fatalf("AppendAudit: %v", err)
	}
	var row writtenRow
	if err := tx.QueryRow(ctx, `select id, at, tableoid from audit where actor = $1`, "launcher:"+credential).
		Scan(&row.id, &row.at, &row.relation); err != nil {
		t.Fatalf("read the appended row: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return row
}

// grantLogIDs is the ids ReadGrantLog answers for the period [since, until), after the id after,
// a page of limit at most.
func grantLogIDs(t *testing.T, ctx context.Context, st *store.Store, since, until time.Time, after int64, limit int) []int64 {
	t.Helper()
	events, err := store.ReadGrantLog(ctx, st, store.GrantLogQuery{Since: since, Until: until, After: after, Limit: limit})
	if err != nil {
		t.Fatalf("ReadGrantLog [%s, %s): %v", since, until, err)
	}
	ids := make([]int64, 0, len(events))
	for _, ev := range events {
		ids = append(ids, ev.ID)
	}
	return ids
}

// requireGrantLogReads fails t unless the grant log of the hour that starts at row's time holds
// row, read through st.
func requireGrantLogReads(t *testing.T, ctx context.Context, st *store.Store, row writtenRow, where string) {
	t.Helper()
	if ids := grantLogIDs(t, ctx, st, row.at, row.at.Add(time.Hour), 0, 100); !slices.Contains(ids, row.id) {
		t.Errorf("the grant log of the hour from %s answers ids %v, want row %d, %s", row.at, ids, row.id, where)
	}
}

// auditTupleKey distinguishes retained rows even when numeric IDs repeat. at is normalized to
// UTC when read, so time.Time's comparable representation agrees for equal database instants.
type auditTupleKey struct {
	generation string
	at         time.Time
	id         int64
}

// auditTuple is one stored audit row as the catalogs identify it: the relation that holds it, its
// physical position, the transaction that wrote it, and the row itself.
type auditTuple struct {
	relation        uint32
	ctid, xmin, row string
}

// tupleChange describes how key's stored tuple got differs from was, the tuple it held: its
// relation, its physical position and the transaction that wrote it, which name no caller text,
// and only whether the row's content changed. The content itself, the row's whole JSON with its
// caller text and facts, never enters a diagnostic, since the runtime driver keeps these lines as
// evidence. The comparison stays the whole tuple's (got != was); only what is printed differs.
func tupleChange(key auditTupleKey, got, was auditTuple) string {
	if got == (auditTuple{}) {
		return fmt.Sprintf("row %s/%s/%d is gone: it was in relation %d at %s, written by %s",
			key.generation, key.at.Format(time.RFC3339Nano), key.id, was.relation, was.ctid, was.xmin)
	}
	return fmt.Sprintf("row %s/%s/%d changed: relation %d, was %d; ctid %s, was %s; xmin %s, was %s; content changed %t",
		key.generation, key.at.Format(time.RFC3339Nano), key.id, got.relation, was.relation, got.ctid, was.ctid, got.xmin, was.xmin, got.row != was.row)
}

// readAuditTuples is every audit row by its full generation, timestamp and numeric ID.
func readAuditTuples(t *testing.T, ctx context.Context, q auditQuerier) map[auditTupleKey]auditTuple {
	t.Helper()
	rows, err := q.Query(ctx, `select a.source_generation::text, a.at, a.id, a.tableoid, a.ctid::text, a.xmin::text, to_jsonb(a)::text from audit a`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	byKey := map[auditTupleKey]auditTuple{}
	for rows.Next() {
		var key auditTupleKey
		var tuple auditTuple
		if err := rows.Scan(&key.generation, &key.at, &key.id, &tuple.relation, &tuple.ctid, &tuple.xmin, &tuple.row); err != nil {
			t.Fatal(err)
		}
		key.at = key.at.UTC()
		byKey[key] = tuple
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return byKey
}

// auditShape is what the conversion must keep of a relation of audit, read from the catalogs:
// each column with its type, NOT NULL and default, each CHECK constraint, and each secondary index
// by its meaning (indexMeaning). Its owner and privileges are relationAccess.
type auditShape struct {
	columns, checks, secondaries []string
}

// readAuditShape is relation's auditShape, each list sorted but the columns, which are in their
// order.
func readAuditShape(t *testing.T, ctx context.Context, q auditQuerier, relation uint32) auditShape {
	t.Helper()
	var shape auditShape
	for _, read := range []struct {
		into *[]string
		sql  string
	}{
		{&shape.columns, `select a.attname || ' ' || format_type(a.atttypid, a.atttypmod)
				|| case when a.attnotnull then ' not null' else '' end
				|| coalesce(' default ' || pg_get_expr(d.adbin, d.adrelid), '')
			from pg_attribute a left join pg_attrdef d on d.adrelid = a.attrelid and d.adnum = a.attnum
			where a.attrelid = $1 and a.attnum > 0 and not a.attisdropped order by a.attnum`},
		{&shape.checks, `select conname || ' ' || pg_get_constraintdef(oid) from pg_constraint
			where conrelid = $1 and contype = 'c' order by 1`},
		{&shape.secondaries, `select pg_get_indexdef(indexrelid) from pg_index where indrelid = $1 and not indisprimary`},
	} {
		rows, err := q.Query(ctx, read.sql, relation)
		if err != nil {
			t.Fatal(err)
		}
		if *read.into, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
			t.Fatal(err)
		}
	}
	for i, def := range shape.secondaries {
		shape.secondaries[i] = indexMeaning(def)
	}
	slices.Sort(shape.secondaries)
	return shape
}

// tablePrivileges is every privilege a table's ACL can hold.
var tablePrivileges = []string{"SELECT", "INSERT", "UPDATE", "DELETE", "TRUNCATE", "REFERENCES", "TRIGGER", "MAINTAIN"}

// relationAccess is who owns relation and who may do what with it, as sorted lines to compare:
// "owner <role>"; one "grant <privilege> to <grantee> by <grantor>[ with grant option]" for each
// entry of its ACL, the owner's implicit default where it has none; and one "<role> may
// <privilege>" for each privilege each of roles holds on it, directly, through PUBLIC or through a
// membership (has_table_privilege).
func relationAccess(t *testing.T, ctx context.Context, q auditQuerier, relation uint32, roles []string) []string {
	t.Helper()
	rows, err := q.Query(ctx, `select 'owner ' || c.relowner::regrole::text from pg_class c where c.oid = $1
		union all
		select format('grant %s to %s by %s%s', a.privilege_type,
				case when a.grantee = 0 then 'public' else a.grantee::regrole::text end, a.grantor::regrole::text,
				case when a.is_grantable then ' with grant option' else '' end)
		from pg_class c cross join lateral aclexplode(coalesce(c.relacl, acldefault('r', c.relowner))) a where c.oid = $1
		union all
		select r.role || ' may ' || p.privilege from unnest($2::text[]) r(role) cross join unnest($3::text[]) p(privilege)
		where has_table_privilege(r.role, $1::oid, p.privilege)`, relation, roles, tablePrivileges)
	if err != nil {
		t.Fatal(err)
	}
	access, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(access)
	return access
}

// privilegeProblems is assertion partition-privileges: the parent and every partition pg_inherits
// lists have want, the source table's owner and privileges as relationAccess reads them for roles,
// whatever default privileges the role that created them held, and whoever created them.
func privilegeProblems(t *testing.T, ctx context.Context, q auditQuerier, want, roles []string) []string {
	t.Helper()
	rows, err := q.Query(ctx, `select 'audit'::regclass::oid, 'the parent'::text
		union all (select c.oid, 'partition ' || c.relname from pg_inherits i join pg_class c on c.oid = i.inhrelid
			where i.inhparent = 'audit'::regclass order by c.relname)`)
	if err != nil {
		t.Fatal(err)
	}
	type relation struct {
		oid  uint32
		name string
	}
	relations, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (relation, error) {
		var r relation
		err := row.Scan(&r.oid, &r.name)
		return r, err
	})
	if err != nil {
		t.Fatal(err)
	}
	var problems []string
	for _, r := range relations {
		if got := relationAccess(t, ctx, q, r.oid, roles); !slices.Equal(got, want) {
			var extra, missing []string
			for _, line := range got {
				if !slices.Contains(want, line) {
					extra = append(extra, line)
				}
			}
			for _, line := range want {
				if !slices.Contains(got, line) {
					missing = append(missing, line)
				}
			}
			problems = append(problems, fmt.Sprintf("%s has %q beyond the source's owner and privileges, and lacks %q", r.name, extra, missing))
		}
	}
	return problems
}

// indexDefinition is pg_get_indexdef's statement, its index and table named.
var indexDefinition = regexp.MustCompile(`^CREATE (UNIQUE )?INDEX \S+ ON (?:ONLY )?\S+ (USING .+)$`)

// indexMeaning is an index's definition without its name or its table's: whether it is unique, its
// method, columns, operator classes and orders, included columns and predicate. Two indexes of one
// meaning do the same work whatever they are called, and a partition's index of the parent's
// meaning is the one that serves it.
func indexMeaning(def string) string {
	m := indexDefinition.FindStringSubmatch(def)
	if m == nil {
		return def
	}
	return m[1] + "INDEX " + m[2]
}

// idSequence is the sequence audit's id default takes its values from, and its state.
type idSequence struct {
	oid         uint32
	name        string
	defaultText string
	lastValue   int64
	isCalled    bool
	// owner and ownerColumn are the column whose OWNED BY the sequence is; owner is 0 for none.
	owner                  uint32
	ownerName, ownerColumn string
}

// readIDSequence is audit's id sequence as the catalogs and the sequence itself say: the sequence
// the id default depends on, the default's text, last_value and is_called, and the column whose
// OWNED BY it is (none when owner is 0).
func readIDSequence(t *testing.T, ctx context.Context, q auditQuerier) idSequence {
	t.Helper()
	var s idSequence
	if err := q.QueryRow(ctx, `select d.refobjid, d.refobjid::regclass::text, pg_get_expr(ad.adbin, ad.adrelid)
		from pg_attrdef ad
		join pg_attribute a on a.attrelid = ad.adrelid and a.attnum = ad.adnum and a.attname = 'id'
		join pg_depend d on d.classid = 'pg_attrdef'::regclass and d.objid = ad.oid and d.refclassid = 'pg_class'::regclass
		join pg_class sq on sq.oid = d.refobjid and sq.relkind = 'S'
		where ad.adrelid = 'audit'::regclass`).Scan(&s.oid, &s.name, &s.defaultText); err != nil {
		t.Fatalf("read the sequence audit.id's default takes: %v", err)
	}
	if err := q.QueryRow(ctx, `select last_value, is_called from `+s.name).Scan(&s.lastValue, &s.isCalled); err != nil {
		t.Fatal(err)
	}
	err := q.QueryRow(ctx, `select d.refobjid, d.refobjid::regclass::text, a.attname::text
		from pg_depend d join pg_attribute a on a.attrelid = d.refobjid and a.attnum = d.refobjsubid
		where d.classid = 'pg_class'::regclass and d.objid = $1 and d.refclassid = 'pg_class'::regclass and d.deptype = 'a'`,
		s.oid).Scan(&s.owner, &s.ownerName, &s.ownerColumn)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal(err)
	}
	return s
}

// auditBefore is what the test reads of audit before a conversion, to hold the converted table to.
type auditBefore struct {
	relation, relfilenode uint32
	tuples                map[auditTupleKey]auditTuple
	shape                 auditShape
	// access is the table's owner and ACL (relationAccess for no role), which the parent and
	// every partition must have.
	access []string
	// secondaries is the secondary indexes the parent and every partition must have: the
	// table's own, less the duplicate (at, id) one, with the standalone id lookup.
	secondaries []string
	sequence    idSequence
	maxID       int64
	maxAt       time.Time
}

// captureAudit reads auditBefore of the unpartitioned audit table.
func captureAudit(t *testing.T, ctx context.Context, q auditQuerier) auditBefore {
	t.Helper()
	var b auditBefore
	if err := q.QueryRow(ctx, `select c.oid, c.relfilenode, (select max(id) from audit), (select max(at) from audit)
		from pg_class c where c.oid = 'audit'::regclass and c.relkind = 'r'`).Scan(&b.relation, &b.relfilenode, &b.maxID, &b.maxAt); err != nil {
		t.Fatalf("read the unpartitioned audit table: %v", err)
	}
	b.tuples = readAuditTuples(t, ctx, q)
	b.shape = readAuditShape(t, ctx, q, b.relation)
	b.access = relationAccess(t, ctx, q, b.relation, nil)
	b.sequence = readIDSequence(t, ctx, q)
	if b.sequence.owner != b.relation || b.sequence.ownerColumn != "id" {
		t.Fatalf("before the conversion audit's id sequence is owned by %s.%s, want audit.id", b.sequence.ownerName, b.sequence.ownerColumn)
	}
	for _, meaning := range b.shape.secondaries {
		if meaning != duplicateAtID {
			b.secondaries = append(b.secondaries, meaning)
		}
	}
	if !slices.Contains(b.secondaries, idLookupIndex) {
		b.secondaries = append(b.secondaries, idLookupIndex)
	}
	slices.Sort(b.secondaries)
	if !slices.Contains(b.secondaries, requestIndex) {
		t.Fatalf("the secondary indexes read before the conversion are %q, which lack %s: the index checks would hold the table to nothing", b.secondaries, requestIndex)
	}
	return b
}

// auditPartition is one partition of the partitioned audit table, as pg_inherits lists it.
type auditPartition struct {
	oid       uint32
	name      string
	isDefault bool
	// from is nil for the partition that starts at MINVALUE; from and to are nil for the default.
	from, to *time.Time
}

func (p auditPartition) holds(at time.Time) bool {
	return !p.isDefault && (p.from == nil || !at.Before(*p.from)) && at.Before(*p.to)
}

// readAuditPartitions is every partition of audit, from pg_inherits: history (from MINVALUE)
// first, then the months in order, the default last.
func readAuditPartitions(t *testing.T, ctx context.Context, q auditQuerier) []auditPartition {
	t.Helper()
	rows, err := q.Query(ctx, `select c.oid, c.relname::text, pg_get_expr(c.relpartbound, c.oid) = 'DEFAULT',
			(regexp_match(pg_get_expr(c.relpartbound, c.oid), 'FROM \(''([^'']+)''\)'))[1]::timestamptz,
			(regexp_match(pg_get_expr(c.relpartbound, c.oid), 'TO \(''([^'']+)''\)'))[1]::timestamptz
		from pg_inherits i join pg_class c on c.oid = i.inhrelid where i.inhparent = 'audit'::regclass`)
	if err != nil {
		t.Fatal(err)
	}
	parts, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (auditPartition, error) {
		var p auditPartition
		err := row.Scan(&p.oid, &p.name, &p.isDefault, &p.from, &p.to)
		return p, err
	})
	if err != nil {
		t.Fatal(err)
	}
	// rank orders history (from MINVALUE) first, the months by their start, the default last.
	rank := func(p auditPartition) int {
		switch {
		case p.isDefault:
			return 2
		case p.from == nil:
			return 0
		}
		return 1
	}
	slices.SortFunc(parts, func(a, b auditPartition) int {
		if c := cmp.Compare(rank(a), rank(b)); c != 0 || rank(a) != 1 {
			return c
		}
		return a.from.Compare(*b.from)
	})
	return parts
}

// partitionHolding is the partition of parts whose range holds at, or the default.
func partitionHolding(parts []auditPartition, at time.Time) auditPartition {
	for _, p := range parts {
		if p.holds(at) {
			return p
		}
	}
	return parts[len(parts)-1]
}

// requireRowIn fails t unless row is held by the partition whose range holds its time.
func requireRowIn(t *testing.T, parts []auditPartition, row writtenRow) {
	t.Helper()
	if want := partitionHolding(parts, row.at); row.relation != want.oid {
		t.Errorf("row %d at %s is held by relation %d, want %s (%d)", row.id, row.at, row.relation, want.name, want.oid)
	}
}

// monthStart is the UTC month start of the month that holds at.
func monthStart(at time.Time) time.Time {
	u := at.UTC()
	return time.Date(u.Year(), u.Month(), 1, 0, 0, 0, 0, time.UTC)
}

func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// requireCoverage holds parts to the conversion's coverage: history, which is the original relation
// itself, from MINVALUE to a bound among bounds; whole UTC months, each beginning where the one
// before it ends, up to an end among ends; and one default partition. It answers the bound and
// the end.
func requireCoverage(t *testing.T, parts []auditPartition, history uint32, bounds, ends []time.Time) (bound, end time.Time) {
	t.Helper()
	if len(parts) < 2 || parts[0].from != nil || parts[0].isDefault || !parts[len(parts)-1].isDefault {
		t.Fatalf("the partitions are %+v, want history from MINVALUE first and a default partition last", parts)
	}
	if parts[0].oid != history {
		t.Errorf("the partition from MINVALUE is %s (%d), want the original audit table (%d)", parts[0].name, parts[0].oid, history)
	}
	bound = *parts[0].to
	if !slices.ContainsFunc(bounds, bound.Equal) {
		t.Errorf("history ends at %s, want one of %v", bound.UTC(), bounds)
	}
	end = bound
	for _, p := range parts[1 : len(parts)-1] {
		if p.from == nil || p.isDefault {
			t.Fatalf("partition %s is a second MINVALUE or default partition", p.name)
		}
		if !p.from.Equal(end) {
			t.Errorf("partition %s starts at %s, want %s, where the one before it ends", p.name, p.from.UTC(), end.UTC())
		}
		if !p.from.Equal(monthStart(*p.from)) || !p.to.Equal(monthStart(*p.from).AddDate(0, 1, 0)) {
			t.Errorf("partition %s holds [%s, %s), want one whole UTC month", p.name, p.from.UTC(), p.to.UTC())
		}
		end = *p.to
	}
	if !bound.Equal(monthStart(bound)) {
		t.Errorf("history's bound %s is no UTC month start", bound.UTC())
	}
	if !slices.ContainsFunc(ends, end.Equal) {
		t.Errorf("the month partitions end at %s, want one of %v", end.UTC(), ends)
	}
	return bound, end
}

// requireKept holds the converted table to before: the original relation, unrewritten, holds every
// row it held, each at its own position, written by its own transaction and unchanged; the parent
// and history keep its columns, defaults and CHECK constraints; and the parent and every
// partition have its owner and table privileges (partition-privileges).
func requireKept(t *testing.T, ctx context.Context, q auditQuerier, before auditBefore) {
	t.Helper()
	for _, problem := range keptProblems(t, ctx, q, before) {
		t.Error(problem)
	}
}

func keptProblems(t *testing.T, ctx context.Context, q auditQuerier, before auditBefore) []string {
	t.Helper()
	var problems []string
	var relfilenode uint32
	if err := q.QueryRow(ctx, `select relfilenode from pg_class where oid = $1`, before.relation).Scan(&relfilenode); err != nil {
		t.Fatal(err)
	}
	if relfilenode != before.relfilenode {
		problems = append(problems, fmt.Sprintf("the original audit table's relfilenode is %d, was %d: it was rewritten", relfilenode, before.relfilenode))
	}
	after := readAuditTuples(t, ctx, q)
	for key, tuple := range before.tuples {
		if got := after[key]; got != tuple {
			problems = append(problems, tupleChange(key, got, tuple))
		}
	}
	var parent uint32
	if err := q.QueryRow(ctx, `select 'audit'::regclass::oid`).Scan(&parent); err != nil {
		t.Fatal(err)
	}
	for name, relation := range map[string]uint32{"the parent": parent, "history": before.relation} {
		shape := readAuditShape(t, ctx, q, relation)
		if !slices.Equal(shape.columns, before.shape.columns) {
			problems = append(problems, fmt.Sprintf("%s's columns are %q, want %q", name, shape.columns, before.shape.columns))
		}
		if !slices.Equal(shape.checks, before.shape.checks) {
			problems = append(problems, fmt.Sprintf("%s's CHECK constraints are %q, want %q", name, shape.checks, before.shape.checks))
		}
	}
	if access := privilegeProblems(t, ctx, q, before.access, nil); len(access) > 0 {
		problems = append(problems, "partition-privileges: "+strings.Join(access, "; "))
	}
	return problems
}

// parentKeyProblems is assertion partition-parent-key: the parent's primary key, read through
// pg_constraint and pg_attribute, is exactly (at, id) in that order, backed by a valid unique
// index, and every partition has a valid unique (at, id) index attached to it.
func parentKeyProblems(t *testing.T, ctx context.Context, q auditQuerier) []string {
	t.Helper()
	var index uint32
	var columns []string
	var valid bool
	err := q.QueryRow(ctx, `select con.conindid, i.indisvalid and i.indisready and i.indisunique and i.indisprimary,
			array(select a.attname::text from unnest(con.conkey) with ordinality k(attnum, n)
				join pg_attribute a on a.attrelid = con.conrelid and a.attnum = k.attnum order by k.n)
		from pg_constraint con join pg_index i on i.indexrelid = con.conindid
		where con.conrelid = 'audit'::regclass and con.contype = 'p'`).Scan(&index, &valid, &columns)
	if errors.Is(err, pgx.ErrNoRows) {
		return []string{"the partitioned audit table has no primary key constraint, want PRIMARY KEY (at, id)"}
	}
	if err != nil {
		t.Fatal(err)
	}
	var problems []string
	if !slices.Equal(columns, []string{"at", "id"}) {
		problems = append(problems, fmt.Sprintf("the parent's primary key is %q, want (at, id) in that order", columns))
	}
	if !valid {
		problems = append(problems, "the parent's primary key index is not a valid, ready, unique primary index")
	}
	rows, err := q.Query(ctx, `select c.relname::text, ki.indexrelid is not null,
			coalesce(ki.indisvalid and ki.indisready and ki.indisunique, false),
			coalesce(array(select pg_get_indexdef(ki.indexrelid, k, true) from generate_series(1, ki.indnkeyatts) k order by k), '{}')
		from pg_inherits p join pg_class c on c.oid = p.inhrelid
		left join lateral (select i.* from pg_inherits ip join pg_index i on i.indexrelid = ip.inhrelid
			where ip.inhparent = $1 and i.indrelid = c.oid) ki on true
		where p.inhparent = 'audit'::regclass order by 1`, index)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var partition string
		var attached, validKey bool
		var keys []string
		if err := rows.Scan(&partition, &attached, &validKey, &keys); err != nil {
			t.Fatal(err)
		}
		switch {
		case !attached:
			problems = append(problems, fmt.Sprintf("partition %s has no index attached to the parent's primary key", partition))
		case !validKey || !slices.Equal(keys, []string{"at", "id"}):
			problems = append(problems, fmt.Sprintf("partition %s's key index on %q is not a valid unique (at, id) index", partition, keys))
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return problems
}

// secondaryIndexProblems is assertion partition-secondary-index: the parent's secondary indexes
// are want by meaning (indexMeaning), each valid, and every partition has an index of each of
// those meanings attached to the parent's, each valid.
func secondaryIndexProblems(t *testing.T, ctx context.Context, q auditQuerier, want []string) []string {
	t.Helper()
	rows, err := q.Query(ctx, `select null::text, pg_get_indexdef(i.indexrelid), i.indisvalid and i.indisready
		from pg_index i where i.indrelid = 'audit'::regclass and not i.indisprimary
		union all
		select c.relname::text, null, true from pg_inherits p join pg_class c on c.oid = p.inhrelid
		where p.inhparent = 'audit'::regclass
		union all
		select c.relname::text, pg_get_indexdef(ci.indexrelid), ci.indisvalid and ci.indisready
		from pg_inherits p join pg_class c on c.oid = p.inhrelid
		join pg_index ci on ci.indrelid = c.oid
		join pg_inherits ip on ip.inhrelid = ci.indexrelid
		join pg_index pi on pi.indexrelid = ip.inhparent and pi.indrelid = 'audit'::regclass and not pi.indisprimary
		where p.inhparent = 'audit'::regclass`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	const parent = "the parent"
	meanings := map[string][]string{parent: nil}
	var problems []string
	for rows.Next() {
		var relation, def *string
		var valid bool
		if err := rows.Scan(&relation, &def, &valid); err != nil {
			t.Fatal(err)
		}
		name := parent
		if relation != nil {
			name = "partition " + *relation
		}
		if _, seen := meanings[name]; !seen {
			meanings[name] = nil
		}
		if def == nil {
			continue
		}
		meanings[name] = append(meanings[name], indexMeaning(*def))
		if !valid {
			problems = append(problems, fmt.Sprintf("%s's index %q is not valid", name, *def))
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for _, name := range slices.Sorted(maps.Keys(meanings)) {
		got := slices.Sorted(slices.Values(meanings[name]))
		if !slices.Equal(got, want) {
			problems = append(problems, fmt.Sprintf("%s's secondary indexes are %q, want %q", name, got, want))
		}
	}
	return problems
}

// sequenceProblems is assertion sequence-progress: after a conversion, audit's id default takes the
// same sequence, by object and by text, at the same last_value and is_called, owned by the
// parent's id and no longer by history, and the first write after it, firstWrite, took the next
// value, above every retained id.
func sequenceProblems(before auditBefore, after idSequence, parent uint32, firstWrite int64) []string {
	var problems []string
	if after.oid != before.sequence.oid || after.defaultText != before.sequence.defaultText {
		problems = append(problems, fmt.Sprintf("the parent's id default is %q of sequence %d, want %q of the original sequence %d",
			after.defaultText, after.oid, before.sequence.defaultText, before.sequence.oid))
	}
	if after.lastValue != before.sequence.lastValue || after.isCalled != before.sequence.isCalled {
		problems = append(problems, fmt.Sprintf("the id sequence's last_value and is_called are %d and %t, were %d and %t",
			after.lastValue, after.isCalled, before.sequence.lastValue, before.sequence.isCalled))
	}
	if after.owner != parent || after.ownerColumn != "id" {
		problems = append(problems, fmt.Sprintf("the id sequence is owned by %q.%q (relation %d), want the parent's id (relation %d)",
			after.ownerName, after.ownerColumn, after.owner, parent))
	}
	if after.owner == before.relation {
		problems = append(problems, "the id sequence is still owned by the historical table")
	}
	next := before.sequence.lastValue
	if before.sequence.isCalled {
		next++
	}
	if firstWrite <= before.maxID || firstWrite != next {
		problems = append(problems, fmt.Sprintf("the first write after the conversion took id %d, want %d, the next after every retained id (the largest %d)",
			firstWrite, next, before.maxID))
	}
	return problems
}

// partitionedParent is the oid of the partitioned audit table.
func partitionedParent(t *testing.T, ctx context.Context, q auditQuerier) uint32 {
	t.Helper()
	var parent uint32
	if err := q.QueryRow(ctx, `select oid from pg_class where oid = 'audit'::regclass and relkind = 'p'`).Scan(&parent); err != nil {
		t.Fatalf("read the partitioned audit table: %v", err)
	}
	return parent
}

// backendPID is the backend of pool's one connection.
func backendPID(t *testing.T, ctx context.Context, st *store.Store) int32 {
	t.Helper()
	var pid int32
	if err := st.Pool.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	return pid
}

// preparedStatements is the names of the statements prepared on pool's one connection.
func preparedStatements(t *testing.T, ctx context.Context, st *store.Store) []string {
	t.Helper()
	rows, err := st.Pool.Query(ctx, `select name from pg_prepared_statements order by name`)
	if err != nil {
		t.Fatal(err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return names
}

// RunCodeOnAMonthPartitionedTable is TestTheAuditCodeRunsOnAMonthPartitionedTable. It applies the
// future conversion (testdata/audit_partition_by_month.sql) with psql, in a session fourteen hours
// ahead of UTC, and holds the converted table to the keep-every-row rule by its catalogs and by the
// broker's own writer (AppendAudit) and grant-log reader (ReadGrantLog):
//
//   - At the default bound, over current-month history, an expansion-shaped schema and a row
//     dated past the next month: history is the original relation, unrewritten, holding every row
//     at its own ctid and xmin, and ends at the first UTC month start after now and every row;
//     whole UTC months follow through at least three months past the current one, then a
//     default. Columns, defaults and CHECK constraints are kept, and the parent and every
//     partition have the table's owner and privileges (partition-privileges); the parent's
//     primary key is (at, id) (partition-parent-key) and every partition carries the table's
//     secondary indexes but the duplicate (at, id) one (partition-secondary-index). The id
//     sequence is the same object at the same state, owned by the parent (sequence-progress).
//     A store whose one connection prepared the writer's statements before the conversion
//     writes and reads after it on that connection, with those statements; a store opened
//     after it does too; and a row dated past every month lands in the default and is read.
//   - Before an explicit past bound, over old history only: a bound that is not later than every
//     row, or not a month start, is refused with nothing changed; then the grant log reads one
//     hour across two closed past months' partitions, page by page, and the default.
//   - After the converter's default privileges in the schema came to grant a scenario role more
//     than the source grants it, and with privileges on the source that no default gives: the
//     parent, every partition and a month created later have the source's owner and exactly its
//     privileges, by ACL and by has_table_privilege (partition-privileges). So do they when a
//     second scenario role owns the source and the converter converts it as that role's member.
//
// Controls, each a scratch conversion that completes: without the parent's primary key,
// partition-parent-key fails and partition-secondary-index passes; without the request_id
// index on the parent and new months, partition-secondary-index fails and partition-parent-key
// passes; with the sequence reset below the retained ids, sequence-progress fails; and keeping
// the privileges the converter's defaults gave the new relations, partition-privileges fails.
func RunCodeOnAMonthPartitionedTable(t *testing.T) {
	sql := conversionSQL(t)

	t.Run("the default bound keeps every row and serves the writer and reader across it", func(t *testing.T) {
		ctx := t.Context()
		databaseURL := expandedURL(t)
		st := openAuditStore(t, databaseURL)
		// live's one connection is the one its writer's statements are prepared on, before the
		// conversion and again after it.
		live := openAuditStore(t, databaseURL, "pool_max_conns=1")
		execAll(t, ctx, st.Pool, shapeTheExpansionLacks...)

		now := time.Now().UTC().Truncate(time.Microsecond)
		thisMonth := monthStart(now)
		for i, at := range []time.Time{
			thisMonth.AddDate(0, -2, 5), thisMonth.Add(-time.Microsecond), thisMonth, now.Add(-time.Minute),
			// Past the next month: the default bound must be later than this row too.
			now.Add(45 * 24 * time.Hour),
		} {
			insertAuditAt(t, ctx, st.Pool, at, fmt.Sprintf("fixture:history-%d", i))
		}
		beforeWrite := appendTokenLogin(t, ctx, live)
		requireGrantLogReads(t, ctx, live, beforeWrite, "written before the conversion")
		pid, prepared := backendPID(t, ctx, live), preparedStatements(t, ctx, live)
		if len(prepared) == 0 {
			t.Fatal("live's connection holds no prepared statement after the writer ran: the conversion would meet none")
		}
		before := captureAudit(t, ctx, st.Pool)

		nowBefore := time.Now()
		mustConvert(t, databaseURL, sql)
		nowAfter := time.Now()

		parts := readAuditPartitions(t, ctx, st.Pool)
		var bounds, ends []time.Time
		for _, n := range []time.Time{nowBefore, nowAfter} {
			bound := monthStart(later(n, before.maxAt)).AddDate(0, 1, 0)
			bounds = append(bounds, bound)
			ends = append(ends, later(bound, monthStart(n).AddDate(0, 1, 0)).AddDate(0, 3, 0))
		}
		_, end := requireCoverage(t, parts, before.relation, bounds, ends)
		requireKept(t, ctx, st.Pool, before)
		if problems := parentKeyProblems(t, ctx, st.Pool); len(problems) > 0 {
			t.Errorf("partition-parent-key: %s", strings.Join(problems, "; "))
		}
		if problems := secondaryIndexProblems(t, ctx, st.Pool, before.secondaries); len(problems) > 0 {
			t.Errorf("partition-secondary-index: %s", strings.Join(problems, "; "))
		}
		parent := partitionedParent(t, ctx, st.Pool)
		sequence := readIDSequence(t, ctx, st.Pool)

		if got := backendPID(t, ctx, live); got != pid {
			t.Fatalf("live's connection is backend %d, was %d: the statements prepared before the conversion are gone", got, pid)
		}
		first := appendTokenLogin(t, ctx, live)
		if problems := sequenceProblems(before, sequence, parent, first.id); len(problems) > 0 {
			t.Errorf("sequence-progress: %s", strings.Join(problems, "; "))
		}
		if got := preparedStatements(t, ctx, live); !slices.Equal(got, prepared) {
			t.Errorf("after the conversion live's connection holds prepared statements %q, was %q: the writer did not run on the statements prepared before it", got, prepared)
		}
		requireRowIn(t, parts, first)
		requireGrantLogReads(t, ctx, live, first, "written after the conversion on the connection prepared before it")
		requireGrantLogReads(t, ctx, live, beforeWrite, "written before the conversion")

		opened := openAuditStore(t, databaseURL)
		second := appendTokenLogin(t, ctx, opened)
		if second.id != first.id+1 {
			t.Errorf("the second write after the conversion took id %d, want %d", second.id, first.id+1)
		}
		requireRowIn(t, parts, second)
		requireGrantLogReads(t, ctx, opened, second, "written by a store opened after the conversion")

		beyondAt := end.AddDate(0, 2, 10)
		beyond := writtenRow{id: insertAuditAt(t, ctx, st.Pool, beyondAt, "fixture:beyond"), at: beyondAt}
		if err := st.Pool.QueryRow(ctx, `select tableoid from audit where id = $1`, beyond.id).Scan(&beyond.relation); err != nil {
			t.Fatal(err)
		}
		if !parts[len(parts)-1].isDefault || beyond.relation != parts[len(parts)-1].oid {
			t.Errorf("a row at %s, past every month partition, is held by relation %d, want the default partition", beyondAt, beyond.relation)
		}
		requireGrantLogReads(t, ctx, opened, beyond, "dated past every month partition")
	})

	t.Run("before an explicit past bound the grant log reads across closed month partitions", func(t *testing.T) {
		ctx := t.Context()
		databaseURL := expandedURL(t)
		st := openAuditStore(t, databaseURL)
		thisMonth := monthStart(time.Now())
		bound := thisMonth.AddDate(0, -4, 0)
		var history []writtenRow
		for i, at := range []time.Time{bound.AddDate(0, 0, -40), bound.AddDate(0, 0, -20), bound.Add(-time.Microsecond)} {
			history = append(history, writtenRow{id: insertAuditAt(t, ctx, st.Pool, at, fmt.Sprintf("fixture:history-%d", i)), at: at})
		}
		before := captureAudit(t, ctx, st.Pool)

		for _, refused := range []struct{ why, value string }{
			{"not later than every retained row", bound.AddDate(0, -1, 0).Format(time.DateOnly)},
			{"no month's first day", bound.AddDate(0, 0, 14).Format(time.DateOnly)},
		} {
			code, out := applyConversion(t, databaseURL, sql, "history_before="+refused.value)
			if code != 3 {
				t.Errorf("history_before=%s, %s, exited %d, want psql's 3 for a refused script:\n%s", refused.value, refused.why, code, out)
			}
			var relkind string
			var partitions int
			if err := st.Pool.QueryRow(ctx, `select relkind::text, (select count(*) from pg_inherits where inhparent = 'audit'::regclass)
				from pg_class where oid = 'audit'::regclass`).Scan(&relkind, &partitions); err != nil {
				t.Fatal(err)
			}
			if relkind != "r" || partitions != 0 {
				t.Errorf("after the refused history_before=%s audit is relkind %q with %d partitions, want the table unpartitioned", refused.value, relkind, partitions)
			}
			requireKept(t, ctx, st.Pool, before)
			if got := readIDSequence(t, ctx, st.Pool); got != before.sequence {
				t.Errorf("after the refused history_before=%s the id sequence reads %+v, was %+v", refused.value, got, before.sequence)
			}
		}

		nowBefore := time.Now()
		mustConvert(t, databaseURL, sql, "history_before="+bound.Format(time.DateOnly))
		nowAfter := time.Now()
		parts := readAuditPartitions(t, ctx, st.Pool)
		requireCoverage(t, parts, before.relation, []time.Time{bound},
			[]time.Time{monthStart(nowBefore).AddDate(0, 4, 0), monthStart(nowAfter).AddDate(0, 4, 0)})
		requireKept(t, ctx, st.Pool, before)
		if problems := parentKeyProblems(t, ctx, st.Pool); len(problems) > 0 {
			t.Errorf("partition-parent-key: %s", strings.Join(problems, "; "))
		}
		if problems := secondaryIndexProblems(t, ctx, st.Pool, before.secondaries); len(problems) > 0 {
			t.Errorf("partition-secondary-index: %s", strings.Join(problems, "; "))
		}
		sequence := readIDSequence(t, ctx, st.Pool)
		written := appendTokenLogin(t, ctx, st)
		if problems := sequenceProblems(before, sequence, partitionedParent(t, ctx, st.Pool), written.id); len(problems) > 0 {
			t.Errorf("sequence-progress: %s", strings.Join(problems, "; "))
		}
		requireRowIn(t, parts, written)
		requireGrantLogReads(t, ctx, st, written, "written in the current month's partition")

		// Two closed past months, the first ending half an hour after one row and the second
		// starting a quarter of an hour before the next, and a date past every month.
		next := bound.AddDate(0, 1, 0)
		var rows []writtenRow
		for i, at := range []time.Time{bound.AddDate(0, 0, 3).Add(10 * time.Hour), next.Add(-30 * time.Minute), next.Add(15 * time.Minute),
			next.AddDate(0, 0, 5), thisMonth.AddDate(5, 0, 0).Add(36 * time.Hour)} {
			row := writtenRow{id: insertAuditAt(t, ctx, st.Pool, at, fmt.Sprintf("fixture:month-%d", i)), at: at}
			if err := st.Pool.QueryRow(ctx, `select tableoid from audit where id = $1`, row.id).Scan(&row.relation); err != nil {
				t.Fatal(err)
			}
			requireRowIn(t, parts, row)
			requireGrantLogReads(t, ctx, st, row, "in its own partition")
			rows = append(rows, row)
		}
		for _, row := range history {
			requireGrantLogReads(t, ctx, st, row, "kept in history")
		}
		if rows[1].relation == rows[2].relation || !parts[len(parts)-1].isDefault || rows[4].relation != parts[len(parts)-1].oid {
			t.Errorf("the rows around %s are held by relations %d and %d, and the row past every month by %d: want two month partitions and the default",
				next, rows[1].relation, rows[2].relation, rows[4].relation)
		}
		since, until := rows[1].at, rows[1].at.Add(time.Hour)
		if ids := grantLogIDs(t, ctx, st, since, until, 0, 100); !slices.Equal(ids, []int64{rows[1].id, rows[2].id}) {
			t.Errorf("the grant log of the hour from %s answers %v, want rows %d and %d of two month partitions, in id order", since, ids, rows[1].id, rows[2].id)
		}
		var paged []int64
		for after := int64(0); ; {
			page := grantLogIDs(t, ctx, st, since, until, after, 1)
			if len(page) == 0 {
				break
			}
			if len(paged) > 2 {
				t.Fatalf("paging the hour from %s one row at a time answers more than its two rows: %v", since, append(paged, page...))
			}
			paged = append(paged, page...)
			after = page[len(page)-1]
		}
		if !slices.Equal(paged, []int64{rows[1].id, rows[2].id}) {
			t.Errorf("paging the hour from %s one row at a time answers %v, want %d then %d", since, paged, rows[1].id, rows[2].id)
		}
	})

	// privilegeScenario makes a database of its own whose audit table holds history and
	// privileges no default gives it: INSERT to PUBLIC, SELECT and REFERENCES WITH GRANT OPTION to
	// a scenario role, reader, and its owner's own privileges less TRUNCATE. With ownedByRole the
	// table belongs to a second scenario role, which the converter is made a member of and so may
	// convert it as. Then, after the table exists, the converter's default privileges in the
	// schema change: every table it creates there from then on grants reader SELECT, DELETE and
	// TRUNCATE. It applies sql, failing t unless the conversion completes, and answers the store,
	// the source's owner and privileges (relationAccess for the scenario roles) and those roles.
	privilegeScenario := func(t *testing.T, sql string, ownedByRole bool) (*store.Store, []string, []string) {
		t.Helper()
		ctx := t.Context()
		// The roles first: their cleanups then run after the database's drop, which releases
		// every privilege and default privilege naming them.
		reader := scenarioRole(t, "audit_partition_reader")
		roles, owner := []string{reader}, "current_user"
		if ownedByRole {
			roles = append(roles, scenarioRole(t, "audit_partition_owner"))
			owner = pgx.Identifier{roles[1]}.Sanitize()
		}
		databaseURL := expandedURL(t)
		st := openAuditStore(t, databaseURL)
		now := time.Now()
		for i := range 3 {
			insertAuditAt(t, ctx, st.Pool, now.AddDate(0, 0, i-3), fmt.Sprintf("fixture:history-%d", i))
		}
		schema := pgx.Identifier{tablesSchema(t, st)}.Sanitize()
		if ownedByRole {
			// An owner of a table needs CREATE on its schema.
			execAll(t, ctx, st.Pool, "grant "+owner+" to current_user", "grant usage, create on schema "+schema+" to "+owner,
				"alter table audit owner to "+owner)
		}
		readerName := pgx.Identifier{reader}.Sanitize()
		execAll(t, ctx, st.Pool,
			"grant insert on audit to public",
			"grant select on audit to "+readerName,
			"grant references on audit to "+readerName+" with grant option",
			"revoke truncate on audit from "+owner,
			"alter default privileges in schema "+schema+" grant select, delete, truncate on tables to "+readerName)
		var source uint32
		if err := st.Pool.QueryRow(ctx, `select 'audit'::regclass::oid`).Scan(&source); err != nil {
			t.Fatal(err)
		}
		want := relationAccess(t, ctx, st.Pool, source, roles)
		if !slices.Contains(want, reader+" may SELECT") || slices.Contains(want, reader+" may DELETE") {
			t.Fatalf("the source's access reads %q, which does not hold reader to SELECT alone: the check would compare nothing", want)
		}
		mustConvert(t, databaseURL, sql)
		return st, want, roles
	}

	for _, ownedByRole := range []bool{false, true} {
		name := "the new relations take the source's privileges, not the converter's later default privileges"
		if ownedByRole {
			name = "the new relations take the owner and privileges of a source a role of the converter's owns"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			st, want, roles := privilegeScenario(t, sql, ownedByRole)
			if problems := privilegeProblems(t, ctx, st.Pool, want, roles); len(problems) > 0 {
				t.Errorf("partition-privileges: %s", strings.Join(problems, "; "))
			}
			parts := readAuditPartitions(t, ctx, st.Pool)
			laterMonth := parts[len(parts)-2].to.AddDate(0, 2, 0)
			if _, err := st.Pool.Exec(ctx, `select create_audit_month_partition($1)`, laterMonth); err != nil {
				t.Fatalf("create the partition of %s: %v", laterMonth.Format("2006-01"), err)
			}
			if problems := privilegeProblems(t, ctx, st.Pool, want, roles); len(problems) > 0 {
				t.Errorf("partition-privileges, once the partition of %s was created later: %s", laterMonth.Format("2006-01"), strings.Join(problems, "; "))
			}
			requireRowIn(t, parts, appendTokenLogin(t, ctx, st))
		})
	}

	t.Run("control: keeping the privileges the converter's defaults gave, partition-privileges fails", func(t *testing.T) {
		st, want, roles := privilegeScenario(t, conversionMutant(t, sql, privilegeRevokeLine, "    null;\n"), false)
		problems := privilegeProblems(t, t.Context(), st.Pool, want, roles)
		if !slices.ContainsFunc(problems, func(p string) bool { return strings.Contains(p, roles[0]+" may DELETE") }) {
			t.Errorf("with the converter's default privileges kept, partition-privileges answers %q, want it to name %s's DELETE", problems, roles[0])
		}
		t.Logf("partition-privileges fails as its control should: %s", strings.Join(problems, "; "))
	})

	// convertMutant applies mutated to a database of its own holding three rows of history, failing
	// t unless the conversion completes: a mutant that fails before the assertion it is the control
	// of is no control.
	convertMutant := func(t *testing.T, mutated string) (*store.Store, auditBefore) {
		t.Helper()
		ctx := t.Context()
		databaseURL := expandedURL(t)
		st := openAuditStore(t, databaseURL)
		now := time.Now()
		for i := range 3 {
			insertAuditAt(t, ctx, st.Pool, now.AddDate(0, 0, i-3), fmt.Sprintf("fixture:history-%d", i))
		}
		before := captureAudit(t, ctx, st.Pool)
		if code, out := applyConversion(t, databaseURL, mutated); code != 0 {
			t.Fatalf("the mutated conversion exited %d before reaching the assertion it is the control of:\n%s", code, out)
		}
		return st, before
	}

	t.Run("control: without the parent's primary key, partition-parent-key fails", func(t *testing.T) {
		st, before := convertMutant(t, SeededSQL(t, sql, SeedMissingParentKey))
		problems := parentKeyProblems(t, t.Context(), st.Pool)
		if len(problems) == 0 {
			t.Error("with no primary key on the parent, partition-parent-key passes: it does not read the key")
		}
		t.Logf("partition-parent-key fails as its control should: %s", strings.Join(problems, "; "))
		if problems := secondaryIndexProblems(t, t.Context(), st.Pool, before.secondaries); len(problems) > 0 {
			t.Errorf("with only the parent's primary key missing, partition-secondary-index fails too, so the control is not causal: %s", strings.Join(problems, "; "))
		}
	})

	t.Run("control: without the request_id index on the parent and new months, partition-secondary-index fails", func(t *testing.T) {
		st, before := convertMutant(t, SeededSQL(t, sql, SeedMissingSecondaryIndex))
		problems := secondaryIndexProblems(t, t.Context(), st.Pool, before.secondaries)
		if !slices.ContainsFunc(problems, func(p string) bool { return strings.Contains(p, "the parent") }) ||
			!slices.ContainsFunc(problems, func(p string) bool { return strings.Contains(p, "partition audit_y") }) {
			t.Errorf("with no request_id index on the parent and its new months, partition-secondary-index answers %q, want it to name the parent and a month", problems)
		}
		t.Logf("partition-secondary-index fails as its control should: %s", strings.Join(problems, "; "))
		if problems := parentKeyProblems(t, t.Context(), st.Pool); len(problems) > 0 {
			t.Errorf("with only a secondary index missing, partition-parent-key fails too, so the control is not causal: %s", strings.Join(problems, "; "))
		}
	})

	t.Run("control: with the sequence reset below the retained ids, sequence-progress fails", func(t *testing.T) {
		st, before := convertMutant(t, conversionMutant(t, sql, sequenceOwnerLine, sequenceOwnerLine+
			"  perform setval(id_sequence, 1, false);\n"))
		ctx := t.Context()
		sequence := readIDSequence(t, ctx, st.Pool)
		written := appendTokenLogin(t, ctx, st)
		problems := sequenceProblems(before, sequence, partitionedParent(t, ctx, st.Pool), written.id)
		if len(problems) == 0 {
			t.Errorf("with the sequence reset to 1, sequence-progress passes, and the write after the conversion took id %d", written.id)
		}
		t.Logf("sequence-progress fails as its control should: %s", strings.Join(problems, "; "))
	})
}
