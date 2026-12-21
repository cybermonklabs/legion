package store

import (
	"bytes"
	"context"
	"net/url"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

func testServingAuthorityMatrix(t *testing.T) {
	for _, row := range []struct {
		name, setup, diagnostic, startupRole, startupOptions string
	}{
		{name: "safe prepared LOGIN"},
		{name: "inert owner membership", setup: `grant cipher_migrate to serving_login with inherit false,set false,admin false`},
		{name: "safe authentication only", setup: `create role rds_iam nologin; grant rds_iam to serving_login with inherit true,set false,admin false`},
		{name: "unrelated privileged account", setup: `create role unrelated_admin superuser nologin`},
		{name: "inert ADMIN role", setup: `create role inert_admin_target; grant inert_admin_target to serving_login with admin true,inherit false,set false`},
		{name: "INHERIT then SET is inert", setup: `create role bridge; grant bridge to serving_login with inherit true,set false; grant cipher_migrate to bridge with inherit false,set true`},
		{name: "ADMIN behind no-option hop is inert", setup: `create role bridge; grant bridge to serving_login with inherit false,set false,admin false; grant cipher_migrate to bridge with inherit false,set false,admin true`},
		{name: "unreachable ADMIN hop", setup: `create role bridge; grant cipher_migrate to bridge with inherit false,set false,admin true`},
		{name: "inherited attribute is not a selectable identity", setup: `create role attribute_parent createrole; grant attribute_parent to serving_login with inherit true,set false,admin false`},
		{name: "direct SUPERUSER", setup: `alter role serving_login superuser`, diagnostic: "SUPERUSER"},
		{name: "direct CREATEROLE", setup: `alter role serving_login createrole`, diagnostic: "CREATEROLE"},
		{name: "direct BYPASSRLS", setup: `alter role serving_login bypassrls`, diagnostic: "BYPASSRLS"},
		{name: "SET CREATEROLE", setup: `create role attribute_parent createrole; grant attribute_parent to serving_login with inherit false,set true`, diagnostic: "attribute_parent"},
		{name: "ADMIN CREATEROLE recovery", setup: `create role attribute_parent createrole; grant attribute_parent to serving_login with inherit false,set false,admin true`, diagnostic: "attribute_parent"},
		{name: "INHERIT owner", setup: `grant cipher_migrate to serving_login with inherit true,set false`, diagnostic: "CREATE"},
		{name: "SET owner", setup: `grant cipher_migrate to serving_login with inherit false,set true`, diagnostic: "cipher_migrate"},
		{name: "ADMIN owner recovery", setup: `grant cipher_migrate to serving_login with inherit false,set false,admin true`, diagnostic: "cipher_migrate"},
		{name: "SET then INHERIT owner", setup: `create role bridge; grant bridge to serving_login with inherit false,set true; grant cipher_migrate to bridge with inherit true,set false`, diagnostic: "bridge"},
		{name: "inherited ADMIN owner recovery", setup: `create role bridge; grant bridge to serving_login with inherit true,set false; grant cipher_migrate to bridge with inherit false,set false,admin true`, diagnostic: "cipher_migrate"},
		{name: "SET then ADMIN owner recovery", setup: `create role bridge; grant bridge to serving_login with inherit false,set true; grant cipher_migrate to bridge with inherit false,set false,admin true`, diagnostic: "cipher_migrate"},
		{name: "transitive ADMIN recovery", setup: `create role bridge; create role recovered; grant bridge to serving_login with inherit true,set false; grant recovered to bridge with inherit false,set false,admin true; grant cipher_migrate to recovered with inherit false,set false,admin true`, diagnostic: "cipher_migrate"},
		{name: "NOINHERIT login explicit inheritable grant", setup: `alter role serving_login noinherit; grant cipher_migrate to serving_login with inherit true,set false`, diagnostic: "CREATE"},
		{name: "two grantors preserve the inheritable row", setup: `create role grantor_one; create role grantor_two; grant cipher_migrate to grantor_one,grantor_two with inherit false,set false,admin true; grant cipher_migrate to serving_login with inherit false,set false,admin false granted by grantor_one; grant cipher_migrate to serving_login with inherit true,set false,admin false granted by grantor_two`, diagnostic: "CREATE"},
		{name: "session_user remains authoritative", setup: `create role runtime_inert; grant usage on schema public to runtime_inert; grant runtime_inert to serving_login with inherit false,set true; grant cipher_migrate to serving_login with inherit false,set true`, startupRole: "runtime_inert", diagnostic: "cipher_migrate"},
		{name: "cloud provider inherited authority", setup: `create role cloudsqlsuperuser nologin; grant cloudsqlsuperuser to serving_login with inherit true,set false`, diagnostic: "cloudsqlsuperuser"},
		{name: "RDS provider SET authority", setup: `create role rds_superuser nologin; grant rds_superuser to serving_login with inherit false,set true`, diagnostic: "rds_superuser"},
		{name: "write all data", setup: `grant pg_write_all_data to serving_login with inherit true,set false`, diagnostic: "pg_write_all_data"},
		{name: "server program execution", setup: `grant pg_execute_server_program to serving_login with inherit true,set false`, diagnostic: "pg_execute_server_program"},
		{name: "PUBLIC schema CREATE", setup: `grant create on schema public to public`, diagnostic: "CREATE on schema public"},
		{name: "direct schema CREATE", setup: `grant create on schema public to serving_login`, diagnostic: "CREATE on schema public"},
		{name: "SET-only schema CREATE", setup: `create role schema_creator; grant create on schema public to schema_creator; grant schema_creator to serving_login with inherit false,set true`, diagnostic: "schema_creator"},
		{name: "schema grant-option recovery", setup: `alter schema public owner to serving_login; revoke create on schema public from serving_login`, diagnostic: "CREATE WITH GRANT OPTION on schema public"},
		{name: "direct database CREATE", setup: `grant create on database $database to serving_login`, diagnostic: "CREATE on database"},
		{name: "database owner implicit edge", setup: `alter database $database owner to serving_login`, diagnostic: "database"},
		{name: "SET-only database owner", setup: `create role database_owner; alter database $database owner to database_owner; grant database_owner to serving_login with inherit false,set true`, diagnostic: "database_owner"},
		{name: "database owner CREATE recovery", setup: `alter database $database owner to serving_login; revoke create on database $database from serving_login`, diagnostic: "CREATE WITH GRANT OPTION on database"},
		{name: "direct table ownership", setup: `alter table public.audit owner to serving_login`, diagnostic: "OWNER on"},
		{name: "inherited table ownership", setup: `create role object_owner; alter table public.audit owner to object_owner; grant object_owner to serving_login with inherit true,set false`, diagnostic: "object_owner"},
		{name: "sequence ownership", setup: `alter sequence public.authority_sequence owner to serving_login`, diagnostic: "public.authority_sequence"},
		{name: "function ownership", setup: `alter function public.authority_function() owner to serving_login`, diagnostic: "public.authority_function()"},
		{name: "procedure ownership", setup: `create procedure public.authority_procedure() language sql as 'select 1'; alter procedure public.authority_procedure() owner to serving_login`, diagnostic: "public.authority_procedure()"},
		{name: "aggregate ownership", setup: `create aggregate public.authority_sum(integer)(sfunc=pg_catalog.int4pl,stype=integer); alter aggregate public.authority_sum(integer) owner to serving_login`, diagnostic: "public.authority_sum(integer)"},
		{name: "view ownership", setup: `create view public.authority_view as select 1 id; alter view public.authority_view owner to serving_login`, diagnostic: "public.authority_view"},
		{name: "materialized view ownership", setup: `create materialized view public.authority_materialized as select 1 id; alter materialized view public.authority_materialized owner to serving_login`, diagnostic: "public.authority_materialized"},
		{name: "partition ownership", setup: `create table public.authority_partitioned(id integer) partition by range(id); create table public.authority_partition partition of public.authority_partitioned for values from(0) to(10); alter table public.authority_partition owner to serving_login`, diagnostic: "public.authority_partition"},
		{name: "owned type", setup: `create type public.authority_type as enum ('owned'); alter type public.authority_type owner to serving_login`, diagnostic: "public.authority_type"},
		{name: "operator ownership", setup: `create operator public.=== (leftarg=integer,rightarg=integer,function=pg_catalog.int4eq); alter operator public.=== (integer,integer) owner to serving_login`, diagnostic: "public.==="},
		{name: "operator family ownership", setup: `create operator family public.authority_family using btree; alter operator family public.authority_family using btree owner to serving_login`, diagnostic: "public.authority_family"},
		{name: "operator class ownership", setup: `create operator class public.authority_class for type integer using hash as operator 1 = (integer,integer), function 1 pg_catalog.hashint4(integer); alter operator class public.authority_class using hash owner to serving_login`, diagnostic: "public.authority_class"},
		{name: "collation ownership", setup: `create collation public.authority_collation from pg_catalog."C"; alter collation public.authority_collation owner to serving_login`, diagnostic: "public.authority_collation"},
		{name: "conversion ownership", setup: `create conversion public.authority_conversion for 'UTF8' to 'LATIN1' from pg_catalog.utf8_to_iso8859_1; alter conversion public.authority_conversion owner to serving_login`, diagnostic: "public.authority_conversion"},
		{name: "text search configuration ownership", setup: `create text search configuration public.authority_search(copy=pg_catalog.simple); alter text search configuration public.authority_search owner to serving_login`, diagnostic: "public.authority_search"},
		{name: "text search dictionary ownership", setup: `create text search dictionary public.authority_dictionary(template=pg_catalog.simple); alter text search dictionary public.authority_dictionary owner to serving_login`, diagnostic: "public.authority_dictionary"},
		{name: "extended statistics ownership", setup: `create statistics public.authority_stats on kind,actor from public.audit; alter statistics public.authority_stats owner to serving_login`, diagnostic: "public.authority_stats"},
		{name: "cast itself has no owner", setup: `set role cipher_migrate; create type public.authority_cast_type as enum ('one'); reset role; create cast (public.authority_cast_type as text) with inout`},
		{name: "delegated SET parameter", setup: `grant set on parameter session_replication_role to serving_login`, diagnostic: "SET on parameter session_replication_role"},
		{name: "delegated ALTER SYSTEM parameter", setup: `grant alter system on parameter session_replication_role to serving_login`, diagnostic: "ALTER SYSTEM on parameter session_replication_role"},
		{name: "PUBLIC delegated parameter", setup: `grant set on parameter session_replication_role to public`, diagnostic: "session_replication_role"},
		{name: "SET-only delegated parameter", setup: `create role protection_bypass; grant set on parameter session_replication_role to protection_bypass; grant protection_bypass to serving_login with inherit false,set true`, diagnostic: "protection_bypass"},
		{name: "effective replica setting", setup: `grant set on parameter session_replication_role to serving_login`, startupOptions: "-c session_replication_role=replica", diagnostic: "session_replication_role=replica"},
		{name: "unbound schema", setup: `drop table public.broker_schema_migrations; create schema unsupported; grant usage on schema unsupported to cipher_serving`, startupOptions: "-c search_path=unsupported", diagnostic: "unbound Cipher schema"},
		{name: "catalog query failure is closed", setup: `revoke select on pg_catalog.pg_auth_members from public`, diagnostic: "cannot inspect SET/INHERIT/ADMIN"},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := preparedFixture(t)
			f.exec(t, `set role cipher_migrate;
				create table public.broker_schema_migrations(version bigint primary key,applied_at timestamptz default now());
				create table public.audit(kind text,actor text);
				create sequence public.authority_sequence;
				create function public.authority_function() returns integer language sql as 'select 1';
				reset role`)
			var database string
			if err := f.admin.QueryRow(t.Context(), `select current_database()`).Scan(&database); err != nil {
				t.Fatal(err)
			}
			if row.setup != "" {
				f.exec(t, strings.ReplaceAll(row.setup, "$database", pgx.Identifier{database}.Sanitize()))
			}
			dsn := f.login(t, "serving_login")
			if row.startupRole != "" || row.startupOptions != "" {
				parsed, err := url.Parse(dsn)
				if err != nil {
					t.Fatal(err)
				}
				q := parsed.Query()
				if row.startupRole != "" {
					q.Set("role", row.startupRole)
				}
				if row.startupOptions != "" {
					q.Set("options", row.startupOptions)
				}
				// pgx reads a query value's + as a plus, as libpq does, so spaces go as %20.
				parsed.RawQuery = strings.ReplaceAll(q.Encode(), "+", "%20")
				dsn = parsed.String()
			}
			st, err := Open(t.Context(), dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			err = st.CheckServingAuthority(t.Context())
			if row.diagnostic == "" {
				if err != nil {
					t.Fatalf("inert/safe authority refused: %v", err)
				}
				_, err = st.Pool.Exec(t.Context(), `set role cipher_migrate`)
				requireRightsSQLState(t, err, "42501")
			} else if err == nil || !strings.Contains(err.Error(), row.diagnostic) || !strings.HasPrefix(err.Error(), "cipher serving authority refused:") {
				t.Fatalf("authority refusal=%v, want %q", err, row.diagnostic)
			}
			proveAuthorityRecovery(t, st, row.name)
		})
	}
	t.Run("query failure is closed", func(t *testing.T) {
		f := preparedFixture(t)
		st, err := Open(t.Context(), f.login(t, "serving_login"))
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if err := st.CheckServingAuthority(ctx); err == nil {
			t.Fatal("failed authority query was accepted")
		}
	})
	t.Run("PostgreSQL older than 16 fails closed", func(t *testing.T) {
		f := preparedFixture(t)
		st, err := Open(t.Context(), f.login(t, "serving_login"))
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		// Only the reported version is a stand-in; authentication and the
		// identity query execute on the required native PostgreSQL fixture.
		err = checkServingAuthority(t.Context(), olderAuthorityServer{st.Pool})
		if err == nil || !strings.Contains(err.Error(), "PostgreSQL 16 or later") {
			t.Fatalf("unsupported server version accepted: %v", err)
		}
	})
}

