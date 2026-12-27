//go:build natslive

package aws_test

import (
	"context"
	"encoding/json"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"
)

type archivePrepared struct {
	source            archiveSource
	database, archive string
	version, tables   int
	schema            string
	restored          archiveDatabaseState
	state             archiveDatabaseState
	required          []archiveCatalogObject
	deferred, bm25    []string
	inventory         []archiveTOCEntry
	lifecycle         archiveLifecyclePlan
}

func archiveDatabaseURL(t *testing.T, d *dataRig, database string) string {
	t.Helper()
	parsed, err := url.Parse(d.login.url)
	require.NoError(t, err)
	parsed.Host = "127.0.0.1:" + d.port
	parsed.Path = "/" + database
	query := parsed.Query()
	query.Set("sslmode", "disable")
	query.Del("sslrootcert")
	parsed.RawQuery = query.Encode()
	return parsed.String()
}

func archiveContainerDatabaseURL(t *testing.T, d *dataRig, database string) string {
	t.Helper()
	parsed, err := url.Parse(d.login.url)
	require.NoError(t, err)
	parsed.Path = "/" + database
	return parsed.String()
}

func archiveConnect(t *testing.T, d *dataRig, database string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), archiveDatabaseURL(t, d, database))
	require.NoError(t, err)
	return conn
}

func archiveExec(t *testing.T, d *dataRig, database, sql string) {
	t.Helper()
	conn := archiveConnect(t, d, database)
	defer conn.Close(context.WithoutCancel(t.Context()))
	_, err := conn.Exec(t.Context(), sql, pgx.QueryExecModeSimpleProtocol)
	require.NoError(t, err, "database=%s SQL=%s", database, sql)
}

func archiveBootstrapDatabase(t *testing.T, d *dataRig, database string) {
	t.Helper()
	code, out := d.runBootstrap(t, database)
	require.Zero(t, code, out)
	archiveRequireOwners(t, d, database)
}

func archivePrepare(t *testing.T, d *dataRig, source archiveSource) archivePrepared {
	t.Helper()
	started := time.Now()
	prepared := archivePrepared{source: source, database: "archive_" + source.role, archive: source.role + ".dump"}
	archiveBootstrapDatabase(t, d, prepared.database)
	migrated, err := archiveDriver(t, d, source, prepared.database, "migrate", archiveLifecyclePlan{})
	require.NoError(t, err)
	var migrations []archiveLifecycleMigration
	require.NoError(t, json.Unmarshal([]byte(migrated), &migrations))
	require.NotEmpty(t, migrations)
	wantVersions := make([]int, len(migrations))
	for i, migration := range migrations {
		wantVersions[i] = migration.Version
		require.Regexp(t, `^[0-9a-f]{64}$`, migration.Checksum)
		require.Regexp(t, `^[0-9a-f]{64}$`, migration.AppliedChecksum)
	}
	t.Logf("source_migrations role=%s revision=%s definitions=%s", source.role, source.revision, strings.TrimSpace(migrated))
	conn := archiveConnect(t, d, prepared.database)
	var versions []int
	rows, err := conn.Query(t.Context(), "select version from schema_migrations order by version")
	require.NoError(t, err)
	versions, err = pgx.CollectRows(rows, pgx.RowTo[int])
	require.NoError(t, err)
	require.Equal(t, wantVersions, versions, "every required and deferred migration must be recorded")
	prepared.version = versions[len(versions)-1]
	require.NoError(t, conn.Close(t.Context()))
	archiveExec(t, d, prepared.database, archiveScratchCreation)
	if source.role == "candidate" {
		archiveExec(t, d, prepared.database, archiveScratchContraction)
	}
	archiveExec(t, d, prepared.database, `insert into projects (key, name, default_assignee) values ('ARCHIVE', 'Archive reconstruction', 'archive@example.invalid');
insert into issues (key, project_key, number, title, created_by, rank) values ('ARCHIVE-1', 'ARCHIVE', 1, 'Archived production-schema row', '{"kind":"user","id":"archive@example.invalid"}', 'a0');
insert into search_items (kind, id, written_at, node_kind, node_id, text, search)
values ('comment', '7d1c1a4e-0000-4000-8000-000000000001', now(), 'comment', '7d1c1a4e-0000-4000-8000-000000000001', 'archived reconstruction search text', to_tsvector('english', 'archived reconstruction search text'));`)
	beforeLifecycle := archiveCatalog(t, d, prepared.database)
	prepared.lifecycle = archivePlanLifecycle(t, d, source, prepared.database)
	prepared.deferred, prepared.bm25 = prepared.lifecycle.Deferred, prepared.lifecycle.BM25
	var kept []archiveCatalogObject
	for _, object := range beforeLifecycle {
		retired := slices.ContainsFunc(prepared.lifecycle.AbsentIndexes, func(name string) bool {
			return object.Kind == "INDEX" && name == object.Schema+"."+object.Name
		})
		if !retired {
			kept = append(kept, object)
		}
	}
	prepared.required = archiveRequiredObjects(kept, prepared.lifecycle)
	_, err = archiveDriver(t, d, source, prepared.database, "prepare", prepared.lifecycle)
	require.NoError(t, err)
	preparedCatalog := archiveCatalog(t, d, prepared.database)
	for _, object := range preparedCatalog {
		if !slices.ContainsFunc(prepared.required, func(required archiveCatalogObject) bool {
			return required.Kind == object.Kind && required.Schema == object.Schema && required.Name == object.Name
		}) {
			prepared.required = append(prepared.required, object)
		}
	}
	prepared.state = archiveReadState(t, d, prepared.database)
	t.Logf("schema role=%s elapsed=%s", source.role, time.Since(started))
	return prepared
}

