//go:build multiprocess && databaseroles

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/internal/cipher/store/advisory"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

func roleFreshBootstrapSmoke(t *testing.T, in roleInputs) {
	t.Helper()
	t.Run("permanent-fresh-bootstrap-smoke", func(t *testing.T) {
		// This helper must see a completely fresh database, not one already
		// prepared by newRoleFixture's ordinary bootstrap branch.
		f := newRoleFixture(t, in, false)
		before := f.capture(t, in, "fresh-bootstrap-smoke/before")
		private := t.TempDir()
		if err := os.Chmod(private, 0o700); err != nil {
			t.Fatal(err)
		}
		script := filepath.Join(in.path(t, in.target.Source), "packages/envoy/scripts/testdata/bootstrap-cipher-roles-fixture.test.py")
		cmd := exec.CommandContext(t.Context(), "python3", script, "--admin-dsn-env", "CIPHER_ROLE_SMOKE_ADMIN", "--broker", in.path(t, in.target.Broker), "--out", private)
		cmd.Env = roleDatabaseEnvironment("CIPHER_ROLE_SMOKE_ADMIN=" + f.adminURL)
		result := roleRun(t, cmd, "")
		after := f.capture(t, in, "fresh-bootstrap-smoke/after")
		problems := roleCatalogProblems(t, in.path(t, in.target.Inventory), after, nil, true)
		passed := result.Exit == 0 && strings.Contains(result.text, "bootstrap-cipher-roles-fixture: PostgreSQL smoke passed; caller must drop its fixture database")
		observed := map[string]any{"command_exit": result.Exit, "permanent_smoke_completed": passed, "catalog_problems": problems, "before_objects": len(before.Objects), "after_objects": len(after.Objects), "password_authentication_and_wrong_password_controls": passed, "malformed_and_populated_refusals_unchanged": passed, "distinct_migration_serving_logins_and_memberships": passed, "real_candidate_migrate_and_audit_boundary": passed, "unique_login_cleanup_preserves_fixed_roles_and_schema": passed, "script_sha256": runtimeBinaryDigest(t, script)}
		in.save(t, "fresh-bootstrap-smoke/outcome.json", observed)
		in.e.judge("fresh-bootstrap-smoke", "permanent-smoke-driver", passed && len(problems) == 0, "permanent bootstrap smoke executes on its own SCRAM-authenticated native cluster and fresh database; no private capability files enter evidence", observed)
	})
}

// The setup executable is a retained copy of H's runner with nil census, linked
// only into a separate historical producer. Its six embedded sets contain the
// pinned original SQL, never manufactured migration-history rows.
func roleHistoryProcess(t *testing.T, in roleInputs, f *roleFixture, shape, prefix string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), in.path(t, in.manifest.History.Broker), shape)
	cmd.Env = roleDatabaseEnvironment("BROKER_DATABASE_URL="+f.migrationURL, "CIPHER_ROLE_HEAD="+in.manifest.Head)
	result := roleRun(t, cmd, "")
	in.save(t, prefix+"/setup-"+shape+".json", map[string]any{"command": result, "argv": []string{in.manifest.History.Broker, shape}, "shape": shape, "binary_sha256": in.digest(t, in.manifest.History.Broker), "source_manifest_sha256": in.digest(t, in.manifest.History.Manifest)})
	if result.Exit != 0 || !result.Applied {
		t.Fatal("pinned historical producer did not apply its real setup set; not a caught control")
	}
}

func roleOriginalInitial(t *testing.T, in roleInputs, f *roleFixture, prefix string) {
	t.Helper()
	// Reproduce only the original CONNECT-only prerequisite while executing
	// the exact old initial. No full fixture writer may repair expansion ACLs.
	f.exec(t, "REVOKE CREATE ON DATABASE "+pgx.Identifier{f.database}.Sanitize()+" FROM cipher_migrate,"+pgx.Identifier{f.migration}.Sanitize())
	roleHistoryProcess(t, in, f, "initial", prefix)
	f.exec(t, "GRANT CREATE ON DATABASE "+pgx.Identifier{f.database}.Sanitize()+" TO cipher_migrate,"+pgx.Identifier{f.migration}.Sanitize())
}

func roleHistoryState(t *testing.T, f *roleFixture) map[string]json.RawMessage {
	t.Helper()
	var exists bool
	if err := f.admin.QueryRow(t.Context(), `SELECT to_regclass('public.broker_schema_migrations') IS NOT NULL`).Scan(&exists); err != nil {
		t.Fatal(err)
	}
	if !exists {
		return map[string]json.RawMessage{}
	}
	var data []byte
	if err := f.admin.QueryRow(t.Context(), `select coalesce(jsonb_object_agg(version::text,to_jsonb(v)),'{}'::jsonb) from public.broker_schema_migrations v`).Scan(&data); err != nil {
		t.Fatal("read complete actual migration history")
	}
	var state map[string]json.RawMessage
	if err := json.Unmarshal(data, &state); err != nil {
		t.Fatal(err)
	}
	return state
}

