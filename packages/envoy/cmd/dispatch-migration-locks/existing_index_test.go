package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	pgquery "github.com/wasilibs/go-pgquery"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func TestAnExistingValidConcurrentIndexSurvivesTheRetryProof(t *testing.T) {
	for _, row := range []struct {
		name, setup, sql, index, table string
	}{
		{
			name:  "ordinary",
			setup: "create index things_kind on things(kind);",
			sql:   "create index concurrently if not exists things_kind on things(kind);",
			index: "things_kind",
			table: "things",
		},
		{
			name:  "unique",
			setup: "create unique index things_kind on things(kind);",
			sql:   "create unique index concurrently if not exists things_kind on things(kind);",
			index: "things_kind",
			table: "things",
		},
		{
			name: "qualified_quoted_target",
			setup: `create schema "Build.Schema";
				create table "Build.Schema"."Table.Name"(kind text);
				create index "1.index""part" on messages(body);
				create index "1.index""part" on "Build.Schema"."Table.Name"(kind);`,
			sql:   `create index concurrently if not exists "1.index""part" on "Build.Schema"."Table.Name"(kind);`,
			index: `"Build.Schema"."1.index""part"`,
			table: `"Build.Schema"."Table.Name"`,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			setup := row.setup + fmt.Sprintf(`
				do $before$
				declare original record;
				begin
					select c.oid as index_oid, i.indrelid as table_oid, pg_get_indexdef(c.oid) as definition,
						i.indisvalid, i.indisready, i.indislive, i.indisunique
					into strict original
					from pg_class c join pg_index i on i.indexrelid = c.oid
					where c.oid = to_regclass(%s);
					execute format('create function preserved_index_before()
						returns table(index_oid oid, table_oid oid, definition text, indisvalid boolean, indisready boolean, indislive boolean, indisunique boolean)
						language sql as %%L',
						format('select %%L::oid, %%L::oid, %%L::text, %%L::boolean, %%L::boolean, %%L::boolean, %%L::boolean',
							original.index_oid, original.table_oid, original.definition,
							original.indisvalid, original.indisready, original.indislive, original.indisunique));
				end $before$;
				create function preserved_index_commit_audit() returns trigger language plpgsql as $audit$
				begin
					if to_regclass('%s') is not null then
						insert into %s (at, pid, transaction, version, relation, granted, locktype, object,
							server_start_microseconds, database_oid, backend_start_microseconds)
						select clock_timestamp(), l.pid, l.virtualtransaction, new.version, c.oid, true,
							case when c.oid = b.index_oid and i.indrelid = b.table_oid
								and i.indisvalid and i.indisready and i.indislive
								and i.indisvalid = b.indisvalid and i.indisready = b.indisready
								and i.indislive = b.indislive and i.indisunique = b.indisunique
								and pg_get_indexdef(c.oid) = b.definition
							then 'preserved index' else 'changed index' end,
							pg_get_indexdef(c.oid), `+auditIdentityValuesSQL+`
						from preserved_index_before() b
						left join pg_class c on c.oid = to_regclass(%s)
						left join pg_index i on i.indexrelid = c.oid
						cross join pg_locks l
						where l.pid = pg_backend_pid() and l.locktype = 'virtualxid' and l.granted;
					end if;
					return null;
				end $audit$;
				create constraint trigger preserved_index_commit_audit after insert on %s
					deferrable initially deferred for each row execute function preserved_index_commit_audit();`,
				"'"+strings.ReplaceAll(row.index, "'", "''")+"'", auditTable, auditTable, "'"+strings.ReplaceAll(row.index, "'", "''")+"'", versionTable)
			judging := startAdded(t, "20261207220000_preserved_index.up.sql", "-- pgmigrate:non-transactional\n"+row.sql+"\n", setup)
			t.Parallel()
			ctx := judgingContext(t)
			result, c, applied, added := judging.finish(t)
			if !result.Report.passed() {
				t.Fatalf("the existing valid index's migration does not pass: %+v", result.Report)
			}
			proof := provenRetry(t, result, wantProof{relation: row.table, kind: "r", holders: []string{holdAccessExclusive},
				phase: phaseIndexBuild, bound: proofIndexBuildTimeout, logged: milliseconds(proofIndexBuildTimeout), indexBuildTimeout: proofIndexBuildTimeout})
			commit := versionCommit(t, proof, added)
			conn, err := c.server.connect(ctx, applied)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close(ctx)
			var originalOID, currentOID, tableOID uint32
			var originalDefinition, currentDefinition string
			var valid, ready, live, unique, originalUnique bool
			if err := conn.QueryRow(ctx, `select b.index_oid, c.oid, i.indrelid, b.definition, pg_get_indexdef(c.oid),
				i.indisvalid, i.indisready, i.indislive, i.indisunique, b.indisunique
				from preserved_index_before() b join pg_class c on c.oid = to_regclass($1)
				join pg_index i on i.indexrelid = c.oid`, row.index).
				Scan(&originalOID, &currentOID, &tableOID, &originalDefinition, &currentDefinition, &valid, &ready, &live, &unique, &originalUnique); err != nil {
				t.Fatal(err)
			}
			if currentOID != originalOID || tableOID != proof.Options.Relation.OID || currentDefinition != originalDefinition || !valid || !ready || !live || unique != originalUnique {
				t.Errorf("completed index oid=%d, table=%d, definition=%q, valid/ready/live=%t/%t/%t, unique=%t; want original oid=%d, table=%d, definition=%q, true/true/true, unique=%t",
					currentOID, tableOID, currentDefinition, valid, ready, live, unique, originalOID, proof.Options.Relation.OID, originalDefinition, originalUnique)
			}
			for _, run := range result.Runs {
				preserved := slices.DeleteFunc(slices.Clone(run.Audit), func(a auditRow) bool {
					return a.LockType != "preserved index" && a.LockType != "changed index"
				})
				if len(preserved) != 1 || preserved[0].LockType != "preserved index" || preserved[0].Relation != originalOID || preserved[0].Object != originalDefinition {
					t.Errorf("run %s's completed catalog identity is %+v; want original index oid %d, definition %q, and unchanged table/validity/uniqueness", run.Options.label(), preserved, originalOID, originalDefinition)
				}
				if run.Options.ExpectRetries && len(preserved) == 1 && (preserved[0].PID != commit[0].PID || preserved[0].Transaction != commit[0].Transaction) {
					t.Errorf("preserved index was not read in the fresh child's version transaction: index %+v, version %+v", preserved[0], commit[0])
				}
				if slices.ContainsFunc(run.Audit, func(a auditRow) bool { return a.LockType == "index target" }) {
					t.Errorf("run %s built an index instead of preserving the original: %+v", run.Options.label(), run.Audit)
				}
			}
			recorded := added.RecordedIdentity()
			var rows, complete int
			if err := conn.QueryRow(ctx, `select count(*), count(*) filter (where name = $2 and checksum = $3
				and applied_checksum = $4 and applied_at is not null) from `+versionTable+` where version = $1`,
				added.Version, recorded.Name, recorded.Checksum, added.Checksum).Scan(&rows, &complete); err != nil {
				t.Fatal(err)
			}
			if rows != 1 || complete != 1 {
				t.Errorf("the preserved-index migration recorded %d rows, %d complete; want exactly one complete identity", rows, complete)
			}
		})
	}
	t.Parallel()
}

