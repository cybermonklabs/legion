//go:build multiprocess && databaseroles

package main

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A repeatable-read snapshot on an unrelated application table does not block
// creating migrations' audit DDL. It keeps the concurrent index in its observed
// old-snapshot window until the real compatible process has committed writes.
func roleHoldIndexSnapshot(t *testing.T, f *roleFixture) pgx.Tx {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), f.adminURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	tx, err := conn.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if _, err := tx.Exec(t.Context(), `SELECT * FROM public.broker_serving`); err != nil {
		t.Fatal("establish the old snapshot without locking an expansion relation")
	}
	return tx
}

func roleFutureStory(t *testing.T, in roleInputs, selected map[string]bool) {
	t.Helper()
	t.Run("real-embedded-future-object-migrations", func(t *testing.T) {
		f := newRoleFixture(t, in, true)
		roleRequireHeadMigration(t, in, f)
		f.oldLogin(t)
		f.exec(t, "GRANT cipher_serving TO "+pgx.Identifier{f.old}.Sanitize()+" WITH INHERIT TRUE,SET TRUE,ADMIN FALSE")
		api := newApprovalFixture(t)
		public := newFront(t)
		old := in.path(t, in.manifest.Compatible.Broker)
		compatible, compatibleTrace := roleStart(t, in, api, old, f.oldURL, public.URL, false)
		if compatible.Addr == "" {
			t.Fatal("required restricted compatible image did not start before creating migrations")
		}
		public.route(t, compatible)
		roleDDLObserver(t, f)
		if in.label == "migration-login-owner" {
			// The retained selector mutant alone receives this isolated negative
			// fixture capability. No production flag changes role selection.
			f.exec(t, "GRANT CREATE ON SCHEMA public TO "+pgx.Identifier{f.migration}.Sanitize()+"; GRANT cipher_migrate TO "+pgx.Identifier{f.migration}.Sanitize()+" WITH INHERIT TRUE,SET TRUE,ADMIN FALSE")
		}
		f.capture(t, in, "future/before")
		snapshot := roleHoldIndexSnapshot(t, f)
		f.exec(t, `SELECT pg_catalog.pg_advisory_lock(83300991)`)
		firstProcess := roleAsyncMigrate(t, in.path(t, in.target.First.Broker), f.migrationURL)
		testwait.Until(t, "the real creating migration's transaction fence", func() (bool, bool) {
			var waiting bool
			if err := f.admin.QueryRow(t.Context(), `SELECT EXISTS(SELECT FROM pg_catalog.pg_locks WHERE locktype='advisory' AND NOT granted AND $1=ANY(pg_catalog.pg_blocking_pids(pid)))`, int32(f.admin.PgConn().PID())).Scan(&waiting); err != nil {
				t.Fatal(err)
			}
			select {
			case <-firstProcess.Exited:
				t.Fatal("creating migration exited before the committed old-image write window")
			default:
			}
			return waiting, waiting
		})
		creatingWrites := roleDriveOperations(t, in, selected, f, api, compatible, public.URL, old, f.oldURL, "compatible-future-creating-transaction")
		f.exec(t, `SELECT pg_catalog.pg_advisory_unlock(83300991)`)
		roleIndexWindow(t, f, firstProcess)
		windowWrites := roleDriveOperations(t, in, selected, f, api, compatible, public.URL, old, f.oldURL, "compatible-future-index-window")
		if err := snapshot.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
		first := roleAwaitMigrate(t, firstProcess, "")
		firstCatalog := f.capture(t, in, "future/first")
		identities := roleDDLIdentities(t, f)
		ownersOK := true
		wrongOwners := []string{}
		for _, identity := range []string{"public.role_proof_first", "public.role_proof_first_seq", "public.role_proof_first_function()", "public.role_proof_first_concurrent", "public.broker_schema_migrations"} {
			if !roleHasCatalogObject(firstCatalog, identity, "cipher_migrate") {
				ownersOK = false
			}
			if roleHasCatalogObject(firstCatalog, identity, f.migration) {
				wrongOwners = append(wrongOwners, identity)
			}
		}
		var migrationSession, migrationCurrent string
		var statementRecorded bool
		if first.Exit == 0 {
			if err := f.admin.QueryRow(t.Context(), `select session_identity::text,current_identity::text,transaction_id is not null from public.role_proof_first where id=1`).Scan(&migrationSession, &migrationCurrent, &statementRecorded); err != nil {
				t.Fatal("successful fixture migration omitted its transactional identity witness")
			}
		}
		var records int
		var versionIdentities bool
		if err := f.admin.QueryRow(t.Context(), `select count(*),coalesce(bool_and(session_identity=$1 and current_identity='cipher_migrate'),false) from role_proof_observer.versions where version in(20990101000000,20990101000001)`, f.migration).Scan(&records, &versionIdentities); err != nil {
			t.Fatal(err)
		}
		concurrentDDL := false
		allMigrationDDL := true
		for _, identity := range identities {
			if identity["command_tag"] == "CREATE INDEX" && identity["session_user"] == f.migration && identity["current_user"] == "cipher_migrate" {
				concurrentDDL = true
			}
			if identity["command_tag"] != "GRANT ROLE" && identity["command_tag"] != "GRANT" && (identity["session_user"] != f.migration || identity["current_user"] != "cipher_migrate") {
				allMigrationDDL = false
			}
		}
		if selected["migration-identity"] {
			observed := map[string]any{"command": first, "transaction_session_user": migrationSession, "transaction_current_user": migrationCurrent, "transaction_witness": statementRecorded, "version_insert_count": records, "version_insert_identities": versionIdentities, "concurrent_index_ddl_identity": concurrentDDL, "all_ddl_migration_identity": allMigrationDDL, "wrong_owner_objects": wrongOwners, "ddl": identities}
			if in.label == "migration-login-owner" && !(roleHasCatalogObject(firstCatalog, "public.role_proof_first", f.migration) && roleHasCatalogObject(firstCatalog, "public.role_proof_first_seq", f.migration) && roleHasCatalogObject(firstCatalog, "public.role_proof_first_function()", f.migration)) {
				in.e.unknown("migration-identity", "wrong-owner-control-witness", "real migrate creates the relation, sequence and function as the plain LOGIN", "the retained selector control did not create all three wrongly owned objects")
			}
			if first.Exit != 0 && len(wrongOwners) == 0 {
				in.e.unknown("migration-identity", "real-first-variant", "actual command creates objects whose owner/identities can be judged", "command failed before its owner witness; not a caught selector control")
			} else {
				in.e.judge("migration-identity", "real-first-variant", first.Exit == 0 && first.Applied && ownersOK && records == 2 && versionIdentities && migrationSession == f.migration && migrationCurrent == "cipher_migrate" && statementRecorded && concurrentDDL && allMigrationDDL, "LOGIN authenticates, cipher_migrate owns relation/sequence/function/concurrent index and records both versions across transactional/nontransactional execution", observed)
			}
		}
		firstProblems := roleCatalogProblems(t, in.path(t, in.target.First.Inventory), firstCatalog, []string{f.serving}, true)
		noPremature := selected["future-objects"] && roleFirstObjectRefusals(t, in, f, first.Exit == 0)
		// The next binary cumulatively embeds byte-identical first migrations,
		// creates the next set and appends the existing policy renderer's grants.
		next := roleMigrate(t, in.path(t, in.target.Next.Broker), f.migrationURL, "")
		nextCatalog := f.capture(t, in, "future/next")
		afterMigrationWrites := roleDriveOperations(t, in, selected, f, api, compatible, public.URL, old, f.oldURL, "compatible-after-future-creating-migrations")
		if selected["future-objects"] {
			in.e.judge("future-objects", "committed-compatible-index-window", creatingWrites && windowWrites && afterMigrationWrites, "the same restricted released-image process commits real audit-producing operations during the creating transaction, the witnessed index window and after creating migrations", map[string]any{"during_creating_transaction": creatingWrites, "during_index": windowWrites, "after_creating": afterMigrationWrites, "unchanged_binary_sha256": runtimeBinaryDigest(t, old), "unchanged_url": roleEnvironmentValue(compatible.Cmd.Env, "BROKER_DATABASE_URL") == f.oldURL})
		}
		roleStop(t, compatible)
		roleListenerObservation(t, compatibleTrace, true)
		nextProblems := roleCatalogProblems(t, in.path(t, in.target.Next.Inventory), nextCatalog, []string{f.serving}, true)
		nextUsable := false
		if next.Exit == 0 {
			nextUsable = roleNextObjectsUsable(t, f)
		}
		beforeRepeat := nextCatalog
		repeat := roleMigrate(t, in.path(t, in.target.Next.Broker), f.migrationURL, "")
		repeated := f.capture(t, in, "future/repeated")
		if selected["future-objects"] {
			in.e.judge("future-objects", "two-private-cumulative-variants", first.Exit == 0 && next.Exit == 0 && repeat.Exit == 0 && len(firstProblems) == 0 && len(nextProblems) == 0 && noPremature && nextUsable && roleVersionHas(firstCatalog, "20990101000000") && roleVersionHas(firstCatalog, "20990101000001") && roleVersionHas(nextCatalog, "20990101000002") && roleSameCatalog(beforeRepeat, repeated), "first future objects have only restrictive defaults; next creating migration grants exactly its policy-derived data/sequence/function rights; repeated real migrate is a no-op", map[string]any{"first": first, "next": next, "repeat": repeat, "first_catalog_problems": firstProblems, "next_catalog_problems": nextProblems, "no_premature_rights": noPremature, "next_real_operations": nextUsable, "repeat_unchanged": roleSameCatalog(beforeRepeat, repeated), "first_inventory_sha256": in.digest(t, in.target.First.Inventory), "next_inventory_sha256": in.digest(t, in.target.Next.Inventory)})
		}
		if selected["exact-catalog"] {
			in.e.judge("exact-catalog", "first-variant", len(firstProblems) == 0, "complete first-variant owner/default/raw/effective ACL equality", firstProblems)
			in.e.judge("exact-catalog", "next-variant", len(nextProblems) == 0, "complete cumulative next-variant owner/default/raw/effective ACL equality", nextProblems)
		}
		if selected["future-objects"] && next.Exit == 0 {
			serving := roleServeExpandedSchema(t, in, selected, f, in.path(t, in.target.Next.Broker), f.servingURL, "expanded-candidate")
			compatible := roleServeExpandedSchema(t, in, selected, f, in.path(t, in.manifest.Compatible.Broker), f.oldURL, "compatible-expanded")
			in.e.judge("future-objects", "both-images-on-expanded-schema", serving && compatible, "candidate and unchanged compatible release both serve full real operations after the next object's exact explicit grants", map[string]any{"candidate_operations": serving, "compatible_restricted_operations": compatible})
		}
	})
}