func archiveComplete(t *testing.T, d *dataRig, prepared archivePrepared) archivePrepared {
	t.Helper()
	started, source := time.Now(), prepared.source
	reference := archiveSchemaReference(t, d, prepared)
	prepared.restored = prepared.state
	prepared.restored.Catalog = archiveCatalog(t, d, reference)
	prepared.schema = archiveSchemaDump(t, d, reference)
	archiveBackup(t, d, prepared.database, prepared.archive)
	prepared.inventory = archiveInventory(t, d, prepared.archive)
	prepared.tables = archiveTableCount(prepared.inventory)
	require.NoError(t, archiveInventoryComplete(prepared.required, prepared.inventory))
	require.True(t, archiveTOCHas(prepared.inventory, "TABLE DATA", "public", "issues"))
	require.True(t, archiveTOCHas(prepared.inventory, "EXTENSION", "-", "btree_gin"))
	for _, extension := range []string{"vector", "pg_textsearch"} {
		require.True(t, archiveTOCHas(prepared.inventory, "EXTENSION", "-", extension))
		require.True(t, archiveTOCHas(prepared.inventory, "COMMENT", "-", "EXTENSION "+extension))
	}
	t.Logf("prepared role=%s revision=%s source_sha256=%s migration_version=%d archive_sha256=%s required_objects=%d TABLE_DATA=%d issues_sentinel=true scratch=%t elapsed=%s", source.role, source.revision, source.digest, prepared.version, archiveDigest(archiveRead(t, filepath.Join(d.root, "work/s3", prepared.archive))), len(prepared.required), prepared.tables, source.role != "candidate", time.Since(started))
	archiveLogState(t, prepared.state)
	return prepared
}

func archiveBackup(t *testing.T, d *dataRig, database, name string) {
	t.Helper()
	saved := d.login
	d.login.url = archiveContainerDatabaseURL(t, d, database)
	code, out := d.backupDump(t, name)
	d.login = saved
	require.Zero(t, code, out)
	require.NoError(t, archiveWarningMissing(out))
	data := archiveRead(t, filepath.Join(d.root, "work/s3", name))
	require.True(t, strings.HasPrefix(string(data), "PGDMP"))
	require.NotContains(t, string(data), archiveWarning)
	t.Logf("production_backup database=%s archive=%s\n%s", database, name, out)
}

func archiveResetTarget(t *testing.T, d *dataRig, candidate archivePrepared) {
	t.Helper()
	d.sql(t, "postgres", "drop database dispatch")
	d.sql(t, "postgres", "create database dispatch with template "+pgx.Identifier{candidate.database}.Sanitize()+" owner "+pgx.Identifier{d.login.username}.Sanitize()+" strategy file_copy")
	code, out := d.runBootstrap(t, "dispatch")
	require.Zero(t, code, out)
	require.False(t, archiveHasScratch(t, d, "dispatch"))
	require.Equal(t, candidate.state, archiveReadState(t, d, "dispatch"))
	t.Logf("initial_target=post_contraction template=%s scratch=false schema_ledger_rows=equal", candidate.database)
}

func archiveHasScratch(t *testing.T, d *dataRig, database string) bool {
	t.Helper()
	return d.sql(t, database, "select to_regclass('public."+archiveScratch+"') is not null") == "t"
}

func archiveRequireOwners(t *testing.T, d *dataRig, database string) {
	t.Helper()
	owners := d.sql(t, database, "select string_agg(extname || ':' || extversion || ':' || extowner::regrole::text, ',' order by extname) from pg_extension where extname in ('vector', 'pg_textsearch')")
	require.Equal(t, "pg_textsearch:1.5.1:"+masterRole+",vector:0.8.7:"+masterRole, owners)
	t.Logf("database=%s administrator_extension_owners=%s", database, owners)
}