func TestServingAuthorityChecksTheSchemaWhenMigrationHistoryIsAbsent(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, setup, schema, diagnostic string
	}{
		{name: "safe empty public", schema: "public"},
		{name: "safe empty broker_test", schema: "broker_test", setup: `create schema broker_test; grant usage,create on schema broker_test to cipher_migrate; grant usage on schema broker_test to cipher_serving`},
		{name: "PUBLIC CREATE without history", schema: "public", setup: `grant create on schema public to public`, diagnostic: "CREATE on schema public"},
		{name: "object owner without history", schema: "public", setup: `create table public.authority_probe(id integer); alter table public.authority_probe owner to serving_login`, diagnostic: "public.authority_probe"},
		{name: "SET owner without history", schema: "public", setup: `grant cipher_migrate to serving_login with inherit false,set true`, diagnostic: "cipher_migrate"},
		{name: "administrator without history", schema: "public", setup: `alter role serving_login superuser`, diagnostic: "SUPERUSER"},
		{name: "unsupported current schema", schema: "unsupported", setup: `create schema unsupported; grant usage on schema unsupported to cipher_serving`, diagnostic: "unbound Cipher schema"},
		{name: "no current schema", schema: "absent", diagnostic: "unbound Cipher schema"},
		{name: "present wrong-kind history", schema: "public", setup: `create view public.broker_schema_migrations as select 1::bigint version,timestamptz '2026-01-01 00:00:00+00' applied_at; grant select on public.broker_schema_migrations to cipher_serving`, diagnostic: "unbound Cipher schema"},
		{name: "history catalog query failure", schema: "public", setup: `revoke select on pg_catalog.pg_class from public`, diagnostic: "unbound Cipher schema"},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := preparedFixture(t)
			if row.setup != "" {
				f.exec(t, row.setup)
			}
			parsed, err := url.Parse(f.login(t, "serving_login"))
			if err != nil {
				t.Fatal(err)
			}
			q := parsed.Query()
			q.Set("search_path", row.schema)
			parsed.RawQuery = q.Encode()
			st, err := Open(t.Context(), parsed.String())
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			before := completeRoleCatalogSnapshot(t, f.admin)
			err = st.CheckServingAuthority(t.Context())
			if row.diagnostic == "" {
				if err != nil {
					t.Fatalf("safe empty schema refused authority inspection: %v", err)
				}
				check, err := st.CheckVersions(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				if err := CheckServingVersions(check); err == nil || !strings.Contains(err.Error(), "missing required migration 1") {
					t.Fatalf("the empty schema must reach the read-only missing-migration gate: %v", err)
				}
			} else if err == nil || !strings.HasPrefix(err.Error(), "cipher serving authority refused:") || !strings.Contains(err.Error(), row.diagnostic) {
				t.Fatalf("unsafe or unbound schema authority=%v, want %q", err, row.diagnostic)
			}
			if after := completeRoleCatalogSnapshot(t, f.admin); !bytes.Equal(before, after) {
				t.Fatal("authority/version inspection changed catalogs without migration history")
			}
		})
	}
}