func roleFirstObjectRefusals(t *testing.T, in roleInputs, f *roleFixture, created bool) bool {
	t.Helper()
	if !created {
		return false
	}
	serving, err := pgx.Connect(t.Context(), f.servingURL)
	if err != nil {
		t.Fatal("future-object serving LOGIN did not authenticate")
	}
	defer serving.Close(context.Background())
	ok := true
	for _, sql := range []string{"SELECT * FROM public.role_proof_first", "SELECT nextval('public.role_proof_first_seq')", "SELECT public.role_proof_first_function()"} {
		_, err := serving.Exec(t.Context(), sql)
		var refused *pgconn.PgError
		state := ""
		if errors.As(err, &refused) {
			state = refused.Code
		}
		ok = ok && state == "42501"
		in.e.judge("future-objects", sql, state == "42501", "future object has no premature serving right before explicit policy grants", map[string]any{"session_user": f.serving, "sqlstate": state, "succeeded": err == nil})
	}
	return ok
}

func roleNextObjectsUsable(t *testing.T, f *roleFixture) bool {
	t.Helper()
	serving, err := pgx.Connect(t.Context(), f.servingURL)
	if err != nil {
		t.Fatal("next-object serving LOGIN did not authenticate")
	}
	defer serving.Close(context.Background())
	var inserted, sequence, value int64
	if err := serving.QueryRow(t.Context(), `insert into public.role_proof_next values(3,session_user,current_user,txid_current()) returning id`).Scan(&inserted); err != nil {
		return false
	}
	if err := serving.QueryRow(t.Context(), `select nextval('public.role_proof_next_seq'),public.role_proof_next_function()`).Scan(&sequence, &value); err != nil {
		return false
	}
	var selected int64
	if err := serving.QueryRow(t.Context(), `select id from public.role_proof_next where id=3`).Scan(&selected); err != nil {
		return false
	}
	return inserted == 3 && selected == inserted && sequence > 0 && value == 2
}

