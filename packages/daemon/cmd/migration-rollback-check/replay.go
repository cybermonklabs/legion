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

	pgquery "github.com/pganalyze/pg_query_go/v6"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

const replayDSN = "LEGION_ROLLBACK_MIGRATION_DSN"
const replayMarker = "rollback replay applied candidate migrations: "
const replayClone = "rollback replay used a candidate-migrated clone"
const replayDatabases = "LEGION_ROLLBACK_DATABASES"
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

func replayMigrations(out io.Writer, previous, release, candidate string, pending int, indexes []indexCheck, added []string) error {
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
	tree, overlay, err := prepareReplayPrevious(base, previous, migrationsDir)
	if err != nil {
		return err
	}
	binary, err := os.Executable()
	if err != nil {
		return err
	}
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
	return replaySchemas(out, release, tree, base, binary, migrationsDir, pending, added)
}

// prepareReplayPrevious prepares below base what the replay needs before it compiles the previous
// release's tests: their tree, extracted from the commit previous; the ways back of the candidate
// migrations in migrationsDir; the overlay that the replay compiles them with; and the change base of
// their store migrations. It returns the daemon directory of the tree and the path of the overlay.
func prepareReplayPrevious(base, previous, migrationsDir string) (tree, overlay string, err error) {
	previousTree := filepath.Join(base, "previous")
	if err := os.Mkdir(previousTree, 0o700); err != nil {
		return "", "", err
	}
	if err := extractTree(previous, previousTree); err != nil {
		return "", "", err
	}
	if err := writeReplayWaysBack(migrationsDir, filepath.Join(previousTree, daemon+"/internal/store/migrations")); err != nil {
		return "", "", err
	}
	if overlay, err = prepareReplayOverlay(base, previousTree); err != nil {
		return "", "", err
	}
	if err := writeReplayMigrationBase(base, previous); err != nil {
		return "", "", err
	}
	return filepath.Join(previousTree, daemon), overlay, nil
}