func roleHistoryPreserved(before, after map[string]json.RawMessage) bool {
	for version, row := range before {
		if !bytes.Equal(row, after[version]) {
			return false
		}
	}
	return true
}

func roleNewAppliedChecksums(t *testing.T, in roleInputs, f *roleFixture, variant roleVariant, before map[string]json.RawMessage) bool {
	t.Helper()
	migrations, err := pgmigrate.LoadBuilt(os.DirFS(filepath.Join(in.path(t, variant.Source), "packages/envoy/internal/cipher/store")), "migrations")
	if err != nil {
		t.Fatal("retained migration set does not load")
	}
	after := roleHistoryState(t, f)
	ok := true
	for _, migration := range migrations {
		version := fmt.Sprint(migration.Version)
		if _, exists := before[version]; exists {
			continue
		}
		var row struct {
			Name     string `json:"name"`
			Checksum string `json:"checksum"`
			Applied  string `json:"applied_checksum"`
		}
		if json.Unmarshal(after[version], &row) != nil {
			ok = false
			continue
		}
		identity := migration.RecordedIdentity()
		ok = ok && row.Name == identity.Name && row.Checksum == identity.Checksum && row.Applied == migration.Checksum
	}
	return ok
}

func roleServingSQL(t *testing.T, f *roleFixture, sql string) (string, bool) {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), f.servingURL)
	if err != nil {
		t.Fatal("historical serving LOGIN did not authenticate")
	}
	defer conn.Close(context.Background())
	_, err = conn.Exec(t.Context(), sql)
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		return pg.Code, false
	}
	if err != nil {
		t.Fatal("serving probe failed without a PostgreSQL verdict")
	}
	return "", true
}