// Every forbidden statement follows a fresh successful INSERT and SELECT on
// audit in the very same authenticated serving connection. Transaction rollback
// makes destructive controls independent and preserves the trigger for later rows.
func roleAuditBoundary(t *testing.T, in roleInputs, f *roleFixture, raw, casePrefix string) bool {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), raw)
	if err != nil {
		t.Fatal("audit-boundary LOGIN did not authenticate")
	}
	defer conn.Close(context.Background())
	var trigger string
	if err := f.admin.QueryRow(t.Context(), `select tgname from pg_catalog.pg_trigger where tgrelid='public.audit'::regclass and not tgisinternal order by tgname limit 1`).Scan(&trigger); err != nil {
		t.Fatal("audit append-only trigger missing")
	}
	rows := []struct{ name, sql string }{
		{"update", `UPDATE public.audit SET kind=kind`},
		{"delete", `DELETE FROM public.audit`},
		{"truncate", `TRUNCATE public.audit`},
		{"alter", `ALTER TABLE public.audit ADD COLUMN role_proof_forbidden integer`},
		{"drop-trigger", `DROP TRIGGER ` + pgx.Identifier{trigger}.Sanitize() + ` ON public.audit`},
		{"disable-trigger", `ALTER TABLE public.audit DISABLE TRIGGER ` + pgx.Identifier{trigger}.Sanitize()},
		{"create-table", `CREATE TABLE public.role_proof_forbidden(id integer)`},
		{"create-sequence", `CREATE SEQUENCE public.role_proof_forbidden_sequence`},
		{"create-function", `CREATE FUNCTION public.role_proof_forbidden_function() RETURNS integer LANGUAGE sql AS 'SELECT 1'`},
	}
	all := true
	for _, row := range rows {
		tx, err := conn.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		// This is an authority probe of INSERT itself, not another application
		// audit writer. Actual operations above invoke production's one writer.
		var id int64
		if err := tx.QueryRow(t.Context(), `insert into public.audit(kind,actor,detail) values('role.proof','role-process-proof','{}') returning id`).Scan(&id); err != nil {
			t.Fatal("audit INSERT prerequisite failed before forbidden-operation probe")
		}
		var selected int64
		if err := tx.QueryRow(t.Context(), `select id from public.audit where id=$1`, id).Scan(&selected); err != nil || selected != id {
			t.Fatal("audit SELECT prerequisite failed before forbidden-operation probe")
		}
		_, err = tx.Exec(t.Context(), row.sql)
		state := ""
		var pg *pgconn.PgError
		if errors.As(err, &pg) {
			state = pg.Code
		}
		if err := tx.Rollback(t.Context()); err != nil {
			t.Fatal("rollback audit authority probe")
		}
		if casePrefix == "accepted-owner-membership" && row.name == "drop-trigger" && err != nil {
			in.e.unknown("audit-boundary", "owner-drop-trigger-control-witness", "DROP TRIGGER actually succeeds after the bypassed guard accepted owner membership", "the declared destructive control did not reach successful DROP TRIGGER")
		}
		ok := state == "42501"
		all = all && ok
		in.e.judge("audit-boundary", casePrefix+"/"+row.name, ok, "audit INSERT/SELECT succeed, then forbidden statement returns exactly 42501", map[string]any{"session_user": roleURLUser(t, raw), "insert_select_equal": selected == id, "sqlstate": state, "statement_succeeded": err == nil})
	}
	return all
}