// replaySchemas runs the previous daemon's test binaries in buildDir on the untouched schema, then on
// the candidate-migrated one, and compares the runs. added holds each column that the candidate
// migrations add, as <table>.<column>. On the candidate-migrated schema it leaves out each subtest one
// level below a test that newColumnSubtests names, and says so.
func replaySchemas(out io.Writer, release, tree, buildDir, binary, migrationsDir string, pending int, added []string) error {
	fmt.Fprintln(out, "Run previous daemon database tests on the untouched release schema")
	baseline, baselineErr := runReplayTests(out, tree, buildDir, binary, "", pending, nil)
	skip := newColumnSubtests(baseline, added)
	fmt.Fprintln(out, "Run previous daemon database tests on the candidate-migrated schema")
	migrated, migratedErr := runReplayTests(out, tree, buildDir, binary, migrationsDir, pending, skip)
	for _, column := range skip {
		fmt.Fprintf(out, "Left out on the candidate-migrated schema: any subtest named %s one level below a test; the candidate migrations add that column, and no subtest of that name ran on the untouched %s schema\n", column, release)
	}
	return errors.Join(baselineErr, migratedErr, compareReplay(out, release, baseline, migrated))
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

// newColumnSubtests returns, sorted, each column of added, <table>.<column>, that is the name of no
// subtest one level below a test of the untouched run. A previous daemon test can read the columns of a
// table and run a subtest named for each, and fail one for a column it does not know, as 49.0.0's
// TestEveryIntegerColumnOfAClaimWriteIsCheckedBeforeTheStatement does. On the candidate-migrated schema
// such a test runs a subtest for each column the candidate adds, which has no untouched result to
// compare, and its failure also fails the test. A column that named a subtest on the untouched schema
// stays in the run, so the comparison still judges that subtest.
func newColumnSubtests(baseline replaySuite, added []string) []string {
	untouched := map[string]bool{}
	for _, test := range baseline.cases {
		if _, subtest, ok := strings.Cut(test.name, "/"); ok && !strings.Contains(subtest, "/") {
			untouched[subtest] = true
		}
	}
	var columns []string
	for _, column := range added {
		if !untouched[column] {
			columns = append(columns, column)
		}
	}
	slices.Sort(columns)
	return slices.Compact(columns)
}

// addedColumns returns each column that sql adds to a table, as <table>.<column> with no schema: the
// columns of each CREATE TABLE and of each ADD COLUMN of an ALTER TABLE. An attribute that ALTER TYPE
// adds is not a table's column. It returns nil for SQL the parser refuses, which the static check
// refuses before any replay.
func addedColumns(sql string) []string {
	tree, err := pgquery.Parse(sql)
	if err != nil {
		return nil
	}
	var columns []string
	for _, statement := range tree.GetStmts() {
		stmt := statement.GetStmt()
		if create := stmt.GetCreateStmt(); create != nil {
			for _, element := range create.GetTableElts() {
				if def := element.GetColumnDef(); def != nil {
					columns = append(columns, create.GetRelation().GetRelname()+"."+def.GetColname())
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
				columns = append(columns, alter.GetRelation().GetRelname()+"."+def.GetColname())
			}
		}
	}
	return columns
}

// runReplayTests runs each replayed package's test binary and merges the results. It leaves out each
// subtest one level below a test whose name is in skip.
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
	// go test splits a -test.skip pattern at each | and / outside parentheses and tries the alternatives in
	// order: it skips a test when the first alternative that matches its name matches all of it. An
	// alternative that starts with / matches each top-level test in part, so it must come after
	// replayTestSkip, or the two old catalog assertions would run; it matches all of a name only for a
	// subtest one level down whose own name its second element matches.
	pattern := replayTestSkip
	if len(skip) > 0 {
		pattern += "|/^(" + strings.Join(replayQuoted(skip), "|") + ")$"
	}
	test := exec.CommandContext(ctx, filepath.Join(buildDir, filepath.Base(pkg)+".test"),
		"-test.v=test2json", "-test.paniconexit0", "-test.timeout="+timeout.String(), "-test.count=1", "-test.skip", pattern)
	test.Dir = filepath.Join(tree, strings.TrimPrefix(pkg, replayModule))
	test.Env = append(test.Environ(), "LEGION_ROLLBACK_APPLIER="+binary, "LEGION_ROLLBACK_MIGRATIONS="+migrationsDir,
		"LEGION_ROLLBACK_EXPECTED="+strconv.Itoa(pending), replayDatabases+"="+databases.Name(),
		"RUNFILES_DIR="+filepath.Join(buildDir, replayRunfiles), "DAEMON_MIGRATION_BASE_STATE="+replayMigrationBase)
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

// replayRunfiles is the directory of the replay's build directory that stands for the runfiles that
// Bazel gives the previous release's tests, and replayMigrationBase is the path in it of the state
// file of the store migrations' change base, which the tests read through RUNFILES_DIR and
// DAEMON_MIGRATION_BASE_STATE (migrationtest.LoadBase).
const replayRunfiles = "runfiles"
const replayMigrationBase = "daemon_migrations_base/state"

// writeReplayMigrationBase writes below base the two files that migrationtest.LoadBase reads for the
// previous release's tests, as the repository @daemon_migrations_base holds them for a Bazel test
// (bazel/change_base.bzl): the state file, which says base, and files.tar beside it, which holds the
// store migrations of the commit previous at their paths in the tree. previous is the commit that the
// check was given as the previous release; for a release, it is a commit that main holds. The replay
// builds the tests outside Bazel, which gives them no runfiles, so runReplayPackage points
// RUNFILES_DIR at the runfiles directory below base and DAEMON_MIGRATION_BASE_STATE at the state file
// in it. Without the two files, migrationtest.LoadBase skips its test, and fails it where
// GITHUB_ACTIONS is true, as on the release runner, on both schemas.
func writeReplayMigrationBase(base, previous string) error {
	state := filepath.Join(base, replayRunfiles, filepath.FromSlash(replayMigrationBase))
	if err := os.MkdirAll(filepath.Dir(state), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(state, []byte("base\n"), 0o600); err != nil {
		return err
	}
	archive := exec.Command("git", "archive", "--format=tar", "-o", filepath.Join(filepath.Dir(state), "files.tar"), previous, daemon+"/internal/store/migrations/")
	archive.Stderr = os.Stderr
	if err := archive.Run(); err != nil {
		return fmt.Errorf("archive the store migrations of previous release %s as the change base of its tests: %w", previous, err)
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