func roleHistoryRepair(t *testing.T, in roleInputs) {
	t.Helper()
	variant := in.head.roleVariant
	if in.label == "remove-old-identity-decl" || in.label == "remove-forward-repair" {
		variant = in.target.roleVariant
	}
	for _, shape := range []string{"fresh", "expansion-without-initial", "old-initial-before-corrected-creators", "genuinely-deficient-original-expansion"} {
		t.Run("history-"+shape, func(t *testing.T) {
			f := newRoleFixture(t, in, true)
			prefix := "history/" + shape
			beforeRows := map[string]json.RawMessage{}
			switch shape {
			case "expansion-without-initial":
				roleHistoryProcess(t, in, f, "expansion", prefix)
				beforeRows = roleHistoryState(t, f)
			case "old-initial-before-corrected-creators":
				roleOriginalInitial(t, in, f, prefix)
				beforeRows = roleHistoryState(t, f)
			case "genuinely-deficient-original-expansion":
				roleOriginalInitial(t, in, f, prefix)
				roleHistoryProcess(t, in, f, "deficient", prefix)
				beforeRows = roleHistoryState(t, f)
			}
			before := f.capture(t, in, prefix+"/before")
			denied := map[string]string{}
			helpersRestricted := true
			if shape == "genuinely-deficient-original-expansion" {
				for name, sql := range map[string]string{"generation-helper": "SELECT public.audit_source_generation()", "expansion-select": "SELECT * FROM public.audit_generations", "audit-insert": `INSERT INTO public.audit(kind,actor,detail) VALUES('grant.used','session:process-history-repair','{}')`} {
					state, _ := roleServingSQL(t, f, sql)
					denied[name] = state
				}
				if err := f.admin.QueryRow(t.Context(), `select count(*)=2 and bool_and(not pg_catalog.has_function_privilege('cipher_serving',p.oid,'EXECUTE') and not exists(select from pg_catalog.aclexplode(coalesce(p.proacl,pg_catalog.acldefault('f',p.proowner))) a where a.grantee=0 and a.privilege_type='EXECUTE')) from pg_catalog.pg_proc p where p.oid in('public.audit_at()'::regprocedure,'public.audit_source_generation()'::regprocedure)`).Scan(&helpersRestricted); err != nil {
					t.Fatal(err)
				}
				in.e.judge("history-repair", "deficient-precondition", helpersRestricted && denied["generation-helper"] == "42501" && denied["expansion-select"] == "42501" && denied["audit-insert"] == "42501", "the exact old initial and five unedited expansion files really lack expansion/default-helper serving rights", map[string]any{"sqlstates": denied, "both_helpers_no_public_or_serving_execute": helpersRestricted, "initial": json.RawMessage(beforeRows["20261208034000"])})
			}
			result := roleMigrate(t, in.path(t, variant.Broker), f.migrationURL, "")
			after := f.capture(t, in, prefix+"/after")
			afterRows := roleHistoryState(t, f)
			preserved := roleHistoryPreserved(beforeRows, afterRows)
			checksums := roleNewAppliedChecksums(t, in, f, variant, beforeRows)
			problems := roleCatalogProblems(t, in.path(t, variant.Inventory), after, []string{f.serving}, true)
			operation := false
			if result.Exit == 0 {
				_, generation := roleServingSQL(t, f, "SELECT public.audit_source_generation()")
				_, expansion := roleServingSQL(t, f, "SELECT * FROM public.audit_generations")
				_, inserted := roleServingSQL(t, f, `INSERT INTO public.audit(kind,actor,detail) VALUES('grant.used','session:process-history-repair','{}')`)
				var count int
				if err := f.admin.QueryRow(t.Context(), `select count(*) from public.audit where actor='session:process-history-repair'`).Scan(&count); err != nil {
					t.Fatal(err)
				}
				operation = generation && expansion && inserted && count == 1
			}
			if in.label == "remove-forward-repair" && shape == "genuinely-deficient-original-expansion" {
				state, _ := roleServingSQL(t, f, "SELECT * FROM public.audit_generations")
				in.e.judge("history-repair", "forward-repair-deficient-causal-witness", result.Exit == 0 && state == "", "only the actual forward repair can restore this already-recorded deficient history", map[string]any{"command": result, "same_expansion_select_sqlstate": state, "terminal_names_missing_right": strings.Contains(result.text, "audit_generations") || strings.Contains(result.text, "audit_at") || strings.Contains(result.text, "audit_source_generation")})
			}
			in.save(t, prefix+"/outcome.json", map[string]any{"command": result, "before_rows": beforeRows, "after_rows": afterRows, "new_applied_text_checksums": checksums, "catalog_problems": problems, "same_serving_operations_commit": operation})
			in.e.judge("history-repair", shape, result.Exit == 0 && result.Applied && preserved && checksums && operation && len(problems) == 0, "H repairs real historical catalogs, preserves every original named field including application time, and records true newly applied text", map[string]any{"command": result, "original_rows_preserved": preserved, "new_actual_checksums": checksums, "committed_serving_operations": operation, "catalog_problems": problems, "before_versions": len(before.Versions)})
			if shape == "fresh" && result.Exit == 0 {
				roleHistoryIdentityCases(t, in, f, variant, prefix)
			}
		})
	}
	t.Run("H-refuses-real-already-recorded-mark", func(t *testing.T) {
		f := newRoleFixture(t, in, true)
		roleHistoryProcess(t, in, f, "marks", "history/advanced-mark")
		before := f.capture(t, in, "history/advanced-mark/before")
		result := roleMigrate(t, in.path(t, in.head.Broker), f.migrationURL, "audit_marks")
		after := f.capture(t, in, "history/advanced-mark/after")
		in.e.judge("history-repair", "H-already-applied-audit-marks", roleVersionHas(before, "20261208140615") && result.Exit != 0 && result.NamedDiagnostic && roleSameCatalog(before, after), "shipped pre-mark H refuses the real already-recorded mark identity without ACL or history convergence", map[string]any{"command": result, "catalog_unchanged": roleSameCatalog(before, after)})
	})
}