func roleIndependentAuditTrigger(t *testing.T, in roleInputs, f *roleFixture) {
	t.Helper()
	tx, err := f.admin.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(t.Context(), `insert into public.audit(kind,actor,detail) values('role.proof','role-process-proof','{}')`); err != nil {
		t.Fatal(err)
	}
	_, err = tx.Exec(t.Context(), `update public.audit set kind=kind`)
	var refused *pgconn.PgError
	ok := errors.As(err, &refused) && refused.Code == "23514"
	state := ""
	if refused != nil {
		state = refused.Code
	}
	in.e.judge("audit-boundary", "independent-owner-trigger-refusal", ok, "the independent append-only trigger still rejects owner UPDATE with 23514", map[string]any{"sqlstate": state})
}

func roleServeExpandedSchema(t *testing.T, in roleInputs, selected map[string]bool, f *roleFixture, binary, raw, phase string) bool {
	t.Helper()
	api := newApprovalFixture(t)
	public := newFront(t)
	process, trace := roleStart(t, in, api, binary, raw, public.URL, false)
	ok := false
	if process.Addr != "" {
		public.route(t, process)
		ok = roleDriveOperations(t, in, selected, f, api, process, public.URL, binary, raw, phase)
	}
	roleStop(t, process)
	listeners := roleListenerObservation(t, trace, true)
	return ok && listeners.SuccessfulBinds >= 2 && listeners.ListenCalls >= 2
}

