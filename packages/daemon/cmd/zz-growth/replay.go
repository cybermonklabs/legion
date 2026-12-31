//go:build cgo

package main

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

const replayDSN = "LEGION_ROLLBACK_MIGRATION_DSN"
const replayMarker = "rollback replay applied candidate migrations: "
const replayClone = "rollback replay used a candidate-migrated clone"
const exactCatalogTest = "TestMigrateAppliesNothingASecondTime"
const catalogEquivalenceTest = "TestADatabaseMainMigratedEndsAtTheSchemaOfAFreshDatabase"
const replayTestSkip = "^(" + exactCatalogTest + "|" + catalogEquivalenceTest + ")$"
const replayCatalogManifest = ".rollback-catalog.json"

// replayHarnessDSN names the harness database the replay builds from the previous release's
// sessionlog migrations, whose schema_version records which of them it applied.
const replayHarnessDSN = "LEGION_ROLLBACK_HARNESS_DSN"

// replayDatabases are the databases the replay reads: the daemon store's test template, which the
// candidate migrates, and the harness database, nil when the replay has none.
type replayDatabases struct {
	store, harness *pg.Pool
}

func applyReplayMigrations(ctx context.Context, out io.Writer, dir string) error {
	dsn := os.Getenv(replayDSN)
	if dsn == "" {
		return fmt.Errorf("%s is required", replayDSN)
	}
	all, err := migrations.Load(os.DirFS(dir))
	if err != nil {
		return err
	}
	expected, err := strconv.Atoi(os.Getenv("LEGION_ROLLBACK_EXPECTED"))
	if err != nil || expected < 1 {
		return errors.New("rollback replay requires the number of new migrations")
	}
	pool, err := pg.Open(ctx, dsn)
	if err != nil {
		return fmt.Errorf("open rollback test template: %w", err)
	}
	defer pool.Close()
	databases := replayDatabases{store: pool}
	harness, err := openReplayHarness(ctx)
	if err != nil {
		return err
	}
	if harness != nil {
		defer harness.Close()
		databases.harness = harness
	}
	var applied int
	err = replayCandidate(ctx, out, databases, dir, func(ctx context.Context) error {
		var err error
		applied, err = pool.Migrate(ctx, all)
		return err
	})
	if err != nil {
		return err
	}
	if applied != expected {
		return fmt.Errorf("rollback replay applied %d of %d candidate migrations", applied, expected)
	}
	fmt.Fprintf(out, "%s%d\n", replayMarker, applied)
	return nil
}

// openReplayHarness opens the harness database the replay names in LEGION_ROLLBACK_HARNESS_DSN,
// nil when it names none.
func openReplayHarness(ctx context.Context) (*pg.Pool, error) {
	dsn := os.Getenv(replayHarnessDSN)
	if dsn == "" {
		return nil, nil
	}
	harness, err := pg.Open(ctx, dsn)
	if err != nil {
		return nil, fmt.Errorf("open the harness database for rollback replay: %w", err)
	}
	return harness, nil
}

// replayCandidate judges the candidate's catalog checks against the previous schema, applies the
// candidate migrations with migrate, then refuses each relation or type PostgreSQL created with a
// new table whose name an older relation or type has.
func replayCandidate(ctx context.Context, out io.Writer, databases replayDatabases, dir string, migrate func(context.Context) error) error {
	data, err := os.ReadFile(filepath.Join(dir, replayCatalogManifest))
	if err != nil {
		return fmt.Errorf("read catalog checks for rollback replay: %w", err)
	}
	var catalog replayCatalog
	if err := json.Unmarshal(data, &catalog); err != nil {
		return fmt.Errorf("read catalog checks for rollback replay: %w", err)
	}
	for _, part := range catalog.Outside {
		fmt.Fprintf(out, "Not proven: %s, which an outside input gives: a configured or agent-supplied program can itself be an SQL client holding the store's credentials\n", part)
	}
	ctx = pg.InClass(ctx, pg.ClassBoot)
	before, err := readCatalogObjects(ctx, databases.store)
	if err != nil {
		return fmt.Errorf("read the previous schema's relations and types for rollback replay: %w", err)
	}
	if err := checkReplayCatalog(ctx, out, databases, catalog); err != nil {
		return err
	}
	if err := migrate(ctx); err != nil {
		return err
	}
	return checkCompanionNames(ctx, out, databases.store, catalog, before)
}