func roleHistoryIdentityCases(t *testing.T, in roleInputs, f *roleFixture, variant roleVariant, prefix string) {
	t.Helper()
	original := roleHistoryState(t, f)
	f.exec(t, `UPDATE public.broker_schema_migrations SET name=NULL,checksum=NULL,applied_checksum=NULL WHERE version=20261208034000`)
	cleared := roleHistoryState(t, f)
	filled := roleMigrate(t, in.path(t, variant.Broker), f.migrationURL, "")
	after := roleHistoryState(t, f)
	var oldRow, newRow map[string]json.RawMessage
	_ = json.Unmarshal(cleared["20261208034000"], &oldRow)
	_ = json.Unmarshal(after["20261208034000"], &newRow)
	fillOK := filled.Exit == 0 && string(newRow["name"]) == `"20261208034000_database_rights.up.sql"` && string(newRow["checksum"]) == `"a874aa41e0556f770d2e2abc71a29d5e9454bf8a79d2813005977d7685c7a62a"` && string(newRow["applied_checksum"]) == "null"
	for key, value := range oldRow {
		if key != "name" && key != "checksum" {
			fillOK = fillOK && bytes.Equal(value, newRow[key])
		}
	}
	in.e.judge("history-repair", "supported-NULL-name-fill", fillOK, "only name/checksum fill; applied text remains unknown and application time is unchanged", map[string]any{"command": filled, "before": oldRow, "after": newRow})
	for _, defect := range []struct{ name, sql string }{
		{"unrelated-name", `name='20261208034000_unrelated.up.sql'`},
		{"unrelated-checksum", `checksum=repeat('0',64)`},
		{"unrelated-applied-text", `applied_checksum=repeat('0',64)`},
	} {
		f.exec(t, "UPDATE public.broker_schema_migrations SET "+defect.sql+" WHERE version=20261208034000")
		before := f.capture(t, in, prefix+"/"+defect.name+"-before")
		result := roleMigrate(t, in.path(t, variant.Broker), f.migrationURL, "")
		after := f.capture(t, in, prefix+"/"+defect.name+"-after")
		in.e.judge("history-repair", defect.name, result.Exit != 0 && roleSameCatalog(before, after), "unrelated identity or applied-text checksum refuses without a committed change", map[string]any{"command": result, "catalog_unchanged": roleSameCatalog(before, after)})
		var row struct {
			Name, Checksum string
			Applied        *string `json:"applied_checksum"`
		}
		if err := json.Unmarshal(original["20261208034000"], &row); err != nil {
			t.Fatal(err)
		}
		f.exec(t, `UPDATE public.broker_schema_migrations SET name=$1,checksum=$2,applied_checksum=$3 WHERE version=20261208034000`, row.Name, row.Checksum, row.Applied)
	}
}

func roleMarkComposition(t *testing.T, in roleInputs) {
	t.Helper()
	finals := map[string][]byte{}
	for _, candidate := range []struct {
		name    string
		variant roleVariant
	}{{"C-before", in.target.CBefore}, {"C-after", in.target.CAfter}} {
		for _, shape := range []string{"fresh", "original-mark-no-initial", "recorded-initial", "recorded-initial-and-mark"} {
			t.Run(candidate.name+"/"+shape, func(t *testing.T) {
				f := newRoleFixture(t, in, true)
				prefix := "composition/" + candidate.name + "/" + shape
				if strings.HasPrefix(shape, "recorded-initial") {
					roleOriginalInitial(t, in, f, prefix)
				}
				if shape == "original-mark-no-initial" {
					roleHistoryProcess(t, in, f, "marks", prefix)
				}
				if shape == "recorded-initial-and-mark" {
					roleHistoryProcess(t, in, f, "recorded-marks", prefix)
				}
				beforeRows := map[string]json.RawMessage{}
				if shape != "fresh" {
					beforeRows = roleHistoryState(t, f)
				}
				if strings.Contains(shape, "mark") {
					// Reproduce original prepared mark grants with the shared head
					// producer, without adding an invented version record.
					grant := filepath.Join(in.path(t, in.head.CBefore.Source), "packages/envoy/internal/cipher/store/migrations/20261211084613_audit_marks_rights_synth.up.sql")
					data, err := os.ReadFile(grant)
					if err != nil {
						t.Fatal(err)
					}
					f.exec(t, "SET ROLE cipher_migrate; "+string(data)+" RESET ROLE")
				}
				// A trusted-extension member may be owned by the migration role.
				// Give that named type a permitted explicit PUBLIC ACL so a broad
				// owned-type sweep causes an observable out-of-scope ACL write.
				f.exec(t, `CREATE EXTENSION btree_gist WITH SCHEMA public; ALTER TYPE public.gbtreekey4 OWNER TO cipher_migrate; GRANT USAGE ON TYPE public.gbtreekey4 TO PUBLIC`)
				before := f.capture(t, in, prefix+"/before")
				result := roleMigrate(t, in.path(t, candidate.variant.Broker), f.migrationURL, "")
				after := f.capture(t, in, prefix+"/after")
				typacl := roleNamedTypePreserved(before, after, "public.gbtreekey4") && roleNamedTypePreserved(before, after, "public.gbtreekey8")
				if in.label == "stale-premark-snapshot" && result.Exit != 0 && !strings.Contains(result.text, "audit_marks in stale pre-mark snapshot") {
					in.e.unknown("mark-composition", prefix+"/stale-control-cause", "false unknown-mark refusal from the stale historical writer", "candidate refused for an unrelated reason")
				}
				if in.label == "broad-type-sweep" && result.Exit != 0 {
					in.e.unknown("mark-composition", prefix+"/type-control-cause", "the broad type sweep commits and changes the named extension's raw ACL", "candidate refused before the declared raw-ACL preservation assertion")
				}
				in.e.judge("mark-composition", prefix+"/type-snapshot-scope", result.Exit == 0 && typacl, "named btree_gist extension types keep nullable or explicit raw typacl byte-identical; historical writers never change an out-of-scope type ACL", map[string]any{"raw_typacl_preserved": typacl, "committed_out_of_scope_type_acl_write": result.Exit == 0 && !typacl})
				problems := roleCatalogProblems(t, in.path(t, candidate.variant.Inventory), after, []string{f.serving}, true)
				rowsOK := roleHistoryPreserved(beforeRows, roleHistoryState(t, f))
				checksums := roleNewAppliedChecksums(t, in, f, candidate.variant, beforeRows)
				operations := false
				if result.Exit == 0 {
					operations = roleMarkOperations(t, in, f, prefix)
				}
				normalized := roleNormalizedRights(after)
				if finals[candidate.name] == nil && result.Exit == 0 {
					finals[candidate.name] = normalized
				}
				same := finals[candidate.name] != nil && bytes.Equal(finals[candidate.name], normalized)
				in.save(t, prefix+"/outcome.json", map[string]any{"candidate": candidate.name, "shipped_H": false, "command": result, "catalog_problems": problems, "original_rows_preserved": rowsOK, "new_applied_text_checksums": checksums, "named_extension_raw_typacl_unchanged": typacl, "normalized_final_rights": json.RawMessage(normalized)})
				in.e.judge("mark-composition", candidate.name+"/"+shape, result.Exit == 0 && result.Applied && rowsOK && checksums && operations && typacl && len(problems) == 0 && same, "test-built candidate composes scoped snapshots with real mark histories, exact final rights and byte-identical named extension typacl", map[string]any{"command": result, "rows_preserved": rowsOK, "checksums": checksums, "mark_privilege_effects": operations, "raw_typacl_preserved": typacl, "catalog_problems": problems, "same_normalized_final_catalog": same})
			})
		}
	}
	in.e.judge("mark-composition", "C-before-C-after-final-catalog-equality", len(finals["C-before"]) > 0 && bytes.Equal(finals["C-before"], finals["C-after"]), "both synthetic orderings have identical complete normalized final object/owner/raw/effective/default ACL catalogs; only intentional history differs", map[string]any{"C-before_sha256": exportDigest(finals["C-before"]), "C-after_sha256": exportDigest(finals["C-after"])})
}

