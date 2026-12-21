package store

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// The store package cannot import auditpartitiontest, which imports store. Apply
// the real psql fixture here too, as the separate migration LOGIN, never admin.
func convertPreparedAudit(t *testing.T, f preparedRoleFixture) {
	t.Helper()
	config, err := pgxpool.ParseConfig(f.login(t, "migration_login"))
	if err != nil {
		t.Fatal("parse the prepared fixture migration URL")
	}
	conn := config.ConnConfig
	command := exec.CommandContext(t.Context(), "psql", "-X", "-q", "-v", "ON_ERROR_STOP=1",
		"-c", "set role cipher_migrate", "-c", "set timezone='Pacific/Kiritimati'",
		"-f", "testdata/audit_partition_by_month.sql")
	command.Env = []string{"PATH=" + os.Getenv("PATH"), "PGHOST=" + conn.Host,
		"PGPORT=" + strconv.Itoa(int(conn.Port)), "PGUSER=" + conn.User,
		"PGPASSWORD=" + conn.Password, "PGDATABASE=" + conn.Database, "PGSSLMODE=disable"}
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("canonical migration-LOGIN conversion: %v\n%s", err, output)
	}
}

func partitionedPreparedFixture(t *testing.T) (preparedRoleFixture, *PreparedMigrations) {
	t.Helper()
	f, beforeConversion := migratedRightsFixture(t)
	beforeConversion.Close()
	convertPreparedAudit(t, f)
	// Reopen after conversion: a pre-conversion preflight is no proof that the
	// converted catalog can open an actual guarded operator.
	m, err := OpenPreparedMigrations(t.Context(), f.login(t, "migration_login"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Close)
	if err := CheckDatabaseRights(t.Context(), f.admin, "public"); err != nil {
		t.Fatal(err)
	}
	return f, m
}

func TestPreparedOperatorsAcceptTheCanonicalPartitionedAuditForm(t *testing.T) {
	t.Parallel()
	f, m := partitionedPreparedFixture(t)
	before := completeRoleCatalogSnapshot(t, f.admin)
	if err := m.MigrateAll(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, completeRoleCatalogSnapshot(t, f.admin)) {
		t.Fatal("a prepared converted no-op migration changed catalogs or recorded history")
	}
	serving, err := Open(t.Context(), f.login(t, "serving_login"))
	if err != nil {
		t.Fatal(err)
	}
	defer serving.Close()
	if err := serving.CheckServingAuthority(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := serving.Pool.Exec(t.Context(), `insert into public.audit(kind,actor,detail)
		values('grant.revoked','fixture:canonical-partition','{}')`); err != nil {
		t.Fatal(err)
	}
	pass, err := m.BackfillAuditFacts(t.Context())
	if err != nil || !pass.Complete() || pass.Inserted != 1 {
		t.Fatalf("converted prepared backfill: %+v, %v", pass, err)
	}
	fresh := uuid.New()
	if rotation, err := m.RotateAuditGeneration(t.Context(), fresh); err != nil || rotation.Result != Rotated {
		t.Fatalf("converted prepared generation rotation: %+v, %v", rotation, err)
	}
	var login, current string
	if err := m.store.Pool.QueryRow(t.Context(), `select session_user::text,current_user::text`).Scan(&login, &current); err != nil || login != "migration_login" || current != "cipher_migrate" {
		t.Fatalf("converted execution identity %s/%s, %v", login, current, err)
	}
	// The same maintenance helper creates a later partition with the parent's
	// exact rights and both refusals. Renaming the default proves that discovery
	// follows pg_inherits, not an audit_* naming convention.
	var later, defaultRelation string
	if err := m.store.Pool.QueryRow(t.Context(), `select public.create_audit_month_partition(
		(date_trunc('month',now() at time zone 'UTC')+interval '2 years')::date)::text`).Scan(&later); err != nil {
		t.Fatal(err)
	}
	if err := f.admin.QueryRow(t.Context(), `select partdefid::regclass::text from pg_catalog.pg_partitioned_table
		where partrelid='public.audit'::regclass`).Scan(&defaultRelation); err != nil {
		t.Fatal(err)
	}
	if _, err := m.store.Pool.Exec(t.Context(), "alter table "+defaultRelation+" rename to fixture_unrelated_name"); err != nil {
		t.Fatal(err)
	}
	if _, err := serving.Pool.Exec(t.Context(), "insert into "+later+`(at,kind,actor,detail) values(
		(date_trunc('month',now() at time zone 'UTC') at time zone 'UTC')+interval '2 years',
		'grant.revoked','fixture:later-canonical-partition','{}')`); err != nil {
		t.Fatal(err)
	}
	if err := CheckDatabaseRights(t.Context(), f.admin, "public"); err != nil {
		t.Fatal(err)
	}
	if err := m.MigrateAll(t.Context()); err != nil {
		t.Fatal(err)
	}
	// Today's full scoped writer must handle the form it inventories, without
	// requiring the four helpers on an unconverted creating migration.
	rendered, err := RenderDatabaseRightsMigration()
	if err != nil {
		t.Fatal(err)
	}
	tx, err := m.store.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(t.Context(), string(rendered)); err != nil {
		t.Fatal(err)
	}
	if err := CheckDatabaseRights(t.Context(), tx, "public"); err != nil {
		t.Fatal(err)
	}
}

func TestPreparedOperatorsRejectNoncanonicalPartitionedAuditForms(t *testing.T) {
	t.Parallel()
	for _, defect := range []struct{ name, sql string }{
		{"missing helper", `drop function public.protect_audit_relation(regclass)`},
		{"helper owner", `alter function public.copy_audit_privileges(regclass,regclass) owner to $administrator`},
		{"helper PUBLIC EXECUTE", `grant execute on function public.create_audit_month_partition(date) to public`},
		{"helper serving EXECUTE", `grant execute on function public.partition_audit_by_month(date) to cipher_serving`},
		{"helper SECURITY DEFINER", `alter function public.protect_audit_relation(regclass) security definer`},
		{"helper definition", `alter function public.create_audit_month_partition(date) stable`},
		{"parent owner", `alter table public.audit owner to $administrator`},
		{"parent PUBLIC ACL", `grant select on public.audit to public`},
		{"partition owner", `alter table $partition owner to $administrator`},
		{"partition PUBLIC ACL", `grant insert on $partition to public`},
		{"partition excess serving ACL", `grant update on $partition to cipher_serving`},
		{"partition missing serving ACL", `revoke select on $partition from cipher_serving`},
		{"partition column ACL", `grant update(actor) on $partition to cipher_serving`},
		{"missing parent refusal", `drop trigger audit_append_only on public.audit`},
		{"missing partition refusal", `drop trigger audit_append_only on $partition`},
		{"disabled partition refusal", `alter table $partition disable trigger audit_append_only`},
		{"replica-only partition refusal", `alter table $partition enable replica trigger audit_append_only`},
		{"wrong refusal function", `drop trigger audit_append_only on $partition;
			create trigger audit_append_only before update or delete or truncate on $partition for each statement
			execute function public.refuse_audit_facts_backfill_change()`},
		{"wrong refusal events", `drop trigger audit_append_only on $partition;
			create trigger audit_append_only before delete on $partition for each statement execute function public.refuse_audit_change()`},
		{"missing partition row refusal", `drop trigger audit_append_only_rows on public.audit`},
		{"detached history", `alter table public.audit detach partition $history`},
		{"unrelated partition", `set role cipher_migrate;
			create table public.unrelated_root(id integer) partition by range(id);
			create table public.audit_shaped_name partition of public.unrelated_root for values from (0) to (10); reset role`},
	} {
		t.Run(defect.name, func(t *testing.T) {
			f, m := partitionedPreparedFixture(t)
			var partition, history, administrator string
			if err := f.admin.QueryRow(t.Context(), `select partdefid::regclass::text,current_user::text
				from pg_catalog.pg_partitioned_table where partrelid='public.audit'::regclass`).Scan(&partition, &administrator); err != nil {
				t.Fatal(err)
			}
			if err := f.admin.QueryRow(t.Context(), `select c.oid::regclass::text from pg_catalog.pg_inherits i
				join pg_catalog.pg_class c on c.oid=i.inhrelid where i.inhparent='public.audit'::regclass
				and starts_with(pg_catalog.pg_get_expr(c.relpartbound,c.oid),'FOR VALUES FROM (MINVALUE) TO (')`).Scan(&history); err != nil {
				t.Fatal(err)
			}
			f.exec(t, strings.NewReplacer("$partition", partition, "$history", history,
				"$administrator", pgx.Identifier{administrator}.Sanitize()).Replace(defect.sql))
			before := completeRoleCatalogSnapshot(t, f.admin)
			opened, err := OpenPreparedMigrations(t.Context(), f.login(t, "migration_login"))
			if opened != nil {
				opened.Close()
				t.Fatal("noncanonical converted catalog opened a prepared operator")
			}
			if err == nil {
				t.Fatal("missing read-only prepared-opening refusal")
			}
			if err := m.MigrateAll(t.Context()); err == nil {
				t.Fatal("locked no-pending migration accepted the changed form")
			}
			if err := CheckDatabaseRights(t.Context(), f.admin, "public"); err == nil {
				t.Fatal("terminal census accepted the changed form")
			}
			if !bytes.Equal(before, completeRoleCatalogSnapshot(t, f.admin)) {
				t.Fatal("form refusal changed catalogs, ACLs or recorded history")
			}
		})
	}
}

func TestPreparedOperatorsRejectMixedUnpartitionedAuditHelpers(t *testing.T) {
	t.Parallel()
	f, m := migratedRightsFixture(t)
	// The helper is real fixture text, but the conversion is deliberately not
	// called. This committed half form must be refused, not treated as metadata.
	text, err := os.ReadFile("testdata/audit_partition_by_month.sql")
	if err != nil {
		t.Fatal(err)
	}
	start := bytes.Index(text, []byte("create or replace function protect_audit_relation("))
	if start < 0 {
		t.Fatal("the conversion fixture's first helper was not found")
	}
	end := bytes.Index(text[start:], []byte("$$;"))
	if end < 0 {
		t.Fatal("the conversion fixture's first complete helper was not found")
	}
	f.exec(t, "set role cipher_migrate; "+string(text[start:start+end+3])+" reset role")
	before := completeRoleCatalogSnapshot(t, f.admin)
	opened, err := OpenPreparedMigrations(t.Context(), f.login(t, "migration_login"))
	if opened != nil {
		opened.Close()
		t.Fatal("a mixed unpartitioned/helper form opened")
	}
	if err == nil {
		t.Fatal("the mixed form was not refused")
	}
	if err := m.MigrateAll(t.Context()); err == nil {
		t.Fatal("a mixed form reached a successful migration")
	}
	if !bytes.Equal(before, completeRoleCatalogSnapshot(t, f.admin)) {
		t.Fatal("mixed-form refusal changed catalogs or history")
	}
}

func TestPartitionedRightsFixturePreparationUsesTheCanonicalForm(t *testing.T) {
	t.Parallel()
	f, initial := partitionedPreparedFixture(t)
	initial.Close()
	policy, err := DatabaseRightsPolicy()
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := collectDatabaseRights(t.Context(), f.admin, "public")
	if err != nil {
		t.Fatal(err)
	}
	objects := make(map[string]DatabaseObjectRights, len(policy.Objects))
	for _, object := range policy.Objects {
		objects[objectRightsKey(object.Kind, object.Name, object.Arguments)] = object
	}
	if _, err := (&rightsGuard{policy}).auditForm("public", catalog, objects); err != nil {
		t.Fatal(err)
	}
	// This is an administrator preparation test, not a runtime converter input.
	// The real preparation command must repair all declared roots, helpers and
	// real partitions before any prepared operator can reopen the database.
	// PostgreSQL moves an owned sequence with its table; transfer relations
	// before touching sequences so the setup never tries to split their owners.
	for _, sequences := range []bool{false, true} {
		for _, object := range objects {
			if (object.Kind == "sequence") != sequences {
				continue
			}
			if _, err := f.admin.Exec(t.Context(), "alter "+object.SQLKind()+" "+object.Qualified("public")+" owner to old_login"); err != nil {
				t.Fatal(err)
			}
		}
	}
	fixture := databaseRightsFixture{admin: f.admin, dsn: f.dsn, old: "old_login", migrate: "migration_login", serving: "serving_login"}
	inventory, err := DatabaseRightsJSON()
	if err != nil {
		t.Fatal(err)
	}
	if output, err := fixture.prepare(t, inventory).CombinedOutput(); err != nil {
		t.Fatalf("prepare the complete partitioned fixture: %v\n%s", err, output)
	}
	if err := CheckDatabaseRights(t.Context(), f.admin, "public"); err != nil {
		t.Fatal(err)
	}
	current, err := OpenPreparedMigrations(t.Context(), f.login(t, "migration_login"))
	if err != nil {
		t.Fatal(err)
	}
	defer current.Close()
	if err := current.MigrateAll(t.Context()); err != nil {
		t.Fatal(err)
	}
}