func archiveLogRuntime(t *testing.T, d *dataRig) {
	t.Helper()
	t.Logf("runtime_test=%s fixture=loaded_pg17 rendered_dump_image=%s rendered_restore_image=%s execution_inside_image=false binary_source=//bazel/postgres:postgres17_textsearch source_definition=//bazel/postgres/extensions.bzl", t.Name(), d.dump.Image, d.restore.Image)
	t.Logf("restore_script_sha256=%s backup_script_sha256=%s", archiveDigest([]byte(d.restore.Command[0])), archiveDigest([]byte(d.dump.Command[0])))
	sourcePath := archiveRunfile(t, os.Getenv("DISPATCH_ARCHIVE_POSTGRES_SOURCE"))
	t.Logf("postgres_source_definition_sha256=%s", archiveDigest(archiveRead(t, sourcePath)))
	for _, program := range []string{"postgres", "psql", "pg_dump", "pg_restore"} {
		filename := filepath.Join(d.bin, program)
		out, err := exec.CommandContext(t.Context(), filename, "--version").CombinedOutput()
		require.NoError(t, err, "%s", out)
		require.Contains(t, string(out), "17.12")
		t.Logf("program=%s version=%s executable_sha256=%s", program, strings.TrimSpace(string(out)), archiveDigest(archiveRead(t, filename)))
	}
	for _, name := range []string{"postgresql-17.12", "pgvector-0.8.7", "pg_textsearch-1.5.1"} {
		t.Logf("fixture_source_pin=%s", name)
	}
	conn := archiveConnect(t, d, "dispatch")
	defer conn.Close(context.WithoutCancel(t.Context()))
	var attributes struct {
		Login, Superuser, CreateDB, CreateRole, Replication, BypassRLS bool
		Connect, Create, Temporary, OwnsDatabase                       bool
	}
	err := conn.QueryRow(t.Context(), `select rolcanlogin, rolsuper, rolcreatedb, rolcreaterole, rolreplication, rolbypassrls,
  has_database_privilege(current_user, current_database(), 'CONNECT'),
  has_database_privilege(current_user, current_database(), 'CREATE'),
  has_database_privilege(current_user, current_database(), 'TEMPORARY'),
  (select datdba = current_user::regrole from pg_database where datname = current_database())
from pg_roles where rolname = current_user`).Scan(&attributes.Login, &attributes.Superuser, &attributes.CreateDB, &attributes.CreateRole, &attributes.Replication, &attributes.BypassRLS, &attributes.Connect, &attributes.Create, &attributes.Temporary, &attributes.OwnsDatabase)
	require.NoError(t, err)
	require.True(t, attributes.Login)
	require.False(t, attributes.Superuser)
	require.False(t, attributes.CreateDB)
	require.False(t, attributes.CreateRole)
	require.False(t, attributes.Replication)
	require.False(t, attributes.BypassRLS)
	require.True(t, attributes.Connect)
	require.True(t, attributes.Create)
	require.True(t, attributes.OwnsDatabase)
	encoded, err := json.Marshal(attributes)
	require.NoError(t, err)
	t.Logf("bootstrap_login=%s attributes_and_database_privileges=%s", d.login.username, encoded)
	var server string
	require.NoError(t, conn.QueryRow(t.Context(), "select version()").Scan(&server))
	t.Logf("executed_server=%s", server)
	for _, substitution := range []string{
		"aws s3 cp -> test-owned archive files under work/s3",
		"apk add -> no installation; tools are declared Bazel inputs",
		"RDS root certificate path -> test CA; libpq verifies the test server",
		"rendered postgres /bin/sh -> declared BusyBox sh",
		"rendered /bin/bash -> declared Bash",
		"/work,/dump,/tmp/dispatch.*,/tmp/rds-ca-bundle.pem -> isolated test directory",
		"database host/address/port -> isolated loaded PostgreSQL server",
	} {
		t.Logf("substitution=%s", substitution)
	}
	var available string
	require.NoError(t, conn.QueryRow(t.Context(), "select string_agg(name || ':trusted=' || trusted::text, ',' order by name) from pg_available_extension_versions where name in ('vector', 'pg_textsearch') and installed").Scan(&available))
	t.Logf("extension_fixture=%s creation_privilege_refusal_not_established=true", available)
	var adminSuper bool
	require.NoError(t, conn.QueryRow(t.Context(), "select rolsuper from pg_roles where rolname = $1", masterRole).Scan(&adminSuper))
	require.False(t, adminSuper)
}