func roleNamedTypePreserved(before, after roleCatalog, identity string) bool {
	for _, a := range before.Objects {
		if a.Identity != identity || a.Extension != "btree_gist" || !a.ExtensionSafe {
			continue
		}
		for _, b := range after.Objects {
			if b.Identity == identity && b.Extension == "btree_gist" && b.ExtensionSafe {
				if a.RawTypACL == nil {
					return b.RawTypACL == nil
				}
				return b.RawTypACL != nil && *a.RawTypACL == *b.RawTypACL
			}
		}
	}
	return false
}

func roleNormalizedRights(catalog roleCatalog) []byte {
	var effective []map[string]any
	for _, right := range catalog.Effective {
		if right.Identity == "cipher_serving" {
			effective = append(effective, map[string]any{"object": right.Object, "kind": right.Kind, "privilege": right.Privilege, "allowed": right.Allowed})
		}
	}
	data, _ := json.Marshal(map[string]any{"objects": catalog.Objects, "extra_objects": catalog.ExtraObjects, "effective": effective, "defaults": catalog.Defaults, "columns": catalog.Columns, "constraints": catalog.Constraints, "triggers": catalog.Triggers, "indexes": catalog.Indexes, "functions": catalog.Functions, "dependencies": catalog.Dependencies, "extensions": catalog.Extensions})
	return data
}

