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
	"unicode"
	"unicode/utf8"

	pgquery "github.com/pganalyze/pg_query_go/v6"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

const replayDSN = "LEGION_ROLLBACK_MIGRATION_DSN"
const replayMarker = "rollback replay applied candidate migrations: "
const replayClone = "rollback replay used a candidate-migrated clone"
const replayDatabases = "LEGION_ROLLBACK_DATABASES"
const replayColumns = "LEGION_ROLLBACK_COLUMNS"
const exactCatalogTest = "TestMigrateAppliesNothingASecondTime"
const catalogEquivalenceTest = "TestADatabaseMainMigratedEndsAtTheSchemaOfAFreshDatabase"
const replayTestSkip = "^(" + exactCatalogTest + "|" + catalogEquivalenceTest + ")$"
const replayIndexManifest = ".rollback-indexes.json"
const replayWaysBack = ".rollback-ways-back.json"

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
	if err := checkReplayIndexes(ctx, pool, dir); err != nil {
		return err
	}
	applied, err := pool.Migrate(ctx, all)
	if err != nil {
		return err
	}
	if applied != expected {
		return fmt.Errorf("rollback replay applied %d of %d candidate migrations", applied, expected)
	}
	fmt.Fprintf(out, "%s%d\n", replayMarker, applied)
	return nil
}

func writeReplayColumns(ctx context.Context, path string) error {
	dsn := os.Getenv(replayDSN)
	if dsn == "" {
		return fmt.Errorf("%s is required", replayDSN)
	}
	pool, err := pg.Open(ctx, dsn)
	if err != nil {
		return fmt.Errorf("open rollback test template: %w", err)
	}
	defer pool.Close()
	var lines strings.Builder
	err = pool.Read(pg.InClass(ctx, pg.ClassBoot), pg.RepeatableRead, func(ctx context.Context, tx pg.Tx) error {
		lines.Reset()
		rows, err := tx.Query(ctx, pg.Read(`
			select n.nspname, c.relname, a.attname
			from pg_catalog.pg_attribute a
			join pg_catalog.pg_class c on c.oid = a.attrelid
			join pg_catalog.pg_namespace n on n.oid = c.relnamespace
			where c.relkind in ('r', 'p', 'f') and a.attnum > 0 and not a.attisdropped
				and n.nspname <> 'information_schema' and n.nspname !~ '^pg_'
			union all
			select n.nspname, c.relname, ''
			from pg_catalog.pg_class c
			join pg_catalog.pg_namespace n on n.oid = c.relnamespace
			where n.nspname <> 'information_schema' and n.nspname !~ '^pg_'
		`))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var schema, table, name string
			if err := rows.Scan(&schema, &table, &name); err != nil {
				return err
			}
			lines.WriteString(replayCatalogLine(column{relation: relation{schema: schema, table: table}, name: name}) + "\n")
		}
		return rows.Err()
	})
	if err != nil {
		return fmt.Errorf("read the relations and columns of the rollback test template: %w", err)
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		return err
	}
	_, err = file.WriteString(lines.String())
	return errors.Join(err, file.Close())
}

func replayCatalogLine(entry column) string {
	line := strconv.Quote(entry.schema) + " " + strconv.Quote(entry.table)
	if entry.name != "" {
		line += " " + strconv.Quote(entry.name)
	}
	return line
}

