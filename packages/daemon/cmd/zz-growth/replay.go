//go:build cgo

package main

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

const replayDSN = "LEGION_ROLLBACK_MIGRATION_DSN"
const replayMarker = "rollback replay applied candidate migrations: "
const replayClone = "rollback replay used a candidate-migrated clone"
const replayDatabases = "LEGION_ROLLBACK_DATABASES"
const exactCatalogTest = "TestMigrateAppliesNothingASecondTime"
const catalogEquivalenceTest = "TestADatabaseMainMigratedEndsAtTheSchemaOfAFreshDatabase"
const replayTestSkip = "^(" + exactCatalogTest + "|" + catalogEquivalenceTest + ")$"
const replayCatalogManifest = ".rollback-catalog.json"

// replayHarnessDSN names the harness database the replay builds from the previous release's
// sessionlog migrations, whose schema_version records which of them it applied.
const replayHarnessDSN = "LEGION_ROLLBACK_HARNESS_DSN"

// replayPools are the databases the replay reads: the daemon store's test template, which the
// candidate migrates, and the harness database, nil when the replay has none.
type replayPools struct {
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
	databases := replayPools{store: pool}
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
func replayCandidate(ctx context.Context, out io.Writer, databases replayPools, dir string, migrate func(context.Context) error) error {
	data, err := os.ReadFile(filepath.Join(dir, replayCatalogManifest))
	if err != nil {
		return fmt.Errorf("read catalog checks for rollback replay: %w", err)
	}
	var catalog replayCatalog
	if err := json.Unmarshal(data, &catalog); err != nil {
		return fmt.Errorf("read catalog checks for rollback replay: %w", err)
	}
	for _, part := range catalog.Outside {
		fmt.Fprintf(out, "Not proven: %s%s\n", part, replayNotProven)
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

func checkReplayCatalog(ctx context.Context, out io.Writer, databases replayPools, catalog replayCatalog) error {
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
		// A refusal that an accepted-migration record takes prints as one accepted line with the
		// record's reason, as the applier prints each line it accepts.
		judged := func(line string, err error, record string) {
			switch {
			case err == nil:
				accepted = append(accepted, line)
			case record != "":
				accepted = append(accepted, fmt.Sprintf("%sby record: %s; accepted by record: %s", replayAccepted, strings.Join(strings.Fields(err.Error()), " "), record))
			default:
				problems = append(problems, err)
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
			line, err := checkReplayTrigger(ctx, tx, trigger, release)
			judged(line, err, trigger.Record)
		}
		for _, fk := range catalog.ForeignKeys {
			line, err := checkReplayForeignKey(ctx, tx, fk, release)
			judged(line, err, fk.Record)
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
	build := []string{"test", "-c", "-o", base, "-overlay", overlay}
	for _, pkg := range replayPackages {
		build = append(build, "./"+strings.TrimPrefix(pkg, replayModule))
	}
	cmd := exec.Command("go", build...)
	cmd.Dir, cmd.Stdout, cmd.Stderr = tree, out, out
	fmt.Fprintln(out, "Compile previous daemon database tests")
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("compile previous daemon database tests: %w", err)
	}
	harnessDSN, drop, err := replayHarness(out, catalog)
	if err != nil {
		return err
	}
	defer drop()

	// Some previous-release tests observe sessions across the shared PostgreSQL server.
	fmt.Fprintln(out, "Run previous daemon database tests on the untouched release schema")
	baseline, baselineErr := runReplayTests(out, tree, base, binary, "", "", pending)
	fmt.Fprintln(out, "Run previous daemon database tests on the candidate-migrated schema")
	migrated, migratedErr := runReplayTests(out, tree, base, binary, migrationsDir, harnessDSN, pending)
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

func runReplayTests(out io.Writer, tree, buildDir, binary, migrationsDir, harnessDSN string, pending int) (replaySuite, error) {
	type result struct {
		suite replaySuite
		log   bytes.Buffer
		err   error
	}
	results := make([]result, len(replayPackages))
	var packages sync.WaitGroup
	for i, pkg := range replayPackages {
		p := &results[i]
		packages.Go(func() {
			p.suite, p.err = runReplayPackage(&p.log, tree, buildDir, binary, migrationsDir, harnessDSN, pkg, pending)
		})
	}
	packages.Wait()

	suite := newReplaySuite()
	var problems []error
	for i := range results {
		p := &results[i]
		_, logErr := p.log.WriteTo(out)
		maps.Copy(suite.cases, p.suite.cases)
		maps.Copy(suite.packages, p.suite.packages)
		maps.Copy(suite.databases, p.suite.databases)
		if p.err != nil {
			problems = append(problems, fmt.Errorf("run replay tests in %s: %w", replayPackages[i], p.err))
		}
		problems = append(problems, logErr)
	}
	return suite, errors.Join(problems...)
}

func runReplayPackage(out io.Writer, tree, buildDir, binary, migrationsDir, harnessDSN, pkg string, pending int) (replaySuite, error) {
	const timeout = 30 * time.Minute
	const waitDelay = timeout / 10
	ctx, cancel := context.WithTimeout(context.Background(), timeout+waitDelay)
	defer cancel()

	databases, err := os.CreateTemp("", "rollback-replay-databases-")
	if err != nil {
		return replaySuite{}, err
	}
	defer os.Remove(databases.Name())
	if err := databases.Close(); err != nil {
		return replaySuite{}, err
	}
	test := exec.CommandContext(ctx, filepath.Join(buildDir, filepath.Base(pkg)+".test"),
		"-test.v=test2json", "-test.paniconexit0", "-test.timeout="+timeout.String(), "-test.count=1", "-test.skip", replayTestSkip)
	test.Dir = filepath.Join(tree, strings.TrimPrefix(pkg, replayModule))
	test.Env = append(test.Environ(), replayTestEnv(binary, migrationsDir, harnessDSN, pending)...)
	test.Env = append(test.Env, replayDatabases+"="+databases.Name())
	test.WaitDelay = waitDelay
	var raw bytes.Buffer
	test.Stdout, test.Stderr = &raw, &raw
	started := time.Now()
	testErr := test.Run()
	if testErr != nil {
		// go test adds abnormal exits to the diagnostic before test2json reads it.
		var exit *exec.ExitError
		if ctx.Err() != nil {
			fmt.Fprintf(&raw, "*** Test killed: ran too long (%v).\n", timeout+waitDelay)
		} else if errors.Is(testErr, exec.ErrWaitDelay) {
			fmt.Fprintf(&raw, "*** Test I/O incomplete %v after exiting.\n", waitDelay)
		}
		if !errors.As(testErr, &exit) || !exit.Exited() || raw.Len() == 0 {
			fmt.Fprintln(&raw, testErr)
		} else if raw.Bytes()[raw.Len()-1] != '\n' {
			raw.WriteByte('\n')
		}
		fmt.Fprintf(&raw, "\x16FAIL\t%s\t%.3fs\n", pkg, time.Since(started).Seconds())
	}
	cmd := exec.Command("go", "tool", "test2json", "-p", pkg, "-t")
	cmd.Dir, cmd.Stdin = test.Dir, &raw
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return replaySuite{}, err
	}
	if err := cmd.Start(); err != nil {
		return replaySuite{}, err
	}
	suite, readErr := readReplayOutput(out, stdout)
	waitErr := cmd.Wait()
	_, logErr := stderr.WriteTo(out)
	var exit *exec.ExitError
	if errors.As(testErr, &exit) && suite.hasTestFailures() {
		testErr = nil
	}
	namesErr := readReplayDatabases(databases.Name(), suite.databases)
	if namesErr == nil {
		schema := "untouched"
		if migrationsDir != "" {
			schema = "candidate-migrated"
		}
		namesErr = errors.Join(suite.unnamed(schema)...)
	}
	return suite, errors.Join(readErr, waitErr, logErr, testErr, namesErr)
}

func readReplayDatabases(path string, databases map[string]bool) error {
	contents, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read the rollback replay database names: %w", err)
	}
	if len(contents) == 0 {
		return nil
	}
	names, found := strings.CutSuffix(string(contents), "\n")
	if !found {
		return fmt.Errorf("the rollback replay database names in %s end inside a name", path)
	}
	for _, name := range strings.Split(names, "\n") {
		if !replayDatabaseName.MatchString(name) {
			return fmt.Errorf("the rollback replay database names in %s hold %q, which testdb.RandomName does not draw", path, name)
		}
		databases[name] = true
	}
	return nil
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
	names := filepath.Join(previousTree, daemon, "internal/testpg/testdb/testdb.go")
	source, err = os.ReadFile(names)
	if err != nil {
		return "", fmt.Errorf("read the previous daemon's PostgreSQL test database names: %w", err)
	}
	if body, err = injectReplayDatabases(string(source)); err != nil {
		return "", err
	}
	replacements[names] = filepath.Join(base, "testdb.go")
	if err := os.WriteFile(replacements[names], []byte(body), 0o600); err != nil {
		return "", err
	}
	for name, source := range map[string]string{replayCloneHook: replayCloneSource, replayDatabaseHook: replayDatabaseSource} {
		hook := filepath.Join(previousTree, daemon, "internal/testpg/testdb", name)
		if _, err := os.Lstat(hook); !errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("the previous daemon's PostgreSQL test package already has %s: %v", name, err)
		}
		replacements[hook] = filepath.Join(base, name)
		if err := os.WriteFile(replacements[hook], []byte(source), 0o600); err != nil {
			return "", err
		}
	}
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
		rollbackReplayClone(t)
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

func injectReplayDatabases(source string) (string, error) {
	const named = "\treturn prefix + \"_\" + hex.EncodeToString(suffix[:]), nil\n"
	if strings.Count(source, named) != 1 {
		return "", errors.New("the previous daemon's test database names have no recognized hook")
	}
	return strings.Replace(source, named, `	name := prefix + "_" + hex.EncodeToString(suffix[:])
	if err := rollbackReplayDatabase(name); err != nil {
		return "", err
	}
	return name, nil
`, 1), nil
}

const replayDatabaseHook = "rollback_replay_databases.go"

const replayDatabaseSource = `package testdb

import (
	"errors"
	"os"
)

func rollbackReplayDatabase(name string) error {
	path := os.Getenv("` + replayDatabases + `")
	if path == "" {
		return errors.New("rollback replay: ` + replayDatabases + ` names no file for the database names that testdb draws")
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		return err
	}
	if _, err := file.WriteString(name + "\n"); err != nil {
		file.Close()
		return err
	}
	return file.Close()
}
`

const replayCloneHook = "rollback_replay.go"

const replayCloneSource = `package testdb

import "testing"

func rollbackReplayClone(t testing.TB) {
	t.Log("` + replayClone + `")
}
`

var replayCloneLine = "    " + replayCloneHook + ":" +
	strconv.Itoa(strings.Count(replayCloneSource[:strings.Index(replayCloneSource, "t.Log(")], "\n")+1) + ": " + replayClone

const replayModule = "github.com/sjawhar/legion/daemon/"

var replayPackages = []string{
	replayModule + "internal/store",
	replayModule + "internal/record",
}

type replayReport struct {
	result  string
	name    string
	elapsed string
	line    string
}

type replayPiece struct {
	text     string
	database bool
}

type replayCase struct {
	name      string
	pkg       string
	result    string
	elapsed   string
	lines     []string
	reports   []replayReport
	records   []string
	unplaced  []string
	crashed   bool
	clone     bool
	templates []string
	partial   string
	pending   bool
	kind      string
}

type replaySuite struct {
	cases     map[string]*replayCase
	packages  map[string]*replayCase
	databases map[string]bool
}

func (suite replaySuite) hasTestFailures() bool {
	for _, test := range suite.cases {
		if test.result == "fail" {
			return true
		}
	}
	return false
}

func (suite replaySuite) templates() map[string]int {
	counts := map[string]int{}
	for _, test := range slices.Concat(slices.Collect(maps.Values(suite.cases)), slices.Collect(maps.Values(suite.packages))) {
		for _, prefix := range test.templates {
			counts[prefix]++
		}
	}
	return counts
}

func (suite replaySuite) unnamed(schema string) []error {
	var problems []error
	templates := suite.templates()
	for _, prefix := range slices.Sorted(maps.Keys(templates)) {
		drawn := 0
		for name := range suite.databases {
			if strings.HasPrefix(name, prefix+"_template_") && len(name) == len(prefix+"_template_")+16 {
				drawn++
			}
		}
		if drawn < templates[prefix] {
			problems = append(problems, fmt.Errorf("UNKNOWN: the database hook wrote %d %s_template_ names for %d migrated %s templates on the %s schema", drawn, prefix, templates[prefix], prefix, schema))
		}
	}
	return problems
}

var (
	replayDatabaseName = regexp.MustCompile(`^[A-Za-z0-9_]+_[0-9a-f]{16}$`)
	replayFrameReport  = regexp.MustCompile(`^(?:    )*--- (PASS|FAIL|SKIP): (\S+) \(([0-9]+\.[0-9]+s)\)$`)
	replayApplied      = regexp.MustCompile(`^` + regexp.QuoteMeta(replayMarker) + `[1-9][0-9]*$`)
	replayTemplate     = regexp.MustCompile(`^testdb: migrated template (legion_(?:store|record)_test) in (?:(?:[0-9]+h)?(?:[0-9]+m)?[0-9]+(?:\.[0-9]{1,3})?s|[0-9]+ms)$`)
	replayStoreLog     = regexp.MustCompile(`^([0-9]{4}/[0-9]{2}/[0-9]{2} [0-9]{2}:[0-9]{2}:[0-9]{2}) (?:` + strings.Join(replayQuoted(replayStoreRecords), "|") + `)((?:` + replayStoreField.String() + `)*)$`)
	replayStoreField   = regexp.MustCompile(` [A-Za-z_][A-Za-z0-9_]*=(` + replayFieldValue + `)`)
	replayRetry        = regexp.MustCompile("^" + regexp.QuoteMeta("WARN tree lock: retrying transaction") + " operation=" + replayFieldValue + " reason=" + replayFieldValue + "(?: cause=" + replayFieldValue + ")?$")
	replayIdentifier   = regexp.MustCompile(`[A-Za-z0-9_$]+`)
	replayTraceSummary = regexp.MustCompile(`^sqlcheck: (?:no statement was sent under a tree scope, so this binary's tests checked none` +
		`|[0-9]+ statements sent under a tree scope; [0-9]+ of them the daemon's reads of tree state across the project, or not classed)$`)
	replayElapsed = regexp.MustCompile(`^[0-9]+\.[0-9]{3}s$`)
)

var replayStoreRecords = []string{
	"INFO outbox notice queued",
	"ERROR outbox notice queued outside a commit scope: its line was written at once, before its transaction committed or rolled back",
	"WARN store: a commit's reply was lost; the store says the transaction committed",
	"WARN store: a commit's reply was lost and the store cannot say whether it landed; its commit hooks wait until it can",
	"WARN store: a transaction whose outcome was unknown committed; its commit hooks run now",
	"INFO store: a transaction whose outcome was unknown did not commit; its commit hooks are dropped",
	"ERROR store: the pool closed before the store said whether a transaction committed; its commit hooks did not run",
	"ERROR store: a commit hook the watcher ran panicked",
	"WARN store: the server sets no idle bound on the project's hold, so a silent holder keeps the hold until TCP ends its session",
	"ERROR legion: second pooled connection requested while one is held",
	"WARN legion: a session's connection could not be given back clean, so it is closed and not returned to the pool",
	"WARN legion: a write transaction committed with no write statement; open it read-only",
	"WARN tree lock: retrying transaction",
}

func replayQuoted(texts []string) []string {
	quoted := make([]string, len(texts))
	for i, text := range texts {
		quoted[i] = regexp.QuoteMeta(text)
	}
	return quoted
}

const replayNameDelimiters = " \t'(),.;:=/?[]"

// replayNotProven ends each line the applier prints for a program that an outside input gives.
const replayNotProven = ", which an outside input gives: a configured or agent-supplied program can itself be an SQL client holding the store's credentials"

// replayApplierLine is a line the applier prints while it migrates a template: a check it
// accepted, or a program it cannot prove. The runner attributes it to whichever test is active.
func replayApplierLine(line string) bool {
	return strings.HasPrefix(line, replayAccepted) || strings.HasPrefix(line, "Not proven: ") && strings.HasSuffix(line, replayNotProven)
}

func (test *replayCase) read(output, kind string) {
	for {
		piece, rest, found := strings.Cut(output, "\n")
		if piece != "" || found {
			switch {
			case !test.pending:
				test.pending, test.kind = true, kind
			case test.kind != kind:
				test.kind = "mixed"
			}
			test.partial += piece
		}
		if !found {
			return
		}
		test.classify(test.partial, test.kind)
		test.partial, test.pending = "", false
		output = rest
	}
}

func (test *replayCase) finish() {
	if test.pending {
		test.classify(test.partial, test.kind)
		test.partial, test.pending = "", false
	}
}

func (test *replayCase) classify(line, kind string) {
	if test.name != "" && (test.crashed || kind != "frame" && (strings.HasPrefix(line, "panic: ") || strings.HasPrefix(line, "fatal error: "))) {
		test.crashed = true
		test.lines = append(test.lines, line)
		return
	}
	switch {
	case kind == "frame" && test.name == "":
		if line == "PASS" || line == "FAIL" {
			return
		}
		if elapsed, found := strings.CutPrefix(line, "FAIL\t"+test.pkg+"\t"); found && replayElapsed.MatchString(elapsed) {
			return
		}
	case kind == "frame":
		if report := replayFrameReport.FindStringSubmatch(line); report != nil && report[2] == test.name {
			test.reports = append(test.reports, replayReport{result: strings.ToLower(report[1]), name: report[2], elapsed: report[3], line: line})
			return
		}
		if line == "=== RUN   "+test.name || line == "=== PAUSE "+test.name || line == "=== CONT  "+test.name {
			return
		}
	case kind == "":
		if replayApplied.MatchString(line) || replayApplierLine(line) {
			return
		}
		if template := replayTemplate.FindStringSubmatch(line); template != nil {
			test.templates = append(test.templates, template[1])
			return
		}
		if test.name == "" && replayTraceSummary.MatchString(line) {
			return
		}
		if test.name != "" && line == replayCloneLine {
			test.clone = true
			return
		}
		if replayStoreRecord(line) {
			test.records = append(test.records, line)
			return
		}
	}
	if test.name != "" && kind != "frame" && !strings.HasPrefix(line, "    ") {
		test.unplaced = append(test.unplaced, line)
	}
	test.lines = append(test.lines, line)
}

func replayStoreRecord(line string) bool {
	record := replayStoreLog.FindStringSubmatch(line)
	if record == nil {
		return false
	}
	if _, err := time.Parse("2006/01/02 15:04:05", record[1]); err != nil {
		return false
	}
	for _, field := range replayStoreField.FindAllStringSubmatch(record[2], -1) {
		if value := field[1]; strings.HasPrefix(value, `"`) {
			if text, err := strconv.Unquote(value); err != nil || strconv.Quote(text) != value {
				return false
			}
		}
	}
	return true
}

const replayFieldValue = `(?:"(?:[^"\\]|\\.)*"|[^\s"=]+)`

var replayFieldShapes = map[string]string{"transaction": `[1-9][0-9]*`, "hooks": `(?:0|[1-9][0-9]*)`}

func replayKeyed(message string, keys ...string) *regexp.Regexp {
	pattern := "^" + regexp.QuoteMeta(message)
	for _, key := range keys {
		pattern += " " + key + "=" + cmp.Or(replayFieldShapes[key], replayFieldValue)
	}
	return regexp.MustCompile(pattern + "$")
}

type replayOutcome struct {
	line    int
	message string
	pattern *regexp.Regexp
}

func replayOutcomeRecord(line int, message string, keys ...string) replayOutcome {
	return replayOutcome{line: line, message: message, pattern: replayKeyed(message, keys...)}
}

var replayOutcomes = []replayOutcome{
	replayOutcomeRecord(435, "WARN store: a commit's reply was lost; the store says the transaction committed", "transaction", "error"),
	replayOutcomeRecord(442, "WARN store: a commit's reply was lost and the store cannot say whether it landed; its commit hooks wait until it can",
		"transaction", "hooks", "error", "status_error"),
	replayOutcomeRecord(542, "WARN store: a transaction whose outcome was unknown committed; its commit hooks run now", "transaction", "hooks"),
	replayOutcomeRecord(546, "INFO store: a transaction whose outcome was unknown did not commit; its commit hooks are dropped", "transaction", "hooks"),
	replayOutcomeRecord(549, "ERROR store: the pool closed before the store said whether a transaction committed; its commit hooks did not run", "transaction", "hooks"),
}

const (
	replayReadCommitted = iota
	replayUnread
	replayWatchedCommitted
	replayWatchedAborted
	replayWatchedClosed
)

func replayLostReplies(outcomes [][]string) (committed, unresolved int) {
	committed = len(outcomes[replayReadCommitted]) + len(outcomes[replayWatchedCommitted])
	unresolved = len(outcomes[replayUnread]) - len(outcomes[replayWatchedCommitted]) - len(outcomes[replayWatchedAborted])
	return committed, unresolved
}

const replayStamp = "2006/01/02 15:04:05 "

type replayRecords struct {
	compared, retried map[string][]string
	outcomes          [][]string
}

func (suite replaySuite) storeRecords(pkg string) replayRecords {
	records := replayRecords{compared: map[string][]string{}, retried: map[string][]string{}, outcomes: make([][]string, len(replayOutcomes))}
	tests := slices.Collect(maps.Values(suite.cases))
	if state := suite.packages[pkg]; state != nil {
		tests = append(tests, state)
	}
	for _, test := range tests {
		if test.pkg != pkg {
			continue
		}
		for _, line := range test.records {
			text := line[len(replayStamp):]
			_, pieces := suite.render([]string{text})
			var key strings.Builder
			for _, piece := range pieces {
				fmt.Fprintf(&key, "%t%q", piece.database, piece.text)
			}
			outcome := slices.IndexFunc(replayOutcomes, func(outcome replayOutcome) bool { return outcome.pattern.MatchString(text) })
			switch {
			case replayRetry.MatchString(text):
				records.retried[key.String()] = append(records.retried[key.String()], line)
			case outcome >= 0:
				records.outcomes[outcome] = append(records.outcomes[outcome], line)
			default:
				records.compared[key.String()] = append(records.compared[key.String()], line)
			}
		}
	}
	for _, lines := range records.compared {
		slices.Sort(lines)
	}
	for _, lines := range records.retried {
		slices.Sort(lines)
	}
	for _, lines := range records.outcomes {
		slices.Sort(lines)
	}
	return records
}

func replayRecordCount(records map[string][]string) int {
	count := 0
	for _, lines := range records {
		count += len(lines)
	}
	return count
}

func compareReplayRecords(out io.Writer, pkg string, baseline, migrated replaySuite) error {
	old, next := baseline.storeRecords(pkg), migrated.storeRecords(pkg)
	fmt.Fprintf(out, "%s store logger records, compared in any order whatever test go test names: %d on the untouched schema, %d on the candidate-migrated schema\n",
		pkg, replayRecordCount(old.compared), replayRecordCount(next.compared))
	fmt.Fprintf(out, "%s tree lock retry records, whose number depends on timing, compared by text alone: %d on the untouched schema, %d on the candidate-migrated schema\n",
		pkg, replayRecordCount(old.retried), replayRecordCount(next.retried))
	retries := slices.Sorted(maps.Keys(old.retried))
	for _, key := range slices.Sorted(maps.Keys(next.retried)) {
		if old.retried[key] == nil {
			retries = append(retries, key)
		}
	}
	var untouchedOnly, migratedOnly []string
	for _, key := range retries {
		before, after := old.retried[key], next.retried[key]
		text := slices.Concat(before, after)[0][len(replayStamp):]
		fmt.Fprintf(out, "%s tree lock retry record %s: %d on the untouched schema, %d on the candidate-migrated schema\n", pkg, text, len(before), len(after))
		switch {
		case len(after) == 0:
			untouchedOnly = append(untouchedOnly, before...)
		case len(before) == 0:
			migratedOnly = append(migratedOnly, after...)
		}
	}
	fmt.Fprintf(out, "%s store commit outcome records, whose text holds the transaction id and depends on timing: %d on the untouched schema, %d on the candidate-migrated schema\n",
		pkg, len(slices.Concat(old.outcomes...)), len(slices.Concat(next.outcomes...)))
	for i, outcome := range replayOutcomes {
		fmt.Fprintf(out, "%s store commit outcome records of commit.go:%d, %s: %d on the untouched schema, %d on the candidate-migrated schema\n",
			pkg, outcome.line, outcome.message, len(old.outcomes[i]), len(next.outcomes[i]))
	}
	committed, unresolved := replayLostReplies(old.outcomes)
	nextCommitted, nextUnresolved := replayLostReplies(next.outcomes)
	fmt.Fprintf(out, "%s lost commit replies, C proved committed (commit.go:435 and :542) and U unresolved (commit.go:442 less :542 and :546): C %d and U %d on the untouched schema, C %d and U %d on the candidate-migrated schema\n",
		pkg, committed, unresolved, nextCommitted, nextUnresolved)
	var outcomes []error
	for _, side := range []struct {
		schema   string
		outcomes [][]string
		left     int
	}{{"untouched", old.outcomes, unresolved}, {"candidate-migrated", next.outcomes, nextUnresolved}} {
		if side.left >= 0 && len(side.outcomes[replayWatchedClosed]) <= side.left {
			continue
		}
		var refusal strings.Builder
		fmt.Fprintf(&refusal, "%s lost commit reply records are inconsistent on the %s schema: %d of commit.go:442 but %d of commit.go:542, %d of commit.go:546 and %d of commit.go:549",
			pkg, side.schema, len(side.outcomes[replayUnread]), len(side.outcomes[replayWatchedCommitted]), len(side.outcomes[replayWatchedAborted]), len(side.outcomes[replayWatchedClosed]))
		for _, line := range slices.Sorted(slices.Values(slices.Concat(side.outcomes...))) {
			fmt.Fprintf(&refusal, "\non the %s schema: %s", side.schema, line)
		}
		outcomes = append(outcomes, errors.New(refusal.String()))
	}
	if len(outcomes) == 0 && (committed > nextCommitted+nextUnresolved || nextCommitted > committed+unresolved) {
		var refusal strings.Builder
		fmt.Fprintf(&refusal, "%s lost commit replies differ after the candidate migrations: C %d and U %d on the untouched schema allow %d to %d committed, C %d and U %d on the candidate-migrated schema allow %d to %d committed",
			pkg, committed, unresolved, committed, committed+unresolved, nextCommitted, nextUnresolved, nextCommitted, nextCommitted+nextUnresolved)
		for _, line := range slices.Sorted(slices.Values(slices.Concat(old.outcomes...))) {
			fmt.Fprintf(&refusal, "\non the untouched schema: %s", line)
		}
		for _, line := range slices.Sorted(slices.Values(slices.Concat(next.outcomes...))) {
			fmt.Fprintf(&refusal, "\non the candidate-migrated schema: %s", line)
		}
		outcomes = append(outcomes, errors.New(refusal.String()))
	}
	for key, before := range old.compared {
		if after := next.compared[key]; len(before) > len(after) {
			untouchedOnly = append(untouchedOnly, before[len(after):]...)
		}
	}
	for key, after := range next.compared {
		if before := old.compared[key]; len(after) > len(before) {
			migratedOnly = append(migratedOnly, after[len(before):]...)
		}
	}
	if len(untouchedOnly)+len(migratedOnly) == 0 {
		return errors.Join(outcomes...)
	}
	slices.Sort(untouchedOnly)
	slices.Sort(migratedOnly)
	var refusal strings.Builder
	fmt.Fprintf(&refusal, "%s store logger records differ after the candidate migrations", pkg)
	for _, line := range untouchedOnly {
		fmt.Fprintf(&refusal, "\non the untouched schema only: %s", line)
	}
	for _, line := range migratedOnly {
		fmt.Fprintf(&refusal, "\non the candidate-migrated schema only: %s", line)
	}
	return errors.Join(append([]error{errors.New(refusal.String())}, outcomes...)...)
}

func newReplaySuite() replaySuite {
	return replaySuite{cases: map[string]*replayCase{}, packages: map[string]*replayCase{}, databases: map[string]bool{}}
}

func readReplayOutput(out io.Writer, stream io.Reader) (replaySuite, error) {
	suite := newReplaySuite()
	var problems []error
	scan := bufio.NewScanner(stream)
	scan.Buffer(make([]byte, 4096), 1<<20)
	for scan.Scan() {
		var event struct {
			Action      string
			Package     string
			Test        string
			Elapsed     *float64
			Output      string
			OutputType  string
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
			test = &replayCase{name: event.Test, pkg: event.Package}
			cases[key] = test
		}
		switch event.Action {
		case "pass", "fail", "skip":
			test.result = event.Action
			if event.Elapsed != nil {
				test.elapsed = strconv.FormatFloat(*event.Elapsed, 'f', 2, 64) + "s"
			}
			test.finish()
		case "output":
			test.read(event.Output, event.OutputType)
		}
	}
	if scan.Err() != nil {
		_, _ = io.Copy(io.Discard, stream)
	}
	for _, test := range suite.cases {
		test.finish()
	}
	for _, pkg := range suite.packages {
		pkg.finish()
	}
	for _, key := range slices.Sorted(maps.Keys(suite.cases)) {
		problems = append(problems, suite.cases[key].unpackaged()...)
	}
	if pkg := suite.packages[""]; pkg != nil {
		problems = append(problems, pkg.unpackaged()...)
	}
	return suite, errors.Join(append(problems, scan.Err())...)
}

func (test *replayCase) unpackaged() []error {
	if test.pkg != "" {
		return nil
	}
	var problems []error
	for _, record := range test.records {
		problems = append(problems, fmt.Errorf("UNKNOWN: an output event with a store logger record has no Package: %q", record))
	}
	return problems
}

func (suite replaySuite) diagnostic(name string) (string, []replayPiece) {
	var reports []string
	for key, test := range suite.cases {
		if key == name || strings.HasPrefix(key, name+"/") {
			for _, report := range test.reports {
				if report.result == test.result && report.elapsed == test.elapsed {
					reports = append(reports, "--- "+strings.ToUpper(report.result)+": "+report.name+" (<duration>)")
				} else {
					reports = append(reports, report.line)
				}
			}
		}
	}
	slices.SortFunc(reports, func(a, b string) int {
		_, a, _ = strings.Cut(a, ": ")
		_, b, _ = strings.Cut(b, ": ")
		return strings.Compare(a, b)
	})
	return suite.render(slices.Concat(suite.cases[name].lines, reports))
}

func (suite replaySuite) render(lines []string) (string, []replayPiece) {
	message := strings.Join(lines, "\n")
	if len(lines) == 0 {
		message = "no direct diagnostic (see any failing subtests)"
	}
	var pieces []replayPiece
	for _, line := range lines {
		start := 0
		for _, span := range replayIdentifier.FindAllStringIndex(line, -1) {
			if token := line[span[0]:span[1]]; suite.databases[token] && replayNameStandsAlone(line, span[0], span[1]) {
				pieces = append(pieces, replayPiece{text: line[start:span[0]]}, replayPiece{text: token[:strings.LastIndexByte(token, '_')], database: true})
				start = span[1]
			}
		}
		pieces = append(pieces, replayPiece{text: line[start:]}, replayPiece{text: "\n"})
	}
	return message, pieces
}

func replayNameStandsAlone(line string, from, to int) bool {
	for next := 0; ; {
		open := strings.IndexByte(line[next:], '"')
		if open < 0 || next+open >= to {
			return replayDelimited(line, from, to)
		}
		open += next
		closing := open + 1
		for {
			quote := strings.IndexByte(line[closing:], '"')
			if quote < 0 {
				closing = len(line)
				break
			}
			closing += quote
			if closing+1 < len(line) && line[closing+1] == '"' {
				closing += 2
				continue
			}
			break
		}
		if from <= closing {
			return open+1 == from && closing == to && closing < len(line) && replayDelimited(line, open, closing+1)
		}
		next = closing + 1
	}
}

func replayDelimited(line string, from, to int) bool {
	before, _ := utf8.DecodeLastRuneInString(line[:from])
	after, _ := utf8.DecodeRuneInString(line[to:])
	return (from == 0 || strings.ContainsRune(replayNameDelimiters, before)) &&
		(to == len(line) || strings.ContainsRune(replayNameDelimiters, after))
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
	return errors.Join(append(problems, suite.unnamed(schema)...)...)
}

func (suite replaySuite) drawn(schema string) string {
	templates := 0
	for _, count := range suite.templates() {
		templates += count
	}
	return fmt.Sprintf("database hook wrote %d names for %d migrated templates on the %s schema", len(suite.databases), templates, schema)
}

func compareReplay(out io.Writer, release string, baseline, migrated replaySuite) error {
	fmt.Fprintf(out, "%s not covered: asserts no newer migration exists\n", exactCatalogTest)
	fmt.Fprintf(out, "%s not covered: exact catalog-equivalence assertion\nThe private database is upgraded only through the old catalog, so it lacks candidate columns and migration versions.\n", catalogEquivalenceTest)
	fmt.Fprintf(out, "The %s\nThe %s\n", baseline.drawn("untouched"), migrated.drawn("candidate-migrated"))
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
		case next.result == "fail":
			untouched, untouchedPieces := baseline.diagnostic(name)
			candidate, candidatePieces := migrated.diagnostic(name)
			if old.result != "fail" {
				problems = append(problems, fmt.Errorf("previous daemon test failed after the candidate migrations: %s\n%s", name, candidate))
				break
			}
			for _, line := range old.unplaced {
				problems = append(problems, fmt.Errorf("%s has a line on the untouched schema that is neither its own output nor a store logger record: %q", name, line))
			}
			for _, line := range next.unplaced {
				problems = append(problems, fmt.Errorf("%s has a line on the candidate-migrated schema that is neither its own output nor a store logger record: %q", name, line))
			}
			switch {
			case !slices.Equal(untouchedPieces, candidatePieces):
				problems = append(problems, fmt.Errorf("%s failure changed after the candidate migrations\nuntouched: %s\nmigrated: %s", name, untouched, candidate))
			case len(old.unplaced)+len(next.unplaced) == 0:
				fmt.Fprintf(out, "%s not covered: fails on the untouched %s schema\n%s\n", name, release, candidate)
			}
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
			untouched, untouchedPieces := baseline.render(old.lines)
			candidate, candidatePieces := migrated.render(next.lines)
			switch {
			case old.result != "fail", !slices.Equal(untouchedPieces, candidatePieces):
				problems = append(problems, fmt.Errorf("%s package failure changed after the candidate migrations\nuntouched: %s\nmigrated: %s", pkg, untouched, candidate))
			case len(next.lines) > 0:
				fmt.Fprintf(out, "%s package not covered: fails on the untouched %s schema\n%s\n", pkg, release, candidate)
			}
		}
		if err := compareReplayRecords(out, pkg, baseline, migrated); err != nil {
			problems = append(problems, err)
		}
		if !covered[pkg] {
			problems = append(problems, fmt.Errorf("%s had no passing test against a candidate-migrated database", pkg))
		}
	}
	return errors.Join(problems...)
}