func roleMarkOperations(t *testing.T, in roleInputs, f *roleFixture, prefix string) bool {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), f.servingURL)
	if err != nil {
		t.Fatal("mark serving LOGIN did not authenticate")
	}
	defer conn.Close(context.Background())
	if _, err := conn.Exec(t.Context(), `INSERT INTO public.audit_marks(marked_at,marker_xid,source_generation) VALUES('2000-01-01',pg_current_xact_id(),public.audit_source_generation())`); err != nil {
		return false
	}
	var rows int
	if err := conn.QueryRow(t.Context(), `SELECT count(*) FROM public.audit_marks WHERE marked_at='2000-01-01'`).Scan(&rows); err != nil || rows != 1 {
		return false
	}
	ok := true
	for _, probe := range []struct{ name, sql string }{{"update", `UPDATE public.audit_marks SET marked_at=marked_at`}, {"truncate", `TRUNCATE public.audit_marks`}, {"alter", `ALTER TABLE public.audit_marks ADD COLUMN forbidden integer`}} {
		tx, err := conn.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		_, err = tx.Exec(t.Context(), probe.sql)
		var pg *pgconn.PgError
		state := ""
		if errors.As(err, &pg) {
			state = pg.Code
		}
		_ = tx.Rollback(t.Context())
		ok = ok && state == "42501"
		in.e.judge("mark-composition", prefix+"/"+probe.name, state == "42501", "unauthorized mark operation returns exactly 42501", map[string]any{"sqlstate": state, "succeeded": err == nil})
	}
	tag, err := conn.Exec(t.Context(), `DELETE FROM public.audit_marks WHERE marked_at='2000-01-01'`)
	var remaining int
	if err := f.admin.QueryRow(t.Context(), `SELECT count(*) FROM public.audit_marks WHERE marked_at='2000-01-01'`).Scan(&remaining); err != nil {
		t.Fatal(err)
	}
	return ok && err == nil && tag.RowsAffected() == 1 && remaining == 0
}

func roleAsyncMigrate(t *testing.T, binary, raw string) *cmdtest.Process {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), binary, migrateCommand)
	cmd.Env = roleDatabaseEnvironment("BROKER_DATABASE_URL=" + raw)
	return cmdtest.Start(t, "real-locked-census-migrate", cmd)
}

func roleAwaitMigrate(t *testing.T, process *cmdtest.Process, diagnostic string) roleCommandResult {
	t.Helper()
	testwait.Receive(t, "real migrate's terminal process verdict", process.Exited)
	return roleCommandObservation(t, process.Cmd.ProcessState.ExitCode(), process.Output.String(), diagnostic)
}

func roleIndexWindow(t *testing.T, f *roleFixture, process *cmdtest.Process) {
	t.Helper()
	testwait.Until(t, "the real concurrent-index process window", func() (bool, bool) {
		var building bool
		if err := f.admin.QueryRow(t.Context(), `SELECT EXISTS(SELECT FROM pg_catalog.pg_stat_progress_create_index WHERE datid=(SELECT oid FROM pg_catalog.pg_database WHERE datname=current_database()))`).Scan(&building); err != nil {
			t.Fatal(err)
		}
		select {
		case <-process.Exited:
			if !building {
				t.Fatal("migrate exited before its required concurrent-index window")
			}
		default:
		}
		return building, building
	})
}