func checkReplayIndexes(ctx context.Context, pool *pg.Pool, dir string) error {
	data, err := os.ReadFile(filepath.Join(dir, replayIndexManifest))
	if err != nil {
		return fmt.Errorf("read index checks for rollback replay: %w", err)
	}
	var indexes []indexCheck
	if err := json.Unmarshal(data, &indexes); err != nil {
		return fmt.Errorf("read index checks for rollback replay: %w", err)
	}
	if len(indexes) == 0 {
		return nil
	}
	ctx = pg.InClass(ctx, pg.ClassBoot)
	check := func(ctx context.Context, tx pg.Tx) error {
		var blockSize int64
		if err := tx.QueryRow(ctx, pg.Read("select pg_catalog.current_setting('block_size')::bigint")).Scan(&blockSize); err != nil {
			return fmt.Errorf("read PostgreSQL block size for rollback replay: %w", err)
		}
		const pageOverhead = 56
		const itemAlignment = 8
		const heapTIDSize = 8
		limit := (blockSize-pageOverhead)/3/itemAlignment*itemAlignment - heapTIDSize
		var problems []error
		for _, index := range indexes {
			if err := checkReplayIndex(ctx, tx, index, limit); err != nil {
				problems = append(problems, err)
			}
		}
		return errors.Join(problems...)
	}
	if !slices.ContainsFunc(indexes, func(index indexCheck) bool { return index.EarlierTempTable }) {
		return pool.Read(ctx, pg.RepeatableRead, check)
	}
	return pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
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

func replayMigrations(out io.Writer, previous, release, candidate string, pending int, indexes []indexCheck, added, ifTableNew []column) error {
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
	manifest, err := json.Marshal(indexes)
	if err != nil {
		return err
	}
	checks, err := os.OpenFile(filepath.Join(migrationsDir, replayIndexManifest), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("create index checks for rollback replay: %w", err)
	}
	_, err = checks.Write(manifest)
	if err := errors.Join(err, checks.Close()); err != nil {
		return fmt.Errorf("write index checks for rollback replay: %w", err)
	}
	previousTree := filepath.Join(base, "previous")
	if err := os.Mkdir(previousTree, 0o700); err != nil {
		return err
	}
	if err := extractTree(previous, previousTree); err != nil {
		return err
	}
	if err := writeReplayWaysBack(migrationsDir, filepath.Join(previousTree, migrationPath)); err != nil {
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

	// Some previous-release tests observe sessions across the shared PostgreSQL server.
	return replaySchemas(out, release, tree, base, binary, migrationsDir, pending, added, ifTableNew)
}

func replaySchemas(out io.Writer, release, tree, buildDir, binary, migrationsDir string, pending int, added, ifTableNew []column) error {
	fmt.Fprintln(out, "Run previous daemon database tests on the untouched release schema")
	baseline, baselineErr := runReplayTests(out, tree, buildDir, binary, "", pending, nil)
	var catalogErr error
	if len(added)+len(ifTableNew) > 0 && len(baseline.catalog) == 0 {
		catalogErr = fmt.Errorf("UNKNOWN: the replay read no relation or column of a test template on the untouched %s schema, so it cannot tell which columns the candidate migrations add", release)
	} else {
		ifTableNew = slices.DeleteFunc(slices.Clone(ifTableNew), func(c column) bool { return baseline.catalog[column{relation: c.relation}] })
		added = slices.DeleteFunc(slices.Clone(added), func(c column) bool { return baseline.catalog[c] })
	}
	var names []string
	for _, c := range slices.Concat(added, ifTableNew) {
		names = append(names, c.table+"."+c.name)
	}
	skip := newColumnSubtests(baseline, names)
	names = slices.Sorted(maps.Keys(skip))
	fmt.Fprintln(out, "Run previous daemon database tests on the candidate-migrated schema")
	migrated, migratedErr := runReplayTests(out, tree, buildDir, binary, migrationsDir, pending, names)
	for _, name := range names {
		noun := "column"
		if len(skip[name]) > 1 {
			noun = "columns"
		}
		fmt.Fprintf(out, "Left out on the candidate-migrated schema: any subtest named %s one level below a test, with every subtest below it. go test gives that name to a subtest named for the %s %s, which the candidate migrations add, and no subtest of that name, nor any subtest below one, ran on the untouched %s schema\n", name, noun, strings.Join(skip[name], " and "), release)
	}
	return errors.Join(baselineErr, catalogErr, migratedErr, compareReplay(out, release, baseline, migrated))
}

// writeReplayWaysBack writes, beside the candidate migrations, the way back of each one the previous
// release lacks, newest first: the ways back an operator runs before the previous release's own. It
// marks each way back that keeps its migration's schema_version row. The template's applier reads the
// whole candidate set through migrations.Load; this reads only its new files.
func writeReplayWaysBack(candidateDir, previousDir string) error {
	previous, err := filepath.Glob(filepath.Join(previousDir, "*.up.sql"))
	if err != nil {
		return err
	}
	known := map[string]bool{}
	for _, path := range previous {
		known[filepath.Base(path)] = true
	}
	candidate, err := filepath.Glob(filepath.Join(candidateDir, "*.up.sql"))
	if err != nil {
		return err
	}
	var added []migrations.Migration
	for _, path := range candidate {
		name := filepath.Base(path)
		if known[name] {
			continue
		}
		digits, _, _ := strings.Cut(name, "_")
		version, err := strconv.Atoi(digits)
		if err != nil {
			return fmt.Errorf("read the version of the candidate migration %s: %w", name, err)
		}
		sql, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		added = append(added, migrations.Migration{Version: version, Name: name, SQL: string(sql)})
	}
	slices.SortFunc(added, func(a, b migrations.Migration) int { return cmp.Compare(b.Version, a.Version) })
	type wayBack struct {
		Version     int    `json:"version"`
		Name        string `json:"name"`
		Block       string `json:"block"`
		KeepsItsRow bool   `json:"keepsItsRow"`
	}
	newer := []wayBack{}
	for _, migration := range added {
		block, err := migrations.WayBackOf(migration)
		if errors.Is(err, migrations.ErrNoWayBack) {
			continue
		}
		if err != nil {
			return fmt.Errorf("read the candidate's way back of %s: %w", migration.Name, err)
		}
		newer = append(newer, wayBack{migration.Version, migration.Name, block, keepsItsRow(migration.Version, block)})
	}
	data, err := json.Marshal(newer)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(candidateDir, replayWaysBack), data, 0o600)
}

// keepsItsRow reports whether the way back of version leaves its migration's schema_version row. A way
// back normally deletes that row, so a later chain on the same database asks and skips it.
func keepsItsRow(version int, block string) bool {
	deletes := regexp.MustCompile(`(?i)delete\s+from\s+(public\.)?schema_version\s+where\s+version\s*=\s*` + strconv.Itoa(version) + `\b`)
	return !deletes.MatchString(block)
}

func newColumnSubtests(baseline replaySuite, added []string) map[string][]string {
	untouched := map[string]bool{}
	var long []string
	for _, test := range baseline.cases {
		long = append(long, test.long...)
		if _, below, ok := strings.Cut(test.name, "/"); ok {
			subtest, _, _ := strings.Cut(below, "/")
			untouched[subtest] = true
		}
	}
	for _, pkg := range baseline.packages {
		long = append(long, pkg.long...)
	}
	for _, line := range long {
		for _, element := range strings.Split(line, "/")[1:] {
			if end := strings.IndexFunc(element, func(r rune) bool { return unicode.IsSpace(r) || !strconv.IsPrint(r) }); end >= 0 {
				element = element[:end]
			}
			untouched[element] = true
		}
	}
	skip := map[string][]string{}
	for _, column := range added {
		name := rewriteSubtestName(column)
		kept := strings.Contains(name, "/") || untouched[name]
		for i, r := range name {
			kept = kept || r == '#' && i > 0 && untouched[name[:i]]
		}
		if quoted := strconv.Quote(column); !kept && !slices.Contains(skip[name], quoted) {
			skip[name] = append(skip[name], quoted)
		}
	}
	for _, columns := range skip {
		slices.Sort(columns)
	}
	return skip
}

func rewriteSubtestName(name string) string {
	var b strings.Builder
	for _, r := range name {
		switch {
		case unicode.IsSpace(r):
			b.WriteByte('_')
		case !strconv.IsPrint(r):
			quoted := strconv.QuoteRune(r)
			b.WriteString(quoted[1 : len(quoted)-1])
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func addedColumns(sql string) (columns, ifTableNew []column) {
	tree, err := pgquery.Parse(sql)
	if err != nil {
		return nil, nil
	}
	for _, statement := range tree.GetStmts() {
		stmt := statement.GetStmt()
		if create := stmt.GetCreateStmt(); create != nil {
			for _, element := range create.GetTableElts() {
				def := element.GetColumnDef()
				if def == nil {
					continue
				}
				added := column{relation: tableOf(create.GetRelation()), name: def.GetColname()}
				if create.GetIfNotExists() {
					ifTableNew = append(ifTableNew, added)
				} else {
					columns = append(columns, added)
				}
			}
		}
		alter := stmt.GetAlterTableStmt()
		if alter == nil || alter.GetObjtype() == pgquery.ObjectType_OBJECT_TYPE {
			continue
		}
		for _, command := range alter.GetCmds() {
			cmd := command.GetAlterTableCmd()
			if def := cmd.GetDef().GetColumnDef(); cmd.GetSubtype() == pgquery.AlterTableType_AT_AddColumn && def != nil {
				columns = append(columns, column{relation: tableOf(alter.GetRelation()), name: def.GetColname()})
			}
		}
	}
	return columns, ifTableNew
}

func runReplayTests(out io.Writer, tree, buildDir, binary, migrationsDir string, pending int, skip []string) (replaySuite, error) {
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
			p.suite, p.err = runReplayPackage(&p.log, tree, buildDir, binary, migrationsDir, pkg, pending, skip)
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
		maps.Copy(suite.catalog, p.suite.catalog)
		if p.err != nil {
			problems = append(problems, fmt.Errorf("run replay tests in %s: %w", replayPackages[i], p.err))
		}
		problems = append(problems, logErr)
	}
	return suite, errors.Join(problems...)
}

func runReplayPackage(out io.Writer, tree, buildDir, binary, migrationsDir, pkg string, pending int, skip []string) (replaySuite, error) {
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
	columns, err := os.CreateTemp("", "rollback-replay-columns-")
	if err != nil {
		return replaySuite{}, err
	}
	defer os.Remove(columns.Name())
	if err := columns.Close(); err != nil {
		return replaySuite{}, err
	}
	pattern := replayTestSkip
	if len(skip) > 0 {
		pattern += "|/^(" + strings.Join(replayQuoted(skip), "|") + ")$"
	}
	test := exec.CommandContext(ctx, filepath.Join(buildDir, filepath.Base(pkg)+".test"),
		"-test.v=test2json", "-test.paniconexit0", "-test.timeout="+timeout.String(), "-test.count=1", "-test.skip", pattern)
	test.Dir = filepath.Join(tree, strings.TrimPrefix(pkg, replayModule))
	test.Env = append(test.Environ(), "LEGION_ROLLBACK_APPLIER="+binary, "LEGION_ROLLBACK_MIGRATIONS="+migrationsDir,
		"LEGION_ROLLBACK_EXPECTED="+strconv.Itoa(pending), replayDatabases+"="+databases.Name(), replayColumns+"="+columns.Name())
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
	columnsErr := readReplayColumns(columns.Name(), suite.catalog)
	return suite, errors.Join(readErr, waitErr, logErr, testErr, namesErr, columnsErr)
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
		return fmt.Errorf("the rollback replay database names in %s end in a line with no newline", path)
	}
	for _, name := range strings.Split(names, "\n") {
		if !replayDatabaseName.MatchString(name) {
			return fmt.Errorf("the rollback replay database names in %s hold %q, which testdb.RandomName does not draw", path, name)
		}
		databases[name] = true
	}
	return nil
}

func readReplayColumns(path string, catalog map[column]bool) error {
	contents, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read the relations and columns of the rollback replay's test templates: %w", err)
	}
	if len(contents) == 0 {
		return nil
	}
	lines, found := strings.CutSuffix(string(contents), "\n")
	if !found {
		return fmt.Errorf("the rollback replay's template relations and columns in %s end in a line with no newline", path)
	}
	for _, line := range strings.Split(lines, "\n") {
		entry, ok := replayCatalogEntry(line)
		if !ok {
			return fmt.Errorf("the rollback replay's template relations and columns in %s hold %q, which is neither a schema and a relation nor a schema, a table and a column, each a nonempty name quoted as a Go string and split by one space", path, line)
		}
		catalog[entry] = true
	}
	return nil
}

func replayCatalogEntry(line string) (column, bool) {
	var names []string
	rest := line
	for {
		quoted, err := strconv.QuotedPrefix(rest)
		if err != nil || !strings.HasPrefix(quoted, `"`) {
			return column{}, false
		}
		name, err := strconv.Unquote(quoted)
		if err != nil || name == "" {
			return column{}, false
		}
		names = append(names, name)
		rest = rest[len(quoted):]
		if rest == "" {
			break
		}
		var found bool
		if rest, found = strings.CutPrefix(rest, " "); !found {
			return column{}, false
		}
	}
	switch len(names) {
	case 2:
		return column{relation: relation{schema: names[0], table: names[1]}}, true
	case 3:
		return column{relation: relation{schema: names[0], table: names[1]}, name: names[2]}, true
	}
	return column{}, false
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
	chain := filepath.Join(previousTree, daemon, "internal/testrollback/rollback.go")
	source, err = os.ReadFile(chain)
	if err != nil {
		return "", fmt.Errorf("read the previous daemon's way-back chain: %w", err)
	}
	if body, err = injectReplayWaysBack(string(source)); err != nil {
		return "", err
	}
	replacements[chain] = filepath.Join(base, "testrollback.go")
	if err := os.WriteFile(replacements[chain], []byte(body), 0o600); err != nil {
		return "", err
	}
	hook := filepath.Join(filepath.Dir(chain), replayWaysBackHook)
	if _, err := os.Lstat(hook); !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("the previous daemon's way-back chain package already has %s: %v", replayWaysBackHook, err)
	}
	replacements[hook] = filepath.Join(base, replayWaysBackHook)
	if err := os.WriteFile(replacements[hook], []byte(replayWaysBackSource), 0o600); err != nil {
		return "", err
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
	} else if columns := os.Getenv("`+replayColumns+`"); columns != "" {
		cmd := exec.CommandContext(ctx, os.Getenv("LEGION_ROLLBACK_APPLIER"), "--read-columns", columns)
		cmd.Env = append(os.Environ(), "LEGION_ROLLBACK_MIGRATION_DSN="+templateURL)
		if output, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("read the relations and columns of the previous test template: %w\n%s", err, output)
		}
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

// injectReplayWaysBack starts the previous release's chain of ways back with the candidate's own, as
// an operator rolls back a database the candidate migrated.
func injectReplayWaysBack(source string) (string, error) {
	const run = "func Run(t testing.TB, below, through int, projects []string, exec func(string) error) {\n\tt.Helper()\n"
	if strings.Count(source, run) != 1 {
		return "", errors.New("the previous daemon's way-back chain has no recognized testrollback.Run")
	}
	return strings.Replace(source, run, run+"\trollbackReplayWaysBack(t, projects, exec)\n", 1), nil
}

const replayWaysBackHook = "rollback_replay_ways_back.go"

// replayWaysBackSource runs, on the candidate-migrated run, the way back of each candidate migration
// the database records, newest first, before the chain of the previous release's ways back. It asks
// the database through exec, so a database that the candidate never migrated runs none of them. A way
// back that keeps its schema_version row runs once in a test: after it, the database still records its
// migration. The memory is kept for the test, not for the database, and is never emptied: a test that
// runs the chain on a second database the candidate migrated, or rolls such a migration forward again,
// skips that way back there, so its previous chain runs on the candidate's schema. That can fail a test
// that an operator's rollback would pass, a false refusal. It also leaves a failure of that way back
// on the second database unseen; its first run in the test still shows such a failure. A project key is
// checked as Run checks it.
const replayWaysBackSource = `package testrollback

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

var rollbackReplayRan = struct {
	sync.Mutex
	versions map[testing.TB]map[int]bool
}{versions: map[testing.TB]map[int]bool{}}

func rollbackReplayWaysBack(t testing.TB, projects []string, exec func(string) error) {
	t.Helper()
	dir := os.Getenv("LEGION_ROLLBACK_MIGRATIONS")
	if dir == "" {
		return
	}
	data, err := os.ReadFile(filepath.Join(dir, "` + replayWaysBack + `"))
	if err != nil {
		t.Fatalf("rollback replay: read the candidate's ways back: %v", err)
	}
	var newer []struct {
		Version     int
		Name        string
		Block       string
		KeepsItsRow bool
	}
	if err := json.Unmarshal(data, &newer); err != nil {
		t.Fatalf("rollback replay: read the candidate's ways back: %v", err)
	}
	for _, wayBack := range newer {
		rollbackReplayRan.Lock()
		ran := rollbackReplayRan.versions[t][wayBack.Version]
		rollbackReplayRan.Unlock()
		if ran {
			continue
		}
		unrecorded := fmt.Sprintf("rollback replay: version %d is not recorded", wayBack.Version)
		probe := fmt.Sprintf("do $rollback_replay$ begin if not exists (select from schema_version where version = %d) then "+
			"raise exception '%s'; end if; end $rollback_replay$;", wayBack.Version, unrecorded)
		if err := exec(probe); err != nil {
			if strings.Contains(err.Error(), unrecorded) {
				continue
			}
			t.Fatalf("rollback replay: ask whether the database records %s: %v", wayBack.Name, err)
		}
		blocks := []string{wayBack.Block}
		if strings.Contains(wayBack.Block, "<PROJECT>") {
			if len(projects) == 0 {
				t.Fatalf("rollback replay: the candidate's way back of %s names <PROJECT>, but the test supplied no project", wayBack.Name)
			}
			blocks = nil
			for _, project := range projects {
				if project == "" || strings.Contains(project, "<PROJECT>") {
					t.Fatalf("rollback replay: the candidate's way back of %s needs a project key, got %q", wayBack.Name, project)
				}
				blocks = append(blocks, strings.ReplaceAll(wayBack.Block, "<PROJECT>", project))
			}
		}
		for _, block := range blocks {
			if err := exec(block); err != nil {
				t.Fatalf("rollback replay: run the candidate's way back of %s before the previous release's: %v", wayBack.Name, err)
			}
		}
		if wayBack.KeepsItsRow {
			rollbackReplayRan.Lock()
			if rollbackReplayRan.versions[t] == nil {
				rollbackReplayRan.versions[t] = map[int]bool{}
			}
			rollbackReplayRan.versions[t][wayBack.Version] = true
			rollbackReplayRan.Unlock()
		}
	}
}
`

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
	long      []string
	reports   []replayReport
	records   []replayStoreEntry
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
	catalog   map[column]bool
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
	replayIdentifier   = regexp.MustCompile(`[A-Za-z0-9_$]+`)
	replayTraceSummary = regexp.MustCompile(`^sqlcheck: (?:no statement was sent under a tree scope, so this binary's tests checked none` +
		`|[0-9]+ statements sent under a tree scope; [0-9]+ of them the daemon's reads of tree state across the project, or not classed)$`)
	replayElapsed = regexp.MustCompile(`^[0-9]+\.[0-9]{3}s$`)
)