// Execute the recovery steps as the authenticated LOGIN too. A MEMBER/ADMIN
// catalog spelling alone is not proof that PostgreSQL authorizes the GRANT.
func proveAuthorityRecovery(t *testing.T, st *Store, row string) {
	t.Helper()
	var sql string
	switch row {
	case "ADMIN owner recovery", "inherited ADMIN owner recovery":
		sql = `grant cipher_migrate to serving_login with inherit true,set true`
	case "SET then ADMIN owner recovery":
		sql = `set local role bridge; grant cipher_migrate to serving_login with inherit true,set true`
	case "transitive ADMIN recovery":
		sql = `grant recovered to serving_login with inherit true,set true; set local role recovered;
			grant cipher_migrate to serving_login with inherit true,set true`
	case "ADMIN behind no-option hop is inert":
		sql = `grant cipher_migrate to serving_login with inherit true,set true`
	default:
		return
	}
	tx, err := st.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	_, err = tx.Exec(t.Context(), sql)
	if row == "ADMIN behind no-option hop is inert" {
		requireRightsSQLState(t, err, "42501")
		return
	}
	if err != nil {
		t.Fatalf("PostgreSQL rejected the modeled usable ADMIN recovery: %v", err)
	}
	if _, err := tx.Exec(t.Context(), `set local role cipher_migrate; alter table public.audit add column recovered_authority integer`); err != nil {
		t.Fatalf("the recovered owner could not change the application object: %v", err)
	}
}

type olderAuthorityServer struct{ rightsQuerier }

func (s olderAuthorityServer) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	sql = strings.Replace(sql, "current_setting('server_version_num')::integer", "150000", 1)
	return s.rightsQuerier.QueryRow(ctx, sql, args...)
}