func checkReplayCatalog(ctx context.Context, out io.Writer, databases replayDatabases, catalog replayCatalog) error {
	pool := databases.store
	if len(catalog.Indexes) == 0 && len(catalog.Triggers) == 0 && len(catalog.ForeignKeys) == 0 {
		return nil
	}
	ctx = pg.InClass(ctx, pg.ClassBoot)
	// The pg package opens no transaction inside another, so the harness database's versions are
	// read before the store's transaction.
	var harness *recordedVersions
	if databases.harness != nil && len(catalog.migrationsOf(harnessDatabase)) > 0 {
		var versions recordedVersions
		err := databases.harness.Read(ctx, pg.RepeatableRead, func(ctx context.Context, tx pg.Tx) error {
			var err error
			versions, err = readRecordedVersions(ctx, tx)
			return err
		})
		if err != nil {
			return fmt.Errorf("read the harness database's schema_version for rollback replay: %w", err)
		}
		harness = &versions
	}
	var accepted []string
	check := func(ctx context.Context, tx pg.Tx) error {
		accepted = accepted[:0]
		var blockSize int64
		if err := tx.QueryRow(ctx, pg.Read("select pg_catalog.current_setting('block_size')::bigint")).Scan(&blockSize); err != nil {
			return fmt.Errorf("read PostgreSQL block size for rollback replay: %w", err)
		}
		const pageOverhead = 56
		const itemAlignment = 8
		const heapTIDSize = 8
		limit := (blockSize-pageOverhead)/3/itemAlignment*itemAlignment - heapTIDSize
		var problems []error
		for _, index := range catalog.Indexes {
			if err := checkReplayIndex(ctx, tx, index, limit); err != nil {
				problems = append(problems, err)
			}
		}
		judged := func(line string, err error) {
			if err != nil {
				problems = append(problems, err)
			} else {
				accepted = append(accepted, line)
			}
		}
		if len(catalog.Triggers)+len(catalog.ForeignKeys) == 0 {
			return errors.Join(problems...)
		}
		exempt, err := exemptMigrations(ctx, tx, harness, catalog.Migrations)
		if err != nil {
			return errors.Join(append(problems, fmt.Errorf("read the replay databases' schema_version for rollback replay: %w", err))...)
		}
		release, err := readPreviousRelease(ctx, tx, catalog.without(exempt))
		if err != nil {
			return errors.Join(append(problems, fmt.Errorf("read the previous schema's functions and rules for rollback replay: %w", err))...)
		}
		release.exempt = len(exempt)
		for _, trigger := range catalog.Triggers {
			judged(checkReplayTrigger(ctx, tx, trigger, release))
		}
		for _, fk := range catalog.ForeignKeys {
			judged(checkReplayForeignKey(ctx, tx, fk, release))
		}
		return errors.Join(problems...)
	}
	var err error
	if !slices.ContainsFunc(catalog.Indexes, func(index indexCheck) bool { return index.EarlierTempTable }) {
		err = pool.Read(ctx, pg.RepeatableRead, check)
	} else {
		err = pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
			// PostgreSQL includes the temporary schema in current_schemas only after it exists.
			// Drop the probe before resolving names so it cannot shadow an indexed table.
			if _, err := tx.Exec(ctx, pg.Write(`
				create temporary table rollback_index_path_probe () on commit drop;
				drop table pg_temp.rollback_index_path_probe;
			`)); err != nil {
				return fmt.Errorf("read temporary schema order for rollback replay: %w", err)
			}
			return check(ctx, tx)
		})
	}
	for _, line := range accepted {
		fmt.Fprintln(out, line)
	}
	return err
}

// exemptMigrations lists the embedded migration files of the previous release that the replay
// leaves out: each that its database's schema_version records as applied, with the same checksum
// where that table keeps one. Without a checksum, a version two files of one database share
// leaves neither out, since the record cannot say which one ran. The store's is read in tx;
// harness is what the harness database records, nil when the replay has none, which leaves none
// of its migrations out.
func exemptMigrations(ctx context.Context, store pg.Tx, harness *recordedVersions, embedded []embeddedMigration) (map[migrationFile]bool, error) {
	recorded := map[string]recordedVersions{}
	if harness != nil {
		recorded[harnessDatabase] = *harness
	}
	if slices.ContainsFunc(embedded, func(migration embeddedMigration) bool { return migration.Database == storeDatabase }) {
		versions, err := readRecordedVersions(ctx, store)
		if err != nil {
			return nil, fmt.Errorf("store database: %w", err)
		}
		recorded[storeDatabase] = versions
	}
	type version struct {
		database string
		number   int64
	}
	files := map[version]int{}
	for _, migration := range embedded {
		files[version{migration.Database, migration.Version}]++
	}
	exempt := map[migrationFile]bool{}
	for _, migration := range embedded {
		versions := recorded[migration.Database]
		sum, found := versions.sums[migration.Version]
		if !found {
			continue
		}
		if versions.checksum && sum == migration.SHA256 || !versions.checksum && files[version{migration.Database, migration.Version}] == 1 {
			exempt[migration.migrationFile] = true
		}
	}
	return exempt, nil
}

// recordedVersions is what a schema_version table records: each version, with the SHA-256 of the
// migration when the table keeps a checksum column, or the migration's text in a sql column.
type recordedVersions struct {
	checksum bool
	sums     map[int64]string
}