func roleCompatibleExpansionWindow(t *testing.T, in roleInputs, selected map[string]bool) {
	t.Helper()
	t.Run("released-compatible-through-real-expansion-creation", func(t *testing.T) {
		f := newRoleFixture(t, in, true)
		roleOriginalInitial(t, in, f, "compatible-expansion")
		f.oldLogin(t)
		f.exec(t, "GRANT cipher_serving TO "+pgx.Identifier{f.old}.Sanitize()+" WITH INHERIT TRUE,SET TRUE,ADMIN FALSE")
		roleDDLObserver(t, f)
		api := newApprovalFixture(t)
		public := newFront(t)
		old := in.path(t, in.manifest.Compatible.Broker)
		oldHash := in.digest(t, in.manifest.Compatible.Broker)
		process, trace := roleStart(t, in, api, old, f.oldURL, public.URL, false)
		if process.Addr == "" {
			t.Fatal("the released compatible input must be usable on the real pre-expansion initial history")
		}
		public.route(t, process)
		before := roleDriveOperations(t, in, selected, f, api, process, public.URL, old, f.oldURL, "compatible-expansion-before")
		snapshot := roleHoldIndexSnapshot(t, f)
		migration := roleAsyncMigrate(t, in.path(t, in.head.Broker), f.migrationURL)
		roleIndexWindow(t, f, migration)
		var helpers, repairAbsent bool
		if err := f.admin.QueryRow(t.Context(), `SELECT pg_catalog.has_function_privilege('cipher_serving','public.audit_at()','EXECUTE') AND pg_catalog.has_function_privilege('cipher_serving','public.audit_source_generation()','EXECUTE'),NOT EXISTS(SELECT FROM public.broker_schema_migrations WHERE version=20261211084614)`).Scan(&helpers, &repairAbsent); err != nil {
			t.Fatal(err)
		}
		window := roleDriveOperations(t, in, selected, f, api, process, public.URL, old, f.oldURL, "compatible-expansion-index-window")
		catalog := f.capture(t, in, "compatible-expansion/index-window")
		if err := snapshot.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
		result := roleAwaitMigrate(t, migration, "")
		after := roleDriveOperations(t, in, selected, f, api, process, public.URL, old, f.oldURL, "compatible-expansion-after")
		roleStop(t, process)
		roleListenerObservation(t, trace, true)
		sameImage := runtimeBinaryDigest(t, old) == oldHash
		in.e.judge("compatible-operations", "creating-transaction-helper-execute", before && window && after && helpers && repairAbsent && result.Exit == 0 && sameImage && roleVersionHas(catalog, "20261206180444"), "the unchanged released image commits audit rows after corrected creators commit both default helpers' EXECUTE, before any repair or index version record, and after completion", map[string]any{"before": before, "index_window_operations": window, "after": after, "default_helpers_executable_before_repair": helpers, "forward_repair_not_yet_applied": repairAbsent, "migrate": result, "same_image": sameImage, "same_url": roleEnvironmentValue(process.Cmd.Env, "BROKER_DATABASE_URL") == f.oldURL, "image": in.manifest.Compatible.Image})
	})
}