func TestPreservedBuildRequiresAValidIndexOfTheExactTarget(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, setup, sql, failingBuild string
		want                           bool
	}{
		{"valid", "create index target on things(kind);", "create index concurrently if not exists target on things(kind)", "", true},
		{"valid_unique", "create unique index target on things(kind);", "create unique index concurrently if not exists target on things(kind)", "", true},
		{"unique_for_plain_build", "create unique index target on things(kind);", "create index concurrently if not exists target on things(kind)", "", true},
		{"absent", "", "create index concurrently if not exists target on things(kind)", "", false},
		{"wrong_kind", "create table target(id int);", "create index concurrently if not exists target on things(kind)", "", false},
		{"wrong_table", "create index target on messages(body);", "create index concurrently if not exists target on things(kind)", "", false},
		{"nonunique_for_unique_build", "create index target on things(kind);", "create unique index concurrently if not exists target on things(kind)", "", false},
		{"invalid_same_target", "insert into things(kind) values ('duplicate'), ('duplicate');", "create unique index concurrently if not exists target on things(kind)", "create unique index concurrently target on things(kind)", false},
		{"invalid_wrong_table", "insert into messages(body) values ('duplicate'), ('duplicate');", "create unique index concurrently if not exists target on things(kind)", "create unique index concurrently target on messages(body)", false},
		{"qualified_target_without_index", `create schema "Build.Schema"; create table "Build.Schema"."Table.Name"(kind text); create index target on things(kind);`, `create index concurrently if not exists target on "Build.Schema"."Table.Name"(kind)`, "", false},
		{"qualified_quoted_target", `create schema "Build.Schema"; create table "Build.Schema"."Table.Name"(kind text); create index "1.index""part" on messages(body); create index "1.index""part" on "Build.Schema"."Table.Name"(kind);`, `create index concurrently if not exists "1.index""part" on "Build.Schema"."Table.Name"(kind)`, "", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := judgingContext(t)
			conn := preservedBuildConnection(t)
			if _, err := conn.Exec(ctx, row.setup); err != nil {
				t.Fatal(err)
			}
			if row.failingBuild != "" {
				_, err := conn.Exec(ctx, row.failingBuild)
				var pgErr *pgconn.PgError
				if !errors.As(err, &pgErr) || pgErr.Code != "23505" {
					t.Fatalf("prepare an invalid index: got %v, want a unique violation", err)
				}
			}
			build, err := readPreservedBuild(ctx, conn, row.sql)
			if err != nil {
				t.Fatal(err)
			}
			if (build != nil) != row.want {
				t.Fatalf("preserved build = %+v; want eligible=%t", build, row.want)
			}
			if build != nil {
				if err := build.verify(ctx, conn); err != nil {
					t.Fatalf("the unchanged original is not preserved: %v", err)
				}
			}
		})
	}
}

