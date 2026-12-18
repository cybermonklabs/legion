//go:build hotreadsprocess

package main

import (
	"bytes"
	"errors"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// membershipDSN is dsn with the pair key=value in place of each pair of that key, and every other
// raw query pair kept byte for byte and in its order (testdb.DatabaseURL). pgx, as libpq, decodes a
// URI query's percent escapes and reads a plus as a plus, so url.Values.Encode's plus for a space
// would send default_transaction_isolation as repeatable+read, which Postgres refuses. key and value
// are percent-encoded instead: url.QueryEscape writes a literal plus as %2B, so every plus it leaves
// is a space and is written %20.
func membershipDSN(t testing.TB, dsn, key, value string) string {
	t.Helper()
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal("invalid owned database URL")
	}
	escape := func(s string) string { return strings.ReplaceAll(url.QueryEscape(s), "+", "%20") }
	return testdb.DatabaseURL(*u, strings.TrimPrefix(u.Path, "/"), escape(key)+"="+escape(value))
}

// membershipRestricted is a restricted login: its name, its authenticated TCP URL, and the quoted,
// schema-qualified name of the sequence behind credential_request_events.id that the fixture grants
// it USAGE on.
type membershipRestricted struct{ name, dsn, eventSequence string }

func membershipRestrictedRole(t *testing.T, db *pgx.Conn, dsn string) membershipRestricted {
	t.Helper()
	name := "membership_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	password := uuid.NewString()
	quoted := pgx.Identifier{name}.Sanitize()
	var schema, sequence string
	if db.QueryRow(t.Context(), `select current_schema()`).Scan(&schema) != nil {
		t.Fatal("read restricted writer schema")
	}
	quotedSchema := pgx.Identifier{schema}.Sanitize()
	membershipSQL(t, db, "create role "+quoted+" login password '"+password+"' nosuperuser nocreatedb nocreaterole noinherit")
	t.Cleanup(func() {
		ctx, cancel := testdb.DropContext(t)
		defer cancel()
		_, _ = db.Exec(ctx, "revoke all privileges on all tables in schema "+quotedSchema+" from "+quoted)
		_, _ = db.Exec(ctx, "revoke all privileges on all functions in schema "+quotedSchema+" from "+quoted)
		_, _ = db.Exec(ctx, "revoke all privileges on schema "+quotedSchema+" from "+quoted)
		if sequence != "" {
			if _, err := db.Exec(ctx, "revoke usage on sequence "+sequence+" from "+quoted); err != nil {
				t.Errorf("revoke the restricted fixture's event sequence USAGE (SQLSTATE=%s)", membershipSQLState(err))
			}
		}
		_, _ = db.Exec(ctx, "drop owned by "+quoted)
		_, err := db.Exec(ctx, "drop role "+quoted)
		if err != nil {
			t.Errorf("restricted fixture login cleanup failed (SQLSTATE=%s)", membershipSQLState(err))
		}
	})
	membershipSQL(t, db, "grant usage on schema "+quotedSchema+" to "+quoted)
	// Only existing serving source operations and the SELECTs required by the
	// invoker derivation. DDL, source deletion and maintenance retain the owner.
	membershipSQL(t, db, "grant select on credential_requests,requests,credential_request_events,credential_request_dismissals to "+quoted)
	membershipSQL(t, db, "grant insert on credential_requests,requests,credential_request_events,credential_request_dismissals to "+quoted)
	membershipSQL(t, db, "grant update on requests to "+quoted)
	// The inventoried event INSERTs leave credential_request_events.id to its serial default, whose
	// nextval needs USAGE or UPDATE on the sequence. USAGE is the smaller right: UPDATE would also
	// allow setval, and nextval needs no SELECT. The sequence is the one pg_get_serial_sequence
	// associates with that column, in the table's own schema and with its owner, never a guessed name.
	var owned bool
	if db.QueryRow(t.Context(), `select pg_get_serial_sequence($1,'id'),s.relkind='S' and s.relnamespace=e.relnamespace and s.relowner=e.relowner
 from pg_class e join pg_class s on s.oid=to_regclass(pg_get_serial_sequence($1,'id')) where e.oid=to_regclass($1)`, quotedSchema+".credential_request_events").Scan(&sequence, &owned) != nil || !owned {
		t.Fatal("resolve the fixture's credential_request_events.id sequence")
	}
	membershipSQL(t, db, "grant usage on sequence "+sequence+" to "+quoted)
	membershipSQL(t, db, `insert into membership_process_roles(role_name)values($1)`, name)
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal("invalid owned URL")
	}
	u.User = url.UserPassword(name, password)
	return membershipRestricted{name: name, dsn: u.String(), eventSequence: sequence}
}
func membershipPSQL(t *testing.T, dsn, sql string) (int, string) {
	t.Helper()
	// libpq does not expand a URI supplied in PGDATABASE. Parse it once and
	// provide individual settings; no credential is placed in the process argv.
	u, err := url.Parse(dsn)
	if err != nil || u.User == nil || u.Hostname() == "" {
		t.Fatal("restricted writer requires an authenticated TCP PostgreSQL URL")
	}
	port := u.Port()
	if port == "" {
		port = "5432"
	}
	password, _ := u.User.Password()
	env := append(pendingEnv(t), "PGHOST="+u.Hostname(), "PGPORT="+port, "PGUSER="+u.User.Username(), "PGPASSWORD="+password, "PGDATABASE="+strings.TrimPrefix(u.Path, "/"))
	needOptions := false
	for key, values := range u.Query() {
		switch key {
		case "sslmode", "sslrootcert", "sslcert", "sslkey", "connect_timeout":
			env = append(env, "PG"+strings.ToUpper(key)+"="+values[len(values)-1])
		case "application_name":
			env = append(env, "PGAPPNAME="+values[len(values)-1])
		case "default_transaction_isolation", "search_path", "idle_in_transaction_session_timeout":
			needOptions = true
		case "pool_max_conns", "pool_min_conns":
			// These are pgxpool settings, not PostgreSQL/libpq settings.
		default:
			t.Fatal("unsupported restricted writer connection setting: ", key)
		}
	}
	if needOptions {
		env = append(env, "PGOPTIONS="+membershipPSQLOptions(u))
	}
	// VERBOSITY=sqlstate has libpq print each server error and notice as its severity and
	// SQLSTATE alone ("ERROR:  42501"), with no message, detail, hint or context, so no text
	// the SQL or the server chose can stand for a code. Results go to stdout, which is
	// discarded. ON_ERROR_STOP ends the script at its first error, so the first ERROR line on
	// stderr is the native error.
	cmd := exec.Command("psql", "-X", "-q", "-v", "ON_ERROR_STOP=1", "-v", "VERBOSITY=sqlstate")
	cmd.Env = env
	cmd.Stdin = strings.NewReader(sql)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	exit := 0
	if err := cmd.Run(); err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			exit = ee.ExitCode()
		} else {
			t.Fatal("UNKNOWN: restricted writer process could not start")
		}
	}
	code := ""
	for line := range bytes.Lines(stderr.Bytes()) {
		if state, ok := bytes.CutPrefix(line, []byte("ERROR:  ")); ok {
			state = bytes.TrimSuffix(state, []byte("\n"))
			for _, allowed := range [...]string{"42501", "40001", "40P01", "55P03", "23505"} {
				if bytes.Equal(state, []byte(allowed)) {
					code = allowed
					break
				}
			}
			break
		}
	}
	// stderr may hold a connection failure's text, which can name the login. Keep only the
	// allowlisted SQLSTATE and native process exit.
	return exit, code
}