const replayNameDelimiters = " \t\n'(),.;:=/?[]"

const replaySplitLine = 4096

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
	if len(line) >= replaySplitLine {
		test.long = append(test.long, line)
	}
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
		if replayApplied.MatchString(line) {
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
		if entry, ok := replayStoreRecord(line); ok {
			test.records = append(test.records, entry)
			return
		}
	}
	if test.name != "" && kind != "frame" && !strings.HasPrefix(line, "    ") {
		test.unplaced = append(test.unplaced, line)
	}
	test.lines = append(test.lines, line)
}

func newReplaySuite() replaySuite {
	return replaySuite{cases: map[string]*replayCase{}, packages: map[string]*replayCase{}, databases: map[string]bool{}, catalog: map[column]bool{}}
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
	for _, entry := range test.records {
		problems = append(problems, fmt.Errorf("UNKNOWN: an output event with a store logger record has no Package: %q", entry.line))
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
	return errors.Join(problems...)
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
	var uncovered []string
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
				uncovered = append(uncovered, name)
			}
		case old.result == "pass" && next.result == "pass" && next.clone:
			covered[next.pkg] = true
			withClone++
		case old.result == "pass" && next.result == "pass":
			withoutClone++
		}
	}
	fmt.Fprintf(out, "%d tests passed on both schemas and used a candidate-migrated database. %d passed on both without using that database.\n", withClone, withoutClone)
	read := 0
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
				uncovered = append(uncovered, pkg+" package")
			}
		}
		untouchedRecords, migratedRecords := baseline.storeRecords(pkg), migrated.storeRecords(pkg)
		read += untouchedRecords.count() + migratedRecords.count()
		if err := compareReplayRecords(out, pkg, untouchedRecords, migratedRecords); err != nil {
			problems = append(problems, err)
		}
		if !covered[pkg] {
			problems = append(problems, fmt.Errorf("%s had no passing test against a candidate-migrated database", pkg))
		}
	}
	if read == 0 {
		const unread = "UNKNOWN: no store logger record was read on either schema in any replay package"
		fmt.Fprintln(out, unread)
		problems = append(problems, errors.New(unread))
	}
	reportUncovered(out, uncovered)
	return errors.Join(problems...)
}

// reportUncovered ends the replay's output with how many previous tests, subtests and package
// outputs it leaves out because each fails the same way on both schemas, and their names. A parent
// test and each of its subtests that fails count one each, as each has its own line in the long
// output above; this line holds them all, even when there are none. On GitHub Actions the same
// words are a warning annotation of the run.
func reportUncovered(out io.Writer, names []string) {
	line := fmt.Sprintf("%d previous daemon tests, subtests or package outputs fail the same way on both schemas, so the replay does not cover them", len(names))
	if len(names) == 1 {
		line = "1 previous daemon test, subtest or package output fails the same way on both schemas, so the replay does not cover it"
	}
	if len(names) > 0 {
		line += ": " + strings.Join(names, ", ")
	}
	fmt.Fprintln(out, line)
	if len(names) > 0 && os.Getenv("GITHUB_ACTIONS") == "true" {
		fmt.Fprintf(out, "::warning title=Daemon rollback replay::%s\n", strings.NewReplacer("%", "%25", "\r", "%0D", "\n", "%0A").Replace(line))
	}
}