func TestPreservedBuildRejectsChangedCatalogIdentity(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, change string }{
		{"recreated", "drop index target; create index target on things(kind);"},
		{"renamed", "alter index target rename to other_name;"},
		{"definition", "alter index target set (fillfactor = 70);"},
		{"table", "drop index target; create index target on messages(body);"},
		{"same_oid_other_table", "update pg_index set indrelid = 'messages'::regclass where indexrelid = 'target'::regclass;"},
		{"namespace", "create schema moved; alter table things set schema moved;"},
		{"validity", "update pg_index set indisvalid = false where indexrelid = 'target'::regclass;"},
		{"readiness", "update pg_index set indisready = false where indexrelid = 'target'::regclass;"},
		{"liveness", "update pg_index set indislive = false where indexrelid = 'target'::regclass;"},
		{"uniqueness", "update pg_index set indisunique = true where indexrelid = 'target'::regclass;"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := judgingContext(t)
			conn := preservedBuildConnection(t)
			if _, err := conn.Exec(ctx, "create index target on things(kind)"); err != nil {
				t.Fatal(err)
			}
			build, err := readPreservedBuild(ctx, conn, "create index concurrently if not exists target on things(kind)")
			if err != nil || build == nil {
				t.Fatalf("read the original valid index: build %+v, error %v", build, err)
			}
			tx, err := conn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			if _, err := tx.Exec(ctx, row.change); err != nil {
				t.Fatal(err)
			}
			if err := build.verify(ctx, tx); err == nil {
				t.Fatalf("a changed original index was accepted after %s", row.change)
			}
		})
	}
}

func TestPreservedBuildFailsClosedOnParseAndCatalogErrors(t *testing.T) {
	t.Parallel()
	ctx := judgingContext(t)
	conn := preservedBuildConnection(t)
	if _, err := readPreservedBuild(ctx, conn, "create index concurrently if not exists"); err == nil {
		t.Fatal("malformed SQL was read as an absent original")
	}
	if _, err := conn.Exec(ctx, "create index target on things(kind)"); err != nil {
		t.Fatal(err)
	}
	const sql = "create index concurrently if not exists target on things(kind)"
	build, err := readPreservedBuild(ctx, conn, sql)
	if err != nil || build == nil {
		t.Fatalf("read the original valid index: build %+v, error %v", build, err)
	}
	if err := conn.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := readPreservedBuild(ctx, conn, sql); err == nil {
		t.Fatal("a failed catalog read was treated as an absent original")
	}
	if err := build.verify(ctx, conn); err == nil {
		t.Fatal("a failed catalog read was treated as a preserved original")
	}
}

func preservedBuildConnection(t *testing.T) *pgx.Conn {
	t.Helper()
	ctx := judgingContext(t)
	databaseURL := testdb.DatabaseOn(t, serverURL(t), "", "preserved_build")
	conn, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.WithoutCancel(ctx)) })
	if _, err := conn.Exec(ctx, "create table things(kind text); create table messages(body text);"); err != nil {
		t.Fatal(err)
	}
	return conn
}

type preservedBuild struct {
	Table                                       relationInfo
	OID                                         uint32
	Schema, Name, Definition, CatalogDefinition string
	Valid, Ready, Live, Unique                  bool
}