func roleCensusPlacement(t *testing.T, in roleInputs) {
	t.Helper()
	target := in.head
	if in.label == "remove-production-census" {
		target = in.target
	}
	t.Run("locked-census-before-identity-DDL", func(t *testing.T) {
		f := newRoleFixture(t, in, true)
		f.exec(t, `SET ROLE cipher_migrate; CREATE TABLE public.broker_schema_migrations(version integer PRIMARY KEY,applied_at timestamptz NOT NULL DEFAULT now()); RESET ROLE`)
		hold, err := f.admin.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer hold.Rollback(context.Background())
		if err := advisory.Xact(t.Context(), hold, advisory.Migrate()); err != nil {
			t.Fatal(err)
		}
		watch, err := pgx.Connect(t.Context(), f.adminURL)
		if err != nil {
			t.Fatal(err)
		}
		defer watch.Close(context.Background())
		process := roleAsyncMigrate(t, in.path(t, target.Broker), f.migrationURL)
		testwait.Until(t, "real migrate after preflight to wait on the production migration lock", func() (bool, bool) {
			var waiting bool
			if err := watch.QueryRow(t.Context(), `SELECT EXISTS(SELECT FROM pg_catalog.pg_locks WHERE locktype='advisory' AND NOT granted AND $1=ANY(pg_catalog.pg_blocking_pids(pid)))`, int32(f.admin.PgConn().PID())).Scan(&waiting); err != nil {
				t.Fatal(err)
			}
			select {
			case <-process.Exited:
				t.Fatal("real migration did not reach its locked census placement")
			default:
			}
			return waiting, waiting
		})
		if _, err := watch.Exec(t.Context(), `SET ROLE cipher_migrate; CREATE TABLE public.role_proof_locked_unlisted(id integer); RESET ROLE`); err != nil {
			t.Fatal(err)
		}
		// The lock holder's connection is busy in its transaction; capture uses
		// its own psql observer and must not borrow that connection.
		observer := *f
		observer.admin = watch
		before := observer.capture(t, in, "census/locked/before")
		if err := hold.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
		result := roleAwaitMigrate(t, process, "role_proof_locked_unlisted")
		after := f.capture(t, in, "census/locked/after")
		in.e.judge("census-placement", "locked-before-identity-DDL", result.Exit != 0 && result.NamedDiagnostic && roleSameCatalog(before, after), "the locked production census sees drift planted after preflight before any identity DDL, ACL or history write", map[string]any{"command": result, "catalog_unchanged": roleSameCatalog(before, after)})
	})
	for _, defect := range []struct{ name, sql, diagnostic string }{
		{"table", `SET ROLE cipher_migrate; CREATE TABLE public.role_proof_unlisted(id integer); RESET ROLE`, "role_proof_unlisted"},
		{"routine", `SET ROLE cipher_migrate; CREATE FUNCTION public.role_proof_unlisted() RETURNS integer LANGUAGE sql AS 'SELECT 1'; RESET ROLE`, "role_proof_unlisted"},
		{"type", `SET ROLE cipher_migrate; CREATE TYPE public.role_proof_unlisted AS ENUM ('one'); RESET ROLE`, "role_proof_unlisted"},
		{"operator", `SET ROLE cipher_migrate; CREATE OPERATOR public.=== (LEFTARG=integer,RIGHTARG=integer,FUNCTION=pg_catalog.int4eq); RESET ROLE`, "==="},
		{"collation", `SET ROLE cipher_migrate; CREATE COLLATION public.role_proof_unlisted FROM pg_catalog."C"; RESET ROLE`, "role_proof_unlisted"},
		{"cast", `CREATE CAST (public.audit AS text) WITH INOUT`, "cast"},
		{"unnamed-extension", `SET ROLE cipher_migrate; CREATE TYPE public.role_proof_unlisted AS ENUM ('one'); RESET ROLE; ALTER EXTENSION btree_gist ADD TYPE public.role_proof_unlisted`, "role_proof_unlisted"},
		{"bad-helper", `ALTER FUNCTION public.audit_source_generation() SET search_path=public,pg_catalog,pg_temp`, "audit_source_generation"},
		{"bad-metadata", `CREATE SCHEMA database_switch AUTHORIZATION cipher_migrate; REVOKE ALL ON SCHEMA database_switch FROM PUBLIC`, "deployment metadata"},
	} {
		t.Run("no-pending-census-"+defect.name, func(t *testing.T) {
			f := newRoleFixture(t, in, true)
			roleRequireHeadMigration(t, in, f)
			if defect.name == "unnamed-extension" {
				f.exec(t, `CREATE EXTENSION btree_gist WITH SCHEMA public`)
			}
			f.exec(t, defect.sql)
			before := f.capture(t, in, "census/no-pending-"+defect.name+"/before")
			result := roleMigrate(t, in.path(t, target.Broker), f.migrationURL, defect.diagnostic)
			after := f.capture(t, in, "census/no-pending-"+defect.name+"/after")
			in.e.judge("census-placement", "no-pending-"+defect.name, result.Exit != 0 && result.NamedDiagnostic && roleSameCatalog(before, after), "real no-pending migrate refuses named current-policy drift before a committed change", map[string]any{"command": result, "catalog_unchanged": roleSameCatalog(before, after)})
		})
	}
	t.Run("transactional-prefix-rollback-before-index", func(t *testing.T) {
		f := newRoleFixture(t, in, true)
		roleRequireHeadMigration(t, in, f)
		before := f.capture(t, in, "census/prefix/before")
		result := roleMigrate(t, in.path(t, target.Census["prefix"].Broker), f.migrationURL, "role_proof_unlisted")
		after := f.capture(t, in, "census/prefix/after")
		in.e.judge("census-placement", "prefix-rollback", result.Exit != 0 && result.NamedDiagnostic && roleSameCatalog(before, after), "unsafe transactional prefix rolls back its DDL/history before the concurrent index can start", map[string]any{"command": result, "whole_prefix_unchanged": roleSameCatalog(before, after), "index_started": roleHasCatalogObject(after, "public.role_proof_window_index", "cipher_migrate")})
	})
	for _, shape := range []string{"window-next", "terminal"} {
		t.Run("census-"+shape, func(t *testing.T) {
			f := newRoleFixture(t, in, true)
			roleRequireHeadMigration(t, in, f)
			before := f.capture(t, in, "census/"+shape+"/before")
			beforeRows := roleHistoryState(t, f)
			holder, err := pgx.Connect(t.Context(), f.adminURL)
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Close(context.Background())
			tx, err := holder.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.Background())
			if _, err := tx.Exec(t.Context(), `INSERT INTO public.audit(kind,actor,detail) VALUES('grant.used','fixture:index-window-holder','{}')`); err != nil {
				t.Fatal(err)
			}
			process := roleAsyncMigrate(t, in.path(t, target.Census[shape].Broker), f.migrationURL)
			roleIndexWindow(t, f, process)
			diagnostic := "role_proof_required"
			if shape == "window-next" {
				f.exec(t, `SET ROLE cipher_migrate; CREATE TABLE public.role_proof_window_drift(id integer); RESET ROLE`)
				diagnostic = "role_proof_window_drift"
			}
			if err := tx.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			result := roleAwaitMigrate(t, process, diagnostic)
			_ = f.capture(t, in, "census/"+shape+"/after")
			afterRows := roleHistoryState(t, f)
			sameRows := roleHistoryPreserved(beforeRows, afterRows) && len(beforeRows) == len(afterRows)
			var indexOID uint32
			var valid bool
			if err := f.admin.QueryRow(t.Context(), `SELECT indexrelid,indisvalid AND indisready AND indislive FROM pg_catalog.pg_index WHERE indexrelid=to_regclass('public.role_proof_window_index')`).Scan(&indexOID, &valid); err != nil {
				t.Fatal("window proof requires its actual completed rights-neutral index residue")
			}
			if shape == "window-next" {
				f.exec(t, `DROP TABLE public.role_proof_window_drift`)
			}
			residue := f.capture(t, in, "census/"+shape+"/residue")
			onlyIndex := roleOnlyIndexResidue(before, residue, "public.role_proof_window_index")
			in.e.judge("census-placement", shape+"-recheck", result.Exit != 0 && result.NamedDiagnostic && sameRows && valid && onlyIndex, "nontransactional recheck/final expected-set refusal records no further version or rights writes; only the explicitly allowed valid rights-neutral index remains", map[string]any{"command": result, "history_unchanged": sameRows, "allowed_index": "public.role_proof_window_index", "index_valid": valid, "only_allowed_index_residue": onlyIndex})
			// Retry with the safe same-index set, not the deliberately missing
			// terminal policy root, and prove both residue reuse and no-op repeat.
			retry := roleMigrate(t, in.path(t, in.head.Census["window"].Broker), f.migrationURL, "")
			final := f.capture(t, in, "census/"+shape+"/safe")
			repeat := roleMigrate(t, in.path(t, in.head.Census["window"].Broker), f.migrationURL, "")
			repeated := f.capture(t, in, "census/"+shape+"/repeated")
			var retained uint32
			if err := f.admin.QueryRow(t.Context(), `SELECT to_regclass('public.role_proof_window_index')::oid`).Scan(&retained); err != nil {
				t.Fatal(err)
			}
			in.e.judge("census-placement", shape+"-safe-repeat", retry.Exit == 0 && repeat.Exit == 0 && retained == indexOID && roleSameCatalog(final, repeated), "safe retry retains the explicitly allowed index and safe repeated real migrate leaves the final catalog unchanged", map[string]any{"retry": retry, "repeat": repeat, "index_identity_preserved": retained == indexOID, "repeat_catalog_unchanged": roleSameCatalog(final, repeated)})
		})
	}
}