// readRecordedVersions reads the schema_version an unqualified name reaches. It reads one only
// when that is a table, as the previous release's sessionlog requires in pg_tables: a view or
// another relation of the name records nothing.
func readRecordedVersions(ctx context.Context, tx pg.Tx) (recordedVersions, error) {
	var table int64
	var checksum, text bool
	err := tx.QueryRow(ctx, pg.Read(`
		select coalesce(t.oid::oid::bigint, 0),
		       coalesce(bool_or(a.attname = 'checksum'), false), coalesce(bool_or(a.attname = 'sql'), false)
		from (
			select c.oid
			from (select pg_catalog.to_regclass('schema_version') as oid) r
			left join pg_catalog.pg_class c on c.oid = r.oid and c.relkind in ('r', 'p')
		) t
		left join pg_catalog.pg_attribute a on a.attrelid = t.oid and a.attnum > 0 and not a.attisdropped
		group by t.oid
	`)).Scan(&table, &checksum, &text)
	if err != nil {
		return recordedVersions{}, err
	}
	versions := recordedVersions{checksum: checksum || text, sums: map[int64]string{}}
	if table == 0 {
		return versions, nil
	}
	query := pg.Read(`select version::bigint, '' from schema_version`)
	switch {
	case checksum:
		query = pg.Read(`select version::bigint, coalesce(checksum::text, '') from schema_version`)
	case text:
		query = pg.Read(`select version::bigint, coalesce(pg_catalog.encode(pg_catalog.sha256(pg_catalog.convert_to(sql::text, 'UTF8')), 'hex'), '') from schema_version`)
	}
	rows, err := tx.Query(ctx, query)
	if err != nil {
		return recordedVersions{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var version int64
		var sum string
		if err := rows.Scan(&version, &sum); err != nil {
			return recordedVersions{}, err
		}
		versions.sums[version] = sum
	}
	return versions, rows.Err()
}

// relationKind names a pg_class row's kind, for the queries that name relations.
const relationKind = `case c.relkind
	when 'r' then 'table' when 'p' then 'partitioned table' when 'v' then 'view'
	when 'm' then 'materialized view' when 'f' then 'foreign table' when 'S' then 'sequence'
	when 'i' then 'index' when 'I' then 'partitioned index' when 'c' then 'composite type'
	when 't' then 'TOAST table' else 'relation' end`

// catalogObjects are the oids of the store database's relations and types before the candidate
// migrations, which tell what those migrations created.
type catalogObjects struct {
	relations, types map[int64]bool
}

func readCatalogObjects(ctx context.Context, pool *pg.Pool) (catalogObjects, error) {
	var relations, types []int64
	err := pool.Read(ctx, pg.RepeatableRead, func(ctx context.Context, tx pg.Tx) error {
		return tx.QueryRow(ctx, pg.Read(`
			select array(select c.oid::bigint from pg_catalog.pg_class c), array(select t.oid::bigint from pg_catalog.pg_type t)
		`)).Scan(&relations, &types)
	})
	objects := catalogObjects{relations: map[int64]bool{}, types: map[int64]bool{}}
	for _, oid := range relations {
		objects.relations[oid] = true
	}
	for _, oid := range types {
		objects.types[oid] = true
	}
	return objects, err
}

// checkCompanionNames reads, after the candidate migrations, each relation and type PostgreSQL
// created with a new table that carries a trigger or foreign key: the table, its row and array
// types, its indexes, those of its constraints and the sequences of its serial and identity
// columns. It refuses each one that shares its name with an older relation or type in any schema,
// which an unqualified older statement can reach.
func checkCompanionNames(ctx context.Context, out io.Writer, pool *pg.Pool, catalog replayCatalog, before catalogObjects) error {
	type newTable struct{ schema, table, migration string }
	var tables []newTable
	seen := map[newTable]bool{}
	add := func(table newTable) {
		if !seen[table] {
			seen[table] = true
			tables = append(tables, table)
		}
	}
	for _, trigger := range catalog.Triggers {
		add(newTable{trigger.Schema, trigger.Table, trigger.Migration})
	}
	for _, fk := range catalog.ForeignKeys {
		add(newTable{fk.Schema, fk.Table, fk.Migration})
		add(newTable{fk.ParentSchema, fk.ParentTable, fk.Migration})
	}
	if len(tables) == 0 {
		return nil
	}
	var problems []error
	var accepted []string
	err := pool.Read(ctx, pg.RepeatableRead, func(ctx context.Context, tx pg.Tx) error {
		problems, accepted = nil, nil
		for _, table := range tables {
			found, err := previousRelation(ctx, tx, table.schema, table.table)
			if err != nil {
				return err
			}
			name := column{relation: named(table.schema, table.table)}
			if found.oid == 0 {
				problems = append(problems, fmt.Errorf("migration %s: the candidate migrations leave no %s, so the replay cannot read the names PostgreSQL created with it", table.migration, name))
				continue
			}
			if before.relations[found.oid] {
				continue
			}
			name = column{relation: named(found.schema, found.table)}
			created, err := createdWith(ctx, tx, found.oid, before)
			if err != nil {
				return err
			}
			var names []string
			clash := false
			for _, object := range created {
				names = append(names, object.description)
				older, err := olderNamed(ctx, tx, object.name, before)
				if err != nil {
					return err
				}
				for _, other := range older {
					clash = true
					problems = append(problems, fmt.Errorf("migration %s: PostgreSQL creates %s with %s, and the previous catalog's %s shares its name, which an unqualified older statement can reach",
						table.migration, object.description, name, other))
				}
			}
			if !clash {
				accepted = append(accepted, fmt.Sprintf("%sthe names PostgreSQL created with %s (%s): the previous catalog has no relation or type named like %s in any schema",
					replayAccepted, name, table.migration, strings.Join(names, ", ")))
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("read the names the candidate migrations created for rollback replay: %w", err)
	}
	for _, line := range accepted {
		fmt.Fprintln(out, line)
	}
	return errors.Join(problems...)
}

type createdObject struct {
	name, description string
}

// createdWith lists the relations and types that depend on the table, which PostgreSQL created
// with it, leaving out its row type, which is the table's own name.
func createdWith(ctx context.Context, tx pg.Tx, table int64, before catalogObjects) ([]createdObject, error) {
	rows, err := tx.Query(ctx, pg.Read(`
		with recursive objects(classid, objid) as (
			select 'pg_catalog.pg_class'::pg_catalog.regclass::oid, $1::bigint::oid
			union
			select d.classid, d.objid
			from pg_catalog.pg_depend d
			join objects o on d.refclassid = o.classid and d.refobjid = o.objid
			where d.deptype in ('a', 'i')
		)
		select c.oid::bigint, false, c.relname::text, pg_catalog.format('%s %I.%I', `+relationKind+`, n.nspname, c.relname)
		from objects o
		join pg_catalog.pg_class c on c.oid = o.objid
		join pg_catalog.pg_namespace n on n.oid = c.relnamespace
		where o.classid = 'pg_catalog.pg_class'::pg_catalog.regclass
		union all
		select t.oid::bigint, true, t.typname::text, pg_catalog.format('type %I.%I', n.nspname, t.typname)
		from objects o
		join pg_catalog.pg_type t on t.oid = o.objid
		join pg_catalog.pg_namespace n on n.oid = t.typnamespace
		where o.classid = 'pg_catalog.pg_type'::pg_catalog.regclass and t.typrelid = 0
		order by 4
	`, table))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var created []createdObject
	for rows.Next() {
		var oid int64
		var isType bool
		var object createdObject
		if err := rows.Scan(&oid, &isType, &object.name, &object.description); err != nil {
			return nil, err
		}
		if isType && !before.types[oid] || !isType && !before.relations[oid] {
			created = append(created, object)
		}
	}
	return created, rows.Err()
}

// olderNamed lists the relations and types of the previous schema with the name, in any schema.
func olderNamed(ctx context.Context, tx pg.Tx, name string, before catalogObjects) ([]string, error) {
	rows, err := tx.Query(ctx, pg.Read(`
		select c.oid::bigint, false, pg_catalog.format('%s %I.%I', `+relationKind+`, n.nspname, c.relname)
		from pg_catalog.pg_class c
		join pg_catalog.pg_namespace n on n.oid = c.relnamespace
		where c.relname = $1::text
		union all
		select t.oid::bigint, true, pg_catalog.format('type %I.%I', n.nspname, t.typname)
		from pg_catalog.pg_type t
		join pg_catalog.pg_namespace n on n.oid = t.typnamespace
		where t.typname = $1::text and t.typrelid = 0
		order by 3
	`, name))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var older []string
	for rows.Next() {
		var oid int64
		var isType bool
		var description string
		if err := rows.Scan(&oid, &isType, &description); err != nil {
			return nil, err
		}
		if isType && before.types[oid] || !isType && before.relations[oid] {
			older = append(older, description)
		}
	}
	return older, rows.Err()
}

// buildHarnessDatabase builds the harness database on the replay's PostgreSQL server as the
// previous release's sessionlog does: it applies each of that release's sessionlog migrations in
// version order, each with its schema_version row in one transaction. It returns the database's
// DSN and a function that drops it.
func buildHarnessDatabase(ctx context.Context, serverDSN string, embedded []embeddedMigration) (string, func(), error) {
	if serverDSN == "" {
		return "", nil, errors.New("the harness database requires a PostgreSQL server in LEGION_TEST_PG_DSN")
	}
	admin, err := testdb.DatabaseURL(serverDSN, "postgres")
	if err != nil {
		return "", nil, err
	}
	name, err := testdb.RandomName("rollback_harness")
	if err != nil {
		return "", nil, err
	}
	dsn, err := testdb.DatabaseURL(serverDSN, name)
	if err != nil {
		return "", nil, err
	}
	conn, err := pgx.Connect(ctx, admin)
	if err != nil {
		return "", nil, fmt.Errorf("connect to the admin database: %w", err)
	}
	if _, err := conn.Exec(ctx, "create database "+name); err != nil {
		_ = conn.Close(ctx)
		return "", nil, fmt.Errorf("create %s: %w", name, err)
	}
	drop := func() {
		dropCtx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		_ = testdb.Drop(dropCtx, conn, name)
		_ = conn.Close(dropCtx)
	}
	ctx = pg.InClass(ctx, pg.ClassBoot)
	pool, err := pg.Open(ctx, dsn)
	if err != nil {
		drop()
		return "", nil, fmt.Errorf("open %s: %w", name, err)
	}
	defer pool.Close()
	ordered := slices.Clone(embedded)
	slices.SortFunc(ordered, func(a, b embeddedMigration) int { return cmp.Compare(a.Version, b.Version) })
	for _, migration := range ordered {
		err := pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
			if _, err := tx.Exec(ctx, pg.Write(migration.SQL)); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, pg.Write(`insert into schema_version (version) values ($1)`, migration.Version))
			return err
		})
		if err != nil {
			pool.Close()
			drop()
			return "", nil, fmt.Errorf("apply %s: %w", migration.Path, err)
		}
	}
	return dsn, drop, nil
}

// migrationsOf lists the embedded migrations of one database.
func (catalog replayCatalog) migrationsOf(database string) []embeddedMigration {
	var found []embeddedMigration
	for _, migration := range catalog.Migrations {
		if migration.Database == database {
			found = append(found, migration)
		}
	}
	return found
}

func checkReplayIndex(ctx context.Context, tx pg.Tx, index indexCheck, limit int64) error {
	rows, err := tx.Query(ctx, pg.Read(`
		select target.oid is not null and not coalesce(
			$4::boolean and
			pg_catalog.array_position(pg_catalog.current_schemas(true), temp_ns.nspname) <
			pg_catalog.array_position(pg_catalog.current_schemas(true), target_ns.nspname),
			false
		), key.name,
		       coalesce(pg_catalog.format_type(a.atttypid, a.atttypmod), 'absent'),
		       case
		         when a.attlen > 0 then a.attlen::bigint
		         when a.atttypid in ('pg_catalog.varchar'::regtype, 'pg_catalog.bpchar'::regtype)
		              and a.atttypmod >= 4 then 4 + 4 * (a.atttypmod::bigint - 4)
		         else 0
		       end
		from unnest($3::text[]) as key(name)
		cross join (
			select pg_catalog.to_regclass(case when $1::text = ''
				then pg_catalog.format('%I', $2::text)
				else pg_catalog.format('%I.%I', $1::text, $2::text)
				end) as oid
		) target
		left join pg_catalog.pg_class c on c.oid = target.oid
		left join pg_catalog.pg_namespace target_ns on target_ns.oid = c.relnamespace
		left join pg_catalog.pg_namespace temp_ns on temp_ns.oid = pg_catalog.pg_my_temp_schema()
		left join pg_catalog.pg_attribute a
		     on a.attrelid = target.oid and a.attname = key.name
		    and a.attnum > 0 and not a.attisdropped
	`, index.Schema, index.Table, index.Columns, index.EarlierTempTable))
	if err != nil {
		return index.refusal(fmt.Sprintf("could not read column bounds in the previous release: %v", err))
	}
	defer rows.Close()
	const tupleHeader = 16
	const alignment = 8
	var total int64 = tupleHeader
	var seen int
	for rows.Next() {
		var tableExists bool
		var name, typ string
		var width int64
		if err := rows.Scan(&tableExists, &name, &typ, &width); err != nil {
			return index.refusal(fmt.Sprintf("could not read column bounds in the previous release: %v", err))
		}
		seen++
		if !tableExists {
			continue
		}
		if index.Method != "btree" {
			return index.refusal("uses an access method without a write-compatibility check for this existing table")
		}
		if width == 0 {
			return index.refusal(fmt.Sprintf("cannot prove a byte bound for column %s.%s (%s) in the previous release", index.table(), name, typ))
		}
		total += (width + alignment - 1) / alignment * alignment
	}
	if err := rows.Err(); err != nil {
		return index.refusal(fmt.Sprintf("could not read column bounds in the previous release: %v", err))
	}
	if seen == 0 || seen != len(index.Columns) {
		return index.refusal("could not read every indexed column")
	}
	if total > limit {
		return index.refusal(fmt.Sprintf("can form a %d-byte index row, exceeding the %d-byte limit", total, limit))
	}
	return nil
}

func replayMigrations(out io.Writer, previous, release, candidate string, pending int, catalog replayCatalog) error {
	if os.Getenv("LEGION_TEST_PG_DSN") == "" {
		return errors.New("rollback replay requires an isolated PostgreSQL server in LEGION_TEST_PG_DSN")
	}
	base, err := os.MkdirTemp("", "daemon-rollback-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(base)
	candidateTree := filepath.Join(base, "candidate")
	if err := os.Mkdir(candidateTree, 0o700); err != nil {
		return err
	}
	migrationPath := daemon + "/internal/store/migrations"
	if err := extractTree(candidate, candidateTree, migrationPath); err != nil {
		return err
	}
	migrationsDir := filepath.Join(candidateTree, migrationPath)
	manifest, err := json.Marshal(catalog)
	if err != nil {
		return err
	}
	checks, err := os.OpenFile(filepath.Join(migrationsDir, replayCatalogManifest), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("create catalog checks for rollback replay: %w", err)
	}
	_, err = checks.Write(manifest)
	if err := errors.Join(err, checks.Close()); err != nil {
		return fmt.Errorf("write catalog checks for rollback replay: %w", err)
	}
	previousTree := filepath.Join(base, "previous")
	if err := os.Mkdir(previousTree, 0o700); err != nil {
		return err
	}
	if err := extractTree(previous, previousTree); err != nil {
		return err
	}
	overlay, err := prepareReplayOverlay(base, previousTree)
	if err != nil {
		return err
	}
	binary, err := os.Executable()
	if err != nil {
		return err
	}
	tree := filepath.Join(previousTree, daemon)
	harnessDSN, drop, err := replayHarness(out, catalog)
	if err != nil {
		return err
	}
	defer drop()
	fmt.Fprintln(out, "Run previous daemon database tests on the untouched release schema")
	baseline, baselineErr := runReplayTests(out, tree, overlay, binary, "", "", pending)
	fmt.Fprintln(out, "Run previous daemon database tests on the candidate-migrated schema")
	migrated, migratedErr := runReplayTests(out, tree, overlay, binary, migrationsDir, harnessDSN, pending)
	return errors.Join(baselineErr, migratedErr, compareReplay(out, release, baseline, migrated))
}

// replayHarness builds the harness database on LEGION_TEST_PG_DSN's server when the previous
// release embeds sessionlog migrations. It returns the database's DSN, empty when the release has
// none, and a function that drops it.
func replayHarness(out io.Writer, catalog replayCatalog) (string, func(), error) {
	harness := catalog.migrationsOf(harnessDatabase)
	if len(harness) == 0 {
		return "", func() {}, nil
	}
	dsn, drop, err := buildHarnessDatabase(context.Background(), os.Getenv("LEGION_TEST_PG_DSN"), harness)
	if err != nil {
		return "", nil, fmt.Errorf("build the harness database from the previous release's sessionlog migrations for rollback replay: %w", err)
	}
	fmt.Fprintf(out, "The replay built the harness database from the previous release's %d sessionlog migrations\n", len(harness))
	return dsn, drop, nil
}

// replayTestEnv is what the previous release's tests add to their environment for the applier:
// this binary, the candidate migrations, how many it must apply, and the harness database.
func replayTestEnv(binary, migrationsDir, harnessDSN string, pending int) []string {
	return []string{"LEGION_ROLLBACK_APPLIER=" + binary, "LEGION_ROLLBACK_MIGRATIONS=" + migrationsDir,
		"LEGION_ROLLBACK_EXPECTED=" + strconv.Itoa(pending), replayHarnessDSN + "=" + harnessDSN}
}

func runReplayTests(out io.Writer, tree, overlay, binary, migrationsDir, harnessDSN string, pending int) (replaySuite, error) {
	// These two tests compare the original release's exact catalog, even when later migrations exist.
	cmd := exec.Command("go", "test", "-json", "-timeout=30m", "-count=1", "-skip", replayTestSkip, "-overlay", overlay, "./internal/store", "./internal/record")
	cmd.Dir = tree
	cmd.Env = append(os.Environ(), replayTestEnv(binary, migrationsDir, harnessDSN, pending)...)
	cmd.Stderr = out
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return replaySuite{}, err
	}
	if err := cmd.Start(); err != nil {
		return replaySuite{}, err
	}
	suite, readErr := readReplayOutput(out, stdout)
	waitErr := cmd.Wait()
	var exit *exec.ExitError
	if errors.As(waitErr, &exit) && exit.ExitCode() == 1 && suite.hasTestFailures() {
		waitErr = nil
	}
	return suite, errors.Join(readErr, waitErr)
}

func extractTree(ref, destination string, paths ...string) error {
	archive, err := os.CreateTemp(destination, "source-*.tar")
	if err != nil {
		return err
	}
	defer os.Remove(archive.Name())
	source := exec.Command("git", append([]string{"archive", "--format=tar", ref}, paths...)...)
	source.Stdout, source.Stderr = archive, os.Stderr
	if err := errors.Join(source.Run(), archive.Close()); err != nil {
		return fmt.Errorf("archive daemon source %s: %w", ref, err)
	}
	extract := exec.Command("tar", "-xf", archive.Name(), "-C", destination)
	extract.Stderr = os.Stderr
	if err := extract.Run(); err != nil {
		return fmt.Errorf("extract daemon source %s: %w", ref, err)
	}
	return nil
}

func prepareReplayOverlay(base, previousTree string) (string, error) {
	original := filepath.Join(previousTree, daemon, "internal/testpg/testdb/template.go")
	source, err := os.ReadFile(original)
	if err != nil {
		return "", fmt.Errorf("read the previous daemon's PostgreSQL test template: %w", err)
	}
	body, err := injectReplay(string(source))
	if err != nil {
		return "", err
	}
	replacement := filepath.Join(base, "template.go")
	if err := os.WriteFile(replacement, []byte(body), 0o600); err != nil {
		return "", err
	}
	replacements := map[string]string{original: replacement}
	historical := filepath.Join(previousTree, daemon, "internal/store/migration_20261225235305_test.go")
	switch fixture, err := os.ReadFile(historical); {
	case err == nil:
		ordered := orderHistoricalClaimFixtures(string(fixture))
		if ordered != string(fixture) {
			path := filepath.Join(base, filepath.Base(historical))
			if err := os.WriteFile(path, []byte(ordered), 0o600); err != nil {
				return "", err
			}
			replacements[historical] = path
		}
	case !errors.Is(err, os.ErrNotExist):
		return "", fmt.Errorf("read historical claim fixture: %w", err)
	}
	contents, err := json.Marshal(map[string]map[string]string{"Replace": replacements})
	if err != nil {
		return "", err
	}
	overlay := filepath.Join(base, "overlay.json")
	return overlay, os.WriteFile(overlay, contents, 0o600)
}

func orderHistoricalClaimFixtures(source string) string {
	const signature = "func TestTheUpgradeMarksEachRetiredClaimAsOneWhoseEndKeptItsTask("
	const unordered = `	for token, want := range map[string]bool{
		"legion-legion-legion-2-implementer": true,
		"legion-legion-legion-2-planner":     false,
		"legion-legion-legion-2-tester":      false,
	} {`
	const ordered = `	for _, fixture := range []struct {
		token string
		want bool
	}{
		{"legion-legion-legion-2-implementer", true},
		{"legion-legion-legion-2-planner", false},
		{"legion-legion-legion-2-tester", false},
	} {
		token, want := fixture.token, fixture.want`
	prefix, testAndRest, found := strings.Cut(source, signature)
	if !found {
		return source
	}
	test, rest, hasNext := strings.Cut(testAndRest, "\nfunc ")
	test = strings.Replace(test, unordered, ordered, 1)
	if hasNext {
		test += "\nfunc " + rest
	}
	return prefix + signature + test
}

func injectReplay(source string) (string, error) {
	const migrate = `	if err := s.migrate(ctx, templateURL); err != nil {
		return fmt.Errorf("migrate the template database: %w", err)
	}`
	const clone = "\treturn clone\n"
	const imports = "import (\n"
	if strings.Count(source, migrate) != 1 || strings.Count(source, imports) != 1 || strings.Count(source, clone) != 1 {
		return "", errors.New("the previous daemon's test database template has no recognized migration hook")
	}
	source = strings.Replace(source, imports, imports+"\t\"os/exec\"\n", 1)
	source = strings.Replace(source, clone, `
	if borrowed == "" && os.Getenv("LEGION_ROLLBACK_MIGRATIONS") != "" {
		t.Log("`+replayClone+`")
	}
`+clone, 1)
	return strings.Replace(source, migrate, migrate+`
	if migrations := os.Getenv("LEGION_ROLLBACK_MIGRATIONS"); migrations != "" {
		cmd := exec.CommandContext(ctx, os.Getenv("LEGION_ROLLBACK_APPLIER"), "--apply-migrations", migrations)
		cmd.Env = append(os.Environ(), "LEGION_ROLLBACK_MIGRATION_DSN="+templateURL)
		output, err := cmd.CombinedOutput()
		if err != nil {
			return fmt.Errorf("apply candidate migrations to the previous test template: %w\n%s", err, output)
		}
		fmt.Fprint(os.Stderr, string(output))
	}`, 1), nil
}

var replayPackages = []string{
	"github.com/sjawhar/legion/daemon/internal/store",
	"github.com/sjawhar/legion/daemon/internal/record",
}

type replayCase struct {
	pkg    string
	result string
	lines  []string
	clone  bool
}

type replaySuite struct {
	cases    map[string]*replayCase
	packages map[string]*replayCase
}

func (suite replaySuite) hasTestFailures() bool {
	for _, test := range suite.cases {
		if test.result == "fail" {
			return true
		}
	}
	return false
}

var replayTraceCount = regexp.MustCompile(`^sqlcheck: [0-9]+ statements sent under a tree scope; `)

// replayProcessLog matches a line of the daemon's own log (log/slog's default handler). Parallel
// tests share that log, so the runner attributes each line to whichever test is active.
var replayProcessLog = regexp.MustCompile(`^\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2}(?:\.\d+)? (?:DEBUG|INFO|WARN|ERROR) `)

func readReplayOutput(out io.Writer, stream io.Reader) (replaySuite, error) {
	suite := replaySuite{cases: map[string]*replayCase{}, packages: map[string]*replayCase{}}
	var problems []error
	scan := bufio.NewScanner(stream)
	scan.Buffer(make([]byte, 4096), 1<<20)
	for scan.Scan() {
		var event struct {
			Action      string
			Package     string
			Test        string
			Output      string
			FailedBuild string
		}
		if err := json.Unmarshal(scan.Bytes(), &event); err != nil {
			problems = append(problems, fmt.Errorf("read previous daemon test event: %w", err))
			continue
		}
		fmt.Fprint(out, event.Output)
		cases, key := suite.cases, event.Package+"/"+event.Test
		if event.Test == "" {
			cases, key = suite.packages, event.Package
			if event.FailedBuild != "" || strings.HasPrefix(event.Output, "panic:") {
				problems = append(problems, fmt.Errorf("previous daemon test infrastructure failed in %s: %s", event.Package, event.Output))
			}
		}
		test := cases[key]
		if test == nil {
			test = &replayCase{pkg: event.Package}
			cases[key] = test
		}
		switch event.Action {
		case "pass", "fail", "skip":
			test.result = event.Action
		}
		line := strings.TrimSpace(event.Output)
		switch {
		case strings.Contains(line, replayClone):
			test.clone = true
		case strings.HasPrefix(line, replayMarker), strings.HasPrefix(line, replayAccepted), strings.HasPrefix(line, "testdb: migrated template "),
			replayProcessLog.MatchString(event.Output):
			// The test runner can attribute fixture progress and the shared process log to any
			// active test. The process log starts its line; a test's own output is indented, so a
			// failure message that continues with a timestamp stays part of the failure.
		case replayTraceCount.MatchString(line), strings.HasPrefix(line, "sqlcheck: no statement was sent under a tree scope,"):
			// The trace reports failure details separately from these counters.
		case line == "PASS", line == "FAIL", strings.HasPrefix(line, "ok\t"), strings.HasPrefix(line, "FAIL\t"):
			// Package result events already record these status lines.
		case line != "" && !strings.HasPrefix(line, "===") && !strings.HasPrefix(line, "---"):
			test.lines = append(test.lines, line)
		}
	}
	if scan.Err() != nil {
		_, _ = io.Copy(io.Discard, stream)
	}
	return suite, errors.Join(append(problems, scan.Err())...)
}

var volatileReplayText = []struct {
	pattern     *regexp.Regexp
	replacement string
}{
	{regexp.MustCompile(`\b\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:?\d{2})?\b`), "<time>"},
	{regexp.MustCompile(`\b(?:\d+(?:\.\d+)?(?:ns|µs|μs|us|ms|s|m|h))+\b`), "<duration>"},
	{regexp.MustCompile(`(127\.0\.0\.1|localhost|\[::1\]):\d+\b`), `${1}:<port>`},
	{regexp.MustCompile(`\b([[:alnum:]_]+)_[0-9a-f]{16}\b`), `${1}_<database-id>`},
	{regexp.MustCompile(`\b[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}\b`), "<uuid>"},
}

func (test *replayCase) diagnostic() string {
	message := strings.Join(test.lines, "\n")
	if message == "" {
		return "no direct diagnostic (see any failing subtests)"
	}
	for _, volatile := range volatileReplayText {
		message = volatile.pattern.ReplaceAllString(message, volatile.replacement)
	}
	return message
}

func (suite replaySuite) validate(schema string) error {
	var problems []error
	for _, pkg := range replayPackages {
		hasResult, hasFailure := false, false
		for _, test := range suite.cases {
			if test.pkg == pkg {
				hasResult = hasResult || test.result != ""
				hasFailure = hasFailure || test.result == "fail"
			}
		}
		state := suite.packages[pkg]
		if !hasResult || state == nil || state.result == "" {
			problems = append(problems, fmt.Errorf("UNKNOWN: %s did not complete tests on the %s schema", pkg, schema))
		} else if state.result == "fail" && !hasFailure {
			problems = append(problems, fmt.Errorf("UNKNOWN: %s failed outside a named test on the %s schema", pkg, schema))
		}
	}
	return errors.Join(problems...)
}

func compareReplay(out io.Writer, release string, baseline, migrated replaySuite) error {
	fmt.Fprintf(out, "%s not covered: asserts no newer migration exists\n", exactCatalogTest)
	fmt.Fprintf(out, "%s not covered: exact catalog-equivalence assertion\nThe private database is upgraded only through the old catalog, so it lacks candidate columns and migration versions.\n", catalogEquivalenceTest)
	var problems []error
	if err := errors.Join(baseline.validate("untouched"), migrated.validate("candidate-migrated")); err != nil {
		if len(baseline.cases) == 0 || len(migrated.cases) == 0 {
			return err
		}
		problems = append(problems, err)
	}
	names := make([]string, 0, len(baseline.cases)+len(migrated.cases))
	for name := range baseline.cases {
		names = append(names, name)
	}
	for name := range migrated.cases {
		if baseline.cases[name] == nil {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	var withClone, withoutClone int
	covered := map[string]bool{}
	for _, name := range names {
		old, next := baseline.cases[name], migrated.cases[name]
		switch {
		case next == nil || next.result == "":
			problems = append(problems, fmt.Errorf("%s has no migrated result", name))
		case old == nil || old.result == "":
			problems = append(problems, fmt.Errorf("UNKNOWN: %s has no untouched result", name))
		case next.result == "skip" && old.result != "skip":
			problems = append(problems, fmt.Errorf("%s skipped on the candidate-migrated schema", name))
		case next.result == "fail" && old.result != "fail":
			problems = append(problems, fmt.Errorf("previous daemon test failed after the candidate migrations: %s\n%s", name, next.diagnostic()))
		case next.result == "fail" && old.diagnostic() != next.diagnostic():
			problems = append(problems, fmt.Errorf("%s failure changed after the candidate migrations\nuntouched: %s\nmigrated: %s", name, old.diagnostic(), next.diagnostic()))
		case next.result == "fail":
			fmt.Fprintf(out, "%s not covered: fails on the untouched %s schema\n%s\n", name, release, next.diagnostic())
		case old.result == "pass" && next.result == "pass" && next.clone:
			covered[next.pkg] = true
			withClone++
		case old.result == "pass" && next.result == "pass":
			withoutClone++
		}
	}
	fmt.Fprintf(out, "%d tests passed on both schemas and used a candidate-migrated database. %d passed on both without using that database.\n", withClone, withoutClone)
	for _, pkg := range replayPackages {
		old, next := baseline.packages[pkg], migrated.packages[pkg]
		if old != nil && next != nil && next.result == "fail" {
			switch {
			case old.result != "fail", old.diagnostic() != next.diagnostic():
				problems = append(problems, fmt.Errorf("%s package failure changed after the candidate migrations\nuntouched: %s\nmigrated: %s", pkg, old.diagnostic(), next.diagnostic()))
			case len(next.lines) > 0:
				fmt.Fprintf(out, "%s package not covered: fails on the untouched %s schema\n%s\n", pkg, release, next.diagnostic())
			}
		}
		if !covered[pkg] {
			problems = append(problems, fmt.Errorf("%s had no passing test against a candidate-migrated database", pkg))
		}
	}
	return errors.Join(problems...)
}