func readPreservedBuild(ctx context.Context, q pgmigrate.Querier, sql string) (*preservedBuild, error) {
	tree, err := pgquery.Parse(sql)
	if err != nil {
		return nil, fmt.Errorf("read the concurrent build's original target: %w", err)
	}
	if len(tree.GetStmts()) != 1 {
		return nil, fmt.Errorf("read the concurrent build's original target: want exactly one admitted statement")
	}
	index := tree.GetStmts()[0].GetStmt().GetIndexStmt()
	if index == nil {
		return nil, nil
	}
	table := pgx.Identifier{index.GetRelation().GetRelname()}
	if schema := index.GetRelation().GetSchemaname(); schema != "" {
		table = pgx.Identifier{schema, index.GetRelation().GetRelname()}
	}
	var b preservedBuild
	var kind string
	var parent uint32
	err = q.QueryRow(ctx, `select c.oid, n.nspname::pg_catalog.text, c.relname::pg_catalog.text, c.relkind::pg_catalog.text,
		coalesce(i.indrelid, 0), coalesce(i.indisvalid, false), coalesce(i.indisready, false),
		coalesce(i.indislive, false), coalesce(i.indisunique, false),
		case when i.indexrelid is not null then pg_catalog.pg_get_indexdef(c.oid) else '' end,
		pg_catalog.jsonb_build_array(pg_catalog.to_jsonb(i), c.relam, c.reloptions, c.reltablespace)::pg_catalog.text,
		t.oid, t.oid::pg_catalog.regclass::pg_catalog.text, t.relname::pg_catalog.text, t.relkind::pg_catalog.text
		from pg_catalog.pg_class t join pg_catalog.pg_namespace n on n.oid operator(pg_catalog.=) t.relnamespace
		join pg_catalog.pg_class c on c.relnamespace operator(pg_catalog.=) t.relnamespace and c.relname operator(pg_catalog.=) $2::pg_catalog.name
		left join pg_catalog.pg_index i on i.indexrelid operator(pg_catalog.=) c.oid
		where t.oid operator(pg_catalog.=) pg_catalog.to_regclass($1)`, table.Sanitize(), index.GetIdxname()).
		Scan(&b.OID, &b.Schema, &b.Name, &kind, &parent, &b.Valid, &b.Ready, &b.Live, &b.Unique, &b.Definition, &b.CatalogDefinition,
			&b.Table.OID, &b.Table.Name, &b.Table.Relname, &b.Table.Kind)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the concurrent build's original target %s on %s: %w", index.GetIdxname(), table.Sanitize(), err)
	}
	if kind != "i" || parent != b.Table.OID || !b.Valid || !b.Ready || !b.Live || index.GetUnique() && !b.Unique {
		return nil, nil
	}
	return &b, nil
}

func (b *preservedBuild) verify(ctx context.Context, q pgmigrate.Querier) error {
	var current preservedBuild
	var kind string
	var parent uint32
	err := q.QueryRow(ctx, `select c.oid, n.nspname::pg_catalog.text, c.relname::pg_catalog.text, c.relkind::pg_catalog.text,
		coalesce(i.indrelid, 0), coalesce(i.indisvalid, false), coalesce(i.indisready, false),
		coalesce(i.indislive, false), coalesce(i.indisunique, false),
		pg_catalog.jsonb_build_array(pg_catalog.to_jsonb(i), c.relam, c.reloptions, c.reltablespace)::pg_catalog.text,
		coalesce(t.oid::pg_catalog.regclass::pg_catalog.text, ''), coalesce(t.relname::pg_catalog.text, ''), coalesce(t.relkind::pg_catalog.text, '')
		from pg_catalog.pg_class c join pg_catalog.pg_namespace n on n.oid operator(pg_catalog.=) c.relnamespace
		left join pg_catalog.pg_index i on i.indexrelid operator(pg_catalog.=) c.oid
		left join pg_catalog.pg_class t on t.oid operator(pg_catalog.=) i.indrelid
		where n.nspname operator(pg_catalog.=) $1::pg_catalog.name and c.relname operator(pg_catalog.=) $2::pg_catalog.name`, b.Schema, b.Name).
		Scan(&current.OID, &current.Schema, &current.Name, &kind, &parent, &current.Valid, &current.Ready, &current.Live, &current.Unique, &current.CatalogDefinition,
			&current.Table.Name, &current.Table.Relname, &current.Table.Kind)
	name := pgx.Identifier{b.Schema, b.Name}.Sanitize()
	if err != nil {
		return fmt.Errorf("verify preserved index %s (original oid %d): %w", name, b.OID, err)
	}
	if current.OID != b.OID || current.Schema != b.Schema || current.Name != b.Name || kind != "i" || parent != b.Table.OID ||
		current.Table.Name != b.Table.Name || current.Table.Relname != b.Table.Relname || current.Table.Kind != b.Table.Kind ||
		current.Valid != b.Valid || current.Ready != b.Ready || current.Live != b.Live || current.Unique != b.Unique || current.CatalogDefinition != b.CatalogDefinition {
		return fmt.Errorf("preserved index %s changed: original oid %d on table oid %d, catalog definition %s; catalog oid %d, kind %q, table oid %d, catalog definition %s",
			name, b.OID, b.Table.OID, b.CatalogDefinition, current.OID, kind, parent, current.CatalogDefinition)
	}
	return nil
}