func membershipPSQLOptions(u *url.URL) string {
	var options []string
	for _, key := range []string{"default_transaction_isolation", "search_path", "idle_in_transaction_session_timeout"} {
		if value := u.Query().Get(key); value != "" {
			value = strings.NewReplacer(`\`, `\\`, " ", `\ `).Replace(value)
			options = append(options, "-c "+key+"="+value)
		}
	}
	return strings.Join(options, " ")
}

// TestMembershipPSQLNativeSQLState runs membershipPSQL's real psql as a restricted TCP login on a
// disposable migrated database. The code it answers is the SQLSTATE of the error that stopped the
// script, or none where that SQLSTATE is not allowlisted or no error stopped it: an allowlisted code
// in the error's message, detail, hint or context, in a notice's SQLSTATE or in a result row is
// never answered in its place. It starts no broker.
func TestMembershipPSQLNativeSQLState(t *testing.T) {
	t.Parallel()
	dsn := storetest.URL(t)
	db := membershipConnect(t, dsn)
	membershipSQL(t, db, `create table membership_process_roles(role_name name primary key)`)
	role := membershipRestrictedRole(t, db, dsn)
	const decoys = `select '42501' as result_decoy;
do $$ begin raise notice 'synthetic 42501 decoy' using errcode='42501'; end $$;
`
	for _, tc := range []struct {
		name, sql string
		exit      int
		code      string
	}{
		// psql exits 3 when ON_ERROR_STOP ends the script at an error.
		{"listed_state_over_its_message", `do $$ begin raise exception 'synthetic 42501 decoy' using errcode='40001'; end $$;`, 3, "40001"},
		{"listed_state_over_decoys", decoys + `do $$ begin raise exception 'synthetic 42501 decoy' using errcode='40P01', detail='42501', hint='42501'; end $$;`, 3, "40P01"},
		{"actual_insufficient_privilege", `do $$ begin raise notice 'synthetic 40001 decoy' using errcode='40001'; end $$;
delete from credential_requests where false;`, 3, "42501"},
		{"unlisted_state_after_decoys", decoys + `do $$ begin execute 'select 1/0 -- 42501'; end $$;`, 3, ""},
		{"no_native_error", decoys, 0, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exit, code := membershipPSQL(t, role.dsn, tc.sql)
			t.Logf("exit=%d sqlstate=%q", exit, code)
			if exit != tc.exit || code != tc.code {
				t.Fatalf("membershipPSQL answered exit=%d sqlstate=%q, want exit=%d sqlstate=%q", exit, code, tc.exit, tc.code)
			}
		})
	}
}

func (s *membershipSuite) compatibilityHistory(t *testing.T) {
	dsn := s.clone(t, 1)
	db := membershipConnect(t, dsn)
	role := membershipRestrictedRole(t, db, dsn)
	proxy := membershipDatabaseProxy(t, dsn)
	// Every version record is a separate gate, including the transactional
	// creating file, each concurrent index, and the later grant transaction.
	files, err := filepath.Glob(filepath.Join(s.e.manifest.Source, "internal/cipher/store/migrations/*.up.sql"))
	if err != nil || len(files) == 0 {
		t.Fatal("read pending membership migration intervals")
	}
	var classes []string
	var gates []*membershipGate
	records, indexes := 0, 0
	for _, file := range files {
		version, err := strconv.ParseInt(strings.SplitN(filepath.Base(file), "_", 2)[0], 10, 64)
		if err != nil {
			t.Fatal("read migration version")
		}
		var applied bool
		if db.QueryRow(t.Context(), `select exists(select 1 from broker_schema_migrations where version=$1)`, version).Scan(&applied) != nil {
			t.Fatal("read compatible migration history")
		}
		if applied {
			continue
		}
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal("read migration class")
		}
		if bytes.Contains(raw, []byte("-- pgmigrate:non-transactional")) {
			indexes++
			classes = append(classes, "concurrent_index")
			gates = append(gates, proxy.arm("concurrent_index", indexes))
		}
		records++
		classes = append(classes, "migration_record")
		gates = append(gates, proxy.arm("migration_record", records))
	}
	if records == 0 || indexes == 0 {
		t.Fatal("compatibility history needs transactional and concurrent files")
	}
	for _, class := range []string{"seed_lock", "seed_select", "cutover_lock", "backfill_select", "reconcile_anchors"} {
		classes = append(classes, class)
		gates = append(gates, proxy.arm(class, 1))
	}
	for _, g := range gates {
		defer g.open()
	}
	r := membershipStartMigrate(t, s.inputs, dsn, "membership-compatibility-history", proxy)
	ok, noEarly := true, true
	queries := &membershipHistoryQueries{Querier: db}
	refusals, onlySeedRefusals, seedAtBoundary := 0, true, false
	var boundaryTriggers int64
	var observations []map[string]any
	for i, g := range gates {
		stmt := membershipAwaitGate(t, g, r)
		id := "compat-" + uuid.NewString()
		type result struct {
			exit int
			code string
		}
		done := make(chan result, 1)
		go func() {
			exit, code := membershipPSQL(t, role.dsn, `insert into credential_requests(id,kind,approver,body,expires_at)values('`+id+`','launcher_credential','ada@example.com','{}',now()+interval '1 hour');`)
			done <- result{exit, code}
		}()
		var got result
		testwait.Until(t, "compatibility insert result or creating-DDL lock", func() (bool, bool) {
			select {
			case got = <-done:
				return true, true
			default:
			}
			var ddlWait bool
			err := db.QueryRow(t.Context(), `select exists(select 1 from pg_stat_activity where usename=$1 and $2::int=any(pg_blocking_pids(pid)))`, role.name, int32(stmt.PID)).Scan(&ddlWait)
			if err != nil {
				t.Fatal("observe compatibility source insert")
			}
			if ddlWait {
				// A transactional DDL boundary can hold a source lock. Let it
				// commit, but the next ordinal gate still holds off later grants.
				g.open()
			}
			return false, false
		})
		exit, code := got.exit, got.code
		ok = ok && exit == 0 && code == ""
		var sourceCommitted, seed, anchorGrant bool
		_ = queries.QueryRow(t.Context(), `select exists(select 1 from credential_requests where id=$1),
 exists(select 1 from pg_trigger where tgrelid='credential_requests'::regclass and tgname='pending_membership_seed' and not tgisinternal and tgenabled in('O','A') and tgfoid=to_regprocedure('pending_membership_seed_record()')),
 case when to_regclass('pending_memberships') is null then false else has_table_privilege($2,to_regclass('pending_memberships'),'INSERT') end`, id, role.name).Scan(&sourceCommitted, &seed, &anchorGrant)
		prePhase := classes[i] == "migration_record" || classes[i] == "concurrent_index"
		refused := prePhase && seed && !anchorGrant && exit != 0 && code == "42501" && !sourceCommitted
		if exit != 0 || code != "" || !sourceCommitted {
			refusals++
			onlySeedRefusals = onlySeedRefusals && refused
		}
		if classes[i] == "seed_lock" {
			err := queries.QueryRow(t.Context(), `select count(*)from pg_trigger where not tgisinternal and tgname like 'pending_membership_%'and tgrelid=any(array['credential_requests'::regclass,'requests'::regclass,'credential_request_events'::regclass,'credential_request_dismissals'::regclass])`).Scan(&boundaryTriggers)
			noEarly = err == nil && boundaryTriggers == 0
			seedAtBoundary = seed && boundaryTriggers == 1
		}
		observations = append(observations, map[string]any{"interval": classes[i], "statement": stmt, "writer_exit": exit, "sqlstate": code, "record_id": id, "source_committed": sourceCommitted, "seed_trigger_enabled": seed, "anchor_insert_granted": anchorGrant, "early_seed_refusal": refused})
		g.open()
	}
	a := r.finish(t, db)
	equal := membershipLists(t, queries)
	cause := refusals > 0 && onlySeedRefusals && seedAtBoundary && membershipSucceeded(a) && equal
	s.e.judgeLegacy(t, "compatibility/insert-history", ok && a.Exit == 0 && a.Progress.complete() && equal, cause, queries.errors, map[string]any{"intervals": observations, "attempt": a, "login": role.name, "lists_equal": equal})
	s.e.judgeLegacy(t, "compatibility/no-trigger-between-files-and-phase", noEarly, cause, queries.errors, map[string]any{"no_source_triggers": noEarly, "source_triggers": boundaryTriggers, "early_seed_trigger": seedAtBoundary, "restricted_seed_refusals": refusals})
}
func (s *membershipSuite) rights(t *testing.T, iso string) {
	dsn := membershipDefault(t, s.clone(t, 1), iso)
	db := membershipConnect(t, dsn)
	role := membershipRestrictedRole(t, db, dsn)
	a := membershipStartMigrate(t, s.inputs, dsn, "membership-rights", nil).finish(t, db)
	if a.Exit != 0 || !a.Progress.complete() {
		t.Fatal("restricted writer fixture failed to initialize")
	}
	if iso == "read_committed" {
		reading, err := membershipAnchorRights(t, db, role.name)
		s.e.judge(t, "anchor_rights_exact", err == nil && reading.exact(), map[string]any{"restricted_login": role.name, "reading": reading, "read_sqlstate": membershipSQLState(err), "serving_identity": "current schema owner before identity split"})
		id := "missing-update-" + uuid.NewString()
		membershipSQL(t, db, "revoke update on pending_memberships from "+pgx.Identifier{role.name}.Sanitize())
		exit, code := membershipPSQL(t, role.dsn, `insert into credential_requests(id,kind,approver,body,expires_at)values('`+id+`','launcher_credential','ada@example.com','{}',now()+interval '1 hour');`)
		membershipSQL(t, db, "grant update on pending_memberships to "+pgx.Identifier{role.name}.Sanitize())
		var exists bool
		_ = db.QueryRow(t.Context(), `select exists(select 1 from credential_requests where id=$1)`, id).Scan(&exists)
		s.e.judge(t, "rights/compatibility-anchor-update-control", exit != 0 && code == "42501" && !exists, map[string]any{"exit": exit, "sqlstate": code, "source_committed": exists})
	}
	// Each isolation default gets its own row, after the read-committed anchor rows above.
	id, request := membershipRaceRecord(t, db, "agent_secret")
	control := membershipActiveDeleteStart(t, db, role, iso, id, request)
	control.refuse(t, db, role)
	control.end(t, db, role)
	s.e.judge(t, "rights/"+iso+"/"+membershipActiveDeleteRow, control.ok(), control)
	for _, actor := range []string{"head", "compatibility"} {
		for _, writer := range membershipWriterRows {
			t.Run(actor+"_"+writer, func(t *testing.T) { s.writerClass(t, dsn, db, role, iso, actor, writer) })
		}
	}
}

// membershipAnchorRightsReading is anchor_rights_exact's reading of one restricted login: each
// relation privilege that differs from the inventoried mask, every PUBLIC privilege on the three
// membership relations and the membership functions, each membership function whose EXECUTE for
// the login differs from the inventory, and the SECURITY DEFINER and function counts.
type membershipAnchorRightsReading struct {
	RelationMismatches []string `json:"relation_privilege_mismatches"`
	PublicRelations    []string `json:"public_relation_privileges"`
	PublicFunctions    []string `json:"public_function_privileges"`
	ExecuteMismatches  []string `json:"function_execute_mismatches"`
	Definers           int      `json:"security_definer_functions"`
	Functions          int      `json:"function_count"`
}

func (r membershipAnchorRightsReading) exact() bool {
	return len(r.RelationMismatches) == 0 && len(r.PublicRelations) == 0 && len(r.PublicFunctions) == 0 &&
		len(r.ExecuteMismatches) == 0 && r.Definers == 0 && r.Functions == 11
}

// membershipAnchorRights reads the inventoried rights: SELECT, INSERT and UPDATE on the anchors;
// SELECT, INSERT, UPDATE and DELETE on the active entries; SELECT only on the generation marker;
// no TRUNCATE, REFERENCES, TRIGGER or MAINTAIN; EXECUTE only on the four functions its statements
// call; nothing for PUBLIC; and no SECURITY DEFINER function.
func membershipAnchorRights(t *testing.T, db *pgx.Conn, role string) (membershipAnchorRightsReading, error) {
	t.Helper()
	var r membershipAnchorRightsReading
	err := db.QueryRow(t.Context(), `with masks(relation,required) as (values
   ('pending_memberships',array['SELECT','INSERT','UPDATE']),
   ('pending_membership_entries',array['SELECT','INSERT','UPDATE','DELETE']),
   ('pending_membership_generations',array['SELECT'])
  ), functions as (
   select p.oid,p.proname,p.prosecdef,coalesce(p.proacl,acldefault('f',p.proowner)) acl
   from pg_proc p join pg_namespace n on n.oid=p.pronamespace where n.nspname=current_schema() and p.proname like 'pending_membership_%'
  ) select
   (select coalesce(array_agg(m.relation||':'||p.privilege order by m.relation,p.privilege),'{}') from masks m
     cross join unnest(array['SELECT','INSERT','UPDATE','DELETE','TRUNCATE','REFERENCES','TRIGGER','MAINTAIN'])p(privilege)
     where has_table_privilege($1,m.relation,p.privilege) is distinct from (p.privilege=any(m.required))),
   (select coalesce(array_agg(c.relname||':'||a.privilege_type order by c.relname,a.privilege_type),'{}') from pg_class c
     cross join lateral aclexplode(coalesce(c.relacl,acldefault('r',c.relowner)))a
     where c.oid in (select to_regclass(relation) from masks) and a.grantee=0),
   (select coalesce(array_agg(f.proname||':'||a.privilege_type order by f.proname,a.privilege_type),'{}') from functions f
     cross join lateral aclexplode(f.acl)a where a.grantee=0),
   (select coalesce(array_agg(proname::text order by proname),'{}') from functions
     where has_function_privilege($1,oid,'EXECUTE') is distinct from
      (proname in ('pending_membership_version','pending_membership_require_tracking','pending_membership_refresh','pending_membership_derive'))),
   (select count(*) from functions where prosecdef),
   (select count(*) from functions)`, role).Scan(&r.RelationMismatches, &r.PublicRelations, &r.PublicFunctions, &r.ExecuteMismatches, &r.Definers, &r.Functions)
	return r, err
}

// TestMembershipAnchorRightsExact runs anchor_rights_exact's reading on a disposable migrated
// database with the driver's stand-in later grant: its restricted login passes, and each right the
// inventory forbids, UPDATE on the generation marker or PUBLIC EXECUTE on a membership function,
// fails it until the test revokes it again. It starts no broker.
func TestMembershipAnchorRightsExact(t *testing.T) {
	t.Parallel()
	dsn := storetest.URL(t)
	db := membershipConnect(t, dsn)
	membershipSQL(t, db, `create table membership_process_roles(role_name name primary key)`)
	role := membershipRestrictedRole(t, db, dsn)
	membershipSQL(t, db, membershipGrantFile)
	quoted := pgx.Identifier{role.name}.Sanitize()
	read := func(label string) membershipAnchorRightsReading {
		t.Helper()
		reading, err := membershipAnchorRights(t, db, role.name)
		if err != nil {
			t.Fatalf("%s: anchor_rights_exact could not read the catalog (SQLSTATE=%s)", label, membershipSQLState(err))
		}
		return reading
	}
	if reading := read("inventoried login"); !reading.exact() {
		t.Fatalf("the inventoried restricted login failed anchor_rights_exact: %+v", reading)
	}
	for _, control := range []struct {
		name, grant, revoke, want string
		caught                    func(membershipAnchorRightsReading) []string
	}{
		{"marker_update", "grant update on pending_membership_generations to " + quoted, "revoke update on pending_membership_generations from " + quoted,
			"pending_membership_generations:UPDATE", func(r membershipAnchorRightsReading) []string { return r.RelationMismatches }},
		{"public_function_execute", "grant execute on function pending_membership_sync_entry() to public", "revoke execute on function pending_membership_sync_entry() from public",
			"pending_membership_sync_entry:EXECUTE", func(r membershipAnchorRightsReading) []string { return r.PublicFunctions }},
	} {
		membershipSQL(t, db, control.grant)
		reading := read(control.name)
		membershipSQL(t, db, control.revoke)
		if reading.exact() || !slices.Contains(control.caught(reading), control.want) {
			t.Fatalf("anchor_rights_exact did not refuse %s by %s: %+v", control.name, control.want, reading)
		}
		t.Logf("anchor_rights_exact refused %s: %+v", control.name, reading)
	}
	if reading := read("restored login"); !reading.exact() {
		t.Fatalf("the restored restricted login failed anchor_rights_exact: %+v", reading)
	}
}

// membershipActiveDeleteRow is the per-isolation rights row of the restricted active-DELETE control.
const membershipActiveDeleteRow = "compatibility-active-delete-control"

// membershipActiveDeleteRecord reads the control's record by its own keys: the agent_secret sources
// with its id, the requests linked to it, the state of its request, and its anchor and active entry.
// A failed read answers the zero record, which no check accepts.
type membershipActiveDeleteRecord struct {
	Sources  int64  `json:"agent_secret_sources"`
	Requests int64  `json:"linked_requests"`
	State    string `json:"request_state"`
	Anchor   bool   `json:"anchor"`
	Computed bool   `json:"anchor_computed"`
	Revision int64  `json:"anchor_revision"`
	Empty    bool   `json:"anchor_intervals_null"`
	Entry    bool   `json:"active_entry"`
}

func membershipActiveDeleteRead(t *testing.T, db *pgx.Conn, id, request string) membershipActiveDeleteRecord {
	t.Helper()
	var r membershipActiveDeleteRecord
	if db.QueryRow(t.Context(), `select (select count(*) from credential_requests where id=$1 and kind='agent_secret'),
 (select count(*) from requests where record_id=$1),
 coalesce((select state from requests where id=$2 and record_id=$1),''),
 a.record_id is not null,coalesce(a.computed,false),coalesce(a.revision,0),
 coalesce(a.stored_pending is null and a.pending is null and a.expired is null,false),
 exists(select 1 from pending_membership_entries where record_id=$1)
 from (select 1) one left join pending_memberships a on a.record_id=$1`, id, request).Scan(&r.Sources, &r.Requests, &r.State, &r.Anchor, &r.Computed, &r.Revision, &r.Empty, &r.Entry) != nil {
		return membershipActiveDeleteRecord{}
	}
	return r
}

// membershipActiveDeleteSnapshot reads every row the control's ending can change, each relation
// filtered on the record's own key: its source without the body and code, its requests without the
// reason and decision detail, its events without the detail and credential id, its dismissal, its
// anchor and active entry, and the current generation row by its primary key. It aggregates no whole
// table, so it stays small on the million-row history clone, and it answers "" when the read fails.
// The caller keeps the text in memory and puts only its digest in evidence.
func membershipActiveDeleteSnapshot(t *testing.T, db *pgx.Conn, id string) string {
	t.Helper()
	var snapshot string
	if db.QueryRow(t.Context(), `select jsonb_build_object(
 'source',(select to_jsonb(c)-'body'-'code' from credential_requests c where c.id=$1),
 'requests',(select jsonb_agg(to_jsonb(r)-'reason'-'decision_detail' order by r.id) from requests r where r.record_id=$1),
 'events',(select jsonb_agg(to_jsonb(e)-'detail'-'credential_id' order by e.id) from credential_request_events e where e.record_id=$1),
 'dismissal',(select to_jsonb(d) from credential_request_dismissals d where d.record_id=$1),
 'anchor',(select to_jsonb(a) from pending_memberships a where a.record_id=$1),
 'entry',(select to_jsonb(n) from pending_membership_entries n where n.record_id=$1),
 'generation',(select to_jsonb(g) from pending_membership_generations g where g.generation=pending_membership_version()))::text`, id).Scan(&snapshot) != nil {
		return ""
	}
	return snapshot
}

// membershipActiveDeleteRights is anchor_rights_exact's reading of the login, and whether the login
// holds the source rights the ending uses: SELECT on the four source relations, which the derivation
// reads, and UPDATE on requests. A failed read answers the zero reading, which no check accepts.
func membershipActiveDeleteRights(t *testing.T, db *pgx.Conn, role string) (membershipAnchorRightsReading, bool) {
	t.Helper()
	reading, err := membershipAnchorRights(t, db, role)
	if err != nil {
		return membershipAnchorRightsReading{}, false
	}
	var source bool
	err = db.QueryRow(t.Context(), `select has_table_privilege($1,'credential_requests','SELECT') and has_table_privilege($1,'requests','SELECT')
 and has_table_privilege($1,'requests','UPDATE') and has_table_privilege($1,'credential_request_events','SELECT')
 and has_table_privilege($1,'credential_request_dismissals','SELECT')`, role).Scan(&source)
	return reading, err == nil && source
}

// membershipActiveDelete is the observation of rights/<iso>/compatibility-active-delete-control: the
// authenticated restricted TCP login ends a real pending agent_secret request through psql, first
// without DELETE on pending_membership_entries, then with only that right restored. Its fields are
// ids, record readings, rights readings, psql's exits and first-ERROR SQLSTATEs, and digests of the
// snapshots; the snapshots themselves stay in memory.
type membershipActiveDelete struct {
	RecordID  string `json:"record_id"`
	RequestID string `json:"request_id"`
	Login     string `json:"restricted_login"`
	Isolation string `json:"transaction_isolation"`

	Before          membershipActiveDeleteRecord  `json:"before"`
	Withheld        membershipAnchorRightsReading `json:"withheld_rights"`
	WithheldSource  bool                          `json:"withheld_source_rights"`
	RefusedExit     int                           `json:"refused_exit"`
	RefusedSQLState string                        `json:"refused_sqlstate"`
	Preserved       bool                          `json:"refusal_preserved_snapshot"`
	BeforeSHA256    string                        `json:"before_snapshot_sha256"`
	RefusedSHA256   string                        `json:"refused_snapshot_sha256"`
	Refused         membershipActiveDeleteRecord  `json:"after_refusal"`

	Restored       membershipAnchorRightsReading `json:"restored_rights"`
	RestoredSource bool                          `json:"restored_source_rights"`
	EndedExit      int                           `json:"ended_exit"`
	EndedSQLState  string                        `json:"ended_sqlstate"`
	Ended          membershipActiveDeleteRecord  `json:"after_ending"`
	Derived        bool                          `json:"derivation_agrees"`
	Lists          bool                          `json:"lists_agree"`

	// ending is the one script both attempts send.
	ending string
}

// membershipActiveDeleteStart requires the record to be one agent_secret source with its one pending
// request, a computed anchor with at least one non-null interval and an active entry.
// Otherwise it stops the test as UNKNOWN before any attempt.
// It builds the ending both attempts send: in one transaction, a guard that the backend is the
// restricted login, over TCP, at the transaction isolation iso names, then the request's real
// terminal UPDATE. A failed guard stops the script with an unlisted SQLSTATE, never 42501.
func membershipActiveDeleteStart(t *testing.T, db *pgx.Conn, role membershipRestricted, iso, id, request string) *membershipActiveDelete {
	t.Helper()
	level := "read committed"
	if iso == "repeatable_read_by_default" {
		level = "repeatable read"
	}
	c := &membershipActiveDelete{RecordID: id, RequestID: request, Login: role.name, Isolation: level, Before: membershipActiveDeleteRead(t, db, id, request)}
	if b := c.Before; b.Sources != 1 || b.Requests != 1 || b.State != "pending" || !b.Anchor || !b.Computed || b.Empty || !b.Entry {
		t.Fatalf("UNKNOWN: the active-delete record is not one pending agent_secret request with a computed anchor and an active entry: %+v", b)
	}
	c.ending = `begin;
do $$ begin if current_user<>'` + role.name + `' or inet_client_addr() is null or current_setting('transaction_isolation')<>'` + level + `' then raise exception 'wrong restricted TCP writer or isolation'; end if; end $$;
update requests set state='denied',decided_at=now(),decided_by='broker' where id='` + request + `';
commit;
`
	return c
}

// refuse withholds only DELETE on pending_membership_entries, reads the login's rights, sends the
// ending and grants the right back at once. A deferred grant restores it when a failure stops refuse
// first, so no later writer runs without it.
func (c *membershipActiveDelete) refuse(t *testing.T, db *pgx.Conn, role membershipRestricted) {
	t.Helper()
	quoted := pgx.Identifier{role.name}.Sanitize()
	membershipSQL(t, db, "revoke delete on pending_membership_entries from "+quoted)
	restored := false
	defer func() {
		if restored {
			return
		}
		ctx, cancel := testdb.DropContext(t)
		defer cancel()
		if _, err := db.Exec(ctx, "grant delete on pending_membership_entries to "+quoted); err != nil {
			t.Errorf("restore the restricted login's active-entry DELETE (SQLSTATE=%s)", membershipSQLState(err))
		}
	}()
	c.Withheld, c.WithheldSource = membershipActiveDeleteRights(t, db, role.name)
	before := membershipActiveDeleteSnapshot(t, db, c.RecordID)
	c.RefusedExit, c.RefusedSQLState = membershipPSQL(t, role.dsn, c.ending)
	membershipSQL(t, db, "grant delete on pending_membership_entries to "+quoted)
	restored = true
	after := membershipActiveDeleteSnapshot(t, db, c.RecordID)
	c.Refused = membershipActiveDeleteRead(t, db, c.RecordID, c.RequestID)
	c.Preserved = before != "" && before == after
	c.BeforeSHA256, c.RefusedSHA256 = membershipTextDigest(before), membershipTextDigest(after)
}

// end reads the login's rights again and sends the same ending. It then reads the record, compares
// its anchor with a fresh derivation, and compares the whole lists, whose legacy predicates cover
// that record.
func (c *membershipActiveDelete) end(t *testing.T, db *pgx.Conn, role membershipRestricted) {
	t.Helper()
	c.Restored, c.RestoredSource = membershipActiveDeleteRights(t, db, role.name)
	c.EndedExit, c.EndedSQLState = membershipPSQL(t, role.dsn, c.ending)
	c.Ended = membershipActiveDeleteRead(t, db, c.RecordID, c.RequestID)
	_ = db.QueryRow(t.Context(), `select coalesce((select (a.stored_pending,a.pending,a.expired,a.dismissed) is not distinct from (d.stored_pending,d.pending,d.expired,d.dismissed) and d.request_count=1
 from pending_memberships a cross join pending_membership_derive(array[$1::text]) d where a.record_id=$1),false)`, c.RecordID).Scan(&c.Derived)
	c.Lists = membershipLists(t, db)
}

// ok is the row's verdict. The withheld reading must differ from the inventory in DELETE on the
// active entries alone, so every other inventoried right is held and anchor DELETE and generation
// writes stay absent. The refusal must be psql's ON_ERROR_STOP exit 3 with SQLSTATE 42501 and leave
// every snapshot row, the pending request and the anchor's intervals, computed flag and revision as
// they were. With exactly the inventory restored, the same ending must exit 0 with no error, deny the
// request, keep the computed anchor with a later revision and all three intervals null, remove the
// active entry, and agree with the derivation and with the lists, whose legacy predicates cover that
// record. No other failure passes for the missing DELETE: a 42501 from another missing right also
// fails the restored ending.
func (c *membershipActiveDelete) ok() bool {
	withheld := c.Withheld
	onlyDelete := slices.Equal(withheld.RelationMismatches, []string{"pending_membership_entries:DELETE"})
	withheld.RelationMismatches = nil
	e := c.Ended
	return onlyDelete && withheld.exact() && c.WithheldSource &&
		c.RefusedExit == 3 && c.RefusedSQLState == "42501" && c.Preserved && c.Refused == c.Before &&
		c.Restored.exact() && c.RestoredSource &&
		c.EndedExit == 0 && c.EndedSQLState == "" && e.Sources == 1 && e.Requests == 1 && e.State == "denied" &&
		e.Anchor && e.Computed && e.Revision > c.Before.Revision && e.Empty && !e.Entry &&
		c.Derived && c.Lists
}

// TestMembershipActiveDeleteRightsRollback runs rights/<iso>/compatibility-active-delete-control's
// control under each isolation default on a small disposable migrated database with the driver's
// stand-in later grant, through membershipPSQL as an authenticated restricted TCP login. Its own
// reads of the database show that the refused ending left the request pending with its anchor
// revision and active entry, and that the login held its inventoried rights again before the second
// attempt. They then show that the restored ending denied the request and removed only the active
// entry, keeping the computed anchor with a later revision and null intervals. It starts no broker.
func TestMembershipActiveDeleteRightsRollback(t *testing.T) {
	t.Parallel()
	for _, iso := range []string{"read_committed", "repeatable_read_by_default"} {
		t.Run(iso, func(t *testing.T) {
			dsn := membershipDefault(t, storetest.URL(t), iso)
			db := membershipConnect(t, dsn)
			membershipSQL(t, db, `create table membership_process_roles(role_name name primary key)`)
			role := membershipRestrictedRole(t, db, dsn)
			membershipSQL(t, db, membershipGrantFile)
			// membershipRaceRecord links its request to an existing enrollment, and a fresh store has none.
			ciphertest.InsertSession(t, db, ada)
			id, request := membershipRaceRecord(t, db, "agent_secret")
			var revision int64
			if err := db.QueryRow(t.Context(), `select a.revision from pending_memberships a
 join pending_membership_entries n on n.record_id=a.record_id join requests r on r.record_id=a.record_id
 where a.record_id=$1 and a.computed and r.id=$2 and r.state='pending'`, id, request).Scan(&revision); err != nil {
				t.Fatalf("the fixture record has no pending request with a computed anchor and an active entry (SQLSTATE=%s)", membershipSQLState(err))
			}
			c := membershipActiveDeleteStart(t, db, role, iso, id, request)
			c.refuse(t, db, role)
			var unchanged bool
			err := db.QueryRow(t.Context(), `select exists(select 1 from requests where id=$2 and record_id=$1 and state='pending' and decided_at is null and decided_by is null)
 and exists(select 1 from pending_memberships where record_id=$1 and computed and revision=$3)
 and exists(select 1 from pending_membership_entries where record_id=$1)
 and not exists(select 1 from credential_request_events where record_id=$1)`, id, request, revision).Scan(&unchanged)
			if err != nil || !unchanged || c.RefusedExit != 3 || c.RefusedSQLState != "42501" {
				t.Fatalf("ending without active-entry DELETE: exit=%d sqlstate=%q unchanged=%t (SQLSTATE=%s); want exit 3, 42501 and the request, anchor and entry unchanged", c.RefusedExit, c.RefusedSQLState, unchanged, membershipSQLState(err))
			}
			if reading, err := membershipAnchorRights(t, db, role.name); err != nil || !reading.exact() {
				t.Fatalf("the refusal left the login without its inventoried rights: %+v (SQLSTATE=%s)", reading, membershipSQLState(err))
			}
			c.end(t, db, role)
			var ended bool
			err = db.QueryRow(t.Context(), `select exists(select 1 from requests where id=$2 and record_id=$1 and state='denied' and decided_by='broker' and decided_at is not null)
 and exists(select 1 from pending_memberships where record_id=$1 and computed and revision>$3 and stored_pending is null and pending is null and expired is null)
 and not exists(select 1 from pending_membership_entries where record_id=$1)`, id, request, revision).Scan(&ended)
			if err != nil || !ended || c.EndedExit != 0 || c.EndedSQLState != "" || !membershipLists(t, db) {
				t.Fatalf("ending with active-entry DELETE restored: exit=%d sqlstate=%q denied_with_retained_anchor=%t (SQLSTATE=%s); want exit 0, no error, the request denied, the computed anchor kept with a later revision and null intervals, no active entry and equal lists", c.EndedExit, c.EndedSQLState, ended, membershipSQLState(err))
			}
			if !c.ok() {
				t.Fatalf("the control refused the run its database shows passing: %+v", c)
			}
			t.Logf("refused exit=%d sqlstate=%q; restored exit=%d; anchor revision %d -> %d", c.RefusedExit, c.RefusedSQLState, c.EndedExit, revision, c.Ended.Revision)
		})
	}
}

// DDL and maintenance source mutations remain owner operations. No restricted
// login gains a source privilege just to make a maintenance row succeed.
func membershipMaintenanceClass(name string) bool {
	return slices.Contains([]string{"source_delete", "event_update_delete", "dismissal_update_delete", "migration_0026_0033_and_maintenance_sql", "direct_fixture_write", "secret_record_without_request"}, name)
}
func (s *membershipSuite) writerClass(t *testing.T, dsn string, db *pgx.Conn, role membershipRestricted, iso, actor, name string) {
	if actor == "compatibility" && !membershipMaintenanceClass(name) {
		// The rollback login executes the source DML itself. An owner-backed
		// broker followed by an unrelated UPDATE cannot prove invoker rights.
		ok := membershipRestrictedWriter(t, db, role, name)
		s.e.judge(t, "rights/"+iso+"/"+actor+"/"+name, ok && membershipLists(t, db),
			map[string]any{"actor_class": "authenticated restricted compatibility source writer", "login": role.name, "source_writer_class": name})
		return
	}
	f := s.fixture
	profiles := membershipBodyConfig(t, f)
	front := s.origin
	binary := "broker"
	if actor == "compatibility" {
		binary = "baseline-broker"
	}
	p := membershipStartBroker(t, f, filepath.Join(s.inputs, "bin", binary), dsn, front.URL, "BROKER_PROFILES_FILE="+profiles)
	front.route(t, p)
	pods := f.pods(t, front.URL)
	launch := pods.LogIn(approvalLauncherService, approvalLauncherAccount)
	pod := pods.Enroll(launch, "membership-writer-"+uuid.NewString(), approvalPodAccount)
	asked := pods.Ask(pod, approvalSecretName)
	if asked.RecordID == nil {
		t.Fatal("native writer did not create a pending source record")
	}
	id, request := *asked.RecordID, asked.RequestID
	authority := "serving image"
	ok := true
	switch name {
	case "record_insert", "old_writer":
		ok = membershipLists(t, db)
	case "request_insert_state_deadline_hold":
		for _, sql := range []string{`update requests set judge_until=now()+interval '1 hour'where id=$1`, `update requests set pending_expires_at=now()-interval '1 hour'where id=$1`, `update requests set judge_until=null,state='expired',decided_at=now()where id=$1`} {
			membershipSQL(t, db, sql, request)
			ok = ok && membershipLists(t, db)
		}
	case "apply_decision_grant", "apply_decision_deny":
		browser := ciphertest.NewBrowser(t, front.URL, brokerTransport, f.issuer)
		browser.SignIn(t, id, map[string]any{"email": ada, "email_verified": true, "hd": ciphertest.SignInDomain})
		browser.Decide(t, id, name == "apply_decision_grant")
		ok = membershipLists(t, db)
	case "machine_terminal_event":
		machineID, code := membershipDevice(t, f, front.URL)
		status, _ := membershipHTTP(t, front.URL, f.dispatchToken(t), "POST", "/v1/credential-requests/"+machineID+"/deny", map[string]string{"approver": ada, "code": code})
		ok = status == 200 && membershipLists(t, db)
	case "rollback":
		before := membershipRevision(t, db, id)
		exit, _ := membershipNative(t, filepath.Join(s.inputs, "bin/driver"), dsn, "rollback", id, request, front.URL)
		var state string
		_ = db.QueryRow(t.Context(), `select state from requests where id=$1`, request).Scan(&state)
		ok = exit == 0 && before == membershipRevision(t, db, id) && state == "pending" && membershipLists(t, db)
	case "cancel_before_deadline", "requests_then_terminal_event_same_record":
		pods.Cancel(pod, request)
		var state string
		var events int
		_ = db.QueryRow(t.Context(), `select state,(select count(*)from credential_request_events where record_id=$2 and event='cancelled')from requests where id=$1`, request, id).Scan(&state, &events)
		ok = state == "cancelled" && events == 1 && membershipLists(t, db)
	case "cancel_at_or_after_deadline", "cancel_null_deadline":
		if name == "cancel_null_deadline" {
			membershipSQL(t, db, `update requests set pending_expires_at=null where id=$1`, request)
		} else {
			membershipSQL(t, db, `update requests set pending_expires_at=now()-interval '1 hour'where id=$1`, request)
		}
		pods.Cancel(pod, request)
		ok = membershipLists(t, db)
	case "dismissal", "dismiss_keeps_stored_pending", "backfill_dismiss_expire_adopt":
		membershipSQL(t, db, `update requests set pending_expires_at=now()-interval '1 hour'where id=$1`, request)
		status, _ := membershipHTTP(t, front.URL, f.dispatchToken(t), "POST", "/v1/credential-requests/"+id+"/dismiss", map[string]string{"approver": ada})
		ok = status == 200 && membershipLists(t, db)
	case "source_delete":
		authority = "existing owner maintenance"
		membershipSQL(t, db, `delete from request_secrets where request_id=$1;`, request)
		membershipSQL(t, db, `delete from requests where id=$1`, request)
		_, refused := db.Exec(t.Context(), `update credential_requests set approver=approver where id=$1`, id)
		machineID, _ := membershipRaceRecord(t, db, "launcher_credential")
		membershipSQL(t, db, `alter table credential_requests disable trigger credential_requests_no_update`)
		membershipSQL(t, db, `delete from credential_requests where id=$1`, machineID)
		membershipSQL(t, db, `alter table credential_requests enable trigger credential_requests_no_update`)
		ok = membershipSQLState(refused) == "P0001" && membershipLists(t, db)
	case "event_update_delete", "dismissal_update_delete", "direct_fixture_write":
		authority = "existing owner maintenance"
		ok = membershipMaintenanceWrites(t, db, id, name) && membershipLists(t, db)
	case "migration_0026_0033_and_maintenance_sql":
		authority = "existing migration login"
		ok = membershipMigrationWriters(t, db, s.e.manifest.Source) && membershipLists(t, db)
	case "exact_judge_boundary", "exact_deadline_boundary":
		ok = membershipBoundaryEquality(t, db, id, request, name)
	case "deny_undecidable":
		membershipStopBroker(t, p)
		p = membershipStartBroker(t, f, filepath.Join(s.inputs, "bin", binary), dsn, front.URL, "BROKER_SIGNIN=off")
		front.route(t, p)
		ok = membershipAwaitState(t, db, request, "denied") && membershipLists(t, db)
	case "broker_moved_end":
		moved := membershipStartBroker(t, f, filepath.Join(s.inputs, "bin", binary), dsn, "http://127.0.0.1:1")
		front.route(t, moved)
		reply := pods.Ask(pod, approvalSecretName)
		ok = reply.RecordID != nil && membershipLists(t, db)
		front.route(t, p)
	case "enrollment_end":
		membershipSQL(t, db, `update enrollments set lease_expires_at=now()-interval '1 hour'where id=$1`, pod.EnrollmentID)
		exit, _ := membershipNative(t, filepath.Join(s.inputs, "bin/driver"), dsn, "enrollment_end", id, request, front.URL)
		var ended bool
		_ = db.QueryRow(t.Context(), `select revoked_at is not null from enrollments where id=$1`, pod.EnrollmentID).Scan(&ended)
		ok = exit == 0 && ended && membershipLists(t, db)
	case "end_pending_requests_idempotent_event", "expire_pending":
		membershipSQL(t, db, `update requests set pending_expires_at=now()-interval '1 hour'where id=$1`, request)
		operation := "request_expire"
		if name == "end_pending_requests_idempotent_event" {
			operation = "end_idempotent"
		}
		exit, _ := membershipNative(t, filepath.Join(s.inputs, "bin/driver"), dsn, operation, id, request, front.URL)
		var state string
		var events int
		_ = db.QueryRow(t.Context(), `select state,(select count(*)from credential_request_events where record_id=$2 and event='expired')from requests where id=$1`, request, id).Scan(&state, &events)
		ok = exit == 0 && state == "expired" && events == 1 && membershipLists(t, db)
	case "secret_record_without_request":
		authority = "existing fixture writer"
		membershipSQL(t, db, `delete from request_secrets where request_id=$1`, request)
		membershipSQL(t, db, `delete from requests where id=$1`, request)
		ok = membershipLists(t, db)
	case "machine_nonterminal_event_ignored":
		authority = "existing supported maintenance SQL"
		machineID, _ := membershipRaceRecord(t, db, "launcher_credential")
		before := membershipRevision(t, db, machineID)
		membershipSQL(t, db, `insert into credential_request_events(record_id,event,actor)values($1,'revoked','broker')`, machineID)
		ok = membershipRevision(t, db, machineID) == before && membershipLists(t, db)
	case "login_device_no_requests_row":
		ok = membershipDeviceLogin(t, f, front.URL, db)
	case "log_judged_handover", "adopt_move_held_keys_unchanged", "immediately_decided_no_record":
		ok = membershipNativeSpecialWriter(t, f, p, front, pods, pod, launch, db, name, id, request)
	default:
		t.Fatal("writer class has no actual operation")
	}
	observed := map[string]any{"actor_class": authority, "binary": binary, "process_pid": p.Cmd.Process.Pid, "record_id": id}
	if name == "migration_0026_0033_and_maintenance_sql" {
		// 0026 never runs after the cutover; history/migration_0026 runs it where it ran.
		observed["migration_0026"] = "history/migration_0026"
	}
	s.e.judge(t, "rights/"+iso+"/"+actor+"/"+name, ok, observed)
	membershipStopBroker(t, p)
}

func membershipRestrictedWriter(t *testing.T, db *pgx.Conn, role membershipRestricted, name string) bool {
	t.Helper()
	writer := membershipConnect(t, role.dsn)
	id := strings.ReplaceAll(uuid.NewString(), "-", "") + strings.ReplaceAll(uuid.NewString(), "-", "")
	request := uuid.NewString()
	var enrollment string
	if db.QueryRow(t.Context(), `select id::text from enrollments limit 1`).Scan(&enrollment) != nil {
		t.Fatal("restricted source writer needs an existing enrollment")
	}
	exec := func(sql string, args ...any) bool {
		tag, err := writer.Exec(t.Context(), sql, args...)
		return err == nil && tag.RowsAffected() > 0 && membershipLists(t, db)
	}
	if name == "immediately_decided_no_record" {
		var before, after int64
		if db.QueryRow(t.Context(), `select count(*)from pending_memberships`).Scan(&before) != nil ||
			!exec(`insert into requests(id,enrollment_id,reason,state,rules_version)values($1,$2,'immediate','granted','v1')`, request, enrollment) ||
			db.QueryRow(t.Context(), `select count(*)from pending_memberships`).Scan(&after) != nil {
			return false
		}
		return before == after
	}
	if name == "machine_terminal_event" || name == "machine_nonterminal_event_ignored" || name == "login_device_no_requests_row" {
		machineID := strings.ReplaceAll(uuid.NewString(), "-", "") + strings.ReplaceAll(uuid.NewString(), "-", "")
		if !exec(`insert into credential_requests(id,kind,approver,body,expires_at)values($1,'launcher_credential','ada@example.com','{}',now()+interval '1 hour')`, machineID) {
			return false
		}
		event := "expired"
		if name == "machine_nonterminal_event_ignored" {
			event = "revoked"
		}
		return name == "login_device_no_requests_row" || exec(`insert into credential_request_events(record_id,event,actor)values($1,$2,'broker')`, machineID, event)
	}
	if !exec(`insert into credential_requests(id,kind,approver,body,expires_at,enrollment_id)values($1,'agent_secret','ada@example.com','{}',now()+interval '1 hour',$2)`, id, enrollment) {
		return false
	}
	if name == "record_insert" {
		return true
	}
	if !exec(`insert into requests(id,enrollment_id,record_id,reason,state,rules_version,pending_expires_at)values($1,$2,$3,'restricted source operation','pending','v1',now()+interval '1 hour')`, request, enrollment, id) {
		return false
	}
	switch name {
	case "old_writer":
		return true
	case "exact_judge_boundary", "exact_deadline_boundary":
		return membershipBoundaryEquality(t, writer, id, request, name) && membershipLists(t, db)
	case "request_insert_state_deadline_hold", "log_judged_handover":
		return exec(`update requests set judge_until=now()+interval '30 minutes'where id=$1`, request) &&
			exec(`update requests set judge_until=null,pending_expires_at=now()-interval '1 hour'where id=$1`, request)
	case "dismissal", "dismiss_keeps_stored_pending", "backfill_dismiss_expire_adopt":
		return exec(`update requests set pending_expires_at=now()-interval '1 hour'where id=$1`, request) &&
			exec(`insert into credential_request_dismissals(record_id,dismissed_by)values($1,'ada@example.com')`, id)
	case "adopt_move_held_keys_unchanged":
		var next string
		if db.QueryRow(t.Context(), `select id::text from enrollments where id<>$1::uuid limit 1`, enrollment).Scan(&next) != nil {
			return false
		}
		return exec(`update requests set enrollment_id=$2 where id=$1`, request, next)
	}
	state := "cancelled"
	switch name {
	case "apply_decision_grant":
		state = "granted"
	case "apply_decision_deny", "deny_undecidable":
		state = "denied"
	case "expire_pending", "end_pending_requests_idempotent_event":
		state = "expired"
	case "rollback", "cancel_before_deadline", "cancel_at_or_after_deadline", "cancel_null_deadline", "requests_then_terminal_event_same_record", "broker_moved_end", "enrollment_end":
		// These source-ending paths all cancel the authoritative request.
	default:
		t.Fatal("restricted writer class has no source DML: ", name)
	}
	if name == "cancel_at_or_after_deadline" || state == "expired" {
		if !exec(`update requests set pending_expires_at=now()-interval '1 hour'where id=$1`, request) {
			return false
		}
	} else if name == "cancel_null_deadline" {
		if !exec(`update requests set pending_expires_at=null where id=$1`, request) {
			return false
		}
	}
	tx, err := writer.Begin(t.Context())
	if err != nil {
		return false
	}
	defer tx.Rollback(t.Context())
	before := membershipRevision(t, db, id)
	_, err = tx.Exec(t.Context(), `update requests set state=$2,decided_at=now(),decided_by='broker'where id=$1`, request, state)
	if err == nil {
		event := state
		if event == "granted" {
			event = "approved"
		}
		_, err = tx.Exec(t.Context(), `insert into credential_request_events(record_id,event,actor)values($1,$2,'broker')on conflict do nothing`, id, event)
		if err == nil && name == "end_pending_requests_idempotent_event" {
			_, err = tx.Exec(t.Context(), `insert into credential_request_events(record_id,event,actor)values($1,$2,'broker')on conflict do nothing`, id, event)
		}
	}
	if err != nil {
		return false
	}
	if name == "rollback" {
		return tx.Rollback(t.Context()) == nil && membershipRevision(t, db, id) == before && membershipLists(t, db)
	}
	return tx.Commit(t.Context()) == nil && membershipRevision(t, db, id) > before && membershipLists(t, db)
}