func roleOnlyIndexResidue(before, after roleCatalog, identity string) bool {
	if !roleHasCatalogObject(after, identity, "cipher_migrate") {
		return false
	}
	// Filter only the declared index's catalog entries. ACLs, owners, defaults,
	// role paths, helper bodies and full migration history remain compared.
	objects := after.Objects[:0:0]
	for _, object := range after.Objects {
		if object.Identity != identity {
			objects = append(objects, object)
		}
	}
	after.Objects = objects
	indexes := after.Indexes[:0:0]
	for _, index := range after.Indexes {
		if index.Identity != identity {
			indexes = append(indexes, index)
		}
	}
	after.Indexes = indexes
	dependencies := after.Dependencies[:0:0]
	for _, raw := range after.Dependencies {
		var dependency struct {
			Object string `json:"object"`
		}
		if json.Unmarshal(raw, &dependency) != nil || dependency.Object != identity {
			dependencies = append(dependencies, raw)
		}
	}
	after.Dependencies = dependencies
	columns := after.Columns[:0:0]
	for _, raw := range after.Columns {
		var column struct {
			Relation string `json:"relation"`
		}
		if json.Unmarshal(raw, &column) != nil || column.Relation != identity {
			columns = append(columns, raw)
		}
	}
	after.Columns = columns
	after.CreationSQLSHA256 = before.CreationSQLSHA256
	return roleSameCatalog(before, after)
}
